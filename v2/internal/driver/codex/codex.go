// Package codex is the driver for the codex CLI. A turn is
// `codex exec --json --sandbox workspace-write`, with the prompt on stdin and
// saddle's MCP server given as `-c mcp_servers.saddle.*` overrides, so the
// owner's own codex config is read and never written. Checked against
// codex-cli 0.172.0, which the fixtures in testdata were recorded from.
package codex

import (
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/brandonapol/saddle/v2/internal/driver"
)

func init() { driver.Register(Driver{}) }

// Driver is the codex driver. Its zero value is ready to use.
type Driver struct {
	Bin string           // the CLI; empty means "codex" on PATH
	Now func() time.Time // the clock a quota error's reset time is read against; nil means time.Now
}

// Name is "codex".
func (Driver) Name() string { return "codex" }

func (d Driver) bin() string {
	if d.Bin != "" {
		return d.Bin
	}
	return "codex"
}

// Probe asks the CLI for its version and its login status. Neither starts a
// model turn.
func (d Driver) Probe(ctx context.Context) (driver.Info, error) {
	if _, err := exec.LookPath(d.bin()); err != nil {
		return driver.Info{Detail: err.Error()}, nil
	}
	out, err := exec.CommandContext(ctx, d.bin(), "--version").Output()
	if err != nil {
		return driver.Info{Installed: true, Detail: "codex --version: " + err.Error()}, ctx.Err()
	}
	info := driver.Info{Installed: true, Version: strings.TrimPrefix(strings.TrimSpace(string(out)), "codex-cli ")}
	// `codex login status` exits 0 when signed in and 1 with "Not logged in".
	out, err = exec.CommandContext(ctx, d.bin(), "login", "status").CombinedOutput()
	var exit *exec.ExitError
	switch {
	case err == nil:
		info.SignedIn = true
	case errors.As(err, &exit):
		info.Detail = strings.TrimSpace(string(out)) + ": run `codex login`"
	default:
		info.Detail = "codex login status: " + err.Error()
	}
	return info, ctx.Err()
}

// Start is the command for the first turn of a session.
func (d Driver) Start(t driver.Turn) driver.Cmd { return d.cmd(t) }

// Resume is the command for a later turn. `codex exec resume` takes no
// sandbox flag of its own, so the turn's flags go before the subcommand,
// where exec reads them for both.
func (d Driver) Resume(t driver.Turn, session string) driver.Cmd { return d.cmd(t, "resume", session) }

// Attach is `codex resume <id>`: the interactive CLI on a recorded session.
func (d Driver) Attach(session string) driver.Cmd {
	return driver.Cmd{Argv: []string{d.bin(), "resume", session}}
}

