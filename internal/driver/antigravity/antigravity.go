// Package antigravity is the driver for Google's Antigravity CLI, agy. It
// was written against agy 1.5.30.
//
// That CLI's print mode (`agy -p`) cannot be given an MCP server for one
// turn: it reads them from the owner's own config and from the workspace. Its
// ACP server (`agy acp`) takes them, and the working directory, per session.
// ACP is a dialogue, so a turn is `saddle acp ... -- agy acp`: the bridge
// (internal/acp) holds the dialogue and prints it, and Parse reads its lines.
package antigravity

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strings"

	"github.com/brandonapol/saddle/internal/driver"
)

// Server is the name the MCP server is given: its tools are saddle/<tool> in
// a rule and saddle__<tool> in a tool event.
const Server = "saddle"

// ReadOnly is the deny rule that makes a session read-only. agy never asks
// before an edit inside its workspace, so a turn that carries the rule gets
// the attempt's directory as its workspace: an edit of any file of the repo
// is then outside it, asked for, and refused. agy does not ask before it
// writes in the system's temp directory either, so a repo kept there is not
// held read-only.
const ReadOnly = "write_file(*)"

// Driver is the antigravity driver.
type Driver struct {
	Bin string // the CLI; empty is "agy" on PATH
	// Bridge is the command of `saddle acp`; empty is this binary, which in
	// a turn is saddle.
	Bridge []string
}

func init() { driver.Register(Driver{}) }

// Name is "antigravity".
func (Driver) Name() string { return "antigravity" }

func (d Driver) bin() string {
	if d.Bin != "" {
		return d.Bin
	}
	return "agy"
}

func (d Driver) bridge() []string {
	if len(d.Bridge) > 0 {
		return slices.Clone(d.Bridge)
	}
	self, err := os.Executable()
	if err != nil {
		self = "saddle"
	}
	return []string{self, "acp"}
}

// Probe asks the CLI for its version and whether someone is signed in.
// Neither starts a model turn.
func (d Driver) Probe(ctx context.Context) (driver.Info, error) {
	bin, err := exec.LookPath(d.bin())
	if err != nil {
		return driver.Info{Detail: err.Error()}, nil
	}
	out, err := exec.CommandContext(ctx, bin, "--version").Output()
	if err != nil {
		return driver.Info{Detail: "agy --version: " + err.Error()}, nil
	}
	info := driver.Info{Installed: true, Version: strings.TrimSpace(string(out))} // 1.5.30
	// It exits 0 when signed in, and prints the account, which is not kept.
	if err := exec.CommandContext(ctx, bin, "login", "--status").Run(); err != nil {
		info.Detail = "not signed in: run agy login"
	} else {
		info.SignedIn = true
	}
	return info, nil
}

// Start is the command for the first turn of a session.
func (d Driver) Start(t driver.Turn) driver.Cmd { return d.cmd(t, "") }

// Resume is the command for a later turn of the session with this id.
func (d Driver) Resume(t driver.Turn, session string) driver.Cmd { return d.cmd(t, session) }

// Attach is `agy --conversation <id>`: an ACP session is a conversation of
// the CLI's own.
func (d Driver) Attach(session string) driver.Cmd {
	return driver.Cmd{Argv: []string{d.bin(), "--conversation", session}}
}

// cmd builds one turn: the bridge's flags, then the ACP server's command
// with the extra arguments from config. The prompt goes in on stdin.
func (d Driver) cmd(t driver.Turn, session string) driver.Cmd {
	cwd, allow := t.Cwd, t.Allow
	if slices.Contains(t.Deny, ReadOnly) && t.Dir != "" {
		cwd = t.Dir
	}
	argv := append(d.bridge(), "--cwd", cwd, "--mode", "default")
	if len(t.MCP.Command) > 0 {
		argv = append(argv, "--mcp", server(t.MCP))
		// A turn cannot ask, so a tool that is not allowed is refused: the
		// agent must always be able to reach saddle.
		allow = append([]string{"mcp(" + Server + "/*)"}, allow...)
	}
	if t.Model != "" {
		argv = append(argv, "--model", t.Model)
	}
	if session != "" {
		argv = append(argv, "--session", session)
	}
	for _, rule := range allow {
		argv = append(argv, "--allow", rule)
	}
	for _, rule := range t.Deny {
		argv = append(argv, "--deny", rule)
	}
	argv = append(argv, "--", d.bin(), "acp")
	return driver.Cmd{Argv: append(argv, t.Args...), Stdin: t.Prompt}
}

// server is the MCP server as ACP spells one: its env is a list.
func server(m driver.MCP) string {
	type pair struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	}
	env := []pair{}
	for _, k := range slices.Sorted(maps.Keys(m.Env)) {
		env = append(env, pair{k, m.Env[k]})
	}
	data, _ := json.Marshal(map[string]any{"name": Server, "command": m.Command[0], "args": m.Command[1:], "env": env})
	return string(data)
}

// Permit spells the roles as rules of the bridge, which answers agy's
// permission requests from them: agy's ACP server reads no rules for one
// session. A worker may do anything but push or open or merge a PR. The
// orchestrator may read, run read-only git and gh, and call saddle. agy ends
// its turn at a refusal, as it does when its user says no; the bridge then
// prompts it again, so saddle's turn goes on.
func (Driver) Permit(role string, _ []string) (allow, deny, args []string) {
	if role == "orchestrator" {
		return []string{"read_file(*)", "command(git status)", "command(git log)", "command(git diff)", "command(git show)",
			"command(gh pr view)", "command(gh pr list)", "command(gh pr checks)", "command(gh pr diff)",
			"command(gh issue view)", "command(gh issue list)", "command(gh run view)", "command(gh run list)"}, []string{ReadOnly}, nil
	}
	return []string{"*"}, []string{"command(git push)", "command(gh pr create)", "command(gh pr merge)"}, nil
}
