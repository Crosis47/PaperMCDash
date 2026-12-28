package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strings"
	"time"
)

type aiProgress struct {
	Answer   string `json:"answer,omitempty"`
	Summary  string `json:"summary,omitempty"`
	Activity string `json:"activity,omitempty"`
	Tokens   int    `json:"tokens,omitempty"`
}

type aiUsage struct {
	Total  int `json:"total_tokens"`
	Input  int `json:"input_tokens"`
	Output int `json:"output_tokens"`
}
type aiBlock struct{ Type, Text string }
type aiReply struct {
	Choices []struct {
		Message aiMessage
		Delta   aiMessage
		Finish  string `json:"finish_reason"`
	}
	Output  []struct{ Content, Summary []aiBlock }
	Content []aiBlock
	Details struct{ Reason string } `json:"incomplete_details"`
	Status  string
	Stop    string `json:"stop_reason"`
	Usage   aiUsage
}

var errAIOutputLimit = errors.New("The provider reached the output token limit (4,096 requested). Ask for a shorter answer or lower the reasoning effort.")
var errAIStream = errors.New("Incomplete provider response. Try a smaller request or check the API format.")

type aiStream struct {
	cfg             aiConfig
	notify          func(aiProgress)
	answer, summary strings.Builder
	activity        string
	usage           aiUsage
	last            time.Time
	finished        bool
}

func (s *aiStream) clean(text string, final bool) string {
	key := s.cfg.Key
	if key == "" {
		return text
	}
	// Hold back any possible key fragment across token boundaries.
	if !final {
		tail := len(text)
		if i := strings.LastIndex(text, key); i >= 0 {
			tail -= i + len(key)
		}
		for n := min(len(key)-1, tail); n > 0; n-- {
			if strings.HasSuffix(text, key[:n]) {
				text = text[:len(text)-n]
				break
			}
		}
	}
	return strings.ReplaceAll(text, key, "[redacted]")
}

func (s *aiStream) snapshot(final bool) aiProgress {
	tokens := s.usage.Total
	if tokens == 0 {
		tokens = s.usage.Input + s.usage.Output
	}
	return aiProgress{Answer: s.clean(s.answer.String(), final), Summary: s.clean(s.summary.String(), final), Activity: s.activity, Tokens: tokens}
}

func (s *aiStream) complete(reply aiReply) error {
	if reply.Details.Reason == "max_output_tokens" || reply.Stop == "max_tokens" || (len(reply.Choices) > 0 && reply.Choices[0].Finish == "length") {
		return errAIOutputLimit
	}
	if reply.Status == "cancelled" || reply.Status == "canceled" || reply.Status == "failed" || reply.Status == "incomplete" {
		return errAIStream
	}
	var parts, summaries []string
	switch s.cfg.Format {
	case "responses":
		for _, item := range reply.Output {
			for _, b := range item.Content {
				if b.Type == "output_text" {
					parts = append(parts, b.Text)
				}
			}
			for _, b := range item.Summary {
				if b.Type == "summary_text" {
					summaries = append(summaries, b.Text)
				}
			}
		}
	case "messages":
		for _, b := range reply.Content {
			if b.Type == "text" {
				parts = append(parts, b.Text)
			}
		}
	default:
		if len(reply.Choices) > 0 {
			parts = append(parts, reply.Choices[0].Message.Content)
		}
	}
	if len(parts) > 0 {
		s.answer.Reset()
		s.answer.WriteString(strings.Join(parts, "\n"))
	}
	if len(summaries) > 0 {
		s.summary.Reset()
		s.summary.WriteString(strings.Join(summaries, "\n"))
	}
	s.usage = reply.Usage
	s.finished = true
	return nil
}

