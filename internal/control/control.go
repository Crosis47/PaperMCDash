// Package control defines the private dashboard-to-bridge protocol.
package control

import (
	"errors"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Release builds embed their tag in both binaries. Source builds target the
// first published bridge with a control socket.
var Version = "v0.2.0-beta.3"

type Request struct {
	Action   string `json:"action"`
	Interval string `json:"interval,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

// TerminalInput keeps terminal bytes separate from control-client sizing.
type TerminalInput struct {
	Keys []byte `json:"keys,omitempty"`
	Cols int    `json:"cols,omitempty"`
	Rows int    `json:"rows,omitempty"`
}

func (in TerminalInput) ValidSize() bool {
	return len(in.Keys) == 0 && in.Cols >= 10 && in.Cols <= 500 && in.Rows >= 2 && in.Rows <= 250
}

type Status struct {
	BridgeVersion string `json:"bridgeVersion,omitempty"`
	State         string `json:"state"`
	CanStart      bool   `json:"canStart"`
	CanRestart    bool   `json:"canRestart"`
	EmptyRestart  bool   `json:"emptyRestart,omitempty"`
	Message       string `json:"message,omitempty"`
}

var intervalPattern = regexp.MustCompile(`^([1-9][0-9]{0,8}|([01]?[0-9]|2[0-3]):[0-5][0-9])$`)

var playerName = regexp.MustCompile(`^\.?[a-zA-Z0-9_]{1,16}$`)
var bedrockName = regexp.MustCompile(`^\.?[\p{L}\p{N}_][\p{L}\p{M}\p{N}_ ]*(#[0-9]{1,5})?$`)
var floodgateUUID = regexp.MustCompile(`(?i)^[a-f0-9]{8}(-[a-f0-9]{4}){3}-[a-f0-9]{12}$`)

func (r Request) Validate() error {
	switch r.Action {
	case "fwhitelist-add", "fwhitelist-remove":
		name := r.Reason
		if r.Interval != "" || strings.TrimSpace(name) != name || utf8.RuneCountInString(strings.TrimPrefix(name, ".")) > 40 || (!bedrockName.MatchString(name) && !floodgateUUID.MatchString(name)) {
			return errors.New("enter an Xbox Gamertag without quotes or a Floodgate UUID")
		}
	case "kick", "whitelist":
		if r.Interval != "" || !playerName.MatchString(r.Reason) {
			return errors.New("invalid player name")
		}
	case "broadcast":
		if r.Interval != "" || strings.TrimSpace(r.Reason) == "" || len(r.Reason) > 256 || strings.IndexFunc(r.Reason, unicode.IsControl) >= 0 || strings.ContainsAny(r.Reason, "@\u2028\u2029") {
			return errors.New("use plain text without selectors, up to 256 bytes")
		}
	case "start", "stop", "wait-empty", "cancel-empty", "cancel-uar", "profile", "profile-long":
		if r.Interval != "" || r.Reason != "" {
			return errors.New("unexpected restart parameters")
		}
	case "restart":
		if !intervalPattern.MatchString(r.Interval) {
			return errors.New("enter positive seconds or HH:MM for the restart interval")
		}
		if len(r.Reason) > 256 || strings.IndexFunc(r.Reason, unicode.IsControl) >= 0 || strings.ContainsAny(r.Reason, "\u2028\u2029") {
			return errors.New("enter a single-line restart reason up to 256 bytes")
		}
	default:
		return errors.New("unknown server action")
	}
	return nil
}

func (r Request) RestartCommand() string {
	switch r.Action {
	case "profile":
		return "papermcdash:dashprofile"
	case "profile-long":
		return "papermcdash:dashprofile 30"
	case "cancel-uar":
		return "uar stop"
	case "kick":
		return "minecraft:kick " + r.Reason
	case "whitelist":
		return "minecraft:whitelist add " + r.Reason
	case "fwhitelist-add", "fwhitelist-remove":
		// Let the server's /fwhitelist wrapper resolve Xbox identities.
		target := r.Reason
		if strings.Contains(target, " ") {
			target = `"` + target + `"`
		}
		return "fwhitelist " + strings.TrimPrefix(r.Action, "fwhitelist-") + " " + target
	case "broadcast":
		return "minecraft:say " + r.Reason
	case "wait-empty":
		return "papermcdash:dashrestart wait"
	case "cancel-empty":
		return "papermcdash:dashrestart cancel"
	}
	return strings.TrimSpace("uar now " + r.Interval + " " + strings.TrimSpace(r.Reason))
}
