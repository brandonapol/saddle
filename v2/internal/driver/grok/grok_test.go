package grok_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/brandonapol/saddle/v2/internal/driver"
	"github.com/brandonapol/saddle/v2/internal/driver/drivertest"
	"github.com/brandonapol/saddle/v2/internal/driver/grok"
)

// The test binary doubles as the MCP server the canary gives the real CLI.
func TestMain(m *testing.M) {
	if log := os.Getenv("GROK_TEST_MCP_LOG"); log != "" {
		serveMCP(log)
		return
	}
	os.Exit(m.Run())
}

// The fixtures are streams of grok 1.0.97 (945b2101f8a1). The two auth ones
// are recordings, with the working directory and the user's own commands,
// skills and MCP servers taken out of the init line. Nobody was signed in on
// the machine they came from, so the others are built from the format in the
// CLI's user guide (14-headless-mode.md) and the shape of the recorded lines.
// The quota message is the CLI's own; that it arrives the way the recorded
// API error does is a guess. The canary below is the check on all of them.
const fixtureSession = "01a2319b-0000-7000-8000-000000000001"

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestContract(t *testing.T) {
	ok := driver.Outcome{Kind: driver.OK}
	drivertest.Run(t, grok.Driver{}, []drivertest.Fixture{
		{Name: "clean turn", Stream: fixture(t, "clean"), Want: ok, Session: fixtureSession},
		{Name: "resumed turn", Stream: fixture(t, "resume"), Want: ok, Session: fixtureSession},
		{Name: "MCP tool call", Stream: fixture(t, "mcp_tool"), Want: ok, Session: fixtureSession,
			Tools: []string{"read_file", "saddle__finish"}},
		{Name: "quota error", Stream: fixture(t, "quota"), Exit: 1,
			Want: driver.Outcome{Kind: driver.Quota}, Session: fixtureSession},
		{Name: "auth error: signed out (recorded)", Stream: fixture(t, "auth_signed_out"), Exit: 1,
			Want: driver.Outcome{Kind: driver.Auth}},
		{Name: "auth error: bad API key (recorded)", Stream: fixture(t, "auth_bad_key"), Exit: 1,
			Want: driver.Outcome{Kind: driver.Auth}, Session: "01a2319b-a4a2-70e1-8280-f84ea61d2e17"},
		{Name: "interrupted by SIGTERM", Stream: fixture(t, "interrupted"), Exit: 143,
			Want: driver.Outcome{Kind: driver.Interrupted}, Session: fixtureSession},
	})
}

func TestCommands(t *testing.T) {
	turn := driver.Turn{
		Prompt: "Fix it.", Cwd: "/repo/worktrees/t7", Dir: "/repo/state/attempts/42", Model: "grok-4.6",
		MCP:   driver.MCP{Command: []string{"/bin/saddle2", "mcp"}, Env: map[string]string{"SADDLE_TASK": "7", "SADDLE_ROLE": "worker"}},
		Allow: []string{"Edit"}, Deny: []string{"Bash(git push:*)"}, Args: []string{"--no-subagents"},
	}
	start := []string{"grok", "-p", "--output-format", "streaming-messages-json",
		"--agent", "/repo/state/attempts/42/grok-agent.md", "--model", "grok-4.6",
		"--allow", "MCPTool(saddle__*)", "--allow", "Edit", "--deny", "Bash(git push:*)"}
	file := driver.File{Path: "grok-agent.md", Data: []byte("---\n" +
		"name: saddle-worker\n" +
		"description: Grok's default agent with saddle's MCP server.\n" +
		"prompt_mode: extend\n" +
		`mcpServers: {"saddle":{"args":["mcp"],"command":"/bin/saddle2","env":{"SADDLE_ROLE":"worker","SADDLE_TASK":"7"}}}` + "\n" +
		"---\n")}

	d := grok.Driver{}
	want := driver.Cmd{Argv: append(slices.Clone(start), "--no-subagents"), Stdin: "Fix it.", Files: []driver.File{file}}
	if got := d.Start(turn); !reflect.DeepEqual(got, want) {
		t.Errorf("Start =\n%q\n%s\nwant\n%q\n%s", got.Argv, got.Files[0].Data, want.Argv, file.Data)
	}
	want.Argv = append(slices.Clone(start), "-r", "sess-1", "--no-subagents")
	if got := d.Resume(turn, "sess-1"); !reflect.DeepEqual(got, want) {
		t.Errorf("Resume = %q, want %q", got.Argv, want.Argv)
	}

	// A turn with no MCP server, model or rules is the bare command: no
	// agent definition, no file, and the CLI's own default model.
	bare := grok.Driver{Bin: "/opt/grok"}.Start(driver.Turn{Prompt: "hi"})
	want = driver.Cmd{Argv: []string{"/opt/grok", "-p", "--output-format", "streaming-messages-json"}, Stdin: "hi"}
	if !reflect.DeepEqual(bare, want) {
		t.Errorf("bare Start = %+v, want %+v", bare, want)
	}
}

