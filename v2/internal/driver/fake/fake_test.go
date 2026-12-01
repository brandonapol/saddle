package fake_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/brandonapol/saddle/v2/internal/driver"
	"github.com/brandonapol/saddle/v2/internal/driver/drivertest"
	"github.com/brandonapol/saddle/v2/internal/driver/fake"
)

// The test binary doubles as the MCP server the fake CLI is given.
func TestMain(m *testing.M) {
	if log := os.Getenv("FAKE_TEST_MCP_LOG"); log != "" {
		serveMCP(log)
		return
	}
	os.Exit(m.Run())
}

// serveMCP answers initialize and tools/call on stdio, and appends each call
// to the log so the test can see it arrived. The tool "refuse" fails.
func serveMCP(log string) {
	in := bufio.NewReader(os.Stdin)
	for {
		line, err := in.ReadBytes('\n')
		if err != nil {
			return
		}
		var req struct {
			ID     *int   `json:"id"`
			Method string `json:"method"`
			Params struct {
				Name      string          `json:"name"`
				Arguments json.RawMessage `json:"arguments"`
			} `json:"params"`
		}
		if json.Unmarshal(line, &req) != nil || req.ID == nil {
			continue // a notification
		}
		result := map[string]any{}
		if req.Method == "tools/call" {
			f, err := os.OpenFile(log, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
			if err != nil {
				panic(err)
			}
			fmt.Fprintf(f, "%s %s\n", req.Params.Name, req.Params.Arguments)
			f.Close()
			result = map[string]any{
				"content": []map[string]string{{"type": "text", "text": "recorded " + req.Params.Name}},
				"isError": req.Params.Name == "refuse",
			}
		}
		fmt.Println("server log line the client must skip")
		out, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
		fmt.Println(string(out))
	}
}

// world is what a turn runs in: a worktree, an attempt directory and an MCP
// server that logs its calls.
type world struct {
	turn   driver.Turn
	mcpLog string
}

func newWorld(t *testing.T, prompt string) world {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(t.TempDir(), "mcp.log")
	return world{mcpLog: log, turn: driver.Turn{
		Prompt: prompt,
		Cwd:    t.TempDir(),
		Dir:    t.TempDir(),
		MCP:    driver.MCP{Command: []string{self}, Env: map[string]string{"FAKE_TEST_MCP_LOG": log}},
	}}
}

// command does what the turn wrapper will: write the files into the
// attempt's directory, then run argv in the worktree.
func command(t *testing.T, turn driver.Turn, c driver.Cmd) *exec.Cmd {
	t.Helper()
	for _, f := range c.Files {
		if err := os.WriteFile(filepath.Join(turn.Dir, f.Path), f.Data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command(c.Argv[0], c.Argv[1:]...)
	cmd.Dir = turn.Cwd
	cmd.Env = append(os.Environ(), c.Env...)
	cmd.Stdin = strings.NewReader(c.Stdin)
	cmd.Stderr = os.Stderr
	return cmd
}

// run plays a command to its end and returns its output and exit code.
func run(t *testing.T, turn driver.Turn, c driver.Cmd) ([]byte, int) {
	t.Helper()
	out, err := command(t, turn, c).Output()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatal(err)
	}
	if exit != nil {
		return out, exit.ExitCode()
	}
	return out, 0
}

// live is a turn still running: its lines as they arrive, and its end.
type live struct {
	lines chan string
	done  chan error
}

func start(t *testing.T, turn driver.Turn, c driver.Cmd) live {
	t.Helper()
	cmd := command(t, turn, c)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	l := live{lines: make(chan string, 100), done: make(chan error, 1)}
	go func() {
		sc := bufio.NewScanner(out)
		for sc.Scan() {
			l.lines <- sc.Text()
		}
		close(l.lines)
		l.done <- cmd.Wait()
	}()
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	return l
}

// next waits for the turn's next line, which must contain want.
func (l live) next(t *testing.T, want string) {
	t.Helper()
	select {
	case line := <-l.lines:
		if !strings.Contains(line, want) {
			t.Fatalf("line %q, want one containing %q", line, want)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("no line containing %q arrived", want)
	}
}

// quiet fails if the turn prints or exits in the next moment.
func (l live) quiet(t *testing.T) {
	t.Helper()
	select {
	case line, ok := <-l.lines:
		t.Fatalf("the turn went on (line %q, open %v), want it waiting", line, ok)
	case <-time.After(150 * time.Millisecond):
	}
}

// The contract suite, on streams the fake CLI really printed. This is also
// the ticket's list of what the fake can script, bar the hang below.
func TestContractOnPlayedScripts(t *testing.T) {
	bin := fake.Build(t)
	const reset = 1800000000
	var fixtures []drivertest.Fixture
	var finishLog string
	for _, c := range []struct {
		name    string
		script  fake.Script
		resume  string
		want    driver.Outcome
		session string
		tools   []string
	}{
		{"a clean finish", fake.Finishes(), "", driver.Outcome{Kind: driver.OK}, "fake-session", []string{"finish"}},
		{"a turn that ends without finish", fake.Unfinished(), "", driver.Outcome{Kind: driver.OK}, "fake-session", nil},
		{"a resumed turn", fake.Unfinished(), "earlier-session", driver.Outcome{Kind: driver.OK}, "earlier-session", nil},
		{"a quota error with a reset time", fake.QuotaError(reset), "", driver.Outcome{Kind: driver.Quota, Reset: reset}, "fake-session", nil},
		{"a quota error with no reset time", fake.QuotaError(0), "", driver.Outcome{Kind: driver.Quota}, "fake-session", nil},
		{"an auth error", fake.AuthError(), "", driver.Outcome{Kind: driver.Auth}, "", nil},
		{"a crash mid-stream", fake.Crashes(), "", driver.Outcome{Kind: driver.Crash}, "fake-session", nil},
	} {
		d := fake.Driver{Bin: bin, Script: c.script}
		w := newWorld(t, "Fix the flaky test.")
		cmd := d.Start(w.turn)
		if c.resume != "" {
			cmd = d.Resume(w.turn, c.resume)
		}
		stream, exit := run(t, w.turn, cmd)
		fixtures = append(fixtures, drivertest.Fixture{
			Name: c.name, Stream: stream, Exit: exit, Want: c.want, Session: c.session, Tools: c.tools,
		})
		if left, _ := os.ReadDir(w.turn.Cwd); len(left) != 0 {
			t.Errorf("%s: the turn left %d files in the worktree", c.name, len(left))
		}
		if c.name == "a clean finish" {
			finishLog = w.mcpLog
		}
	}
	drivertest.Run(t, fake.Driver{Bin: bin, Script: fake.Unfinished()}, fixtures)

	calls, err := os.ReadFile(finishLog)
	if err != nil || !strings.HasPrefix(string(calls), `finish {"status":"done"`) {
		t.Errorf("the MCP server's log = %q (%v), want one finish call with status done", calls, err)
	}
	if last := string(fixtures[len(fixtures)-1].Stream); !strings.HasSuffix(last, "half a li\n") {
		t.Errorf("the crash's stream ends %q, want it cut mid-line", last)
	}
}

func TestHang(t *testing.T) {
	d := fake.Driver{Bin: fake.Build(t), Script: fake.Hangs()}
	w := newWorld(t, "Fix the flaky test.")
	l := start(t, w.turn, d.Start(w.turn))
	l.next(t, `"session"`)
	l.next(t, "working on it")
	l.quiet(t)
}

func TestSleepWaitsOnTheFakeClock(t *testing.T) {
	clock := filepath.Join(t.TempDir(), "clock")
	d := fake.Driver{Bin: fake.Build(t), Clock: clock, Script: fake.Script{
		fake.Emit(driver.Event{Kind: driver.Text, Text: "before"}),
		fake.Sleep(time.Hour),
		fake.Emit(driver.Event{Kind: driver.Text, Text: "after"}),
	}}
	w := newWorld(t, "Fix the flaky test.")
	l := start(t, w.turn, d.Start(w.turn))
	l.next(t, "before")
	l.quiet(t)
	if err := os.WriteFile(clock, []byte("3599999"), 0o600); err != nil {
		t.Fatal(err)
	}
	l.quiet(t)
	if err := os.WriteFile(clock, []byte("3600000"), 0o600); err != nil {
		t.Fatal(err)
	}
	l.next(t, "after")
	if err := <-l.done; err != nil {
		t.Errorf("a script that runs out exits with 0; got %v", err)
	}
}

// One registered driver serves every task in a later ticket's test, so each
// task's script travels as its prompt.
func TestAPromptThatIsAScriptIsPlayed(t *testing.T) {
	d := fake.Driver{Bin: fake.Build(t), Script: fake.Hangs()}
	script := fake.Script{
		fake.Raw("a line the driver does not know"),
		fake.Call("refuse", `{}`),
		fake.Call("status", ``),
		fake.Emit(driver.Event{Kind: driver.End}),
		fake.Exit(3),
		fake.Emit(driver.Event{Kind: driver.Text, Text: "never printed"}),
	}
	w := newWorld(t, script.Prompt())
	stream, exit := run(t, w.turn, d.Start(w.turn))
	if exit != 3 {
		t.Errorf("exit = %d, want 3", exit)
	}
	var got []string
	n := driver.NewNormaliser(d)
	if err := n.Run(strings.NewReader(string(stream)), func(_ []byte, events []driver.Event) {
		for _, e := range events {
			got = append(got, string(e.Kind)+" "+e.Tool+e.Text)
		}
	}); err != nil {
		t.Fatal(err)
	}
	want := []string{"error refuse: recorded refuse", "tool statusrecorded status", "end "}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("events = %q, want %q\nstream:\n%s", got, want, stream)
	}

	// With no MCP server a call is an error event, and the turn goes on.
	w.turn.MCP = driver.MCP{}
	stream, _ = run(t, w.turn, d.Start(w.turn))
	if !strings.Contains(string(stream), "given no MCP server") || !strings.Contains(string(stream), `"end"`) {
		t.Errorf("without an MCP server the stream is:\n%s", stream)
	}
}

func TestProbe(t *testing.T) {
	info, err := fake.Driver{Bin: fake.Build(t)}.Probe(context.Background())
	if err != nil || !info.Installed || !info.SignedIn || info.Version == "" {
		t.Errorf("Probe() = %+v, %v; want installed and signed in", info, err)
	}
	info, err = fake.Driver{Bin: filepath.Join(t.TempDir(), "missing")}.Probe(context.Background())
	if err != nil || info.Installed || info.Detail == "" {
		t.Errorf("Probe() of a missing CLI = %+v, %v; want not installed, with the reason, and no error", info, err)
	}
}

func TestMainRefusesABadScriptFile(t *testing.T) {
	bad := filepath.Join(t.TempDir(), "script.json")
	if err := os.WriteFile(bad, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{nil, {filepath.Join(t.TempDir(), "missing")}, {bad}} {
		if code := fake.Main(args, io.Discard); code != 64 {
			t.Errorf("Main(%q) = %d, want 64", args, code)
		}
	}
}
