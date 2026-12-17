package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gurkankaymak/hocon"
	"github.com/pelletier/go-toml/v2"
	"github.com/tidwall/jsonc"
	"mvdan.cc/sh/v3/syntax"
)

var editorFormats = map[string]string{
	".sh": "shell", ".bash": "bash",
	".yml": "yaml", ".yaml": "yaml", ".json": "json", ".mcmeta": "json", ".jsonc": "jsonc",
	".properties": "properties", ".ini": "ini", ".toml": "toml", ".xml": "xml",
	".conf": "hocon", ".hocon": "hocon", ".txt": "text", ".md": "markdown", ".markdown": "markdown", ".log": "log",
}

func editorFormat(name string) string {
	switch path.Base(name) {
	case ".bashrc", ".bash_profile", ".bash_logout", ".bash_aliases":
		return "bash"
	case ".profile":
		return "shell"
	}
	return editorFormats[strings.ToLower(path.Ext(name))]
}

var bashShebang = regexp.MustCompile(`^#![ \t]*(?:\S*/)?(?:env[ \t]+(?:-S[ \t]+)?)?bash(?:\s|$)`)

func scriptFormat(format, text string) string {
	if format == "shell" && bashShebang.MatchString(strings.TrimPrefix(text, "\ufeff")) {
		return "bash"
	}
	return format
}

func (m *fileManager) saveText(w http.ResponseWriter, r *http.Request, root *os.Root, relative string) {
	if r.Header.Get("If-Match") == "" {
		writeError(w, http.StatusPreconditionRequired, "Open the file before saving it")
		return
	}
	content, err, ok := checkedText(w, r, relative)
	if !ok {
		return
	}
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	m.replaceFile(w, r, root, relative, strings.NewReader(content), true)
}

func validateText(w http.ResponseWriter, r *http.Request, _ *os.Root, relative string) {
	_, err, ok := checkedText(w, r, relative)
	if !ok {
		return
	}
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"valid": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"valid": true})
}

func checkedText(w http.ResponseWriter, r *http.Request, relative string) (string, error, bool) {
	format := editorFormat(relative)
	if format == "" || format == "log" || (strings.HasPrefix(r.URL.Path, "/api/files/yaml") && format != "yaml") {
		writeError(w, http.StatusBadRequest, "Choose an editable configuration or text file")
		return "", nil, false
	}
	if r.Header.Get("Content-Type") != "text/plain; charset=utf-8" {
		writeError(w, http.StatusUnsupportedMediaType, "Expected UTF-8 text")
		return "", nil, false
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, filePreviewLimit))
	if err != nil {
		writeFileBodyError(w, err)
		return "", nil, false
	}
	text := string(data)
	if !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
		writeError(w, http.StatusBadRequest, "Expected UTF-8 text without null bytes")
		return "", nil, false
	}
	format = scriptFormat(format, text)
	if override := r.URL.Query().Get("format"); override != "" && !strings.HasPrefix(r.URL.Path, "/api/files/yaml") {
		format = override
	}
	return text, syntaxErrorFor(format, strings.TrimPrefix(text, "\ufeff")), true
}

var hoconPosition = regexp.MustCompile(` at: ([0-9]+):([0-9]+), `)

func syntaxErrorFor(format, text string) error {
	switch format {
	case "text", "markdown":
		return nil
	case "shell", "bash":
		dialect := syntax.LangPOSIX
		if format == "bash" {
			dialect = syntax.LangBash
		}
		// Parsing only. Never invoke a shell or evaluate commands in a draft.
		_, err := syntax.NewParser(syntax.Variant(dialect)).Parse(strings.NewReader(strings.ReplaceAll(text, "\r\n", "\n")), "")
		switch e := err.(type) {
		case syntax.ParseError:
			return fmt.Errorf("line %d, column %d: %s", e.Pos.Line(), e.Pos.Col(), e.Text)
		case syntax.LangError:
			return fmt.Errorf("line %d, column %d: %s", e.Pos.Line(), e.Pos.Col(), strings.TrimPrefix(e.Error(), e.Pos.String()+": "))
		}
		return err
	case "yaml":
		return yamlSyntaxError(text)
	case "properties", "ini":
		return checkSettings(text, format == "ini")
	case "toml":
		var doc map[string]any
		err := toml.Unmarshal([]byte(text), &doc)
		if parse, ok := errors.AsType[*toml.DecodeError](err); ok {
			line, column := parse.Position()
			return fmt.Errorf("line %d, column %d: %w", line, column, err)
		}
		return err
	case "json", "jsonc":
		data := []byte(text)
		if format == "jsonc" {
			data = jsonc.ToJSON(data)
		}
		var raw json.RawMessage
		err := json.Unmarshal(data, &raw)
		if parse, ok := errors.AsType[*json.SyntaxError](err); ok {
			return fmt.Errorf("line %d: %w", 1+strings.Count(text[:parse.Offset], "\n"), err)
		}
		return err
	case "xml":
		decoder := xml.NewDecoder(strings.NewReader(text))
		depth, roots := 0, 0
		for {
			token, err := decoder.Token()
			line, _ := decoder.InputPos()
			if err == io.EOF {
				if roots == 0 {
					return fmt.Errorf("line %d: expected a root element", line)
				}
				return nil
			}
			if err != nil {
				return err
			}
			switch t := token.(type) {
			case xml.StartElement:
				seen := make(map[xml.Name]bool, len(t.Attr))
				for _, attr := range t.Attr {
					if seen[attr.Name] {
						return fmt.Errorf("line %d: duplicate attribute %s", line, attr.Name.Local)
					}
					seen[attr.Name] = true
				}
				if depth == 0 {
					roots++
				}
				if roots > 1 {
					return fmt.Errorf("line %d: multiple root elements", line)
				}
				depth++
			case xml.EndElement:
				depth--
			case xml.CharData:
				if depth == 0 && strings.TrimSpace(string(t)) != "" {
					return fmt.Errorf("line %d: text outside root element", line)
				}
			}
		}
	case "hocon":
		// Parse local syntax only. The library otherwise reads include targets
		// even in unresolved mode. Mask standalone directives and reserve the
		// scanner keyword everywhere else before passing any text to it.
		local := hoconInclude.ReplaceAllString(text, "")
		_, err := hocon.ParseStringUnresolved(strings.ReplaceAll(local, "include", "includ_"))
		if err != nil {
			return errors.New(hoconPosition.ReplaceAllString(err.Error(), " at line $1, column $2: "))
		}
		return nil
	default:
		return errors.New("Unsupported editor format")
	}
}

