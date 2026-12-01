package grok

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/brandonapol/saddle/v2/internal/driver"
)

// line is one line of the streaming-messages-json format: the Messages API
// stream, with a system/init line first and a result line last.
type line struct {
	Type      string `json:"type"`
	Subtype   string `json:"subtype"`
	SessionID string `json:"session_id"`
	Message   struct {
		Content []block `json:"content"`
	} `json:"message"`
	IsError bool     `json:"is_error"`
	Errors  []string `json:"errors"`
	Cost    float64  `json:"total_cost_usd"`
	Usage   struct {
		In         int64 `json:"input_tokens"`
		Out        int64 `json:"output_tokens"`
		CacheRead  int64 `json:"cache_read_input_tokens"`
		CacheWrite int64 `json:"cache_creation_input_tokens"`
	} `json:"usage"`
}

// block is one content block of an assistant message.
type block struct {
	Type  string          `json:"type"`
	Text  string          `json:"text"`
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input"`
}

// summaryMax is how much of a tool's input is kept as its summary.
const summaryMax = 200

// Parse reads one line of the CLI's output: a JSON line of its stream, or
// the "Error: ..." line it prints on stderr when it gives up.
func (Driver) Parse(raw []byte) []driver.Event {
	raw = bytes.TrimSpace(raw)
	if msg, ok := bytes.CutPrefix(raw, []byte("Error: ")); ok {
		return []driver.Event{failure(string(msg))}
	}
	var l line
	if len(raw) == 0 || raw[0] != '{' || json.Unmarshal(raw, &l) != nil {
		return nil
	}
	switch l.Type {
	case "system":
		// A run that fails before its session exists has an empty id.
		if l.Subtype == "init" && l.SessionID != "" {
			return []driver.Event{{Kind: driver.Session, Session: l.SessionID}}
		}
	case "assistant":
		var events []driver.Event
		for _, b := range l.Message.Content {
			switch {
			case b.Type == "text" && b.Text != "":
				events = append(events, driver.Event{Kind: driver.Text, Text: b.Text})
			case b.Type == "tool_use":
				events = append(events, tool(b))
			}
		}
		return events
	case "result":
		u := l.Usage
		events := []driver.Event{{Kind: driver.Usage, In: u.In + u.CacheRead + u.CacheWrite, Out: u.Out, Cost: l.Cost}}
		if l.IsError || len(l.Errors) > 0 {
			msg := strings.Join(l.Errors, "; ")
			if msg == "" {
				msg = l.Subtype
			}
			events = append(events, failure(msg))
		}
		return append(events, driver.Event{Kind: driver.End})
	}
	return nil
}

// tool is a tool event. Grok calls an MCP tool through its own use_tool,
// whose input names the tool: the event carries that name, saddle__finish.
func tool(b block) driver.Event {
	name, input := b.Name, b.Input
	var via struct {
		Name  string          `json:"tool_name"`
		Input json.RawMessage `json:"tool_input"`
	}
	if name == "use_tool" && json.Unmarshal(input, &via) == nil && via.Name != "" {
		name, input = via.Name, via.Input
	}
	summary := string(input)
	if len(summary) > summaryMax {
		summary = strings.ToValidUTF8(summary[:summaryMax], "") + "…"
	}
	return driver.Event{Kind: driver.Tool, Tool: name, Text: summary}
}

// What the CLI says when the provider is out of quota, and when nobody is
// signed in. It gives no reset time.
var (
	quotaWords = []string{"rate limit", "too many requests", "status 429", "usage limit", "weekly limit",
		"out of credits", "payment required", "status 402"}
	authWords = []string{"not signed in", "not authenticated", "incorrect api key", "invalid api key",
		"unauthorized", "status 401", "grok login"}
)

// failure is an error event, sorted by its message.
func failure(msg string) driver.Event {
	e := driver.Event{Kind: driver.Error, Err: driver.ErrOther, Text: msg}
	low := strings.ToLower(msg)
	for _, w := range quotaWords {
		if strings.Contains(low, w) {
			e.Err = driver.ErrQuota
			return e
		}
	}
	for _, w := range authWords {
		if strings.Contains(low, w) {
			e.Err = driver.ErrAuth
			break
		}
	}
	return e
}

// Classify is the shared rule, after grok's own: it exits 130 on SIGINT and
// 143 on SIGTERM, having closed its stream with a "cancelled" error result,
// and that is an interrupt, not a crash.
func (Driver) Classify(exit int, tail []driver.Event) driver.Outcome {
	if exit == 130 || exit == 143 {
		return driver.Outcome{Kind: driver.Interrupted, Detail: "stopped by a signal"}
	}
	return driver.Classify(exit, tail)
}