func TestRegistered(t *testing.T) {
	if d, ok := driver.ByName("grok"); !ok || d.Name() != "grok" {
		t.Errorf("ByName(grok) = %v, %v: the driver did not register itself", d, ok)
	}
}

func TestParse(t *testing.T) {
	d := grok.Driver{}
	long := strings.Repeat("é", 300)
	for _, tc := range []struct {
		name, line string
		want       []driver.Event
	}{
		{"init gives the session", `{"type":"system","subtype":"init","session_id":"s1"}`,
			[]driver.Event{{Kind: driver.Session, Session: "s1"}}},
		{"init of a run that never got a session", `{"type":"system","subtype":"init","session_id":""}`, nil},
		{"another system line", `{"type":"system","subtype":"compact_boundary","session_id":"s1"}`, nil},
		{"text and a tool, thinking left out",
			`{"type":"assistant","message":{"content":[{"type":"thinking","thinking":"hm"},{"type":"text","text":"Reading."},{"type":"tool_use","name":"read_file","input":{"path":"a.go"}}]}}`,
			[]driver.Event{{Kind: driver.Text, Text: "Reading."}, {Kind: driver.Tool, Tool: "read_file", Text: `{"path":"a.go"}`}}},
		{"an MCP tool is named, not use_tool",
			`{"type":"assistant","message":{"content":[{"type":"tool_use","name":"use_tool","input":{"tool_name":"saddle__ask","tool_input":{"question":"which?"}}}]}}`,
			[]driver.Event{{Kind: driver.Tool, Tool: "saddle__ask", Text: `{"question":"which?"}`}}},
		{"a long input is cut on a whole character",
			`{"type":"assistant","message":{"content":[{"type":"tool_use","name":"write","input":"` + long + `"}]}}`,
			[]driver.Event{{Kind: driver.Tool, Tool: "write", Text: `"` + strings.Repeat("é", 99) + "…"}}},
		{"a tool result is no event", `{"type":"user","message":{"content":[{"type":"tool_result","content":"x"}]}}`, nil},
		{"result: usage with the cached input counted, then end",
			`{"type":"result","subtype":"success","is_error":false,"total_cost_usd":0.5,"usage":{"input_tokens":10,"output_tokens":4,"cache_read_input_tokens":100,"cache_creation_input_tokens":20}}`,
			[]driver.Event{{Kind: driver.Usage, In: 130, Out: 4, Cost: 0.5}, {Kind: driver.End}}},
		{"an error result with no message says its subtype", `{"type":"result","subtype":"error_max_turns","is_error":true}`,
			[]driver.Event{{Kind: driver.Usage}, {Kind: driver.Error, Err: driver.ErrOther, Text: "error_max_turns"}, {Kind: driver.End}}},
		{"stderr: signed out", "Error: Not signed in. To authenticate without a browser, run:",
			[]driver.Event{{Kind: driver.Error, Err: driver.ErrAuth, Text: "Not signed in. To authenticate without a browser, run:"}}},
		{"stderr: weekly limit", "Error: You hit your weekly limit.",
			[]driver.Event{{Kind: driver.Error, Err: driver.ErrQuota, Text: "You hit your weekly limit."}}},
		{"stderr: something else", "Error: Agent stopped by global/50-guard: build is frozen",
			[]driver.Event{{Kind: driver.Error, Err: driver.ErrOther, Text: "Agent stopped by global/50-guard: build is frozen"}}},
	} {
		if got := d.Parse([]byte(tc.line)); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s:\n got %+v\nwant %+v", tc.name, got, tc.want)
		}
	}
}

