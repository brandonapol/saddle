package mcp

import (
	"context"
	"io"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/brandonapol/saddle/internal/core"
	"github.com/brandonapol/saddle/internal/store"
)

// empty is a store nobody has used: it has no orchestrator task yet.
func empty(t *testing.T) *world {
	t.Helper()
	w := &world{t: t, state: filepath.Join(t.TempDir(), ".saddle")}
	s, err := store.Open(w.state)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	w.s = s
	return w
}

func (w *world) activeUntil() int64 {
	until, _ := strconv.ParseInt(w.snap().Settings[store.Connected].Value, 10, 64)
	return until
}

// The owner's own session (saddle connect) names no task: the orchestrator's
// is made by the first tool it calls, and every call says it is active, a
// wait for as long as the wait may last and then no longer than any other.
func TestTheOwnersOwnSessionGetsTheOrchestratorsTaskAndIsMarkedActive(t *testing.T) {
	w := empty(t)
	now := time.UnixMilli(1_700_000_000_000)
	w.s.Now = func() time.Time { return now }
	session := Caller{Role: core.Orchestrator, Connected: true}
	if r := w.do(session, "status", nil); r.Summary != "0 live tasks, 0 open questions" {
		t.Errorf("status = %+v", r)
	}
	live := w.snap().Live
	if len(live) != 1 || live[0].Role != core.Orchestrator {
		t.Fatalf("after the session's first call the live tasks are %+v; want the orchestrator's", live)
	}
	if got, want := w.activeUntil(), now.Add(ActiveFor).UnixMilli(); got != want {
		t.Errorf("active until %d; want %d, %s after the call", got, want, ActiveFor)
	}
	// The owner's message to "orchestrator" reaches that task, and wait
	// returns it to the session.
	if r := w.do(Caller{Role: "owner"}, "message", Args{"task": "orchestrator", "body": "work on these two"}); !strings.Contains(r.Summary, "message queued for t1") {
		t.Errorf("message = %+v", r)
	}
	now = now.Add(time.Minute)
	r := w.do(session, "wait", Args{"timeout": float64(5)})
	if len(r.Rows) != 1 || r.Rows[0] != "from owner (message): work on these two" {
		t.Errorf("wait = %+v; want the owner's message", r)
	}
	if got, want := w.activeUntil(), now.Add(ActiveFor).UnixMilli(); got != want {
		t.Errorf("after wait returned, active until %d; want %d", got, want)
	}
	if r := w.do(session, "ask_owner", Args{"question": "Both at once?"}); r.ID != 1 {
		t.Errorf("ask_owner = %+v; want question 1, asked by the orchestrator's task", r)
	}
	if got := w.snap(); len(got.Live) != 1 || len(got.Questions) != 1 || got.Questions[0].Task != live[0].ID {
		t.Errorf("after ask_owner: %d live tasks, questions %+v; want one task and its question", len(got.Live), got.Questions)
	}
}

// A wait in progress keeps the session active past ActiveFor.
func TestAWaitKeepsTheOwnersSessionActiveForAsLongAsItMayLast(t *testing.T) {
	w := empty(t)
	now := time.UnixMilli(1_700_000_000_000)
	w.s.Now = func() time.Time { return now }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := Do(ctx, w.s, Caller{Role: core.Orchestrator, Connected: true}, "wait", nil)
		done <- err
	}()
	want := now.Add(ActiveFor + maxWait).UnixMilli()
	for deadline := time.Now().Add(30 * time.Second); w.activeUntil() != want; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("during a wait, active until %d; want %d", w.activeUntil(), want)
		}
	}
	cancel() // the session went away
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got, want := w.activeUntil(), now.Add(ActiveFor).UnixMilli(); got != want {
		t.Errorf("after the session went, active until %d; want %d: the engine's orchestrator takes over then", got, want)
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// `saddle mcp` with the orchestrator's role and no task is the owner's own
// session; the engine's own turns name their task and are not.
func TestMainTakesAnOrchestratorWithNoTaskForTheOwnersOwnSession(t *testing.T) {
	for task, connected := range map[string]bool{"": true, "1": false} {
		w := newWorld(t)
		env := map[string]string{"SADDLE_ROLE": core.Orchestrator, "SADDLE_TASK": task, "SADDLE_STATE": w.state}
		call := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"status","arguments":{}}}` + "\n"
		var errb strings.Builder
		in, client := io.Pipe()
		go func() { _, _ = client.Write([]byte(call)) }()
		answered := writerFunc(func(p []byte) (int, error) { return len(p), client.Close() }) // the client leaves once it has its answer
		if code := Main(context.Background(), func(k string) string { return env[k] }, "test", in, answered, &errb); code != 0 {
			t.Fatalf("exit %d: %s", code, errb.String())
		}
		if got := w.activeUntil() != 0; got != connected {
			t.Errorf("with SADDLE_TASK=%q the session was marked active: %t; want %t", task, got, connected)
		}
	}
}

// The owner's own session names the task it means in the task argument, as
// any other caller does: message, hold, release, kill and retry reach that
// task and not the orchestrator's.
func TestTheOwnersOwnSessionReachesAWorkerNamedInTheTaskArgument(t *testing.T) {
	w := newWorld(t)
	session := Caller{Role: core.Orchestrator, Connected: true}
	me := w.task(store.Task{Title: "a change"})

	w.do(session, "message", Args{"task": name(me), "body": "Use the new API."})
	if msgs := w.pending(me); len(msgs) != 1 || msgs[0].Body != "Use the new API." {
		t.Errorf("inbox = %+v, want the owner's message to the named task", msgs)
	}
	if task := w.is(me, "ready: slot"); task.Held {
		t.Error("a message held the task")
	}

	w.do(session, "hold", Args{"task": name(me)})
	if task := w.is(me, "ready: held"); !task.Held {
		t.Error("hold did not hold the named task")
	}
	w.do(session, "release", Args{"task": name(me)})
	w.is(me, "ready: slot")

	w.do(session, "kill", Args{"task": name(me)})
	w.is(me, "closed: killed")
	w.do(session, "retry", Args{"task": name(me)})
	w.is(me, "ready: slot")
}
