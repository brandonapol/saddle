package claude

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/brandonapol/saddle/internal/driver"
	"github.com/brandonapol/saddle/internal/driver/drivertest"
)

// The fixtures are streams of claude 2.1.333. clean, mcp, resume and auth
// were recorded from the CLI (see testdata/README.md); quota is built from
// the auth recording's shape, because a usage limit cannot be provoked.
const mcpSession = "4dbbcccc-73bb-4a1b-aec0-c6ba8d0537aa"

func stream(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestContract(t *testing.T) {
	drivertest.Run(t, Driver{}, []drivertest.Fixture{
		{Name: "clean turn", Stream: stream(t, "clean"), Want: driver.Outcome{Kind: driver.OK},
			Session: "54d13285-8c5e-4641-8de2-c4aa3e98b4b9"},
		{Name: "MCP tool call", Stream: stream(t, "mcp"), Want: driver.Outcome{Kind: driver.OK},
			Session: mcpSession, Tools: []string{"ToolSearch", "mcp__saddle__finish"}},
		{Name: "resumed turn", Stream: stream(t, "resume"), Want: driver.Outcome{Kind: driver.OK},
			Session: mcpSession},
		{Name: "quota error", Stream: stream(t, "quota"), Exit: 1,
			Want:    driver.Outcome{Kind: driver.Quota, Reset: 1796140800},
			Session: "00000000-0000-4000-8000-000000000429"},
		{Name: "auth error", Stream: stream(t, "auth"), Exit: 1, Want: driver.Outcome{Kind: driver.Auth},
			Session: "8030d437-566f-4457-93f8-c3fdb62f2f62"},
	})
}

func TestRegistered(t *testing.T) {
	if d, ok := driver.ByName("claude"); !ok || d.Name() != "claude" {
		t.Fatalf("ByName(claude) = %v, %v", d, ok)
	}
}

var turn = driver.Turn{
	Prompt: "Fix it.",
	Cwd:    "/repo/worktrees/t7",
	Dir:    "/repo/state/attempts/42",
	Model:  "sonnet",
	MCP:    driver.MCP{Command: []string{"/bin/saddle", "mcp"}, Env: map[string]string{"SADDLE_TASK": "7"}},
	Allow:  []string{"Edit", "Bash(git commit:*)"},
	Deny:   []string{"Bash(git push:*)"},
	Args:   []string{"--effort", "high"},
}

func TestCommands(t *testing.T) {
	start := Driver{}.Start(turn)
	want := []string{"claude", "-p", "--output-format", "stream-json", "--verbose", "--model", "sonnet",
		"--mcp-config", "/repo/state/attempts/42/claude-mcp.json", "--effort", "high",
		"--allowedTools", "mcp__saddle", "Edit", "Bash(git commit:*)", "--disallowedTools", "Bash(git push:*)"}
	if !slices.Equal(start.Argv, want) {
		t.Errorf("Start argv:\n got %q\nwant %q", start.Argv, want)
	}
	if start.Stdin != turn.Prompt || len(start.Env) != len(turnEnv) {
		t.Errorf("Start: stdin %q, env %q", start.Stdin, start.Env)
	}
	const config = `{"mcpServers":{"saddle":{"command":"/bin/saddle","args":["mcp"],"env":{"SADDLE_TASK":"7"}}}}`
	if len(start.Files) != 1 || start.Files[0].Path != "claude-mcp.json" || string(start.Files[0].Data) != config {
		t.Errorf("Start files = %+v, want claude-mcp.json holding %s", start.Files, config)
	}

	resume := Driver{Bin: "/opt/claude"}.Resume(turn, "abc")
	want = slices.Insert(slices.Clone(want), 9, "--resume", "abc")
	want[0] = "/opt/claude"
	if !slices.Equal(resume.Argv, want) {
		t.Errorf("Resume argv:\n got %q\nwant %q", resume.Argv, want)
	}

	bare := Driver{}.Start(driver.Turn{Prompt: "Hi."})
	want = []string{"claude", "-p", "--output-format", "stream-json", "--verbose"}
	if !slices.Equal(bare.Argv, want) || len(bare.Files) != 0 {
		t.Errorf("a turn with no MCP, model or lists: argv %q, files %+v", bare.Argv, bare.Files)
	}
}

// events reads a fixture through the normaliser.
func events(t *testing.T, name string) []driver.Event {
	t.Helper()
	var all []driver.Event
	n := driver.NewNormaliser(Driver{})
	if err := n.Run(bytes.NewReader(stream(t, name)), func(_ []byte, got []driver.Event) {
		all = append(all, got...)
	}); err != nil {
		t.Fatal(err)
	}
	return all
}

func usage(t *testing.T, name string) (in, out int64, cost float64) {
	t.Helper()
	for _, e := range events(t, name) {
		if e.Kind == driver.Usage {
			in, out, cost = in+e.In, out+e.Out, cost+e.Cost
		}
	}
	return in, out, cost
}

func TestUsageComesFromTheResultLine(t *testing.T) {
	// One usage event per turn, though every assistant line carries usage.
	if in, out, cost := usage(t, "clean"); in != 2+34870+11837 || out != 4 || cost != 0.0070945700000000006 {
		t.Errorf("clean turn: in %d, out %d, cost %v", in, out, cost)
	}
	// The resumed turn's total_cost_usd (0.00816506) is the whole session's:
	// counting it would bill the first turn twice.
	if in, out, cost := usage(t, "resume"); in != 2+51+47119 || out != 4 || cost != 0.00048359 {
		t.Errorf("resumed turn: in %d, out %d, cost %v", in, out, cost)
	}
	// A CLI that does not print model_usage_since_last_result.
	got := Driver{}.Parse([]byte(`{"type":"result","total_cost_usd":0.5,"usage":{"input_tokens":3,"output_tokens":1}}`))
	want := []driver.Event{{Kind: driver.Usage, In: 3, Out: 1, Cost: 0.5}, {Kind: driver.End}}
	if !slices.Equal(got, want) {
		t.Errorf("result without the since-last map = %+v, want %+v", got, want)
	}
}

func TestParse(t *testing.T) {
	all := events(t, "mcp")
	var texts []string
	var finish driver.Event
	for _, e := range all {
		if e.Kind == driver.Text {
			texts = append(texts, e.Text)
		}
		if e.Tool == "mcp__saddle__finish" {
			finish = e
		}
	}
	if !slices.Equal(texts, []string{"ok"}) {
		t.Errorf("texts = %q, want only the agent's reply", texts)
	}
	if finish.Text != `{"status":"done","summary":"hello"}` {
		t.Errorf("finish's summary = %q, want its input", finish.Text)
	}
	if last := all[len(all)-1]; last.Kind != driver.End {
		t.Errorf("last event = %+v, want end", last)
	}

	long := `{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Write","input":{"content":"` +
		strings.Repeat("é", 500) + `"}}]}}`
	got := Driver{}.Parse([]byte(long))
	if len(got) != 1 || len(got[0].Text) > summaryMax+len("…") || !strings.HasSuffix(got[0].Text, "…") {
		t.Errorf("a long tool input was not cut: %d bytes", len(got[0].Text))
	}

	// The signed-out stream: the CLI's own message is an error, not text.
	for _, e := range events(t, "auth") {
		if e.Kind == driver.Text {
			t.Errorf("the auth stream gave text %q", e.Text)
		}
	}
}

func TestClassify(t *testing.T) {
	d := Driver{}
	quota := driver.Event{Kind: driver.Error, Err: driver.ErrQuota, Text: "limit"}
	timed := quota
	timed.Reset = 1796140800
	other := driver.Event{Kind: driver.Error, Err: driver.ErrOther, Text: "boom"}
	for _, c := range []struct {
		name string
		exit int
		tail []driver.Event
		want driver.Outcome
	}{
		{"the reset before the message", 1, []driver.Event{timed, quota}, driver.Outcome{Kind: driver.Quota, Reset: 1796140800, Detail: "limit"}},
		{"the reset after the message", 1, []driver.Event{quota, timed}, driver.Outcome{Kind: driver.Quota, Reset: 1796140800, Detail: "limit"}},
		{"a limit that names no reset", 1, []driver.Event{quota}, driver.Outcome{Kind: driver.Quota, Detail: "limit"}},
		{"a failed result", 1, []driver.Event{other, {Kind: driver.End}}, driver.Outcome{Kind: driver.Crash, Detail: "boom"}},
		{"killed with no stream", 137, nil, driver.Outcome{Kind: driver.Crash, Detail: "exit 137"}},
		{"clean", 0, []driver.Event{{Kind: driver.End}}, driver.Outcome{Kind: driver.OK}},
	} {
		if got := d.Classify(c.exit, c.tail); got != c.want {
			t.Errorf("%s: Classify = %+v, want %+v", c.name, got, c.want)
		}
	}

	// The result line of a turn the API refused: its status sorts the error.
	got := d.Parse([]byte(`{"type":"result","is_error":true,"api_error_status":429,"result":"limit"}`))
	if len(got) != 2 || got[0].Err != driver.ErrQuota || got[1].Kind != driver.End {
		t.Errorf("a 429 result = %+v, want a quota error and the end", got)
	}
	got = d.Parse([]byte(`{"type":"result","is_error":true,"subtype":"error_max_turns"}`))
	if len(got) != 2 || got[0].Err != driver.ErrOther || got[0].Text != "error_max_turns" {
		t.Errorf("a failed result with no text = %+v, want its subtype as the error", got)
	}
}

// fakeCLI is a script that answers --version and auth status as claude does.
func fakeCLI(t *testing.T, status string, exit int) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "claude")
	script := "#!/bin/sh\nif [ \"$1\" = --version ]; then echo '2.1.333 (Claude Code)'; exit 0; fi\n" +
		"if [ \"$1 $2 $3\" = 'auth status --json' ]; then echo '" + status + "'; exit " + string(rune('0'+exit)) + "; fi\n" +
		"echo 'a model turn was started' >&2; exit 9\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

