package cli

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/brandonapol/saddle/v2/internal/core"
	"github.com/brandonapol/saddle/v2/internal/driver"
	"github.com/brandonapol/saddle/v2/internal/driver/fake"
	"github.com/brandonapol/saddle/v2/internal/store"
	"github.com/brandonapol/saddle/v2/internal/turn"
)

// terminal is what an attached CLI prints, read while it still runs.
type terminal struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *terminal) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *terminal) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// eventually waits for the database, or the terminal, to say something.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(60 * time.Second); !cond(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting until %s", what)
		}
	}
}

func attachedNow(t *testing.T, s *store.Store, id int64) bool {
	t.Helper()
	snap, err := s.Snapshot(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	return snap.Attached(id)
}

// The whole of attach, on the fake driver in interactive mode and a real
// turn wrapper: a running turn is interrupted only once the human agrees,
// the CLI then runs on the task's session in its worktree under the marker,
// nobody else attaches meanwhile, and the marker goes when the CLI exits.
func TestAttachInterruptsTheTurnWhenToldToAndRunsTheCLIUnderTheMarker(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	state, worktree := filepath.Join(root, ".saddle2"), filepath.Join(root, "worktree")
	if err := os.Mkdir(worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	bin := fake.Build(t)
	t.Setenv(fake.BinEnv, bin)
	driver.Register(fake.Driver{Bin: bin})
	// The wrapper is the real saddle2, built to run turns on the fake CLI.
	saddle := filepath.Join(root, "saddle2")
	if out, err := exec.Command("go", "build", "-tags", "fake", "-o", saddle, "github.com/brandonapol/saddle/v2/cmd/saddle").CombinedOutput(); err != nil {
		t.Fatalf("build saddle2: %v\n%s", err, out)
	}
	s := open(t, state)
	var id, att int64
	err = s.Tx(context.Background(), func(x *store.Tx) error {
		created, err := x.CreateTask(store.Task{Title: "a task", Prompt: fake.Hangs().Prompt(), Provider: "fake", Worktree: worktree})
		if err != nil {
			return err
		}
		id = created.ID
		if _, _, err := x.Transition(id, core.Event{Kind: core.SlotGranted}); err != nil {
			return err
		}
		att, err = x.StartAttempt(store.Attempt{Task: id, Provider: "fake"})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	attempt := func(id int64) (a store.Attempt) {
		t.Helper()
		if err := s.Tx(context.Background(), func(x *store.Tx) (err error) { a, err = x.Attempt(id); return err }); err != nil {
			t.Fatal(err)
		}
		return a
	}
	if msg := fails(t, 1, "attach", "--state", state, "t1"); !strings.Contains(msg, "no session to attach to") {
		t.Errorf("before its first turn: stderr %q does not say it has no session", msg)
	}
	if _, err := turn.Spawn(saddle, state, id, att); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { // no turn outlives the test
		if a := attempt(att); a.Ended == 0 && a.PID > 0 {
			_ = syscall.Kill(a.PID, syscall.SIGKILL)
			_, _ = turn.Alive(context.Background(), s, state, att)
		}
	})
	eventually(t, "the turn runs and has a session", func() bool { return attempt(att).PID != 0 && task(t, s, id).Session != "" })

	// The human says no: the turn carries on and nothing stays attached.
	var out, errb bytes.Buffer
	code := Main([]string{"attach", "--state", state, "t1"}, Env{Stdin: strings.NewReader("n\n"), Stdout: &out, Stderr: &errb, Build: "test"})
	if code != 1 || !strings.Contains(out.String(), "Interrupt it and attach? [y/N]") || !strings.Contains(errb.String(), "not attached") {
		t.Fatalf("declined: exit %d, stdout %q, stderr %q", code, out.String(), errb.String())
	}
	if a := attempt(att); a.Ended != 0 || attachedNow(t, s, id) {
		t.Fatalf("declined: the turn ended (%+v) or the marker stayed", a)
	}

	// The human says yes, then leaves the CLI by ending its input.
	keys, typed := io.Pipe()
	shown, before := &terminal{}, ensured
	done := make(chan int, 1)
	go func() {
		done <- Main([]string{"attach", "--state", state, "t1"}, Env{Stdin: keys, Stdout: shown, Stderr: shown, Build: "test"})
	}()
	if _, err := io.WriteString(typed, "y\n"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the CLI runs on the session, in the worktree", func() bool {
		return strings.Contains(shown.String(), "attached to [fake-session] in "+worktree)
	})
	if a := attempt(att); a.Outcome != "interrupted" {
		t.Errorf("the turn ended %q (%s) before the CLI ran, want interrupted", a.Outcome, a.Detail)
	}
	if got := task(t, s, id); got.State != "working" || !attachedNow(t, s, id) {
		t.Errorf("while the CLI runs: task %s/%s, attached %v; want it working and attached", got.State, got.Reason, attachedNow(t, s, id))
	}
	if msg := fails(t, 1, "attach", "--state", state, "t1"); !strings.Contains(msg, "attached to already") {
		t.Errorf("a second attach: stderr %q does not say someone is attached", msg)
	}
	if !attachedNow(t, s, id) {
		t.Error("the refused attach took the first one's marker off")
	}
	_ = typed.Close()
	if code := <-done; code != 0 {
		t.Fatalf("attach: exit %d, terminal %q", code, shown.String())
	}
	if attachedNow(t, s, id) || ensured != before+1 {
		t.Errorf("after the CLI exits: attached %v, engine asked for %d times; want the marker gone and one ask", attachedNow(t, s, id), ensured-before)
	}
	err = s.Tx(context.Background(), func(x *store.Tx) error {
		last, err := x.LastAttempt(id)
		if last.ID != att {
			t.Errorf("attempt %d was started while attached", last.ID)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	// The orchestrator is attached to by name, in the repo: it has no worktree.
	err = s.Tx(context.Background(), func(x *store.Tx) error {
		o, err := x.CreateTask(store.Task{Title: "orchestrator", Role: core.Orchestrator, Session: "its-session"})
		if err != nil {
			return err
		}
		a, err := x.StartAttempt(store.Attempt{Task: o.ID, Provider: "fake"})
		if err != nil {
			return err
		}
		_, err = x.EndAttempt(a, "ok", "")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := ok(t, "attach", "--state", state, "orchestrator"); !strings.Contains(got, "attached to [its-session] in "+root+"\n") {
		t.Errorf("attach orchestrator printed %q, want its session, in the repo", got)
	}
}

func TestAttachNamesATaskOrTheOrchestrator(t *testing.T) {
	state := t.TempDir()
	open(t, state)
	if msg := fails(t, 2, "attach", "--state", state, "orchestrator"); !strings.Contains(msg, "is not a task") {
		t.Errorf("no orchestrator yet: stderr %q", msg)
	}
	if msg := fails(t, 1, "attach", "--state", state, "t9"); !strings.Contains(msg, "saddle2 status") {
		t.Errorf("an unknown task: stderr %q does not say where to look", msg)
	}
	if msg := fails(t, 2, "attach", "--state", state); !strings.Contains(msg, "usage: saddle2 attach") {
		t.Errorf("no task: stderr %q", msg)
	}
	cmd := AttachCommand(state, 14)
	if got := strings.Join(cmd.Args[1:], " "); got != "attach --state "+state+" t14" {
		t.Errorf("the TUI would run %q", got)
	}
}
