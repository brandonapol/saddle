package antigravity_test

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

	"github.com/brandonapol/saddle/internal/acp"
	"github.com/brandonapol/saddle/internal/driver"
	"github.com/brandonapol/saddle/internal/driver/antigravity"
	"github.com/brandonapol/saddle/internal/driver/drivertest"
)

// The test binary doubles as the bridge (`saddle acp`) and as the MCP server
// the canary gives the real CLI.
func TestMain(m *testing.M) {
	if log := os.Getenv("AGY_TEST_MCP_LOG"); log != "" {
		serveMCP(log)
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "acp" {
		os.Exit(acp.Main(context.Background(), os.Args[2:], os.Stdin, os.Stdout, os.Stderr))
	}
	os.Exit(m.Run())
}

// The sessions of the recorded fixtures (testdata/README.md).
const (
	cleanSession = "ee4359ea-02a6-4a46-9476-7263737342ea"
	mcpSession   = "337547b3-8295-4573-9e56-0fe400b7df68"
)

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// sessionIn is the session a recorded dialogue prompts.
func sessionIn(t *testing.T, stream []byte) string {
	t.Helper()
	for _, e := range parseAll(stream) {
		if e.Kind == driver.Session {
			return e.Session
		}
	}
	t.Fatal("the fixture prompts no session")
	return ""
}

func parseAll(stream []byte) (events []driver.Event) {
	for _, l := range bytes.Split(stream, []byte("\n")) {
		events = append(events, antigravity.Driver{}.Parse(l)...)
	}
	return events
}

func TestContract(t *testing.T) {
	ok, crash := driver.Outcome{Kind: driver.OK}, driver.Outcome{Kind: driver.Crash}
	refused := fixture(t, "refused")
	drivertest.Run(t, antigravity.Driver{Bridge: []string{"saddle", "acp"}}, []drivertest.Fixture{
		{Name: "clean turn (recorded)", Stream: fixture(t, "clean"), Want: ok, Session: cleanSession},
		{Name: "resumed turn (recorded)", Stream: fixture(t, "resume"), Want: ok, Session: cleanSession},
		{Name: "MCP tool call (recorded)", Stream: fixture(t, "mcp"), Want: ok, Session: mcpSession,
			Tools: []string{"write_file", "read_file", "run_command", "saddle__ping"}},
		// agy ends its turn when an action is refused, and the bridge prompts it
		// again: one turn of saddle's, two of agy's, and the turn itself is ok.
		{Name: "refused action (recorded)", Stream: refused, Want: ok, Session: sessionIn(t, refused), Tools: []string{"run_command", "run_command"}},
		{Name: "unknown model (recorded)", Stream: fixture(t, "badmodel"), Exit: 1, Want: crash},
		{Name: "lost session (recorded)", Stream: fixture(t, "lost_session"), Exit: 1, Want: crash},
		{Name: "agent died (recorded)", Stream: fixture(t, "agent_died"), Exit: 1, Want: crash},
		{Name: "auth error", Stream: fixture(t, "auth"), Exit: 1, Want: driver.Outcome{Kind: driver.Auth}},
		{Name: "quota error", Stream: fixture(t, "quota"), Exit: 1, Want: driver.Outcome{Kind: driver.Quota}, Session: cleanSession},
	})
}

// A crash says why, from the stream: the agent's own error, or the bridge's.
func TestACrashSaysWhy(t *testing.T) {
	d := antigravity.Driver{}
	for name, want := range map[string]string{
		"badmodel": "Unknown model ID: no-such-model", "lost_session": "Failed to read session",
		"agent_died": "saddle acp: the agent exited before it answered initialize",
	} {
		n := driver.NewNormaliser(d)
		_ = n.Run(bytes.NewReader(fixture(t, name)), func([]byte, []driver.Event) {})
		if got := d.Classify(1, n.Tail()); got.Kind != driver.Crash || !strings.Contains(got.Detail, want) {
			t.Errorf("%s: Classify = %+v, want a crash that says %q", name, got, want)
		}
	}
}

func TestCommands(t *testing.T) {
	turn := driver.Turn{
		Prompt: "Fix it.", Cwd: "/repo/worktrees/t7", Dir: "/repo/state/attempts/42", Model: "gemini-4-neon-high",
		MCP:   driver.MCP{Command: []string{"/bin/saddle", "mcp"}, Env: map[string]string{"SADDLE_TASK": "7", "SADDLE_ROLE": "worker"}},
		Allow: []string{"*"}, Deny: []string{"command(git push)"}, Args: []string{"--sandbox"},
	}
	server := `{"args":["mcp"],"command":"/bin/saddle","env":[{"name":"SADDLE_ROLE","value":"worker"},{"name":"SADDLE_TASK","value":"7"}],"name":"saddle"}`
	head := []string{"/bin/saddle", "acp", "--cwd", "/repo/worktrees/t7", "--mode", "default", "--mcp", server, "--model", "gemini-4-neon-high"}
	rules := []string{"--allow", "mcp(saddle/*)", "--allow", "*", "--deny", "command(git push)", "--", "agy", "acp", "--sandbox"}

	d := antigravity.Driver{Bridge: []string{"/bin/saddle", "acp"}}
	want := driver.Cmd{Argv: slices.Concat(head, rules), Stdin: "Fix it."}
	if got := d.Start(turn); !reflect.DeepEqual(got, want) {
		t.Errorf("Start =\n%q\nwant\n%q", got.Argv, want.Argv)
	}
	want.Argv = slices.Concat(head, []string{"--session", "sess-1"}, rules)
	if got := d.Resume(turn, "sess-1"); !reflect.DeepEqual(got, want) {
		t.Errorf("Resume =\n%q\nwant\n%q", got.Argv, want.Argv)
	}

	// A turn with no MCP server, model or rules is the bare bridge. With no
	// rule nothing agy asks for is allowed.
	bare := antigravity.Driver{Bin: "/opt/agy", Bridge: []string{"saddle", "acp"}}.Start(driver.Turn{Prompt: "hi", Cwd: "/w"})
	want = driver.Cmd{Argv: []string{"saddle", "acp", "--cwd", "/w", "--mode", "default", "--", "/opt/agy", "acp"}, Stdin: "hi"}
	if !reflect.DeepEqual(bare, want) {
		t.Errorf("bare Start = %+v, want %+v", bare, want)
	}
	// With no bridge named, it is this binary: saddle, in a turn.
	self, _ := os.Executable()
	if got := (antigravity.Driver{}).Start(driver.Turn{Cwd: "/w"}).Argv; got[0] != self || got[1] != "acp" {
		t.Errorf("the default bridge is %q, want %q acp", got[:2], self)
	}
}

func TestRegistered(t *testing.T) {
	if d, ok := driver.ByName("antigravity"); !ok || d.Name() != "antigravity" {
		t.Errorf("ByName(antigravity) = %v, %v: the driver did not register itself", d, ok)
	}
}

func TestParse(t *testing.T) {
	d := antigravity.Driver{}
	long := strings.Repeat("é", 300)
	update := func(body string) string {
		return `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s1","update":` + body + `}}`
	}
	for _, tc := range []struct {
		name, line string
		want       []driver.Event
	}{
		{"the bridge's prompt gives the session", `{"jsonrpc":"2.0","id":5,"method":"session/prompt","params":{"sessionId":"s1","prompt":[{"type":"text","text":"hi"}]}}`,
			[]driver.Event{{Kind: driver.Session, Session: "s1"}}},
		{"opening a session is not yet a turn on it", `{"jsonrpc":"2.0","result":{"sessionId":"s1"},"id":2}`, nil},
		{"the agent's words", update(`{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"Reading."}}`),
			[]driver.Event{{Kind: driver.Text, Text: "Reading."}}},
		{"its thinking is left out", update(`{"sessionUpdate":"agent_thought_chunk","content":{"type":"text","text":"hm"}}`), nil},
		{"a tool", update(`{"sessionUpdate":"tool_call","name":"run_command","args":{"CommandLine":"ls"},"rawInput":{"CommandLine":"ls"}}`),
			[]driver.Event{{Kind: driver.Tool, Tool: "run_command", Text: `{"CommandLine":"ls"}`}}},
		{"an MCP tool is named, not call_mcp_tool",
			update(`{"sessionUpdate":"tool_call","name":"call_mcp_tool","args":{"Arguments":{"question":"which?"},"ServerName":"saddle","ToolName":"ask"}}`),
			[]driver.Event{{Kind: driver.Tool, Tool: "saddle__ask", Text: `{"question":"which?"}`}}},
		{"a long input is cut on a whole character", update(`{"sessionUpdate":"tool_call","name":"write_file","rawInput":"` + long + `"}`),
			[]driver.Event{{Kind: driver.Tool, Tool: "write_file", Text: `"` + strings.Repeat("é", 99) + "…"}}},
		{"a tool's progress is no event", update(`{"sessionUpdate":"tool_call_update","name":"run_command","status":"completed"}`), nil},
		{"the running usage of a turn is not added: its result has the sum",
			update(`{"sessionUpdate":"usage_update","used":10,"_meta":{"antigravity":{"turnUsage":{"inputTokens":10,"outputTokens":2}}}}`), nil},
		{"the prompt's result: usage with the cached input counted, then end",
			`{"jsonrpc":"2.0","result":{"stopReason":"end_turn","usage":{"inputTokens":10,"outputTokens":4,"cachedReadTokens":100,"cachedWriteTokens":20,"thoughtTokens":3}},"id":5}`,
			[]driver.Event{{Kind: driver.Usage, In: 130, Out: 4}, {Kind: driver.End}}},
		{"a turn that stopped for another reason says so", `{"jsonrpc":"2.0","result":{"stopReason":"max_tokens"},"id":5}`,
			[]driver.Event{{Kind: driver.Usage}, {Kind: driver.Error, Err: driver.ErrOther, Text: "the turn stopped: max_tokens"}, {Kind: driver.End}}},
		{"another result is no event", `{"jsonrpc":"2.0","result":{},"id":3}`, nil},
		{"an error: signed out", `{"jsonrpc":"2.0","error":{"code":-32000,"message":"Authentication required"},"id":2}`,
			[]driver.Event{{Kind: driver.Error, Err: driver.ErrAuth, Text: "Authentication required"}}},
		{"an error: out of quota", `{"jsonrpc":"2.0","error":{"code":-32603,"message":"RESOURCE_EXHAUSTED"},"id":5}`,
			[]driver.Event{{Kind: driver.Error, Err: driver.ErrQuota, Text: "RESOURCE_EXHAUSTED"}}},
		{"an error: something else", `{"jsonrpc":"2.0","error":{"code":-32602,"message":"Unknown model ID: x"},"id":4}`,
			[]driver.Event{{Kind: driver.Error, Err: driver.ErrOther, Text: "Unknown model ID: x"}}},
		{"the bridge declining a request of the agent's is no failure",
			`{"jsonrpc":"2.0","id":"7","error":{"code":-32601,"message":"saddle acp does not do fs/read_text_file"}}`, nil},
		{"what agy logs on stderr", "2026/12/13 14:00:00 server started", nil},
	} {
		if got := d.Parse([]byte(tc.line)); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s:\n got %+v\nwant %+v", tc.name, got, tc.want)
		}
	}
}