func TestProbe(t *testing.T) {
	ctx := context.Background()
	info, err := Driver{Bin: filepath.Join(t.TempDir(), "no-such-claude")}.Probe(ctx)
	if err != nil || info.Installed || info.Detail == "" {
		t.Errorf("a missing CLI: %+v, %v; want not installed, with the reason", info, err)
	}

	info, err = Driver{Bin: fakeCLI(t, `{"loggedIn": true, "authMethod": "claude.ai"}`, 0)}.Probe(ctx)
	if want := (driver.Info{Installed: true, SignedIn: true, Version: "2.1.333"}); err != nil || info != want {
		t.Errorf("signed in: %+v, %v; want %+v", info, err, want)
	}

	info, err = Driver{Bin: fakeCLI(t, `{"loggedIn": false, "authMethod": "none"}`, 1)}.Probe(ctx)
	if err != nil || !info.Installed || info.SignedIn || info.Version != "2.1.333" || info.Detail == "" {
		t.Errorf("signed out: %+v, %v; want installed, not signed in, with the reason", info, err)
	}

	info, err = Driver{Bin: fakeCLI(t, `Unknown command: auth`, 1)}.Probe(ctx)
	if err != nil || !info.Installed || info.SignedIn || info.Detail == "" {
		t.Errorf("a CLI with no auth status: %+v, %v; want installed, not signed in, with the reason", info, err)
	}
}

