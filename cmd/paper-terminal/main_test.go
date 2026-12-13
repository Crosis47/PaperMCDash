package main

import (
	"bufio"
	"bytes"
	"strings"
	"testing"
)

func TestControlStream(t *testing.T) {
	const input = "%begin 1 1 0\n%end 1 1 0\n%session-changed $0 paper\n" +
		"%begin 1 2 1\n%4 321 80 24 5 8\n%end 1 2 1\n" +
		"%output %4 already captured\n%begin 1 3 1\n\x1b[31mred\x1b[0m\n%output literal\n%end 1 3 1\n" +
		"%output %4 after\n"
	scanner := bufio.NewScanner(strings.NewReader(input))
	var snapshot bytes.Buffer
	p := pane{id: "%4", pid: "321", width: 80, height: 24}
	if err := p.snapshot(scanner, &snapshot, false); err != nil {
		t.Fatal(err)
	}
	if got := snapshot.String(); got != "80 24\n\x1b[31mred\x1b[0m\r\n%output literal\x1b[0m\x1b[9;6H" {
		t.Fatalf("snapshot %q", got)
	}
	if !scanner.Scan() || scanner.Text() != "%output %4 after" {
		t.Fatal("lost first live output")
	}
	if got := string(unescape("\\033[32m\\303\\251\\134033\\015\\012")); got != "\x1b[32mé\\033\r\n" {
		t.Fatalf("output %q", got)
	}
}

func TestChangedPaneRejected(t *testing.T) {
	scanner := bufio.NewScanner(strings.NewReader("%begin 1 1 0\n%end 1 1 0\n%begin 1 2 1\n%4 322 80 24 5 8\n%end 1 2 1\n"))
	var output bytes.Buffer
	p := pane{id: "%4", pid: "321", width: 80, height: 24}
	if p.snapshot(scanner, &output, true) == nil || output.Len() != 0 {
		t.Fatal("unexpected process accepted")
	}
}

func TestResizeDuringAttach(t *testing.T) {
	const input = "%begin 1 1 0\n%end 1 1 0\n%begin 1 2 1\n%4 321 120 35 0 0\n%end 1 2 1\n%begin 1 3 1\né\n%end 1 3 1\n"
	p := pane{id: "%4", pid: "321", width: 80, height: 24}
	var output bytes.Buffer
	if err := p.snapshot(bufio.NewScanner(strings.NewReader(input)), &output, true); err != nil {
		t.Fatal(err)
	}
	if output.String() != "120 35 12\né\x1b[0m\x1b[1;1H" {
		t.Fatalf("wrong snapshot dimensions or byte length: %q", output.String())
	}
	if p.matches(pane{id: "%4", pid: "321", width: 120, height: 35}, false) {
		t.Fatal("legacy clients require a new snapshot after resizing")
	}
}
