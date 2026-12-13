// paper-terminal runs as the Linux user who owns the Paper tmux session.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Crosis47/PaperMCDash/internal/control"
)

type pane struct {
	session, id, pid string
	width, height    int
}

func main() {
	target := flag.String("target", "", "Paper tmux pane, e.g. paper:0.0")
	socket := flag.String("socket", "", "Unix socket in a private shared directory")
	launcher := flag.String("start-script", os.Getenv("PAPER_START_SCRIPT"), "absolute path to an executable that starts Paper in detached tmux")
	flag.Parse()
	if *launcher != "" && !filepath.IsAbs(*launcher) {
		log.Fatal("Use an absolute path for the Paper startup script")
	}
	if *target == "" || !filepath.IsAbs(*socket) {
		log.Fatal("Specify -target and an absolute -socket path")
	}
	if _, err := exec.LookPath("tmux"); err != nil {
		log.Fatal(err)
	}
	listener, err := net.Listen("unix", *socket)
	if err != nil {
		log.Fatal(err)
	}
	defer listener.Close()
	if err = os.Chmod(*socket, 0660); err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	controls := &serverControls{target: *target, launcher: *launcher}
	controlSocket := *socket + ".control"
	controlListener, err := net.Listen("unix", controlSocket)
	if err != nil {
		log.Fatal(err)
	}
	defer controlListener.Close()
	if err = os.Chmod(controlSocket, 0660); err != nil {
		log.Fatal(err)
	}
	go controls.listen(ctx, controlListener)
	go func() { <-ctx.Done(); listener.Close() }()
	log.Printf("Serving pane %s on %s", *target, *socket)
	for {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		go func() {
			defer conn.Close()
			if err := serve(ctx, conn, *target, false); err != nil && !errors.Is(err, io.EOF) && ctx.Err() == nil {
				log.Printf("Terminal disconnected: %v", err)
			}
		}()
	}
}

// A shell waiting for Java would receive subsequent keystrokes when Java exits.
// Require the pane's original process to have exec'd Java itself.
func inspect(ctx context.Context, target string) (pane, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	const format = "#{session_id} #{pane_id} #{pane_pid} #{pane_width} #{pane_height} " +
		"#{pane_dead} #{synchronize-panes} #{destroy-unattached} #{exit-unattached} #{pane_in_mode}"
	out, err := exec.CommandContext(ctx, "tmux", "display-message", "-p", "-t", target, format).Output()
	if err != nil {
		return pane{}, err
	}
	fields := strings.Fields(string(out))
	if len(fields) != 10 || strings.Join(fields[5:], " ") != "0 0 off 0 0" {
		return pane{}, errors.New("need a live pane outside copy mode with synchronize-panes, destroy-unattached and exit-unattached off")
	}
	p := pane{session: fields[0], id: fields[1], pid: fields[2]}
	p.width, _ = strconv.Atoi(fields[3])
	p.height, _ = strconv.Atoi(fields[4])
	exe, err := os.Readlink("/proc/" + p.pid + "/exe")
	if err != nil || filepath.Base(exe) != "java" {
		return pane{}, errors.New("start Paper with exec java in a dedicated pane")
	}
	return p, nil
}

func (p pane) matches(current pane, fit bool) bool {
	if fit {
		current.width, current.height = p.width, p.height
	}
	return current == p
}

func serve(parent context.Context, conn net.Conn, target string, fit bool) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	p, err := inspect(ctx, target)
	if err != nil {
		return err
	}
	// ignore-size lets normal clients take priority. tmux remembers our
	// refresh-client dimensions and uses them again after SSH detaches.
	cmd := exec.CommandContext(ctx, "tmux", "-C", "attach-session", "-E", "-f", "ignore-size", "-t", p.session)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	if err = cmd.Start(); err != nil {
		return err
	}
	defer func() { cancel(); stdin.Close(); cmd.Wait() }()
	context.AfterFunc(ctx, func() { conn.Close() })
	lines := bufio.NewScanner(stdout)
	lines.Buffer(nil, 4<<20)
	if _, err = fmt.Fprintf(stdin, "display-message -p -t %s \"#{pane_id} #{pane_pid} #{pane_width} #{pane_height} #{cursor_x} #{cursor_y}\" ; capture-pane -pe -S -1000 -t %s\n", p.id, p.id); err != nil {
		return err
	}
	if err = p.snapshot(lines, conn, fit); err != nil {
		return err
	}
	go func() {
		defer cancel()
		p.input(ctx, conn, stdin, fit)
	}()
	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if current, err := inspect(ctx, p.id); err != nil || !p.matches(current, fit) {
					cancel()
					return
				}
			}
		}
	}()
	prefix := "%output " + p.id + " "
	for lines.Scan() {
		line := lines.Text()
		if strings.HasPrefix(line, prefix) {
			if _, err = conn.Write(unescape(line[len(prefix):])); err != nil {
				return err
			}
		} else if strings.HasPrefix(line, "%exit") || strings.HasPrefix(line, "%error ") || strings.HasPrefix(line, "%session-changed ") {
			return io.EOF
		}
	}
	return lines.Err()
}

