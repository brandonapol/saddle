// Package grok is the driver for the grok CLI. It was written against grok
// 1.0.97: `grok -p --output-format streaming-messages-json`, a later turn
// with `-r <id>`, permissions through --allow and --deny.
//
// That CLI has no flag or variable naming an MCP config file: it reads MCP
// servers from the user's own config, from the worktree, and from the
// definition of the agent it runs. So the generated config is an agent
// definition in the attempt's directory, passed with --agent, that extends
// grok's default agent with the one server.
package grok

import (
	"bytes"
	"context"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/brandonapol/saddle/v2/internal/driver"
)

// Server is the name the MCP server is given. Grok names its tools
// saddle__<tool>, and a server of the agent definition replaces one of the
// same name from any other config.
const Server = "saddle"

// agentFile is the generated agent definition, in the attempt's directory.
const agentFile = "grok-agent.md"

// Driver is the grok driver.
type Driver struct {
	Bin string // the CLI; empty is "grok" on PATH
}

func init() { driver.Register(Driver{}) }

// Name is "grok".
func (Driver) Name() string { return "grok" }

func (d Driver) bin() string {
	if d.Bin != "" {
		return d.Bin
	}
	return "grok"
}

// Probe asks the CLI for its version and its model list. Neither starts a
// model turn, and the model list says when nobody is signed in.
func (d Driver) Probe(ctx context.Context) (driver.Info, error) {
	bin, err := exec.LookPath(d.bin())
	if err != nil {
		return driver.Info{Detail: err.Error()}, nil
	}
	out, err := exec.CommandContext(ctx, bin, "--version").Output()
	if err != nil {
		return driver.Info{Detail: "grok --version: " + err.Error()}, nil
	}
	info := driver.Info{Installed: true}
	if f := strings.Fields(string(out)); len(f) > 1 { // grok 1.0.97 (945b2101f8a1) [alpha]
		info.Version = f[1]
	}
	out, err = exec.CommandContext(ctx, bin, "models").CombinedOutput()
	switch {
	case err != nil:
		info.Detail = "grok models: " + err.Error()
	case bytes.Contains(bytes.ToLower(out), []byte("not authenticated")):
		info.Detail = "not signed in: run grok login"
	default:
		info.SignedIn = true
	}
	return info, nil
}

// Start is the command for the first turn of a session.
func (d Driver) Start(t driver.Turn) driver.Cmd { return d.cmd(t, "") }

// Resume is the command for a later turn of the session with this id.
func (d Driver) Resume(t driver.Turn, session string) driver.Cmd { return d.cmd(t, session) }

// Attach is `grok -r <id>`, which carries on under the same id.
func (d Driver) Attach(session string) driver.Cmd {
	return driver.Cmd{Argv: []string{d.bin(), "-r", session}}
}

// cmd builds one turn. The prompt goes in on stdin, which a bare -p reads.
func (d Driver) cmd(t driver.Turn, session string) driver.Cmd {
	c := driver.Cmd{
		Argv:  []string{d.bin(), "-p", "--output-format", "streaming-messages-json"},
		Stdin: t.Prompt,
	}
	allow := t.Allow
	if len(t.MCP.Command) > 0 {
		c.Files = []driver.File{{Path: agentFile, Data: agentDefinition(t.MCP)}}
		c.Argv = append(c.Argv, "--agent", filepath.Join(t.Dir, agentFile))
		// A turn cannot ask, so a tool that is not allowed is refused: the
		// worker must always be able to reach saddle.
		allow = append([]string{"MCPTool(" + Server + "__*)"}, allow...)
	}
	if t.Model != "" {
		c.Argv = append(c.Argv, "--model", t.Model)
	}
	for _, rule := range allow {
		c.Argv = append(c.Argv, "--allow", rule)
	}
	for _, rule := range t.Deny {
		c.Argv = append(c.Argv, "--deny", rule)
	}
	if session != "" {
		c.Argv = append(c.Argv, "-r", session)
	}
	c.Argv = append(c.Argv, t.Args...)
	return c
}

// agentDefinition is a grok agent definition: YAML front matter and an empty
// body. JSON is YAML, so the server is written as JSON and needs no quoting
// rules of its own.
// Permit spells the roles as claude does: grok takes the same rules. Not
// yet checked on a real turn (#1000).
func (Driver) Permit(role string, _ []string) (allow, deny, args []string) {
	if role == "orchestrator" {
		return []string{"Bash(git status:*)", "Bash(git log:*)", "Bash(git diff:*)", "Bash(git show:*)",
			"Bash(gh pr view:*)", "Bash(gh pr list:*)", "Bash(gh issue view:*)"}, []string{"Edit", "Write"}, nil
	}
	return []string{"Bash"}, []string{"Bash(git push:*)", "Bash(gh pr create:*)", "Bash(gh pr merge:*)"},
		[]string{"--permission-mode", "acceptEdits"}
}

func agentDefinition(m driver.MCP) []byte {
	server := map[string]any{"command": m.Command[0], "args": m.Command[1:]}
	if len(m.Env) > 0 {
		server["env"] = m.Env
	}
	servers, _ := json.Marshal(map[string]any{Server: server})
	return []byte("---\n" +
		"name: saddle-worker\n" +
		"description: Grok's default agent with saddle's MCP server.\n" +
		"prompt_mode: extend\n" +
		"mcpServers: " + string(servers) + "\n" +
		"---\n")
}
