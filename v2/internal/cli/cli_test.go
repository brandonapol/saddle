package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/brandonapol/saddle/v2/internal/core"
	"github.com/brandonapol/saddle/v2/internal/store"
)

// ensured counts the commands that asked for an engine. No test starts one:
// engine.Ensure would run this test binary as if it were saddle2.
var ensured int

func TestMain(m *testing.M) {
	ensure = func(context.Context, *store.Store, string, string) error {
		ensured++
		return nil
	}
	// No test reads the owner's own key for Jev, or writes their credentials file.
	dir, err := os.MkdirTemp("", "cli-test")
	if err != nil {
		panic(err)
	}
	for k, v := range map[string]string{"JEV_TOKEN": "", "TYPESAFE_API_KEY": "", "XDG_CONFIG_HOME": dir} {
		_ = os.Setenv(k, v)
	}
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

func run(args []string, stdout, stderr io.Writer) int {
	return Main(args, Env{Stdin: strings.NewReader(""), Stdout: stdout, Stderr: stderr, Build: "test"})
}

func TestVersionPrintsTheBuildID(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{"version"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
	got := strings.TrimSpace(out.String())
	if !strings.HasPrefix(got, "saddle2 ") || len(got) <= len("saddle2 ") {
		t.Fatalf("version output %q has no build id", got)
	}
}

func TestUnknownCommandSaysWhatToRun(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{"nope"}, &out, &errb); code != 2 {
		t.Fatalf("exit %d, want 2", code)
	}
	if !strings.Contains(errb.String(), `no command "nope"`) || !strings.Contains(errb.String(), "usage: saddle2 <command>") || !strings.Contains(errb.String(), "\n  status ") {
		t.Fatalf("stderr %q does not say what to run", errb.String())
	}
}

func TestTurnNeedsAnAttempt(t *testing.T) {
	for _, args := range [][]string{{"turn"}, {"turn", "t14"}, {"turn", "-no-such-flag", "1"}} {
		var out, errb bytes.Buffer
		if code := run(args, &out, &errb); code != 2 || errb.Len() == 0 {
			t.Errorf("%q: exit %d, stderr %q; want 2 and the usage", args, code, errb.String())
		}
	}
}

func TestEngineAndDownTakeNoArguments(t *testing.T) {
	for _, args := range [][]string{{"engine", "now"}, {"down", "t1"}, {"down", "-no-such-flag"}} {
		var out, errb bytes.Buffer
		if code := run(args, &out, &errb); code != 2 || !strings.Contains(errb.String(), "usage: saddle2 "+args[0]) {
			t.Errorf("%q: exit %d, stderr %q; want 2 and the usage", args, code, errb.String())
		}
	}
}

// With no engine running, down has nothing to wait for. It leaves its
// request behind, which the next engine clears when it starts.
func TestDownWithNoEngineSucceeds(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{"down", "-state", t.TempDir()}, &out, &errb); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
}

func TestStatesPrintsTheTransitionTable(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{"states"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
	for _, want := range []string{"| State | Meaning | Reasons |", "| `pr_open` |", "| From | Event | To | Also |"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("states output lacks %q", want)
		}
	}
}

func TestUsagePrintsTokensAndCostPerTaskAndProvider(t *testing.T) {
	dir := t.TempDir()
	s, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	s.Now = func() time.Time { return time.Now().Add(-2 * time.Hour) }
	err = s.Tx(context.Background(), func(x *store.Tx) error {
		task, err := x.CreateTask(store.Task{Title: "a task"})
		if err != nil {
			return err
		}
		for _, provider := range []string{"claude", "codex"} {
			att, err := x.StartAttempt(store.Attempt{Task: task.ID, Provider: provider})
			if err != nil {
				return err
			}
			if err := x.AddUsage(att, 1200, 300, 0.5, false); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Close()

	var out, errb bytes.Buffer
	if code := run([]string{"usage", "--state", dir}, &out, &errb); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 3 || strings.Join(strings.Fields(lines[1]), " ") != "t1 claude 1200 300 $0.50" ||
		strings.Join(strings.Fields(lines[2]), " ") != "t1 codex 1200 300 $0.50" {
		t.Errorf("usage printed:\n%s", out.String())
	}
	out.Reset()
	if code := run([]string{"usage", "--state", dir, "--json"}, &out, &errb); code != 0 {
		t.Fatalf("--json: exit %d, stderr %q", code, errb.String())
	}
	var got []core.Usage
	want := core.Usage{Task: 1, Provider: "claude", In: 1200, Out: 300, Cost: 0.5}
	if err := json.Unmarshal(out.Bytes(), &got); err != nil || len(got) != 2 || got[0] != want {
		t.Errorf("--json printed %s (%v), want two totals, the first %+v", out.String(), err, want)
	}
	out.Reset()
	if code := run([]string{"usage", "--state", dir, "--since", "1h", "--json"}, &out, &errb); code != 0 || strings.TrimSpace(out.String()) != "[]" {
		t.Errorf("--since 1h: exit %d, printed %q; want an empty list", code, out.String())
	}
	if code := run([]string{"usage", "extra"}, &out, &errb); code != 2 {
		t.Errorf("an argument: exit %d, want 2", code)
	}
}