// Control mode encloses each command response in matching numbered blocks.
// Ignore events before capture, since the snapshot already includes that output.
func response(lines *bufio.Scanner) ([]string, error) {
	for lines.Scan() {
		header := lines.Text()
		if strings.HasPrefix(header, "%exit") {
			break
		}
		if !strings.HasPrefix(header, "%begin ") {
			continue
		}
		suffix := strings.TrimPrefix(header, "%begin")
		var result []string
		for lines.Scan() {
			line := lines.Text()
			if line == "%error"+suffix {
				return nil, errors.New("tmux command failed")
			}
			if line == "%end"+suffix {
				return result, nil
			}
			result = append(result, line)
		}
	}
	return nil, io.ErrUnexpectedEOF
}

func (p pane) snapshot(lines *bufio.Scanner, w io.Writer, fit bool) error {
	if _, err := response(lines); err != nil {
		return err
	} // attach
	info, err := response(lines)
	if err != nil || len(info) != 1 {
		return errors.New("missing pane information")
	}
	var current pane
	var x, y int
	current.session = p.session
	_, err = fmt.Sscan(info[0], &current.id, &current.pid, &current.width, &current.height, &x, &y)
	if err != nil || !p.matches(current, fit) || current.width < 1 || current.height < 1 {
		return errors.New("pane changed during attach")
	}
	rows, err := response(lines)
	if err != nil {
		return err
	}
	// Delimit the initial screen so xterm can restore the cursor before reflow.
	data := strings.Join(rows, "\r\n") + fmt.Sprintf("\x1b[0m\x1b[%d;%dH", y+1, x+1)
	header := fmt.Sprintf("%d %d", current.width, current.height)
	if fit {
		header += " " + strconv.Itoa(len(data))
	}
	if _, err = fmt.Fprintln(w, header); err != nil {
		return err
	}
	_, err = io.WriteString(w, data)
	return err
}

var escapedByte = regexp.MustCompile("\\\\[0-3][0-7][0-7]")

func unescape(line string) []byte {
	return escapedByte.ReplaceAllFunc([]byte(line), func(code []byte) []byte {
		return []byte{(code[1]-'0')*64 + (code[2]-'0')*8 + code[3] - '0'}
	})
}

func (p pane) input(ctx context.Context, r io.Reader, w io.Writer, fit bool) {
	buf := make([]byte, 1024)
	decoder := json.NewDecoder(r)
	for {
		var in control.TerminalInput
		if fit {
			if decoder.Decode(&in) != nil || len(in.Keys) > 16<<10 {
				return
			}
		} else {
			n, err := r.Read(buf)
			if err != nil {
				return
			}
			in.Keys = buf[:n]
		}
		current, err := inspect(ctx, p.id)
		if err != nil || !p.matches(current, fit) {
			return
		}
		if in.ValidSize() {
			if _, err := fmt.Fprintf(w, "refresh-client -C %d,%d\n", in.Cols, in.Rows); err != nil {
				return
			}
			continue
		}
		if len(in.Keys) == 0 || in.Cols != 0 || in.Rows != 0 {
			return
		}
		// Only hexadecimal byte arguments enter tmux's command parser.
		var command strings.Builder
		fmt.Fprintf(&command, "send-keys -H -t %s", p.id)
		for _, b := range in.Keys {
			fmt.Fprintf(&command, " %02x", b)
		}
		command.WriteByte('\n')
		if _, err = io.WriteString(w, command.String()); err != nil {
			return
		}
	}
}