// TestCanary runs one real turn, to catch the CLI changing its flags or its
// stream. It costs a few tokens, so it runs only with SADDLE_CANARY=1.
func TestCanary(t *testing.T) {
	if os.Getenv("SADDLE_CANARY") != "1" {
		t.Skip("set SADDLE_CANARY=1 to run one real claude turn")
	}
	d := Driver{}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	info, err := d.Probe(ctx)
	if err != nil || !info.Installed || !info.SignedIn {
		t.Fatalf("Probe = %+v, %v: the canary needs claude installed and signed in", info, err)
	}
	t.Logf("claude %s", info.Version)

	run := func(c driver.Cmd, cwd string) (driver.Outcome, string, []driver.Event) {
		cmd := exec.CommandContext(ctx, c.Argv[0], c.Argv[1:]...)
		cmd.Dir, cmd.Stdin = cwd, strings.NewReader(c.Stdin)
		cmd.Env = append(os.Environ(), c.Env...)
		out, err := cmd.Output()
		n := driver.NewNormaliser(d)
		var all []driver.Event
		var session string
		_ = n.Run(bytes.NewReader(out), func(_ []byte, got []driver.Event) {
			for _, e := range got {
				if e.Kind == driver.Session {
					session = e.Session
				}
			}
			all = append(all, got...)
		})
		if !n.Ended() {
			t.Errorf("the stream has no end event (run error: %v):\n%s", err, out)
		}
		return d.Classify(cmd.ProcessState.ExitCode(), n.Tail()), session, all
	}

	cwd := t.TempDir()
	first := driver.Turn{Prompt: "Reply with the single word ok.", Cwd: cwd, Dir: t.TempDir(), Model: "haiku"}
	got, session, all := run(d.Start(first), cwd)
	if got.Kind != driver.OK || session == "" {
		t.Fatalf("the first turn: outcome %+v, session %q, events %+v", got, session, all)
	}
	first.Prompt = "Reply with the single word again."
	got, resumed, all := run(d.Resume(first, session), cwd)
	if got.Kind != driver.OK || resumed != session {
		t.Fatalf("the resumed turn: outcome %+v, session %q (want %q), events %+v", got, resumed, session, all)
	}

	// A command that outlives the CLI's usual two minutes is waited for in
	// the foreground: the turn's last words come after it finished.
	long := driver.Turn{Prompt: "Run `sleep 150; echo marker-$((6*7))` with the Bash tool, wait for it, then reply with its output.",
		Cwd: cwd, Dir: t.TempDir(), Model: "haiku", Allow: []string{"Bash"}, Args: []string{"--permission-mode", "acceptEdits"}}
	got, _, all = run(d.Start(long), cwd)
	var last string
	for _, e := range all {
		if e.Kind == driver.Text {
			last = e.Text
		}
	}
	if got.Kind != driver.OK || !strings.Contains(last, "marker-42") {
		t.Fatalf("the long command's turn: outcome %+v, last words %q; want the output of the command", got, last)
	}
}

