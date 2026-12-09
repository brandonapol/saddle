// Package claude is the driver for the claude CLI (Claude Code): one turn is
// `claude -p --output-format stream-json --verbose` with the prompt on
// stdin. Its flags and stream were checked against claude 2.1.333, which is
// also where the fixtures in testdata come from.
package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/brandonapol/saddle/internal/driver"
)

// mcpFile is the MCP config, in the attempt's directory.
const mcpFile = "claude-mcp.json"

// mcpServer is the name the agent sees saddle's MCP server under: its tools
// are mcp__saddle__<tool>.
const mcpServer = "saddle"

// turnEnv is what a saddle turn needs of the CLI's environment. A turn ends
// when the agent stops talking and takes everything it left in the
// background with it, and no notification arrives in a headless turn, so no
// command may be moved to the background: a long hook or test suite is
// waited for in the foreground. The timeouts fit those: 30 minutes by
// default, 60 at most (the CLI's own are 2 and 10).
var turnEnv = []string{
	"CLAUDE_CODE_DISABLE_BACKGROUND_TASKS=1",
	"BASH_DEFAULT_TIMEOUT_MS=1800000",
	"BASH_MAX_TIMEOUT_MS=3600000",
}

// summaryMax caps a tool event's summary of its input.
const summaryMax = 200

// attributionOff is the settings a turn gets when the repo forbids AI
// attribution: no commit trailer, no PR footer, no session link. It is the
// same as saddle's own .claude/settings.json.
const attributionOff = `{"attribution":{"commit":"","pr":"","sessionUrl":false}}`

func init() { driver.Register(Driver{}) }

// Driver is the claude driver. Bin is the CLI to run; empty means "claude"
// on the PATH.
type Driver struct {
	Bin string
}

// Name is "claude".
func (Driver) Name() string { return "claude" }

func (d Driver) bin() string {
	if d.Bin != "" {
		return d.Bin
	}
	return "claude"
}

// Probe asks the CLI for its version and its sign-in, which starts no model
// turn. `claude auth status` prints JSON and exits 1 when signed out.
func (d Driver) Probe(ctx context.Context) (driver.Info, error) {
	bin, err := exec.LookPath(d.bin())
	if err != nil {
		return driver.Info{Detail: err.Error()}, nil
	}
	out, err := exec.CommandContext(ctx, bin, "--version").Output()
	if err != nil {
		return driver.Info{Detail: "claude --version: " + err.Error()}, nil
	}
	info := driver.Info{Installed: true}
	info.Version, _, _ = strings.Cut(strings.TrimSpace(string(out)), " ")

	var status struct {
		LoggedIn bool `json:"loggedIn"`
	}
	out, err = exec.CommandContext(ctx, bin, "auth", "status", "--json").Output()
	var exit *exec.ExitError
	switch {
	case err != nil && !errors.As(err, &exit):
		return info, err
	case json.Unmarshal(out, &status) != nil:
		info.Detail = "claude auth status did not print JSON"
	case !status.LoggedIn:
		info.Detail = "not signed in: run claude auth login"
	}
	info.SignedIn = status.LoggedIn
	return info, nil
}

// Start is the command for a session's first turn.
func (d Driver) Start(t driver.Turn) driver.Cmd { return d.cmd(t, "") }

// Resume is the command for a later turn of the session.
func (d Driver) Resume(t driver.Turn, session string) driver.Cmd { return d.cmd(t, session) }

// Attach is `claude --resume <id>`, which carries on under the same id.
func (d Driver) Attach(session string) driver.Cmd {
	return driver.Cmd{Argv: []string{d.bin(), "--resume", session}}
}