const hoconQuoted = `"(?:[^"\\\r\n]|\\.)*"`
const hoconTarget = `(?:` + hoconQuoted + `|(?:file|url|classpath)[ \t]*\([ \t]*` + hoconQuoted + `[ \t]*\))`

var hoconInclude = regexp.MustCompile(`(?m)^[ \t]*include[ \t]+(?:` + hoconTarget + `|required[ \t]*\([ \t]*` + hoconTarget + `[ \t]*\))[ \t]*,?[ \t]*(?:(?:#|//).*)?\r?$`)

func checkSettings(text string, ini bool) error {
	continued := false
	for index, line := range strings.Split(text, "\n") {
		line = strings.TrimLeft(line, " \t\f")
		if ini {
			if line == "" || strings.HasPrefix(line, ";") || strings.HasPrefix(line, "#") {
				continue
			}
			if line[0] == '[' {
				section, rest, closed := strings.Cut(line[1:], "]")
				rest = strings.TrimSpace(rest)
				if !closed || strings.TrimSpace(section) == "" || (rest != "" && rest[0] != ';' && rest[0] != '#') {
					return fmt.Errorf("line %d: invalid section header", index+1)
				}
			} else if strings.IndexAny(line, "=:") <= 0 {
				return fmt.Errorf("line %d: expected key=value", index+1)
			}
			continue
		}
		if !continued && (strings.HasPrefix(line, "#") || strings.HasPrefix(line, "!")) {
			continue
		}
		continued = false
		for i := 0; i < len(line); i++ {
			if line[i] != '\\' {
				continue
			}
			i++
			if i == len(line) {
				continued = true
				break
			}
			if line[i] == 'u' {
				for j := 0; j < 4; j++ {
					i++
					if i >= len(line) || !strings.ContainsRune("0123456789abcdefABCDEF", rune(line[i])) {
						return fmt.Errorf("line %d: Unicode escapes require four hexadecimal digits", index+1)
					}
				}
			}
		}
	}
	return nil
}

func (m *fileManager) backupText(ctx context.Context, root, name string, data []byte) error {
	if m.db == nil {
		return errors.New("version storage unavailable")
	}
	tx, err := m.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Retrying a failed replacement must not evict older versions.
	_, err = tx.ExecContext(ctx, `INSERT INTO file_versions(root,path,saved,content)
		SELECT ?,?,?,? WHERE ? IS NOT (
			SELECT content FROM file_versions WHERE root=? AND path=? ORDER BY id DESC LIMIT 1
		)`, root, name, time.Now().UTC().Format(time.RFC3339Nano), string(data), string(data), root, name)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM file_versions WHERE id IN
		(SELECT id FROM file_versions WHERE root=? AND path=? ORDER BY id DESC LIMIT -1 OFFSET 20)`, root, name)
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (m *fileManager) fileVersions(w http.ResponseWriter, r *http.Request, root *os.Root, name string) {
	info, err := fileInfo(root, name)
	if err != nil || !info.Mode().IsRegular() || m.db == nil {
		writeError(w, http.StatusNotFound, "File history unavailable")
		return
	}
	if id := r.URL.Query().Get("id"); id != "" {
		var content string
		err = m.db.QueryRowContext(r.Context(), "SELECT content FROM file_versions WHERE root=? AND path=? AND id=?", root.Name(), name, id).Scan(&content)
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "Backup no longer available")
			return
		}
		if err != nil {
			fileError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"text": content})
		return
	}
	rows, err := m.db.QueryContext(r.Context(), "SELECT id,saved,length(CAST(content AS BLOB)) FROM file_versions WHERE root=? AND path=? ORDER BY id DESC", root.Name(), name)
	if err != nil {
		fileError(w, err)
		return
	}
	defer rows.Close()
	type version struct {
		ID    int64  `json:"id"`
		Saved string `json:"saved"`
		Size  int    `json:"size"`
	}
	versions := []version{}
	for rows.Next() {
		var item version
		if err := rows.Scan(&item.ID, &item.Saved, &item.Size); err != nil {
			fileError(w, err)
			return
		}
		versions = append(versions, item)
	}
	if err := rows.Err(); err != nil {
		fileError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, versions)
}
