package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const consoleTailBytes = 64 << 10

type paperConsole struct {
	feed              healthFeed
	pluginsDir        string
	terminalSocket    string
	logPath           string
	crashDir          string
	address           string
	password          string
	executing         sync.Mutex
	completing        sync.Mutex
	completions       []consoleCompletion
	completionsExpire time.Time
}

type consoleCompletion struct {
	Name        string   `json:"name"`
	Subcommands []string `json:"subcommands,omitempty"`
}

// Paper's RCON sender can concatenate Brigadier help entries without newlines.
var consoleHelpEntry = regexp.MustCompile(`/([a-zA-Z0-9_.?-]+(?::[a-zA-Z0-9_.?-]+)?)(?:[ \t]+([^/\r\n]*))?`)
var consoleHelpLiteral = regexp.MustCompile(`^[a-zA-Z0-9_.:-]+$`)

func parseConsoleCompletions(help string) []consoleCompletion {
	completions := make([]consoleCompletion, 0)
	seen := make(map[string]bool)
	for _, entry := range consoleHelpEntry.FindAllStringSubmatch(help, -1) {
		name := entry[1]
		if seen[name] {
			continue
		}
		seen[name] = true
		completion := consoleCompletion{Name: name}
		syntax := strings.TrimSpace(entry[2])
		if syntax != "" {
			first := strings.Trim(strings.Fields(syntax)[0], "[]()")
			for _, option := range strings.Split(first, "|") {
				if consoleHelpLiteral.MatchString(option) {
					completion.Subcommands = append(completion.Subcommands, option)
				}
			}
			slices.Sort(completion.Subcommands)
			completion.Subcommands = slices.Compact(completion.Subcommands)
		}
		completions = append(completions, completion)
	}
	slices.SortFunc(completions, func(a, b consoleCompletion) int {
		return strings.Compare(a.Name, b.Name)
	})
	return completions
}

func (console *paperConsole) commandCompletions(authenticated bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !authenticated || console.address == "" {
			writeError(w, http.StatusForbidden, "Command suggestions require RCON and dashboard authentication")
			return
		}
		if !console.completing.TryLock() {
			writeError(w, http.StatusConflict, "Command suggestions are loading")
			return
		}
		defer console.completing.Unlock()
		if time.Now().After(console.completionsExpire) {
			help, err := runRCON(r.Context(), console.address, console.password, "minecraft:help")
			if err != nil {
				writeError(w, http.StatusBadGateway, err.Error())
				return
			}
			console.completions = parseConsoleCompletions(help)
			console.completionsExpire = time.Now().Add(time.Minute)
		}
		writeJSON(w, http.StatusOK, console.completions)
	}
}

func (console *paperConsole) validate(authenticated bool) error {
	if console.terminalSocket != "" && !authenticated {
		return errors.New("configure dashboard OIDC or set PPU_PASSWORD to enable the native terminal")
	}
	if console.address == "" && console.password == "" {
		return nil
	}
	host, port, err := net.SplitHostPort(console.address)
	number, portErr := strconv.ParseUint(port, 10, 16)
	if err != nil || host == "" || portErr != nil || number == 0 {
		return errors.New("set PPU_RCON_ADDRESS to a host and port")
	}
	if !validRCONInput(console.password) {
		return errors.New("set PPU_RCON_PASSWORD to the server's RCON password")
	}
	if !authenticated {
		return errors.New("configure dashboard OIDC or set PPU_PASSWORD to enable authenticated console commands")
	}
	return nil
}

func (console *paperConsole) readLog(authenticated bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		result := struct {
			LogConfigured   bool   `json:"logConfigured"`
			TerminalEnabled bool   `json:"terminalEnabled,omitempty"`
			CommandsEnabled bool   `json:"commandsEnabled"`
			Output          string `json:"output"`
			Notice          string `json:"notice,omitempty"`
		}{LogConfigured: console.logPath != "", CommandsEnabled: authenticated && console.address != ""}
		result.TerminalEnabled = authenticated && console.terminalSocket != ""
		if result.LogConfigured {
			if !authenticated && !localCredentialRequest(r) {
				writeError(w, http.StatusForbidden, "Console logs require a local connection or a dashboard password")
				return
			}
			output, err := readConsoleTail(console.logPath)
			switch {
			case errors.Is(err, os.ErrNotExist):
				result.Notice = "Waiting for the Paper console log…"
			case err != nil:
				result.Notice = "Could not read the Paper console log. Check the configured path and permissions."
			default:
				result.Output = output
			}
		}
		writeJSON(w, http.StatusOK, result)
	}
}

func readConsoleTail(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("console log must be a regular file")
	}
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	info, err = file.Stat()
	if err != nil {
		return "", err
	}
	offset := max(0, info.Size()-consoleTailBytes)
	data := make([]byte, info.Size()-offset)
	n, err := file.ReadAt(data, offset)
	if err != nil && err != io.EOF {
		return "", err
	}
	data = data[:n]
	if offset > 0 {
		if line := bytes.IndexByte(data, '\n'); line >= 0 {
			data = data[line+1:]
		}
	}
	return string(data), nil
}

func (console *paperConsole) command(authenticated bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !authenticated || console.address == "" {
			writeError(w, http.StatusForbidden, "Console commands require RCON and dashboard authentication")
			return
		}
		contentType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if contentType != "application/json" {
			writeError(w, http.StatusUnsupportedMediaType, "Expected a JSON request")
			return
		}
		var input struct {
			Command string `json:"command"`
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&input); err != nil || decoder.Decode(new(any)) != io.EOF {
			writeError(w, http.StatusBadRequest, "Invalid console request")
			return
		}
		command := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(input.Command), "/"))
		if !validRCONInput(command) {
			writeError(w, http.StatusBadRequest, "Enter a single command of up to 1,400 bytes")
			return
		}
		if !console.executing.TryLock() {
			writeError(w, http.StatusConflict, "Another console command is in progress")
			return
		}
		defer console.executing.Unlock()
		output, err := runRCON(r.Context(), console.address, console.password, command)
		if err != nil {
			writeError(w, http.StatusBadGateway, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"output": output})
	}
}