// cmd builds a turn. The prompt goes on stdin, so no flag that takes a list
// can swallow it. The allow and deny lists come last for the same reason:
// each takes every argument up to the next flag.
func (d Driver) cmd(t driver.Turn, session string) driver.Cmd {
	c := driver.Cmd{Stdin: t.Prompt, Env: slices.Clone(turnEnv)}
	argv := []string{d.bin(), "-p", "--output-format", "stream-json", "--verbose"}
	if t.Attribution == "none" {
		argv = append(argv, "--settings", attributionOff)
	}
	if t.Model != "" {
		argv = append(argv, "--model", t.Model)
	}
	allow := t.Allow
	if len(t.MCP.Command) > 0 {
		c.Files = []driver.File{{Path: mcpFile, Data: mcpConfig(t.MCP)}}
		argv = append(argv, "--mcp-config", filepath.Join(t.Dir, mcpFile))
		// Without this the agent could not call finish or ask unattended.
		allow = append([]string{"mcp__" + mcpServer}, allow...)
	}
	if session != "" {
		argv = append(argv, "--resume", session)
	}
	argv = append(argv, t.Args...)
	if len(allow) > 0 {
		argv = append(append(argv, "--allowedTools"), allow...)
	}
	if len(t.Deny) > 0 {
		argv = append(append(argv, "--disallowedTools"), t.Deny...)
	}
	c.Argv = argv
	return c
}

// mcpConfig is the file --mcp-config reads: one stdio server.
// noPush is what no worker may run, whatever else it is allowed.
var noPush = []string{"Bash(git push:*)", "Bash(gh pr create:*)", "Bash(gh pr merge:*)"}

// readOnly is the git and gh an orchestrator may run. With no permission
// mode, anything else that would ask is refused: -p has nobody to ask.
var readOnly = []string{
	"Bash(git status:*)", "Bash(git log:*)", "Bash(git diff:*)", "Bash(git show:*)",
	"Bash(gh pr view:*)", "Bash(gh pr list:*)", "Bash(gh pr checks:*)", "Bash(gh pr diff:*)",
	"Bash(gh issue view:*)", "Bash(gh issue list:*)", "Bash(gh run view:*)", "Bash(gh run list:*)",
}

// Permit: acceptEdits lets a worker edit inside its working directory only,
// and Bash is allowed whole, less noPush. Claude does not confine Bash to
// the worktree, and the deny rules match only a command that starts as they
// do: what refuses `git -C . push` is the turn's environment (git.NoPush).
func (Driver) Permit(role string, _ []string) (allow, deny, args []string) {
	if role == "orchestrator" {
		return readOnly, []string{"Edit", "Write", "NotebookEdit"}, nil
	}
	return []string{"Bash"}, noPush, []string{"--permission-mode", "acceptEdits"}
}

func mcpConfig(m driver.MCP) []byte {
	type server struct {
		Command string            `json:"command"`
		Args    []string          `json:"args"`
		Env     map[string]string `json:"env,omitempty"`
	}
	data, _ := json.Marshal(map[string]map[string]server{
		"mcpServers": {mcpServer: {Command: m.Command[0], Args: m.Command[1:], Env: m.Env}},
	})
	return data
}

// line is what Parse reads of one stream-json line.
type line struct {
	Type      string `json:"type"`
	Subtype   string `json:"subtype"`
	SessionID string `json:"session_id"`
	// Error is set on an assistant line the CLI wrote itself in place of the
	// model: authentication_failed, rate_limit, billing_error, ...
	Error   string `json:"error"`
	Message struct {
		Content []struct {
			Type  string          `json:"type"`
			Text  string          `json:"text"`
			Name  string          `json:"name"`
			Input json.RawMessage `json:"input"`
		} `json:"content"`
	} `json:"message"`
	RateLimit struct {
		Status   string `json:"status"`
		ResetsAt int64  `json:"resetsAt"`
		Type     string `json:"rateLimitType"`
		Overage  bool   `json:"isUsingOverage"` // the turn runs on extra usage instead
	} `json:"rate_limit_info"`
	// The result line.
	IsError   bool            `json:"is_error"`
	Result    string          `json:"result"`
	APIStatus json.RawMessage `json:"api_error_status"` // null, or an HTTP status
	Usage     struct {
		Input         int64 `json:"input_tokens"`
		CacheCreation int64 `json:"cache_creation_input_tokens"`
		CacheRead     int64 `json:"cache_read_input_tokens"`
		Output        int64 `json:"output_tokens"`
	} `json:"usage"`
	TotalCost float64 `json:"total_cost_usd"`
	Since     map[string]struct {
		Cost float64 `json:"costUSD"`
	} `json:"model_usage_since_last_result"`
}

