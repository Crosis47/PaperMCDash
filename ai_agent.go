package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// One agent belongs to one interactive question. No tool transcripts are
// parked with the socket, returned to the browser or persisted in settings.
type aiAgent struct {
	a                     *assistant
	owner                 string
	rounds, count, tokens int
	calls                 []agentCall
	items                 []json.RawMessage
	outputs               []any
}

type agentCall struct{ id, name, args string }

const maxLookups = 12
const maxLookupRounds = 6

func (g *aiAgent) configure(p map[string]any, format string) {
	if g == nil {
		return
	}
	if format == "responses" && len(g.outputs) > 0 {
		p["input"] = g.outputs
	}
	if g.count >= maxLookups || g.rounds >= maxLookupRounds {
		return
	}
	var tools []any
	for _, spec := range []struct{ name, desc string }{
		{"server_health", "Read live Paper health and scan status."},
		{"performance_trend", "Read sampled health, GC and individual tick statistics."},
		{"plugin_inventory", "List installed plugin versions and release candidates. Use inspect_dashboard for detailed checks."},
		{"tick_history", fmt.Sprintf("Search up to %d days of individual Paper ticks and matched stack profiles, even after live graphs expire. Supply player for an exact case-insensitive sampled name. Optional start/end are RFC3339 with offset. windowSeconds defaults to 180. For recurring spikes supply minGapMs and maxGapMs between slow ticks. Omit bounds to find the densest window.", g.a.app.tickDays())},
		{"inspect_dashboard", "Inspect one section. query filters plugins by name, investigations by topic, logs/errors/crashes by literal text. For ticks, query selects the end time in Unix ms. For database_analysis it sets the latest bucket start in Unix ms (30 days of database and tick history). Leave query empty to browse. file selects an exact log or crash filename from archives, default latest. offset skips matching rows (or database samples), starting at 0."},
	} {
		props := map[string]any{}
		schema := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
		if spec.name == "tick_history" {
			for _, k := range []string{"player", "start", "end"} {
				props[k] = map[string]string{"type": "string"}
			}
			for _, k := range []string{"windowSeconds", "minGapMs", "maxGapMs"} {
				props[k] = map[string]any{"type": "integer", "minimum": 0}
			}
		}
		if spec.name == "inspect_dashboard" {
			props["section"] = map[string]any{"type": "string", "enum": dashboardSections}
			props["query"] = map[string]any{"type": "string"}
			props["file"] = map[string]any{"type": "string"}
			props["offset"] = map[string]any{"type": "integer", "minimum": 0}
			schema["required"] = []string{"section"}
		}
		tool := map[string]any{"name": spec.name, "description": spec.desc}
		if format == "messages" {
			tool["input_schema"] = schema
		} else {
			tool["parameters"] = schema
			if format == "responses" {
				tool["type"] = "function"
				tool["strict"] = false
			} else {
				tool = map[string]any{"type": "function", "function": tool}
			}
		}
		tools = append(tools, tool)
	}
	p["tools"] = tools
}

type agentItem struct {
	Type, ID, Name, Arguments string
	CallID                    string `json:"call_id"`
	Input                     json.RawMessage
}
type chatToolMessage struct {
	Calls []struct {
		Index    int
		ID       string
		Function struct{ Name, Arguments string }
	} `json:"tool_calls"`
}

