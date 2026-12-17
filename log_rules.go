package main

import (
	"errors"
	"regexp"
	"strings"
)

type logRule struct {
	field, operator, value string
	negative               bool
	pattern                *regexp.Regexp
}

// Parse once per request. Only the first two colons separate fields so
// timestamps, chat and namespaced values can be copied directly from the log.
func parseLogRules(raw []string) ([]logRule, error) {
	if len(raw) > 12 {
		return nil, errors.New("Use at most 12 log rules.")
	}
	rules := make([]logRule, 0, len(raw))
	for _, encoded := range raw {
		parts := strings.SplitN(encoded, ":", 3)
		if len(parts) != 3 || strings.TrimSpace(parts[2]) == "" || len(parts[2]) > 1024 {
			return nil, errors.New("Invalid log rule value.")
		}
		r := logRule{field: parts[0], value: strings.ToLower(parts[2])}
		switch r.field {
		case "line", "message", "plugin", "level":
		default:
			return nil, errors.New("Unknown log field.")
		}
		r.operator, r.negative = strings.CutPrefix(parts[1], "not-")
		switch r.operator {
		case "equal", "starts", "ends":
		case "like":
			// Plain terms are substrings. SQL-style wildcards match the whole field.
			if strings.ContainsAny(r.value, "%_") {
				pattern := strings.NewReplacer("%", ".*", "_", ".").Replace(regexp.QuoteMeta(r.value))
				var err error
				r.pattern, err = regexp.Compile("^" + pattern + "$")
				if err != nil {
					return nil, errors.New("Invalid log pattern.")
				}
			}
		default:
			return nil, errors.New("Unknown log comparison.")
		}
		rules = append(rules, r)
	}
	return rules, nil
}

func (r logRule) matches(value string) bool {
	var ok bool
	switch r.operator {
	case "equal":
		ok = value == r.value
	case "starts":
		ok = strings.HasPrefix(value, r.value)
	case "ends":
		ok = strings.HasSuffix(value, r.value)
	case "like":
		if r.pattern != nil {
			ok = r.pattern.MatchString(value)
		} else {
			ok = strings.Contains(value, r.value)
		}
	}
	return ok != r.negative
}

var paperHeader = regexp.MustCompile(`^(?:\[\d\d:\d\d:\d\d(?:[.,]\d+)?\]\s*)?\[(?:[^\]]*/)?(?:info|warn(?:ing)?|error|severe|fatal|debug|trace)\]:?\s*`)

func (f logFilter) matchesRules(text, level string) bool {
	line := strings.TrimRight(text, "\r\n")
	message := line
	plugin := ""
	if header := paperHeader.FindString(line); header != "" {
		message = line[len(header):]
		if rest, ok := strings.CutPrefix(message, "["); ok {
			if tag, body, found := strings.Cut(rest, "]"); found {
				plugin = tag
				message = strings.TrimSpace(body)
			}
		}
	}
	for _, r := range f.rules {
		value := line
		switch r.field {
		case "message":
			value = message
		case "plugin":
			value = plugin
		case "level":
			value = strings.ToLower(level)
		}
		if r.matches(value) == f.anyRule {
			return f.anyRule
		}
	}
	return !f.anyRule
}