// A worker's turn and the orchestrator's, as Permit and the config's default
// argument spell them. Checked on a real turn by turn.TestRealWorkerTurn.
func TestPermit(t *testing.T) {
	for role, want := range map[string][]string{
		"worker": {"claude", "-p", "--output-format", "stream-json", "--verbose",
			"--permission-mode", "acceptEdits", "--strict-mcp-config", "--allowedTools", "Bash",
			"--disallowedTools", "Bash(git push:*)", "Bash(gh pr create:*)", "Bash(gh pr merge:*)"},
		"orchestrator": {"claude", "-p", "--output-format", "stream-json", "--verbose", "--strict-mcp-config",
			"--allowedTools", "Bash(git status:*)", "Bash(git log:*)", "Bash(git diff:*)", "Bash(git show:*)",
			"Bash(gh pr view:*)", "Bash(gh pr list:*)", "Bash(gh pr checks:*)", "Bash(gh pr diff:*)",
			"Bash(gh issue view:*)", "Bash(gh issue list:*)", "Bash(gh run view:*)", "Bash(gh run list:*)",
			"--disallowedTools", "Edit", "Write", "NotebookEdit"},
	} {
		allow, deny, args := Driver{}.Permit(role, []string{"/repo/.git/worktrees/t1", "/repo/.git/objects"})
		got := Driver{}.Start(driver.Turn{Allow: allow, Deny: deny, Args: append(args, "--strict-mcp-config")}).Argv
		if !slices.Equal(got, want) {
			t.Errorf("%s:\n got %q\nwant %q", role, got, want)
		}
	}
}

