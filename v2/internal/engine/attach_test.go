package engine

import (
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/brandonapol/saddle/v2/internal/core"
	"github.com/brandonapol/saddle/v2/internal/driver/fake"
	"github.com/brandonapol/saddle/v2/internal/store"
)

func (w *world) setAttached(id int64, a *store.Attached) {
	w.t.Helper()
	w.tx(func(x *store.Tx) error { return x.SetAttached(id, a) })
}

// While a human is attached the engine starts the task no turn, whether it
// is ready or working, and a message sent meanwhile waits in the inbox. When
// the attach ends the turn starts and delivers it.
func TestNoTurnStartsWhileAttachedAndMessagesAreDeliveredAfter(t *testing.T) {
	w := newWorld(t)
	ready := w.spawn("Waits for a slot", fake.Hangs())
	working := w.spawn("Wants a turn", fake.Hangs())
	w.tx(func(x *store.Tx) error {
		_, _, err := x.Transition(working, core.Event{Kind: core.SlotGranted})
		return err
	})
	me := store.Attached{PID: os.Getpid(), Started: store.ProcessStart(os.Getpid())}
	w.setAttached(ready, &me)
	w.setAttached(working, &me)
	w.start(w.o)
	// What is not a turn still happens.
	w.until("the working task has its worktree", func(snap store.Snapshot) bool { return task(snap, working).Worktree != "" })
	quiet := func(when string) {
		t.Helper()
		for range 3 {
			w.clock.advance(time.Minute)
			w.settled()
		}
		snap := w.snap()
		if a := w.attempt(1); a.ID != 0 || len(snap.Running) != 0 {
			t.Fatalf("%s: a turn was started for an attached task: %+v", when, a)
		}
		if got := task(snap, ready); got.State != "ready" {
			t.Fatalf("%s: the ready task was given a slot: %+v", when, got)
		}
	}
	quiet("attached")
	w.tx(func(x *store.Tx) error {
		_, err := x.Send(store.Message{To: working, Sender: "owner", Body: "and mind the tests"})
		return err
	})
	quiet("attached, with a message waiting")
	w.tx(func(x *store.Tx) error {
		pending, err := x.Pending(working)
		if len(pending) != 1 {
			t.Errorf("%d messages wait for the attached task, want 1", len(pending))
		}
		return err
	})

	w.setAttached(working, nil)
	w.until("the turn that delivers the message has started", func(store.Snapshot) bool { return w.attempt(1).ID != 0 })
	w.tx(func(x *store.Tx) error {
		got, err := x.Delivered(1)
		if a, _ := x.Attempt(1); a.Task != working || len(got) != 1 || got[0].Body != "and mind the tests" {
			t.Errorf("attempt 1 = %+v with %+v; want the working task's turn, with the owner's message", a, got)
		}
		return err
	})
	w.setAttached(ready, nil)
	w.until("the ready task has its turn", func(snap store.Snapshot) bool {
		return task(snap, ready).State == "working" && len(snap.Running) == 1 && snap.Running[0].Task == ready
	})
}

// A marker left by an attach that died keeps nothing waiting: not one from a
// pid that is gone, not one whose pid now belongs to another process.
func TestAStaleAttachedMarkerIsIgnored(t *testing.T) {
	w := newWorld(t)
	gone := exec.Command("true")
	if err := gone.Run(); err != nil {
		t.Fatal(err)
	}
	dead := w.spawn("Its attach died", fake.Finishes())
	reused := w.spawn("Its attach's pid was reused", fake.Finishes())
	w.setAttached(dead, &store.Attached{PID: gone.Process.Pid, Started: store.ProcessStart(os.Getpid())})
	w.setAttached(reused, &store.Attached{PID: os.Getpid(), Started: "Mon Jan  1 00:00:00 2001"})
	w.start(w.o)
	w.until("both tasks have finished", func(snap store.Snapshot) bool { return finished(dead)(snap) && finished(reused)(snap) })
}