// Parse reads one line of the stream.
func (Driver) Parse(raw []byte) []driver.Event {
	var l line
	if !bytes.HasPrefix(bytes.TrimSpace(raw), []byte("{")) || json.Unmarshal(raw, &l) != nil {
		return nil
	}
	switch l.Type {
	case "system":
		if l.Subtype == "init" && l.SessionID != "" {
			return []driver.Event{{Kind: driver.Session, Session: l.SessionID}}
		}
	case "assistant":
		return l.said()
	case "rate_limit_event":
		if l.RateLimit.Status == "rejected" && !l.RateLimit.Overage {
			text := strings.TrimSpace(l.RateLimit.Type + " limit reached")
			return []driver.Event{{Kind: driver.Error, Err: driver.ErrQuota, Reset: l.RateLimit.ResetsAt, Text: text}}
		}
	case "result":
		return l.ended()
	}
	return nil
}

// said is an assistant line's events: its text and its tool calls, or the
// error the CLI put in the model's place.
func (l line) said() []driver.Event {
	var events []driver.Event
	for _, c := range l.Message.Content {
		switch {
		case c.Type == "text" && l.Error != "":
			events = append(events, driver.Event{Kind: driver.Error, Err: errKind(l.Error, ""), Text: c.Text})
		case c.Type == "text" && c.Text != "":
			events = append(events, driver.Event{Kind: driver.Text, Text: c.Text})
		case c.Type == "tool_use" && c.Name != "":
			summary := string(c.Input)
			if len(summary) > summaryMax {
				summary = strings.ToValidUTF8(summary[:summaryMax], "") + "…"
			}
			events = append(events, driver.Event{Kind: driver.Tool, Tool: c.Name, Text: summary})
		}
	}
	return events
}

// ended is the result line's events: the turn's usage, its error if it
// failed, and the end. The line's token counts are this turn's.
// total_cost_usd is the whole session's on a resumed turn, so the cost is
// taken from model_usage_since_last_result when the CLI prints it.
func (l line) ended() []driver.Event {
	var events []driver.Event
	u := driver.Event{Kind: driver.Usage, Out: l.Usage.Output, Cost: l.TotalCost,
		In: l.Usage.Input + l.Usage.CacheCreation + l.Usage.CacheRead}
	if l.Since != nil {
		u.Cost = 0
		for _, m := range l.Since {
			u.Cost += m.Cost
		}
	}
	if u.In != 0 || u.Out != 0 || u.Cost != 0 {
		events = append(events, u)
	}
	if l.IsError {
		text := l.Result
		if text == "" {
			text = l.Subtype
		}
		events = append(events, driver.Event{Kind: driver.Error, Err: errKind("", string(l.APIStatus)), Text: text})
	}
	return append(events, driver.Event{Kind: driver.End})
}

// errKind sorts an error by the name the CLI gives it on an assistant line,
// or by the API's status on the result line.
func errKind(name, status string) driver.ErrKind {
	switch {
	case name == "authentication_failed" || status == "401":
		return driver.ErrAuth
	case name == "rate_limit" || name == "billing_error" || status == "429":
		return driver.ErrQuota
	}
	return driver.ErrOther
}

// Classify is the shared rule, with one thing of claude's own: the reset
// time is on the rate_limit_event line and the usage-limit message that
// follows it has none, so a quota outcome takes the latest reset in tail.
func (Driver) Classify(exit int, tail []driver.Event) driver.Outcome {
	o := driver.Classify(exit, tail)
	if o.Kind == driver.Quota {
		for _, e := range tail {
			if e.Kind == driver.Error && e.Err == driver.ErrQuota && e.Reset > o.Reset {
				o.Reset = e.Reset
			}
		}
	}
	return o
}
