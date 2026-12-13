// Package control defines the private dashboard-to-bridge protocol.
package control

import (
	"errors"
	"regexp"
	"strings"
	"unicode"
)

type Request struct {
	Action   string `json:"action"`
	Interval string `json:"interval,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

type Status struct {
	State      string `json:"state"`
	CanStart   bool   `json:"canStart"`
	CanRestart bool   `json:"canRestart"`
	Message    string `json:"message,omitempty"`
}

var intervalPattern = regexp.MustCompile(`^([1-9][0-9]{0,8}|([01]?[0-9]|2[0-3]):[0-5][0-9])$`)

func (r Request) Validate() error {
	switch r.Action {
	case "start", "stop":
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
	return strings.TrimSpace("uar now " + r.Interval + " " + strings.TrimSpace(r.Reason))
}