func (c aiConfig) readAIResponse(body io.Reader, notify func(aiProgress)) (string, error) {
	s := aiStream{cfg: c, notify: notify}
	defer s.flushPartial()
	reader := bufio.NewReader(io.LimitReader(body, 8<<20))
	for {
		b, err := reader.Peek(1)
		if err != nil && err != io.EOF {
			return "", providerReadError(err)
		}
		if err != nil {
			return "", errAIStream
		}
		if !bytes.ContainsAny(b, " \n\r\t") {
			break
		}
		reader.Discard(1)
	}
	if b, _ := reader.Peek(1); b[0] == '{' {
		var reply aiReply
		raw, err := io.ReadAll(io.LimitReader(reader, 2<<20))
		if err != nil {
			return "", providerReadError(err)
		}
		if json.Unmarshal(raw, &reply) != nil {
			return "", errAIStream
		}
		if err := c.agent.collect(c.Format, "", raw); err != nil {
			return "", err
		}
		if err := s.complete(reply); err != nil {
			return "", err
		}
	} else if err := s.events(reader); err != nil {
		return "", err
	}
	return s.finalAnswer()
}

// On interruption show the last buffered deltas without releasing a possible key fragment.
func (s *aiStream) flushPartial() {
	if !s.finished && s.notify != nil && s.answer.Len() > 0 && s.answer.Len() <= 64<<10 && s.summary.Len() <= 64<<10 {
		s.notify(s.snapshot(false))
	}
}

func (s *aiStream) finalAnswer() (string, error) {
	if !s.finished || s.answer.Len() > 64<<10 || s.summary.Len() > 64<<10 {
		return "", errAIStream
	}
	p := s.snapshot(true)
	if g := s.cfg.agent; g != nil {
		g.tokens += p.Tokens
		if g.pending() {
			return "", nil
		}
		p.Tokens = g.tokens
	}
	p.Answer = strings.TrimSpace(p.Answer)
	if p.Answer == "" || len(p.Answer) > 64<<10 || len(p.Summary) > 64<<10 {
		return "", errAIStream
	}
	if s.notify != nil {
		s.notify(p)
	}
	return p.Answer, nil
}

func (s *aiStream) events(r io.Reader) error {
	scan := bufio.NewScanner(r)
	scan.Buffer(nil, 2<<20)
	var name string
	var data bytes.Buffer
	var showedAnswer, showedSummary bool
	var lastActivity string
	for {
		line := ""
		if scan.Scan() {
			line = scan.Text()
		} else if scan.Err() != nil || data.Len() == 0 {
			break
		}
		// Some providers close after the last data line without a blank
		// separator. Dispatch it at clean EOF, still requiring completion.
		field, value, _ := strings.Cut(line, ":")
		value = strings.TrimPrefix(value, " ")
		switch field {
		case "event":
			name = value
		case "data":
			if data.Len()+len(value) > 2<<20 {
				return errAIStream
			}
			data.WriteString(value)
			data.WriteByte('\n')
		}
		if line != "" {
			continue
		}
		if data.Len() == 0 {
			name = ""
			continue
		}
		if bytes.Equal(bytes.TrimSpace(data.Bytes()), []byte("[DONE]")) {
			if s.cfg.Format == "chat" {
				s.finished = true
			}
			break
		}
		if err := s.event(name, data.Bytes()); err != nil {
			return err
		}
		data.Reset()
		name = ""
		if s.answer.Len() > 64<<10 || s.summary.Len() > 64<<10 {
			return errAIStream
		}
		if s.finished && s.cfg.Format != "chat" {
			break
		}
		first := (!showedAnswer && s.answer.Len() > 0) || (!showedSummary && s.summary.Len() > 0) || lastActivity != s.activity
		if s.notify != nil && (first || time.Since(s.last) >= 80*time.Millisecond) {
			showedAnswer = s.answer.Len() > 0
			showedSummary = s.summary.Len() > 0
			lastActivity = s.activity
			s.notify(s.snapshot(false))
			s.last = time.Now()
		}
	}
	if err := scan.Err(); err != nil {
		return providerReadError(err)
	}
	if !s.finished {
		return errors.New("The provider stream ended without a completion event. Check the API format and proxy.")
	}
	return nil
}