// A turn that ran on extra usage is not a quota error: the five-hour limit
// was "rejected", and the turn was paid for another way and ended well.
func TestALimitCoveredByExtraUsageIsNotAQuotaError(t *testing.T) {
	const line = `{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":1796140800,"rateLimitType":"five_hour","overageStatus":"allowed","isUsingOverage":true}}`
	if got := (Driver{}).Parse([]byte(line)); got != nil {
		t.Errorf("a limit covered by extra usage gave %+v, want nothing", got)
	}
	if got := (Driver{}).Parse([]byte(strings.Replace(line, "true", "false", 1))); len(got) != 1 || got[0].Err != driver.ErrQuota {
		t.Errorf("a limit with no extra usage gave %+v, want a quota error", got)
	}
}

// Attach is the interactive CLI on the session: no print mode, no prompt on
// stdin, nothing to write first.
func TestAttachIsTheInteractiveCLIOnTheSession(t *testing.T) {
	got := Driver{}.Attach("abc")
	if want := []string{"claude", "--resume", "abc"}; !slices.Equal(got.Argv, want) || got.Stdin != "" || len(got.Files) != 0 {
		t.Errorf("Attach = %+v, want only the argv %q", got, want)
	}
}

// A resumed session first reports what the last turn left behind and prints
// a result line with nothing in it, then starts the real turn. The stream is
// one turn: what follows the first result is read, and the turn ends at the
// last result.
func TestAResumedStreamWithAnEmptyResultFirstIsOneTurn(t *testing.T) {
	n := driver.NewNormaliser(Driver{})
	var all []driver.Event
	err := n.Run(bytes.NewReader(stream(t, "resume_unfinished")), func(_ []byte, got []driver.Event) { all = append(all, got...) })
	if err != nil {
		t.Fatal(err)
	}
	var tools, ends, usage int
	for _, e := range all {
		switch e.Kind {
		case driver.Tool:
			tools++
		case driver.End:
			ends++
		case driver.Usage:
			usage++
		}
	}
	if tools != 1 || ends != 2 || usage != 1 {
		t.Errorf("tools %d, ends %d, usage %d; want the real turn's tool call and usage kept after the first result", tools, ends, usage)
	}
	if tail := n.Tail(); tail[len(tail)-1].Kind != driver.End {
		t.Errorf("the stream does not end on its last result: %+v", tail)
	}
	if got := (Driver{}).Classify(0, n.Tail()); got.Kind != driver.OK {
		t.Errorf("outcome %+v, want ok", got)
	}
}

// A saddle turn has nobody to wait for a background command: the turn ends
// when the agent stops talking and takes the command with it. So the CLI is
// told to keep every command in the foreground, and given a Bash timeout that
// fits a repo's hooks and test suites.
func TestATurnKeepsBashInTheForegroundWithALongTimeout(t *testing.T) {
	for _, c := range []driver.Cmd{Driver{}.Start(driver.Turn{}), Driver{}.Resume(driver.Turn{}, "abc")} {
		for _, want := range []string{"CLAUDE_CODE_DISABLE_BACKGROUND_TASKS=1", "BASH_DEFAULT_TIMEOUT_MS=1800000", "BASH_MAX_TIMEOUT_MS=3600000"} {
			if !slices.Contains(c.Env, want) {
				t.Errorf("env %q lacks %s", c.Env, want)
			}
		}
	}
}

// With the repo's attribution "none" the CLI's own footer and trailers are
// off, as saddle's .claude/settings.json turns them off for this repo; with
// "allowed" or unset the CLI keeps its default.
func TestAttributionSwitch(t *testing.T) {
	base := []string{"claude", "-p", "--output-format", "stream-json", "--verbose"}
	off := []string{"--settings", `{"attribution":{"commit":"","pr":"","sessionUrl":false}}`}
	for attr, extra := range map[string][]string{"none": off, "allowed": nil, "": nil} {
		argv := Driver{}.Start(driver.Turn{Attribution: attr}).Argv
		if want := append(slices.Clone(base), extra...); !slices.Equal(argv, want) {
			t.Errorf("attribution %q:\n got %q\nwant %q", attr, argv, want)
		}
	}
}
