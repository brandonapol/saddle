package antigravity

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/brandonapol/saddle/internal/driver"
)

// line is one line of the dialogue the bridge prints: a JSON-RPC message of
// the Agent Client Protocol, the bridge's or the agent's.
type line struct {
	Method string `json:"method"`
	Params struct {
		SessionID string `json:"sessionId"`
		Update    struct {
			Kind    string `json:"sessionUpdate"`
			Content struct {
				Text string `json:"text"`
			} `json:"content"`
			Name string `json:"name"`
			Args struct {
				ServerName string          `json:"ServerName"`
				ToolName   string          `json:"ToolName"`
				Arguments  json.RawMessage `json:"Arguments"`
			} `json:"args"`
			RawArgs json.RawMessage `json:"rawInput"`
		} `json:"update"`
	} `json:"params"`
	Result struct {
		StopReason string `json:"stopReason"`
		Usage      struct {
			In         int64 `json:"inputTokens"`
			Out        int64 `json:"outputTokens"`
			CacheRead  int64 `json:"cachedReadTokens"`
			CacheWrite int64 `json:"cachedWriteTokens"`
		} `json:"usage"`
	} `json:"result"`
	Error *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// summaryMax is how much of a tool's input is kept as its summary.
const summaryMax = 200

// notFound is JSON-RPC's "method not found": the bridge's own reply to a
// request it does not serve, which is no failure of the turn.
const notFound = -32601

// Parse reads one line of the dialogue. The session is on the prompt the
// bridge sends, so a first turn and a resumed one give it the same way. The
// prompt's result ends the turn and carries its usage; after a refusal the
// bridge prompts again, and each prompt's usage is its own.
func (Driver) Parse(raw []byte) []driver.Event {
	raw = bytes.TrimSpace(raw)
	var l line
	if len(raw) == 0 || raw[0] != '{' || json.Unmarshal(raw, &l) != nil {
		return nil
	}
	switch u := l.Params.Update; {
	case l.Error != nil:
		if l.Error.Code != notFound {
			return []driver.Event{failure(l.Error.Message)}
		}
	case l.Method == "session/prompt" && l.Params.SessionID != "":
		return []driver.Event{{Kind: driver.Session, Session: l.Params.SessionID}}
	case l.Method == "session/update" && u.Kind == "agent_message_chunk" && u.Content.Text != "":
		return []driver.Event{{Kind: driver.Text, Text: u.Content.Text}}
	case l.Method == "session/update" && u.Kind == "tool_call":
		name, input := u.Name, u.RawArgs
		if u.Args.ToolName != "" { // an MCP tool goes through call_mcp_tool
			name, input = u.Args.ServerName+"__"+u.Args.ToolName, u.Args.Arguments
		}
		summary := string(input)
		if len(summary) > summaryMax {
			summary = strings.ToValidUTF8(summary[:summaryMax], "") + "…"
		}
		return []driver.Event{{Kind: driver.Tool, Tool: name, Text: summary}}
	case l.Method == "" && l.Result.StopReason != "":
		use := l.Result.Usage
		events := []driver.Event{{Kind: driver.Usage, In: use.In + use.CacheRead + use.CacheWrite, Out: use.Out}}
		if l.Result.StopReason != "end_turn" {
			events = append(events, failure(fmt.Sprintf("the turn stopped: %s", l.Result.StopReason)))
		}
		return append(events, driver.Event{Kind: driver.End})
	}
	return nil
}

// What agy says when the provider is out of quota (its own pattern for it),
// and when nobody is signed in. It gives no reset time.
var (
	quotaWords = []string{"resource_exhausted", "quota", "exhausted your capacity", "rate limit", "ratelimit", "rate-limit",
		"status 429", "code 429", "too many requests"}
	authWords = []string{"authentication required", "not signed in", "unauthenticated", "status 401", "code 401", "agy login"}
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

// Classify is the shared rule. The bridge exits 0 when agy answered the
// prompt and 1 when it did not, with the reason in the stream.
func (Driver) Classify(exit int, tail []driver.Event) driver.Outcome {
	return driver.Classify(exit, tail)
}
