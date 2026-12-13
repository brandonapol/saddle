package acp_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/brandonapol/saddle/internal/acp"
)

// The test binary doubles as the agent: an ACP server on stdio that plays
// the script its environment names.
func TestMain(m *testing.M) {
	if script := os.Getenv("ACP_TEST_AGENT"); script != "" {
		agent(script)
		return
	}
	os.Exit(m.Run())
}

// agent answers initialize and the session calls, and on a prompt does what
// the script says: "reply" answers; "ask" first asks leave to run the
// command in ACP_TEST_COMMAND and says what it was told; "fs" first makes a
// request the bridge does not serve; "die" exits; "refuse" fails the prompt;
// "nosession" fails to open one. An agent that asked and was refused ends
// its turn there, as agy does; "ask" asks in its first prompt only, "nag" in
// every one.
func agent(script string) {
	in, cwd, prompts := bufio.NewReader(os.Stdin), "", 0
	say := func(v any) {
		data, _ := json.Marshal(v)
		fmt.Println(string(data))
	}
	read := func() (m struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params struct {
			Cwd       string            `json:"cwd"`
			SessionID string            `json:"sessionId"`
			ModelID   string            `json:"modelId"`
			ModeID    string            `json:"modeId"`
			Servers   []json.RawMessage `json:"mcpServers"`
			Prompt    []struct {
				Text string `json:"text"`
			} `json:"prompt"`
		} `json:"params"`
		Result struct {
			Outcome struct {
				Outcome  string `json:"outcome"`
				OptionID string `json:"optionId"`
			} `json:"outcome"`
		} `json:"result"`
		Error json.RawMessage `json:"error"`
	}, ok bool) {
		raw, err := in.ReadBytes('\n')
		return m, err == nil && json.Unmarshal(raw, &m) == nil
	}
	text := func(s string) {
		say(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": "s-new",
			"update": map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]string{"type": "text", "text": s}}}})
	}
	for {
		m, ok := read()
		if !ok {
			return
		}
		result := map[string]any{}
		switch m.Method {
		case "session/new", "session/resume":
			if script == "nosession" {
				say(map[string]any{"jsonrpc": "2.0", "id": m.ID, "error": map[string]any{"code": -32000, "message": "Authentication required"}})
				continue
			}
			cwd = m.Params.Cwd
			servers, _ := json.Marshal(m.Params.Servers)
			text(fmt.Sprintf("%s in %s with %d servers: %s", m.Method, cwd, len(m.Params.Servers), servers))
			if m.Method == "session/new" {
				result["sessionId"] = "s-new"
			}
		case "session/set_model":
			text("model " + m.Params.ModelID)
		case "session/set_mode":
			text("mode " + m.Params.ModeID)
		case "session/prompt":
			text("prompt for " + m.Params.SessionID + ": " + m.Params.Prompt[0].Text)
			switch script {
			case "die":
				os.Exit(3)
			case "refuse":
				say(map[string]any{"jsonrpc": "2.0", "id": m.ID, "error": map[string]any{"code": -32603, "message": "RESOURCE_EXHAUSTED"}})
				continue
			case "ask", "fs", "nag":
				if prompts++; prompts > 1 && script != "nag" {
					break
				}
				method, params := "session/request_permission", map[string]any{
					"toolCall": map[string]any{"name": "run_command", "kind": "execute", "args": map[string]string{"CommandLine": os.Getenv("ACP_TEST_COMMAND")}},
					"options":  []map[string]string{{"optionId": "yes", "kind": "allow_once"}, {"optionId": "no", "kind": "reject_once"}}}
				if script == "fs" {
					method, params = "fs/read_text_file", map[string]any{"path": "/etc/passwd"}
				}
				say(map[string]any{"jsonrpc": "2.0", "id": "p1", "method": method, "params": params})
				answer, _ := read()
				text("told " + answer.Result.Outcome.Outcome + " " + answer.Result.Outcome.OptionID + string(answer.Error))
				if answer.Result.Outcome.OptionID == "no" {
					text("so I stop")
				}
			}
			result["stopReason"] = "end_turn"
		}
		say(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": result})
	}
}

// play runs the bridge against the scripted agent.
func play(t *testing.T, script string, o acp.Options) (code int, out string) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("ACP_TEST_AGENT", script)
	o.Agent = []string{self}
	if o.Cwd == "" {
		o.Cwd = "/the/worktree"
	}
	var buf, stderr bytes.Buffer
	code = acp.Run(context.Background(), o, &buf, &stderr)
	if stderr.Len() > 0 {
		t.Logf("stderr: %s", stderr.String())
	}
	return code, buf.String()
}

