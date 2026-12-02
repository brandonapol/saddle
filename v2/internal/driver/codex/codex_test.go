package codex

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/brandonapol/saddle/v2/internal/driver"
	"github.com/brandonapol/saddle/v2/internal/driver/drivertest"
)

// noon is the clock the quota fixture is read against.
func noon() time.Time { return time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC) }

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestContract(t *testing.T) {
	const session = "01a2319d-50c0-7692-9c9d-b9e8f2bd9e09"
	drivertest.Run(t, Driver{Now: noon}, []drivertest.Fixture{
		{Name: "clean", Stream: fixture(t, "clean"), Want: driver.Outcome{Kind: driver.OK},
			Session: "01a2319c-e7e0-7583-bcf3-de43138d4494"},
		{Name: "mcp tool call", Stream: fixture(t, "mcp"), Want: driver.Outcome{Kind: driver.OK},
			Session: session, Tools: []string{"shell", "saddle.finish"}},
		{Name: "resumed", Stream: fixture(t, "resume"), Want: driver.Outcome{Kind: driver.OK},
			Session: session, Tools: []string{"file_change", "saddle.finish"}},
		{Name: "quota", Stream: fixture(t, "quota"), Exit: 1,
			Want:    driver.Outcome{Kind: driver.Quota, Reset: time.Date(2026, 12, 2, 15, 12, 0, 0, time.UTC).Unix()},
			Session: "01a2319e-0000-7000-8000-000000000000"},
		{Name: "auth", Stream: fixture(t, "auth"), Exit: 1, Want: driver.Outcome{Kind: driver.Auth},
			Session: "01a2319c-f855-7000-a14a-30f449774690"},
		{Name: "bad model", Stream: fixture(t, "badmodel"), Exit: 1, Want: driver.Outcome{Kind: driver.Crash},
			Session: "01a2319a-cc7f-72b3-8805-ddb338102fd6"},
	})
}

func TestRegistered(t *testing.T) {
	if d, ok := driver.ByName("codex"); !ok || d.Name() != "codex" {
		t.Fatalf("ByName(codex) = %v, %v", d, ok)
	}
}

func TestCommands(t *testing.T) {
	turn := driver.Turn{
		Prompt: "Do it.",
		Model:  "the-model",
		MCP: driver.MCP{
			Command: []string{"/bin/saddle2", "mcp"},
			Env:     map[string]string{"SADDLE_TASK": "7", "SADDLE_ROLE": `say "hi"`},
		},
		Allow: []string{"Edit"},
		Args:  []string{"--add-dir", "/repo/.git"},
	}
	head := []string{"codex", "exec", "--json", "--sandbox", "workspace-write", "--model", "the-model",
		"-c", `mcp_servers.saddle.command="/bin/saddle2"`,
		"-c", `mcp_servers.saddle.args=["mcp"]`,
		"-c", `mcp_servers.saddle.env={"SADDLE_ROLE"="say \"hi\"","SADDLE_TASK"="7"}`,
		"--add-dir", "/repo/.git"}
	want := driver.Cmd{Argv: append(append([]string{}, head...), "-"), Stdin: "Do it."}
	if got := (Driver{}).Start(turn); !reflect.DeepEqual(got, want) {
		t.Errorf("Start:\n got %q\nwant %q", got, want)
	}
	want.Argv = append(append([]string{}, head...), "resume", "the-session", "-")
	if got := (Driver{}).Resume(turn, "the-session"); !reflect.DeepEqual(got, want) {
		t.Errorf("Resume:\n got %q\nwant %q", got, want)
	}
	// A turn with nothing but a prompt: no model, no MCP server, no files.
	bare := (Driver{Bin: "/opt/codex"}).Start(driver.Turn{Prompt: "p"})
	if want := []string{"/opt/codex", "exec", "--json", "--sandbox", "workspace-write", "-"}; !reflect.DeepEqual(bare.Argv, want) {
		t.Errorf("bare Start argv = %q, want %q", bare.Argv, want)
	}
	if len(bare.Files) != 0 || len(bare.Env) != 0 {
		t.Errorf("the driver asks for files or env it does not need: %+v", bare)
	}
}