// stubCLI is a script that answers --version and login --status as agy does.
func stubCLI(t *testing.T, status string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "agy")
	script := "#!/bin/sh\ncase \"$1 $2\" in\n'--version ') echo 1.5.30 ;;\n" +
		"'login --status') " + status + " ;;\n*) echo \"a model turn: $*\" >&2; exit 9 ;;\nesac\n"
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
		{"not installed", filepath.Join(t.TempDir(), "no-such-agy"), driver.Info{}},
		{"signed in", stubCLI(t, "echo 'Signed in as someone@example.com (Google OAuth).'"),
			driver.Info{Installed: true, SignedIn: true, Version: "1.5.30"}},
		{"signed out", stubCLI(t, "echo 'Not signed in.'; exit 1"), driver.Info{Installed: true, Version: "1.5.30"}},
	} {
		got, err := antigravity.Driver{Bin: tc.bin}.Probe(ctx)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if !got.SignedIn && got.Detail == "" {
			t.Errorf("%s: Probe gave no reason", tc.name)
		}
		if strings.Contains(got.Detail, "example.com") {
			t.Errorf("%s: Probe kept the account: %q", tc.name, got.Detail)
		}
		got.Detail = ""
		if got != tc.want {
			t.Errorf("%s: Probe = %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

// A worker's turn and the orchestrator's, as Permit spells them and as the
// bridge decides them (internal/acp has the rules' own tests).
func TestPermit(t *testing.T) {
	d := antigravity.Driver{Bridge: []string{"saddle", "acp"}}
	call := func(body string) json.RawMessage { return json.RawMessage(body) }
	command := func(line string) json.RawMessage {
		data, _ := json.Marshal(map[string]any{"name": "run_command", "kind": "execute", "args": map[string]string{"CommandLine": line}})
		return data
	}
	finish := call(`{"name":"call_mcp_tool","kind":"execute","args":{"ServerName":"saddle","ToolName":"finish"}}`)
	other := call(`{"name":"call_mcp_tool","kind":"execute","args":{"ServerName":"github","ToolName":"merge"}}`)
	edit, read := call(`{"name":"write_file","kind":"edit"}`), call(`{"name":"read_file","kind":"read"}`)
	mcp := driver.MCP{Command: []string{"/bin/saddle", "mcp"}}
	for _, tc := range []struct {
		role       string
		cwd        string
		yes, never []json.RawMessage
	}{
		{"worker", "/repo/wt", []json.RawMessage{command("make check"), command("git add -A && git commit -m x"), finish, other, edit, read},
			[]json.RawMessage{command("git push origin HEAD"), command("make check && git push"), command("gh pr create --fill"), command("gh pr merge 3")}},
		// The orchestrator's session has the attempt's directory for its
		// workspace, so an edit of a file of the repo is asked for.
		{"orchestrator", "/repo/state/attempts/42", []json.RawMessage{command("git status"), command("git log --oneline && git status"), command("gh pr list --json number"), finish, read},
			[]json.RawMessage{edit, other, command("touch x"), command("git commit -m x"), command("git log | sh"), command("git log > x"), command("git log $(touch x)"), command("git status; rm -rf .")}},
	} {
		allow, deny, args := d.Permit(tc.role, []string{"/repo/.git/worktrees/t1"})
		c := d.Start(driver.Turn{Cwd: "/repo/wt", Dir: "/repo/state/attempts/42", MCP: mcp, Allow: allow, Deny: deny, Args: args})
		var o struct{ cwd, allow, deny []string }
		for i := 2; i+1 < len(c.Argv) && c.Argv[i] != "--"; i += 2 {
			switch c.Argv[i] {
			case "--cwd":
				o.cwd = append(o.cwd, c.Argv[i+1])
			case "--allow":
				o.allow = append(o.allow, c.Argv[i+1])
			case "--deny":
				o.deny = append(o.deny, c.Argv[i+1])
			}
		}
		if !slices.Equal(o.cwd, []string{tc.cwd}) {
			t.Errorf("%s: the session's directory is %q, want %q", tc.role, o.cwd, tc.cwd)
		}
		for _, tool := range tc.yes {
			if !acp.Permitted(o.allow, o.deny, tool) {
				t.Errorf("%s may not %s", tc.role, tool)
			}
		}
		for _, tool := range tc.never {
			if acp.Permitted(o.allow, o.deny, tool) {
				t.Errorf("%s may %s", tc.role, tool)
			}
		}
	}
}

// Attach is the interactive CLI on the session: no bridge, no prompt on
// stdin, nothing to write first.
func TestAttachIsTheInteractiveCLIOnTheSession(t *testing.T) {
	got := antigravity.Driver{}.Attach("abc")
	if want := []string{"agy", "--conversation", "abc"}; !reflect.DeepEqual(got.Argv, want) || got.Stdin != "" || len(got.Files) != 0 {
		t.Errorf("Attach = %+v, want only the argv %q", got, want)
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

// runTurn runs one real turn the way the turn wrapper will, with the test
// binary as `saddle acp`.
func runTurn(t *testing.T, d antigravity.Driver, turn driver.Turn, c driver.Cmd) (driver.Outcome, []driver.Event) {
	t.Helper()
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
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	t.Logf("%q exited %d\nlast line: %s\nstderr: %s", c.Argv, cmd.ProcessState.ExitCode(), lines[len(lines)-1], strings.TrimSpace(stderr.String()))
	return d.Classify(cmd.ProcessState.ExitCode(), n.Tail()), events
}

func sessionOf(events []driver.Event) string {
	for _, e := range events {
		if e.Kind == driver.Session {
			return e.Session
		}
	}
	return ""
}

// TestCanary runs two real turns in a scratch repo, through the bridge: the
// first calls a stdio MCP tool, the second resumes its session. It spends a
// little quota, so it runs only with SADDLE_CANARY=1, which `make canary`
// sets.
func TestCanary(t *testing.T) {
	if os.Getenv("SADDLE_CANARY") != "1" {
		t.Skip("set SADDLE_CANARY=1 to run two real agy turns")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	d := antigravity.Driver{Bridge: []string{self, "acp"}}
	info, err := d.Probe(context.Background())
	if err != nil || !info.Installed || !info.SignedIn {
		t.Fatalf("agy cannot run a turn here: %+v, %v", info, err)
	}
	t.Logf("agy %s", info.Version)
	repo, log := t.TempDir(), filepath.Join(t.TempDir(), "mcp.log")
	if out, err := exec.Command("git", "-C", repo, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	allow, deny, args := d.Permit("worker", nil)
	turn := driver.Turn{
		Prompt: "Call the ping tool of the saddle MCP server once, then reply with the single word ok.",
		Cwd:    repo, Dir: t.TempDir(), Model: os.Getenv("SADDLE_CANARY_MODEL_antigravity"),
		MCP:   driver.MCP{Command: []string{self}, Env: map[string]string{"AGY_TEST_MCP_LOG": log, "SADDLE_TASK": "7"}},
		Allow: allow, Deny: deny, Args: args,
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
	if !slices.ContainsFunc(events, func(e driver.Event) bool { return e.Kind == driver.Usage && e.In > 0 && e.Out > 0 }) {
		t.Errorf("no usage event counts tokens; events %+v", events)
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