// Transport errors can contain private endpoint details. Report only the category.
func providerReadError(err error) error {
	var network net.Error
	switch {
	case errors.Is(err, context.Canceled):
		return errors.New("The provider request was canceled.")
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &network) && network.Timeout():
		return errors.New("The provider request timed out before completion. Try a lower reasoning effort or check proxy timeouts.")
	case errors.Is(err, io.ErrUnexpectedEOF):
		return errors.New("The provider connection closed unexpectedly during the response. Check provider and proxy logs.")
	default:
		return errors.New("Could not read the provider response. Check the connection and provider logs.")
	}
}

// Only decode public answer text, explicit summaries and known activity types.
// Never forward the upstream event, tool arguments or provider error body.
func (s *aiStream) event(name string, data []byte) error {
	var e struct {
		aiReply
		Type              string
		Error             json.RawMessage
		Delta             json.RawMessage
		Response, Message aiReply
		Block             aiBlock `json:"content_block"`
	}
	if json.Unmarshal(data, &e) != nil || (len(e.Error) > 0 && string(e.Error) != "null") {
		return errAIStream
	}
	if name == "error" {
		return errAIStream
	}
	if e.Type != "" {
		name = e.Type
	}
	if name == "error" {
		return errAIStream
	}
	if err := s.cfg.agent.collect(s.cfg.Format, name, data); err != nil {
		return err
	}
	switch s.cfg.Format {
	case "responses":
		switch name {
		case "response.failed", "response.incomplete", "response.cancelled", "response.canceled":
			if e.Response.Details.Reason == "max_output_tokens" {
				return errAIOutputLimit
			}
			return errAIStream
		case "response.output_text.delta", "response.reasoning_summary_text.delta":
			var text string
			if json.Unmarshal(e.Delta, &text) != nil {
				return errAIStream
			}
			if name == "response.output_text.delta" {
				s.answer.WriteString(text)
			} else {
				s.summary.WriteString(text)
			}
		case "response.reasoning_summary_part.done":
			s.summary.WriteString("\n")
		case "response.web_search_call.searching", "response.web_search_call.in_progress":
			s.activity = "Searching the web"
		case "response.web_search_call.completed":
			s.activity = "Web search complete"
		case "response.file_search_call.searching":
			s.activity = "Searching files"
		case "response.file_search_call.completed":
			s.activity = "File search complete"
		case "response.code_interpreter_call.interpreting":
			s.activity = "Running code"
		case "response.code_interpreter_call.completed":
			s.activity = "Code execution complete"
		case "response.completed", "response.done":
			return s.complete(e.Response)
		}
	case "messages":
		switch name {
		case "message_start":
			s.usage = e.Message.Usage
		case "content_block_start":
			if e.Block.Type == "text" {
				s.answer.WriteString(e.Block.Text)
			}
		case "content_block_delta", "message_delta":
			var d struct {
				Type, Text string
				Stop       string `json:"stop_reason"`
			}
			if json.Unmarshal(e.Delta, &d) != nil || d.Stop == "refusal" {
				return errAIStream
			}
			if d.Stop == "max_tokens" {
				return errAIOutputLimit
			}
			if d.Type == "text_delta" {
				s.answer.WriteString(d.Text)
			}
			if name == "message_delta" {
				s.usage.Output = e.Usage.Output
			}
		case "message_stop":
			s.finished = true
		}
	default:
		if e.Usage.Total > 0 {
			s.usage = e.Usage
		}
		if len(e.Choices) > 0 {
			choice := e.Choices[0]
			switch choice.Finish {
			case "length":
				return errAIOutputLimit
			case "stop", "tool_calls":
				s.finished = true
			case "":
			default:
				return errAIStream
			}
			s.answer.WriteString(choice.Delta.Content)
		}
	}
	return nil
}