func TestParse(t *testing.T) {
	d := Driver{}
	got := d.Parse([]byte(`{"type":"turn.completed","usage":{"input_tokens":17081,"cached_input_tokens":11392,"output_tokens":5}}`))
	want := []driver.Event{{Kind: driver.Usage, In: 17081, Out: 5, Total: true}, {Kind: driver.End}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("turn.completed = %+v, want %+v", got, want)
	}
	got = d.Parse([]byte(`{"type":"item.started","item":{"type":"command_execution","command":"ls"}}`))
	if want := []driver.Event{{Kind: driver.Tool, Tool: "shell", Text: "ls"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("command = %+v, want %+v", got, want)
	}
	// A tool is counted once: when it starts, not again when it completes.
	if got := d.Parse([]byte(`{"type":"item.completed","item":{"type":"command_execution","command":"ls"}}`)); got != nil {
		t.Errorf("a completed command gave %+v", got)
	}
	for _, line := range []string{`{"type":"turn.started"}`, `{"type":"thread.started"}`, `{"type":"item.completed","item":{"type":"reasoning"}}`} {
		if got := d.Parse([]byte(line)); got != nil {
			t.Errorf("Parse(%s) = %+v, want nothing", line, got)
		}
	}
}

func TestFailure(t *testing.T) {
	at := func(h, m int) int64 { return time.Date(2026, 12, 1, h, m, 0, 0, time.UTC).Unix() }
	d := Driver{Now: noon}
	for _, c := range []struct {
		msg   string
		kind  driver.ErrKind
		reset int64
	}{
		{"You’ve hit your usage limit. Upgrade to Plus to continue using Codex (https://chatgpt.com/explore/plus), or try again at 3:12 PM.", driver.ErrQuota, at(15, 12)},
		{"You’ve hit your usage limit. Try again at 11:05 AM.", driver.ErrQuota, at(11, 5)},
		{"You’ve hit your usage limit. Visit https://chatgpt.com/settings/usage to purchase more credits", driver.ErrQuota, 0},
		{"You’ve hit your usage limit, or try again at some point.", driver.ErrQuota, 0},
		{"Quota exceeded. Check your plan and billing details.", driver.ErrQuota, 0},
		{"Not logged in", driver.ErrAuth, 0},
		{"Failed to refresh token: 400 Bad Request", driver.ErrAuth, 0},
		{"stream disconnected before completion", driver.ErrOther, 0},
	} {
		e := d.failure(c.msg)
		if e.Kind != driver.Error || e.Err != c.kind || e.Reset != c.reset || e.Text != c.msg {
			t.Errorf("failure(%q) = %+v, want %s with reset %d", c.msg, e, c.kind, c.reset)
		}
	}
}

func TestClassify(t *testing.T) {
	d := Driver{}
	retry := driver.Event{Kind: driver.Error, Err: driver.ErrQuota, Text: "Reconnecting... 2/5 (429 Too Many Requests)"}
	end := driver.Event{Kind: driver.End}
	for _, c := range []struct {
		name string
		exit int
		tail []driver.Event
		want driver.OutcomeKind
	}{
		{"a retry that then worked", 0, []driver.Event{retry, {Kind: driver.Text, Text: "ok"}, end}, driver.OK},
		{"retries that ran out", 1, []driver.Event{retry, retry}, driver.Quota},
		{"exit 0 with no turn.completed", 0, []driver.Event{{Kind: driver.Session, Session: "s"}}, driver.Crash},
		{"exit 0 with nothing at all", 0, nil, driver.Crash},
		{"killed after its end", 137, []driver.Event{end}, driver.Crash},
	} {
		if got := d.Classify(c.exit, c.tail); got.Kind != c.want {
			t.Errorf("%s: Classify = %+v, want %s", c.name, got, c.want)
		}
	}
}

// script writes an executable that stands in for the codex CLI.
func script(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "codex")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestProbe(t *testing.T) {
	ctx := context.Background()
	version := `if [ "$1" = --version ]; then echo "codex-cli 0.172.0"; exit 0; fi` + "\n"

	got, err := Driver{Bin: script(t, version+`echo "Logged in using ChatGPT"`)}.Probe(ctx)
	if want := (driver.Info{Installed: true, SignedIn: true, Version: "0.172.0"}); err != nil || got != want {
		t.Errorf("signed in: Probe = %+v, %v; want %+v", got, err, want)
	}

	got, err = Driver{Bin: script(t, version+`echo "Not logged in"; exit 1`)}.Probe(ctx)
	if err != nil || !got.Installed || got.SignedIn || got.Version != "0.172.0" || !strings.Contains(got.Detail, "codex login") {
		t.Errorf("signed out: Probe = %+v, %v", got, err)
	}

	got, err = Driver{Bin: filepath.Join(t.TempDir(), "no-such-codex")}.Probe(ctx)
	if err != nil || got.Installed || got.SignedIn || got.Detail == "" {
		t.Errorf("missing: Probe = %+v, %v; a missing CLI is not an error", got, err)
	}
}

// TestCanary runs one real turn, to notice when the CLI's flags or stream
// change. It spends quota, so it runs only with SADDLE_CANARY=1.
func TestCanary(t *testing.T) {
	if os.Getenv("SADDLE_CANARY") != "1" {
		t.Skip("set SADDLE_CANARY=1 to run a real codex turn")
	}
	d := Driver{}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	info, err := d.Probe(ctx)
	if err != nil || !info.Installed || !info.SignedIn {
		t.Skipf("codex is not installed and signed in: %+v, %v", info, err)
	}
	t.Logf("codex %s", info.Version)

	cwd := t.TempDir()
	if out, err := exec.Command("git", "-C", cwd, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	c := d.Start(driver.Turn{Prompt: "Reply with the single word ok.", Cwd: cwd, Dir: t.TempDir()})
	cmd := exec.CommandContext(ctx, c.Argv[0], c.Argv[1:]...)
	cmd.Dir, cmd.Stdin = cwd, strings.NewReader(c.Stdin)
	cmd.Env = append(os.Environ(), c.Env...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	n := driver.NewNormaliser(d)
	var session string
	if err := n.Run(stdout, func(raw []byte, events []driver.Event) {
		t.Logf("%s", raw)
		for _, e := range events {
			if e.Kind == driver.Session {
				session = e.Session
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	exit := 0
	if err := cmd.Wait(); err != nil {
		exit = cmd.ProcessState.ExitCode()
	}
	if got := d.Classify(exit, n.Tail()); got.Kind != driver.OK || session == "" || !n.Ended() {
		t.Errorf("exit %d: outcome %+v, session %q, ended %v; want an ok turn with a session and an end", exit, got, session, n.Ended())
	}
}

// A worker's turn and the orchestrator's, as Permit spells them. Checked on
// real turns by engine.TestRealWorkerTurns and TestRealOrchestratorTurns.
func TestPermit(t *testing.T) {
	for role, want := range map[string][]string{
		"worker": {"codex", "exec", "--json", "--sandbox", "workspace-write", "-c", `mcp_servers.saddle.command="/bin/saddle2"`,
			"-c", `mcp_servers.saddle.default_tools_approval_mode="approve"`, "-c", `approval_policy="never"`,
			"--add-dir", "/repo/.git/worktrees/t1", "--add-dir", "/repo/.git/objects", "-"},
		// No --sandbox: the permission profile is the sandbox. No approval:
		// nobody, and no reviewer of the owner's, lets a write past it.
		// Saddle's own tools are approved, or "never" would refuse them too.
		"orchestrator": {"codex", "exec", "--json", "-c", `mcp_servers.saddle.command="/bin/saddle2"`,
			"-c", `mcp_servers.saddle.default_tools_approval_mode="approve"`, "-c", `default_permissions="saddle"`,
			"-c", `permissions.saddle.filesystem={":root"="read"}`, "-c", "permissions.saddle.network.enabled=true",
			"-c", `approval_policy="never"`, "-"},
	} {
		allow, deny, args := Driver{}.Permit(role, []string{"/repo/.git/worktrees/t1", "/repo/.git/objects"})
		turn := driver.Turn{Allow: allow, Deny: deny, Args: args, MCP: driver.MCP{Command: []string{"/bin/saddle2"}}}
		got := Driver{}.Start(turn).Argv
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s:\n got %q\nwant %q", role, got, want)
		}
	}
}

// Attach is the interactive CLI on the session: no print mode, no prompt on
// stdin, nothing to write first.
func TestAttachIsTheInteractiveCLIOnTheSession(t *testing.T) {
	got := Driver{}.Attach("abc")
	if want := []string{"codex", "resume", "abc"}; !reflect.DeepEqual(got.Argv, want) || got.Stdin != "" || len(got.Files) != 0 {
		t.Errorf("Attach = %+v, want only the argv %q", got, want)
	}
}