// cmd builds a turn. The sandbox must be named: exec's default is read-only.
// Codex has no allow and deny lists, so Turn.Allow and Turn.Deny are not
// used: the sandbox is what holds an unattended turn.
func (d Driver) cmd(t driver.Turn, sub ...string) driver.Cmd {
	argv := []string{d.bin(), "exec", "--json"}
	if !slices.Contains(t.Args, "--sandbox") && !slices.Contains(t.Args, readOnly) {
		argv = append(argv, "--sandbox", "workspace-write")
	}
	if t.Model != "" {
		argv = append(argv, "--model", t.Model)
	}
	if len(t.MCP.Command) > 0 {
		argv = append(argv, "-c", "mcp_servers.saddle.command="+toml(t.MCP.Command[0]))
		if len(t.MCP.Command) > 1 {
			argv = append(argv, "-c", "mcp_servers.saddle.args="+toml(t.MCP.Command[1:]))
		}
		if len(t.MCP.Env) > 0 {
			keys := make([]string, 0, len(t.MCP.Env))
			for k := range t.MCP.Env {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for i, k := range keys {
				keys[i] = toml(k) + "=" + toml(t.MCP.Env[k])
			}
			argv = append(argv, "-c", "mcp_servers.saddle.env={"+strings.Join(keys, ",")+"}")
		}
		if slices.Contains(t.Args, noApproval) { // or codex refuses each of saddle's tools for wanting approval
			argv = append(argv, "-c", `mcp_servers.saddle.default_tools_approval_mode="approve"`)
		}
	}
	argv = append(argv, t.Args...)
	argv = append(argv, sub...)
	return driver.Cmd{Argv: append(argv, "-"), Stdin: t.Prompt} // "-" reads the prompt from stdin
}

// toml writes a string or a list of strings as a TOML value. A JSON string
// is a TOML basic string, and a JSON array of them a TOML array.
// Permit: codex has no allow or deny list; its sandbox is the permission.
// workspace-write, the default here, lets a worker write only under its
// worktree and gitDirs (without which it cannot commit in a worktree: codex
// keeps a worktree's git directory read-only unless it is named) and gives
// it no network, so a push or a gh call fails. `--sandbox read-only` has no
// network either, so the orchestrator gets a permission profile instead:
// everything read-only, with the network that gh needs. A sandbox alone
// does not hold either: when it refuses a write, codex asks for approval,
// and the owner's config may answer for them (`approvals_reviewer =
// "auto_review"`), after which the command, or codex's own file-edit tool,
// writes outside the sandbox. So every turn's approval policy is "never":
// what the sandbox refuses stays refused, for a command and for the edit
// tool alike. A tool of an MCP server wants approval too, so cmd approves
// saddle's own on such a turn. It comes before [providers.codex] args, so
// an owner whose work needs an approval can name another policy there.
func (Driver) Permit(role string, gitDirs []string) (allow, deny, args []string) {
	if role == "orchestrator" {
		return nil, nil, []string{"-c", readOnly, "-c", `permissions.saddle.filesystem={":root"="read"}`,
			"-c", "permissions.saddle.network.enabled=true", "-c", noApproval}
	}
	args = []string{"-c", noApproval}
	for _, dir := range gitDirs {
		args = append(args, "--add-dir", dir)
	}
	return nil, nil, args
}

// readOnly selects the orchestrator's permission profile. A turn that has it
// names no sandbox: the profile is the sandbox. noApproval is every turn's
// approval policy: nothing the sandbox refuses is asked about.
const (
	readOnly   = `default_permissions="saddle"`
	noApproval = `approval_policy="never"`
)

func toml(v any) string {
	data, _ := json.Marshal(v)
	return string(data)
}

// line is one event of `codex exec --json`.
type line struct {
	Type     string `json:"type"`
	ThreadID string `json:"thread_id"`
	Message  string `json:"message"` // error
	Item     struct {
		Type    string `json:"type"`
		Text    string `json:"text"`    // agent_message
		Message string `json:"message"` // error
		Command string `json:"command"` // command_execution
		Server  string `json:"server"`  // mcp_tool_call
		Tool    string `json:"tool"`
		Query   string `json:"query"` // web_search
		Changes []struct {
			Path string `json:"path"`
			Kind string `json:"kind"`
		} `json:"changes"` // file_change
	} `json:"item"`
	Error struct {
		Message string `json:"message"`
	} `json:"error"` // turn.failed
	Usage struct {
		In  int64 `json:"input_tokens"`
		Out int64 `json:"output_tokens"`
	} `json:"usage"` // turn.completed
}

// Parse reads one line of the stream. A tool is reported when it starts, so
// a long command shows while it runs. Only turn.completed is an end:
// turn.failed is an error, and the exit code that follows says the rest.
func (d Driver) Parse(raw []byte) []driver.Event {
	var l line
	if json.Unmarshal(raw, &l) != nil {
		return nil
	}
	switch l.Type {
	case "thread.started":
		if l.ThreadID != "" {
			return []driver.Event{{Kind: driver.Session, Session: l.ThreadID}}
		}
	case "item.started":
		it := l.Item
		switch it.Type {
		case "command_execution":
			return []driver.Event{{Kind: driver.Tool, Tool: "shell", Text: it.Command}}
		case "mcp_tool_call":
			return []driver.Event{{Kind: driver.Tool, Tool: it.Server + "." + it.Tool}}
		case "web_search":
			return []driver.Event{{Kind: driver.Tool, Tool: "web_search", Text: it.Query}}
		case "file_change":
			paths := make([]string, 0, len(it.Changes))
			for _, c := range it.Changes {
				paths = append(paths, c.Kind+" "+c.Path)
			}
			return []driver.Event{{Kind: driver.Tool, Tool: "file_change", Text: strings.Join(paths, ", ")}}
		}
	case "item.completed":
		switch {
		case l.Item.Type == "agent_message" && l.Item.Text != "":
			return []driver.Event{{Kind: driver.Text, Text: l.Item.Text}}
		case l.Item.Type == "error":
			return []driver.Event{d.failure(l.Item.Message)}
		}
	case "error":
		return []driver.Event{d.failure(l.Message)}
	case "turn.failed":
		return []driver.Event{d.failure(l.Error.Message)}
	case "turn.completed":
		return []driver.Event{{Kind: driver.Usage, In: l.Usage.In, Out: l.Usage.Out, Total: true}, {Kind: driver.End}}
	}
	return nil
}

// What codex says when it is out of quota or signed out. Codex has no error
// codes in its stream, only these messages.
var (
	quotaWords = []string{"usage limit", "quota exceeded", "exceeded your current quota", "out of credits", "credit limit", "rate limit", "too many requests"}
	authWords  = []string{"401 unauthorized", "not logged in", "not signed in", "sign in again", "refresh token", "token expired"}
	retryAt    = regexp.MustCompile(`(?i)try again at (.+?)\.?$`)
	ordinal    = regexp.MustCompile(`(\d)(st|nd|rd|th)\b`)
)

// failure is the error event for a message from codex.
func (d Driver) failure(msg string) driver.Event {
	e := driver.Event{Kind: driver.Error, Err: driver.ErrOther, Text: msg}
	low := strings.ToLower(msg)
	switch {
	case containsAny(low, quotaWords):
		e.Err, e.Reset = driver.ErrQuota, d.reset(msg)
	case containsAny(low, authWords):
		e.Err = driver.ErrAuth
	}
	return e
}

func containsAny(s string, words []string) bool {
	for _, w := range words {
		if strings.Contains(s, w) {
			return true
		}
	}
	return false
}

// reset reads when a usage limit lifts from "try again at 3:12 PM" (today)
// or "try again at Dec 2nd, 2026 3:12 PM", both in local time. It is 0 when
// the message names no time this understands.
func (d Driver) reset(msg string) int64 {
	m := retryAt.FindStringSubmatch(strings.TrimSpace(msg))
	if m == nil {
		return 0
	}
	now := time.Now()
	if d.Now != nil {
		now = d.Now()
	}
	at := ordinal.ReplaceAllString(m[1], "$1")
	if t, err := time.ParseInLocation("Jan 2, 2006 3:04 PM", at, now.Location()); err == nil {
		return t.Unix()
	}
	if t, err := time.ParseInLocation("3:04 PM", at, now.Location()); err == nil {
		return time.Date(now.Year(), now.Month(), now.Day(), t.Hour(), t.Minute(), 0, 0, now.Location()).Unix()
	}
	return 0
}

// Classify is the shared rule with two things of codex's own. Codex reports
// each retry of a request as an error ("Reconnecting... 2/5"), so a turn
// that then completed and exited 0 is ok whatever errors came before. And a
// codex that exits 0 without turn.completed did not finish its turn.
func (Driver) Classify(exit int, tail []driver.Event) driver.Outcome {
	if exit == 0 && len(tail) > 0 && tail[len(tail)-1].Kind == driver.End {
		return driver.Outcome{Kind: driver.OK}
	}
	o := driver.Classify(exit, tail)
	if o.Kind == driver.OK {
		return driver.Outcome{Kind: driver.Crash, Detail: "codex exited without finishing its turn"}
	}
	return o
}