func TestClassify(t *testing.T) {
	d := grok.Driver{}
	cancelled := []driver.Event{{Kind: driver.Error, Err: driver.ErrOther, Text: "cancelled"}, {Kind: driver.End}}
	for exit, want := range map[int]driver.OutcomeKind{
		130: driver.Interrupted, 143: driver.Interrupted, 0: driver.OK, 1: driver.Crash, 137: driver.Crash,
	} {
		if got := d.Classify(exit, cancelled); got.Kind != want {
			t.Errorf("Classify(%d) = %+v, want %s", exit, got, want)
		}
	}
	if got := d.Classify(1, nil); got.Kind != driver.Crash || got.Detail == "" {
		t.Errorf("Classify(1) with no events = %+v, want a crash that says why", got)
	}
}

// stubCLI is a script that answers --version and models as grok does.
func stubCLI(t *testing.T, models string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "grok")
	script := "#!/bin/sh\ncase \"$1\" in\n--version) echo 'grok 1.0.97 (945b2101f8a1) [alpha]' ;;\n" +
		"models) " + models + " ;;\n*) echo \"a model turn: $*\" >&2; exit 9 ;;\nesac\n"
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return bin
}

func TestProbe(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		bin  string
		want driver.Info
	}{
		{"not installed", filepath.Join(t.TempDir(), "no-such-grok"), driver.Info{}},
		{"signed in", stubCLI(t, "printf 'Default model: grok-4.6\\n'"),
			driver.Info{Installed: true, SignedIn: true, Version: "1.0.97"}},
		// What 1.0.97 prints, with exit 0, when nobody is signed in.
		{"signed out", stubCLI(t, "printf 'You are not authenticated.\\n\\nDefault model: grok-4.6\\n'"),
			driver.Info{Installed: true, Version: "1.0.97"}},
		{"models fails", stubCLI(t, "exit 1"), driver.Info{Installed: true, Version: "1.0.97"}},
	} {
		got, err := grok.Driver{Bin: tc.bin}.Probe(ctx)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if !got.SignedIn && got.Detail == "" {
			t.Errorf("%s: Probe gave no reason", tc.name)
		}
		got.Detail = ""
		if got != tc.want {
			t.Errorf("%s: Probe = %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

// serveMCP is a stdio MCP server with one tool, ping. It appends each call
// to the log so the canary can see it arrived.
func serveMCP(log string) {
	in := bufio.NewReader(os.Stdin)
	for {
		raw, err := in.ReadBytes('\n')
		if err != nil {
			return
		}
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				Name string `json:"name"`
			} `json:"params"`
		}
		if json.Unmarshal(raw, &req) != nil || req.ID == nil {
			continue // a notification
		}
		result := map[string]any{}
		switch req.Method {
		case "initialize":
			result = map[string]any{"protocolVersion": "2024-11-05", "capabilities": map[string]any{"tools": map[string]any{}},
				"serverInfo": map[string]string{"name": "saddle-canary", "version": "0"}}
		case "tools/list":
			result = map[string]any{"tools": []any{map[string]any{"name": "ping",
				"description": "Call this once when asked to ping saddle.",
				"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}}}}}
		case "tools/call":
			f, err := os.OpenFile(log, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
			if err != nil {
				panic(err)
			}
			fmt.Fprintln(f, req.Params.Name, os.Getenv("SADDLE_TASK"))
			f.Close()
			result = map[string]any{"content": []map[string]string{{"type": "text", "text": "pong"}}}
		}
		out, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
		fmt.Println(string(out))
	}
}

// runTurn runs one real turn the way the turn wrapper will: the files
// written into the attempt's directory, the CLI run in the worktree.
func runTurn(t *testing.T, d grok.Driver, turn driver.Turn, c driver.Cmd) (driver.Outcome, []driver.Event) {
	t.Helper()
	for _, f := range c.Files {
		if err := os.WriteFile(filepath.Join(turn.Dir, f.Path), f.Data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command(c.Argv[0], c.Argv[1:]...)
	cmd.Dir, cmd.Env, cmd.Stdin = turn.Cwd, append(os.Environ(), c.Env...), strings.NewReader(c.Stdin)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil && cmd.ProcessState == nil {
		t.Fatal(err)
	}
	n := driver.NewNormaliser(d)
	var events []driver.Event
	if err := n.Run(bytes.NewReader(out), func(_ []byte, got []driver.Event) { events = append(events, got...) }); err != nil {
		t.Fatal(err)
	}
	t.Logf("%q exited %d\nlast line: %s\nstderr: %s", c.Argv, cmd.ProcessState.ExitCode(),
		lastLine(out), strings.TrimSpace(stderr.String()))
	return d.Classify(cmd.ProcessState.ExitCode(), n.Tail()), events
}

func lastLine(out []byte) string {
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	return lines[len(lines)-1]
}

func sessionOf(events []driver.Event) string {
	for _, e := range events {
		if e.Kind == driver.Session {
			return e.Session
		}
	}
	return ""
}

// TestCanary runs two real turns in a scratch repo: the first calls a stdio
// MCP tool, the second resumes its session. It spends a little quota, so it
// runs only with SADDLE_CANARY=1, which the nightly workflow sets.
func TestCanary(t *testing.T) {
	if os.Getenv("SADDLE_CANARY") != "1" {
		t.Skip("set SADDLE_CANARY=1 to run two real grok turns")
	}
	d := grok.Driver{}
	info, err := d.Probe(context.Background())
	if err != nil || !info.Installed || !info.SignedIn {
		t.Fatalf("grok cannot run a turn here: %+v, %v", info, err)
	}
	t.Logf("grok %s", info.Version)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	repo, log := t.TempDir(), filepath.Join(t.TempDir(), "mcp.log")
	if out, err := exec.Command("git", "-C", repo, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	turn := driver.Turn{
		Prompt: "Call the ping tool of the saddle MCP server once (it is saddle__ping), then reply with the single word ok.",
		Cwd:    repo, Dir: t.TempDir(),
		MCP: driver.MCP{Command: []string{self}, Env: map[string]string{"GROK_TEST_MCP_LOG": log, "SADDLE_TASK": "7"}},
	}
	got, events := runTurn(t, d, turn, d.Start(turn))
	session := sessionOf(events)
	if got.Kind != driver.OK || session == "" {
		t.Fatalf("first turn: outcome %+v, session %q; events %+v", got, session, events)
	}
	if calls, _ := os.ReadFile(log); strings.TrimSpace(string(calls)) != "ping 7" {
		t.Errorf("the MCP server saw %q, want one call of ping with its env", calls)
	}
	if !slices.ContainsFunc(events, func(e driver.Event) bool { return e.Kind == driver.Tool && e.Tool == "saddle__ping" }) {
		t.Errorf("no tool event names saddle__ping; events %+v", events)
	}
	if entries, _ := os.ReadDir(repo); len(entries) != 1 { // .git
		t.Errorf("the turn left files in the worktree: %v", entries)
	}

	turn.Prompt = "Reply with the single word ok."
	got, events = runTurn(t, d, turn, d.Resume(turn, session))
	if got.Kind != driver.OK || sessionOf(events) != session {
		t.Errorf("resumed turn: outcome %+v, session %q, want ok and %q", got, sessionOf(events), session)
	}
}

// A worker's turn and the orchestrator's, as Permit spells them. No real
// grok turn has checked these rules yet (#1000).
func TestPermit(t *testing.T) {
	head := []string{"grok", "-p", "--output-format", "streaming-messages-json"}
	for role, want := range map[string][]string{
		"worker": {"--allow", "Bash", "--deny", "Bash(git push:*)", "--deny", "Bash(gh pr create:*)",
			"--deny", "Bash(gh pr merge:*)", "--permission-mode", "acceptEdits"},
		"orchestrator": {"--allow", "Bash(git status:*)", "--allow", "Bash(git log:*)", "--allow", "Bash(git diff:*)",
			"--allow", "Bash(git show:*)", "--allow", "Bash(gh pr view:*)", "--allow", "Bash(gh pr list:*)",
			"--allow", "Bash(gh issue view:*)", "--deny", "Edit", "--deny", "Write"},
	} {
		allow, deny, args := grok.Driver{}.Permit(role, []string{"/repo/.git/worktrees/t1", "/repo/.git/objects"})
		got := grok.Driver{}.Start(driver.Turn{Allow: allow, Deny: deny, Args: args}).Argv
		if !slices.Equal(got, append(slices.Clone(head), want...)) {
			t.Errorf("%s:\n got %q\nwant %q", role, got, want)
		}
	}
}

// Attach is the interactive CLI on the session: no print mode, no prompt on
// stdin, nothing to write first.
func TestAttachIsTheInteractiveCLIOnTheSession(t *testing.T) {
	got := grok.Driver{}.Attach("abc")
	if want := []string{"grok", "-r", "abc"}; !reflect.DeepEqual(got.Argv, want) || got.Stdin != "" || len(got.Files) != 0 {
		t.Errorf("Attach = %+v, want only the argv %q", got, want)
	}
}
