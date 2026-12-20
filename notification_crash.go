package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"regexp"
	"runtime"
	"strings"
	"time"
)

// Match the logging thread and severity as well as the start of the message.
// Chat, plugin exceptions and early watchdog warnings are not crash evidence.
var paperServerLine = regexp.MustCompile(`^\[(\d\d:\d\d:\d\d)(?:\.\d+)?\] \[(Server thread|Paper Watchdog Thread|Server Watchdog)/(INFO|ERROR|FATAL)\](?: \[minecraft/MinecraftServer\])?: (.*)$`)

type crashMonitor struct {
	activity   func(string, string)
	onIncident func(string)
	restarting bool
	errors     map[string]exceptionBurst
	denied     map[string]time.Time
	started    bool
	file       *os.File
	info       os.FileInfo
	offset     int64
	incident   bool
	last       healthPoint
}

func (m *crashMonitor) close() {
	if m.file != nil {
		m.file.Close()
		m.file = nil
	}
}

func (m *crashMonitor) observe(line string, emit func(string)) {
	if m.activity != nil {
		if name := deniedPlayer(line); name != "" {
			m.whitelistAlert(name, time.Now())
			return
		}
	}
	parts := paperServerLine.FindStringSubmatch(line)
	if parts == nil {
		return
	}
	clock, thread, level, text := parts[1], parts[2], parts[3], parts[4]
	if thread == "Server thread" {
		m.activityLine(level, strings.TrimSpace(text))
	}
	if level == "INFO" {
		if thread == "Server thread" && strings.HasPrefix(text, "Done (") && strings.Contains(text, "For help") {
			if m.incident {
				emit("Server recovered · Paper finished starting at " + clock + " (server time).")
			}
			m.incident = false
			m.last = healthPoint{}
		}
		return
	}
	if m.incident {
		return
	}
	var reason string
	switch {
	case thread == "Paper Watchdog Thread" && strings.HasPrefix(text, "The server has stopped responding!"),
		thread == "Server Watchdog" && strings.HasPrefix(text, "A single server tick took"):
		reason = "Server watchdog timeout"
	case thread == "Server thread" && (strings.HasPrefix(text, "Encountered an unexpected exception") ||
		strings.HasPrefix(text, "This crash report has been saved to:") ||
		strings.HasPrefix(text, "We were unable to save this crash report")):
		reason = "Server crash"
	case thread == "Server thread" && strings.HasPrefix(text, "Failed to start the minecraft server"):
		reason = "Server startup failed"
	default:
		return
	}
	m.incident = true
	if m.onIncident != nil {
		m.onIncident(reason)
	}
	msg := reason + " at " + clock + " (server time). Check latest.log and crash-reports."
	if p := m.last; p.Time > 0 && time.Since(time.UnixMilli(p.Time)) < time.Minute {
		msg += fmt.Sprintf(" Last sample · %d players · %.2f TPS · %.2f MSPT · %.1f GiB heap", p.Online, p.TPS, p.MSPT, float64(p.Heap)/(1<<30))
	}
	emit(msg)
}

// Read only new, complete lines. Limit work even if Paper floods the log.
func (m *crashMonitor) read(f *os.File, size int64, emit func(string)) {
	if size < m.offset {
		m.offset = 0
	}
	if size == m.offset {
		return
	}
	const limit = 2 << 20
	skip := size-m.offset > limit
	if skip {
		m.offset = size - limit
	}
	data, err := io.ReadAll(io.NewSectionReader(f, m.offset, size-m.offset))
	if err != nil {
		return
	}
	for {
		line, rest, ok := bytes.Cut(data, []byte{'\n'})
		if !ok {
			return
		}
		m.offset += int64(len(line) + 1)
		if !skip {
			m.observe(string(line), emit)
		}
		skip = false
		data = rest
	}
}

func openCrashLog(path string) (*os.File, os.FileInfo) {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, nil
	}
	info, err = f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		f.Close()
		return nil, nil
	}
	return f, info
}

func (m *crashMonitor) poll(path string, report healthReport, emit func(string)) {
	if path == "" {
		return
	}
	if m.last.Time == 0 && len(report.Samples) > 0 {
		m.last = report.Samples[len(report.Samples)-1]
	}
	// Drain the previous file even if a quick restart already rotated it.
	if m.file != nil {
		if info, err := m.file.Stat(); err == nil {
			m.read(m.file, info.Size(), emit)
		}
	}
	f, info := openCrashLog(path)
	if f == nil {
		if _, err := os.Stat(path); os.IsNotExist(err) {
			m.started = true
		}
		return
	}
	switch {
	case !m.started:
		// Never replay historical crashes when enabling notifications.
		m.offset = info.Size()
	case m.info == nil || !os.SameFile(m.info, info):
		m.offset = 0
	}
	m.close()
	m.started = true
	m.info = info
	m.file = f
	// Holding a handle open on Windows can prevent Paper from rotating its log.
	if runtime.GOOS == "windows" {
		defer m.close()
	}
	m.read(f, info.Size(), emit)
	if report.Live && len(report.Samples) > 0 {
		m.last = report.Samples[len(report.Samples)-1]
	}
}