func TestATurnOpensASessionAndSendsThePrompt(t *testing.T) {
	server := `{"name":"saddle","command":"/bin/saddle","args":["mcp"],"env":[{"name":"SADDLE_TASK","value":"7"}]}`
	code, out := play(t, "reply", acp.Options{Model: "the-model", Mode: "default", MCP: []string{server}, Prompt: "Fix the test."})
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	for _, want := range []string{
		"session/new in /the/worktree with 1 servers", `SADDLE_TASK`, "model the-model", "mode default",
		"prompt for s-new: Fix the test.",
		`"method":"session/prompt"`, // the bridge's own lines are in the stream too
		`"stopReason":"end_turn"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the stream lacks %q:\n%s", want, out)
		}
	}
	if !strings.HasSuffix(strings.TrimSpace(out), `"result":{"stopReason":"end_turn"}}`) {
		t.Errorf("the prompt's result is not the last line:\n%s", out)
	}
}

func TestATurnResumesTheSessionItIsGiven(t *testing.T) {
	code, out := play(t, "reply", acp.Options{Session: "s-old", Prompt: "And again."})
	if code != 0 || !strings.Contains(out, "session/resume in /the/worktree with 0 servers") || !strings.Contains(out, "prompt for s-old: And again.") {
		t.Errorf("exit %d; want the session resumed and prompted:\n%s", code, out)
	}
	if strings.Contains(out, "model ") || strings.Contains(out, "mode ") {
		t.Errorf("a turn with no model or mode set one:\n%s", out)
	}
}

// A permission request is answered from the rules: what a deny rule matches
// and what no allow rule matches are both refused, since a turn cannot ask.
func TestPermissionRequestsAreAnsweredFromTheRules(t *testing.T) {
	for _, tc := range []struct {
		command     string
		allow, deny []string
		want        string
	}{
		{"make check", []string{"*"}, []string{"command(git push)"}, "told selected yes"},
		{"git push origin HEAD", []string{"*"}, []string{"command(git push)"}, "told selected no"},
		{"make check", nil, nil, "told selected no"},
	} {
		t.Setenv("ACP_TEST_COMMAND", tc.command)
		code, out := play(t, "ask", acp.Options{Allow: tc.allow, Deny: tc.deny, Prompt: "go"})
		if code != 0 || !strings.Contains(out, tc.want) {
			t.Errorf("%q under allow %q deny %q: exit %d, want %q:\n%s", tc.command, tc.allow, tc.deny, code, tc.want, out)
		}
	}
}

// agy ends its turn at a refusal, with the work undone. The bridge sends the
// session a second prompt that says what was refused, so the turn goes on
// without it; an agent that keeps asking for what it may not do is left.
func TestARefusalDoesNotEndTheTurn(t *testing.T) {
	t.Setenv("ACP_TEST_COMMAND", "git push origin HEAD")
	code, out := play(t, "ask", acp.Options{Allow: []string{"*"}, Deny: []string{"command(git push)"}, Prompt: "go"})
	if code != 0 || strings.Count(out, "prompt for s-new: ") != 2 || !strings.Contains(out, "prompt for s-new: saddle refused `git push origin HEAD`") {
		t.Errorf("exit %d; want a second prompt that names the refused command:\n%s", code, out)
	}
	if code, out = play(t, "ask", acp.Options{Allow: []string{"*"}, Prompt: "go"}); code != 0 || strings.Count(out, "prompt for s-new: ") != 1 {
		t.Errorf("exit %d; nothing was refused, so want the one prompt:\n%s", code, out)
	}
	if code, out = play(t, "nag", acp.Options{Prompt: "go"}); code != 0 || strings.Count(out, "prompt for s-new: ") != 1+acp.Refusals {
		t.Errorf("exit %d; want the turn left after %d refusals:\n%s", code, acp.Refusals, out)
	}
}

// A request the bridge does not serve gets an error, and the turn goes on.
func TestAnotherRequestOfTheAgentsIsDeclined(t *testing.T) {
	code, out := play(t, "fs", acp.Options{Allow: []string{"*"}, Prompt: "go"})
	if code != 0 || !strings.Contains(out, `-32601`) || !strings.Contains(out, "saddle acp does not do fs/read_text_file") {
		t.Errorf("exit %d; want the request declined and the turn ended well:\n%s", code, out)
	}
}

// A turn that fails exits 1 with the reason as the stream's last line: the
// agent's own error, or the bridge's when the agent said nothing.
func TestAFailedTurnSaysWhy(t *testing.T) {
	for script, want := range map[string]string{
		"refuse":    `"message":"RESOURCE_EXHAUSTED"`,
		"nosession": `"message":"Authentication required"`,
		"die":       `"message":"saddle acp: the agent exited before it answered session/prompt"`,
	} {
		code, out := play(t, script, acp.Options{Prompt: "go"})
		lines := strings.Split(strings.TrimSpace(out), "\n")
		if last := lines[len(lines)-1]; code != 1 || !strings.Contains(last, want) || strings.Count(out, `"error"`) != 1 {
			t.Errorf("%s: exit %d, last line %s; want exit 1 and one error, %s", script, code, last, want)
		}
	}
	for name, o := range map[string]acp.Options{
		"no agent":    {Cwd: "/w"},
		"no cwd":      {Agent: []string{"true"}},
		"bad server":  {Agent: []string{"true"}, Cwd: "/w", MCP: []string{"{not json"}},
		"not a thing": {Agent: []string{"/no/such/agent"}, Cwd: "/w"},
	} {
		var out bytes.Buffer
		if code := acp.Run(context.Background(), o, &out, &out); code != 1 || !strings.Contains(out.String(), "saddle acp: ") {
			t.Errorf("%s: exit %d, said %q; want 1 and a reason", name, code, out.String())
		}
	}
}

func TestRules(t *testing.T) {
	command := func(line string) json.RawMessage {
		data, _ := json.Marshal(map[string]any{"name": "run_command", "kind": "execute", "args": map[string]string{"CommandLine": line}})
		return data
	}
	mcp := func(server, tool string) json.RawMessage {
		data, _ := json.Marshal(map[string]any{"name": "call_mcp_tool", "kind": "execute", "args": map[string]string{"ServerName": server, "ToolName": tool}})
		return data
	}
	kind := func(name, kind string) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"name":%q,"kind":%q}`, name, kind))
	}
	for _, tc := range []struct {
		name        string
		allow, deny []string
		call        json.RawMessage
		want        bool
	}{
		{"no rule allows nothing", nil, nil, command("ls"), false},
		{"* allows a command", []string{"*"}, nil, command("ls"), true},
		{"* allows a tool with no rule of its own", []string{"*"}, nil, kind("browser_subagent", "other"), true},
		{"a prefix is whole words", []string{"command(git status)"}, nil, command("git status --short"), true},
		{"not part of a word", []string{"command(git stat)"}, nil, command("git status"), false},
		{"nor a longer rule", []string{"command(git status --short)"}, nil, command("git status"), false},
		{"every command of a line needs a rule", []string{"command(git status)"}, nil, command("git status && rm -rf ."), false},
		{"and gets one each", []string{"command(git status)", "command(git log)"}, nil, command("git status; git log | git log"), true},
		{"a redirect is not what the words say", []string{"command(git log)"}, nil, command("git log > out"), false},
		{"nor a substitution", []string{"command(git log)"}, nil, command("git log $(rm x)"), false},
		{"nor backticks", []string{"command(git log)"}, nil, command("git log `rm x`"), false},
		{"command(*) allows those too", []string{"command(*)"}, nil, command("git log > out"), true},
		{"a deny rule wins", []string{"*"}, []string{"command(git push)"}, command("git push"), false},
		{"anywhere on the line", []string{"*"}, []string{"command(git push)"}, command("make check && git push origin x"), false},
		{"and leaves the rest", []string{"*"}, []string{"command(git push)"}, command("git pull"), true},
		{"an MCP server's tools", []string{"mcp(saddle/*)"}, nil, mcp("saddle", "finish"), true},
		{"not another server's", []string{"mcp(saddle/*)"}, nil, mcp("saddle2", "finish"), false},
		{"one MCP tool", []string{"mcp(saddle/ask)"}, nil, mcp("saddle", "finish"), false},
		{"reads", []string{"read_file(*)"}, nil, kind("read_file", "read"), true},
		{"reads are not edits", []string{"read_file(*)"}, nil, kind("write_file", "edit"), false},
		{"an edit denied", []string{"*"}, []string{"write_file(*)"}, kind("replace_file_content", "edit"), false},
		{"a delete is an edit", []string{"*"}, []string{"write_file(*)"}, kind("delete_file", "delete"), false},
		{"a command the call does not spell", []string{"command(git log)"}, nil, kind("run_task", "execute"), false},
		{"a rule that is not one", []string{"command(git log", "command"}, nil, command("git log"), false},
		{"a call that is not JSON", []string{"read_file(*)"}, nil, json.RawMessage(`{`), false},
	} {
		if got := acp.Permitted(tc.allow, tc.deny, tc.call); got != tc.want {
			t.Errorf("%s: Permitted(%q, %q, %s) = %v", tc.name, tc.allow, tc.deny, tc.call, got)
		}
	}
}