// Collect only provider protocol fields. Lookup dispatch waits until the
// entire response has finished successfully, even for streamed arguments.
func (g *aiAgent) collect(format, event string, raw []byte) error {
	if g == nil {
		return nil
	}
	switch format {
	case "responses":
		var e struct {
			Item     json.RawMessage
			Output   []json.RawMessage
			Response struct{ Output []json.RawMessage }
		}
		switch event {
		case "response.output_item.done", "response.completed", "response.done", "":
			if json.Unmarshal(raw, &e) != nil {
				return errAIStream
			}
		default:
			return nil
		}
		if event == "response.output_item.done" {
			g.items = append(g.items, e.Item)
			return nil
		}
		if len(e.Response.Output) > 0 {
			g.items = e.Response.Output
		} else if len(e.Output) > 0 {
			g.items = e.Output
		}
		for _, b := range g.items {
			var v agentItem
			if json.Unmarshal(b, &v) != nil {
				return errAIStream
			}
			if v.Type == "function_call" {
				g.calls = append(g.calls, agentCall{v.CallID, v.Name, v.Arguments})
			}
		}
	case "messages":
		var e struct {
			Content []agentItem
			Block   agentItem `json:"content_block"`
			Delta   struct {
				Partial string `json:"partial_json"`
			}
		}
		if json.Unmarshal(raw, &e) != nil {
			return errAIStream
		}
		if event == "content_block_start" && e.Block.Type == "tool_use" {
			g.calls = append(g.calls, agentCall{e.Block.ID, e.Block.Name, ""})
		} else if event == "content_block_delta" && e.Delta.Partial != "" {
			if len(g.calls) == 0 {
				return errAIStream
			}
			g.calls[len(g.calls)-1].args += e.Delta.Partial
		} else if event == "" {
			for _, b := range e.Content {
				if b.Type == "tool_use" {
					g.calls = append(g.calls, agentCall{b.ID, b.Name, string(b.Input)})
				}
			}
		}
	default:
		var e struct {
			Choices []struct{ Message, Delta chatToolMessage }
		}
		if json.Unmarshal(raw, &e) != nil {
			return errAIStream
		}
		if len(e.Choices) == 0 {
			return nil
		}
		for _, c := range e.Choices[0].Message.Calls {
			g.calls = append(g.calls, agentCall{c.ID, c.Function.Name, c.Function.Arguments})
		}
		for _, c := range e.Choices[0].Delta.Calls {
			if c.Index < 0 || c.Index >= maxLookups {
				return errAIStream
			}
			for len(g.calls) <= c.Index {
				g.calls = append(g.calls, agentCall{})
			}
			v := &g.calls[c.Index]
			v.id += c.ID
			v.name += c.Function.Name
			v.args += c.Function.Arguments
		}
	}
	if len(g.calls) > maxLookups {
		return errAIStream
	}
	for _, c := range g.calls {
		if len(c.args) > 4096 || len(c.name) > 80 || len(c.id) > 512 {
			return errAIStream
		}
	}
	return nil
}

func (g *aiAgent) pending() bool { return g != nil && len(g.calls) > 0 }

func (g *aiAgent) resolve(ctx context.Context, format string, p map[string]any, notify func(aiProgress)) error {
	if g.rounds >= maxLookupRounds || g.count+len(g.calls) > maxLookups {
		return errors.New("Dashboard lookup limit reached. Try a more focused question.")
	}
	g.rounds++
	g.count += len(g.calls)
	var assistantCalls, results []any
	ids := map[string]bool{}
	for _, c := range g.calls {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if c.id == "" || ids[c.id] {
			return errAIStream
		}
		ids[c.id] = true
		if c.args == "" {
			c.args = "{}"
		}
		var args dashboardArgs
		if !strings.HasPrefix(strings.TrimSpace(c.args), "{") || json.Unmarshal([]byte(c.args), &args) != nil {
			return errAIStream
		}
		label, read := g.reader(ctx, c.name, args)
		if notify != nil {
			notify(aiProgress{Activity: fmt.Sprintf("Checking %s · lookup %d", label, g.count-len(g.calls)+len(ids)), Tokens: g.tokens})
		}
		result := read()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if g.count >= maxLookups || g.rounds >= maxLookupRounds {
			result += "\nLookup budget exhausted. Answer using the evidence collected."
		}
		switch format {
		case "responses":
			results = append(results, map[string]any{"type": "function_call_output", "call_id": c.id, "output": result})
		case "messages":
			assistantCalls = append(assistantCalls, map[string]any{"type": "tool_use", "id": c.id, "name": c.name, "input": json.RawMessage(c.args)})
			results = append(results, map[string]any{"type": "tool_result", "tool_use_id": c.id, "content": result})
		default:
			assistantCalls = append(assistantCalls, map[string]any{"type": "function", "id": c.id, "function": map[string]string{"name": c.name, "arguments": c.args}})
			results = append(results, map[string]any{"role": "tool", "tool_call_id": c.id, "content": result})
		}
	}
	if p == nil { // WebSocket continuation is anchored by previous_response_id.
		g.outputs = results
	} else {
		key := "messages"
		if format == "responses" {
			key = "input"
		}
		messages, _ := p[key].([]any)
		if original, ok := p[key].([]aiMessage); ok {
			for _, m := range original {
				messages = append(messages, m)
			}
		}
		switch format {
		case "responses":
			for _, item := range g.items {
				messages = append(messages, item)
			}
		case "messages":
			messages = append(messages, map[string]any{"role": "assistant", "content": assistantCalls})
			results = []any{map[string]any{"role": "user", "content": results}}
		default:
			messages = append(messages, map[string]any{"role": "assistant", "tool_calls": assistantCalls})
		}
		p[key] = append(messages, results...)
		if g.count >= maxLookups || g.rounds >= maxLookupRounds {
			delete(p, "tools")
		}
	}
	g.calls = nil
	g.items = nil
	return nil
}
