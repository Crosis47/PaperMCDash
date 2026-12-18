package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Crosis47/PaperMCDash/internal/control"
)

type serverControls struct {
	target, launcher string
	mu               sync.Mutex
	pending, failure string
	deadline         time.Time
}

func (s *serverControls) listen(ctx context.Context, listener net.Listener) {
	for {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		go func() {
			defer conn.Close()
			conn.SetDeadline(time.Now().Add(6 * time.Second))
			var req control.Request
			if json.NewDecoder(io.LimitReader(conn, 4096)).Decode(&req) != nil {
				return
			}
			// Upgrade this connection only after explicit negotiation. Older
			// dashboards still use the raw keystroke socket.
			if req.Action == "terminal" {
				conn.SetDeadline(time.Time{})
				if _, err := io.WriteString(conn, "fit\n"); err == nil {
					_ = serve(ctx, conn, s.target, true)
				}
				return
			}
			result := s.handle(ctx, req)
			result.BridgeVersion = control.Version
			result.EmptyRestart = true
			json.NewEncoder(conn).Encode(result)
		}()
	}
}

// A missing tmux server or a dead pane is startable. A live shell, a
// permission failure or an unexpected process must never trigger a second JVM.
func (s *serverControls) inspectServer(ctx context.Context) (control.Status, string, string) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	status := control.Status{State: "unknown", Message: "Cannot verify the configured tmux pane."}
	cmd := exec.CommandContext(ctx, "tmux", "display-message", "-p", "-t", s.target, "#{pane_id} #{pane_pid} #{pane_dead} #{pane_in_mode} #{synchronize-panes}")
	cmd.Env = append(os.Environ(), "LC_MESSAGES=C")
	out, err := cmd.CombinedOutput()
	fields := strings.Fields(string(out))
	if err != nil {
		msg := string(out)
		if !strings.HasPrefix(msg, "no server running on ") && !(strings.HasPrefix(msg, "error connecting to ") && strings.Contains(msg, "No such file or directory")) {
			return status, "", ""
		}
		fields = nil
	}
	if len(fields) == 0 || strings.TrimSpace(string(out)) == "0" || (len(fields) == 5 && fields[2] == "1") {
		return control.Status{State: "stopped", CanStart: s.launcher != ""}, "", ""
	}
	if len(fields) != 5 {
		return status, "", ""
	}
	exe, err := os.Readlink("/proc/" + fields[1] + "/exe")
	if err != nil || filepath.Base(exe) != "java" {
		return status, "", ""
	}
	return control.Status{State: "running", CanRestart: fields[3] == "0" && fields[4] == "0"}, fields[0], fields[1]
}

func (s *serverControls) handle(ctx context.Context, req control.Request) control.Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	status, id, pid := s.inspectServer(ctx)
	if s.pending != "" {
		if s.pending == "stopping" && status.State == "stopped" || s.pending == "starting" && status.State == "running" {
			s.pending = ""
		} else if time.Now().Before(s.deadline) {
			return control.Status{State: s.pending}
		} else {
			s.failure = "Server transition timed out. Check the host logs."
			s.pending = ""
		}
	}
	if req.Action == "status" {
		if s.failure != "" {
			status.Message = s.failure
		}
		return status
	}
	if req.Validate() != nil {
		return control.Status{State: "unknown", Message: "Invalid server action."}
	}
	s.failure = ""
	if req.Action == "start" && status.CanStart {
		s.pending = "starting"
		s.deadline = time.Now().Add(2 * time.Minute)
		go s.start(ctx)
		return control.Status{State: s.pending}
	}
	if status.State != "running" || req.Action == "start" {
		status.Message = "Server state changed or this action is unavailable."
		return status
	}
	if req.Action == "stop" {
		// Pin the process before rechecking the pane. SIGTERM runs Paper's
		// shutdown hook even when the terminal client is disconnected.
		number, err := strconv.Atoi(pid)
		if err != nil || number <= 1 {
			return control.Status{State: "unknown"}
		}
		process, err := os.FindProcess(number)
		if err == nil {
			defer process.Release()
			_, currentID, currentPID := s.inspectServer(ctx)
			if currentID == id && currentPID == pid && process.Signal(syscall.SIGTERM) == nil {
				s.pending = "stopping"
				s.deadline = time.Now().Add(2 * time.Minute)
				return control.Status{State: s.pending}
			}
		}
		status.Message = "Could not stop Paper. Check the host logs."
		return status
	}
	if !status.CanRestart {
		status.Message = "Exit tmux copy mode and disable synchronized input to restart."
		return status
	}
	// Clear the complete shared JLine buffer before submitting the plugin command.
	args := []string{"send-keys", "-t", id, "-H", "05", "15"}
	for _, b := range []byte(req.RestartCommand()) {
		args = append(args, fmt.Sprintf("%02x", b))
	}
	args = append(args, "0d")
	send, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if exec.CommandContext(send, "tmux", args...).Run() != nil {
		status.Message = "Could not confirm delivery. Check the Paper console before retrying."
	} else if req.Action == "wait-empty" || req.Action == "cancel-empty" {
		status.Message = "Command sent. Check the PaperMCDash companion status for confirmation."
	} else if req.Action != "restart" {
		status.Message = "Command sent. Check the Paper console for confirmation."
	} else {
		status.Message = "Restart request sent. Check UltimateAutoRestart’s reply in the console."
	}
	return status
}

func (s *serverControls) start(ctx context.Context) {
	launch, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(launch, s.launcher)
	cmd.Dir = filepath.Dir(s.launcher)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		log.Printf("Paper launcher: %v", err)
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.pending == "starting" {
			s.pending = ""
			s.failure = "Start script failed. Check the paper-terminal service logs."
		}
	}
}
