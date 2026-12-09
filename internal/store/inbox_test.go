package store

import (
	"fmt"
	"strings"
	"testing"

	"github.com/brandonapol/saddle/internal/core"
)

// said prints a task's undelivered messages as "sender/kind: body".
func said(t *testing.T, x *Tx, task int64) string {
	t.Helper()
	msgs, err := x.Pending(task)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, m := range msgs {
		out = append(out, m.Sender+"/"+m.Kind+": "+m.Body)
	}
	return strings.Join(out, "\n")
}

func TestAWorkersQuestionAndItsEndGoToTheOrchestratorsInbox(t *testing.T) {
	s := open(t)
	tx(t, s, func(x *Tx) error {
		// With no orchestrator there is nobody to tell, and nothing fails.
		lone, err := x.CreateTask(Task{Title: "Alone"})
		if err != nil {
			return err
		}
		if _, err := x.Ask(lone.ID, "Anyone?", nil); err != nil {
			return err
		}
		orch, _ := x.CreateTask(Task{Title: "orchestrator", Role: core.Orchestrator})
		w, _ := x.CreateTask(Task{Title: "Add a thing"})
		for _, e := range []core.Event{{Kind: core.SlotGranted}, {Kind: core.Asked}} {
			if _, _, err := x.Transition(w.ID, e); err != nil {
				return err
			}
		}
		q, err := x.Ask(w.ID, "Which API?", []string{"v1", "v2"})
		if err != nil {
			return err
		}
		want := `t3/task: t3 "Add a thing" is now blocked: question.` + "\n" +
			fmt.Sprintf("t3/question: Question %d: Which API?\nOptions: v1 | v2\nAnswer it with answer, or pass it to the owner with ask_owner.", q)
		if got := said(t, x, orch.ID); got != want {
			t.Errorf("the orchestrator's inbox:\n%s\nwant\n%s", got, want)
		}
		// The orchestrator's own question is the owner's: it is not sent to itself.
		if _, err := x.Ask(orch.ID, "Merge it?", nil); err != nil {
			return err
		}
		done, _ := x.CreateTask(Task{Title: "Nothing to do"})
		for _, e := range []core.Event{{Kind: core.SlotGranted}, {Kind: core.Finished, Arg: "no_change"}} {
			if _, _, err := x.Transition(done.ID, e); err != nil {
				return err
			}
		}
		if got := said(t, x, orch.ID); got != want+"\n"+`t4/task: t4 "Nothing to do" is now closed: no_change.` {
			t.Errorf("after a task ended, the orchestrator's inbox:\n%s", got)
		}
		return nil
	})
}

func TestSnapshotPendingInterruptedAndRequeue(t *testing.T) {
	s := open(t)
	var live, dead Task
	tx(t, s, func(x *Tx) (err error) {
		live, _ = x.CreateTask(Task{Title: "Live"})
		dead, _ = x.CreateTask(Task{Title: "Dead"})
		_, _, _ = x.Transition(dead.ID, core.Event{Kind: core.Kill})
		for _, m := range []Message{{To: live.ID, Sender: "owner", Body: "one"}, {To: live.ID, Sender: "owner", Kind: "interrupt", Body: "two"},
			{To: dead.ID, Sender: "owner", Body: "too late"}} {
			if _, err := x.Send(m); err != nil {
				return err
			}
		}
		return nil
	})
	pending := func() string {
		snap, err := s.Snapshot(t.Context(), 0)
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprint(snap.Pending)
	}
	if got := pending(); got != "[{1 2 true true}]" {
		t.Errorf("pending = %s; want the live task's two messages, the newest id 2, with an interrupt, from the owner", got)
	}
	tx(t, s, func(x *Tx) error { return x.Interrupted(live.ID) })
	if got := pending(); got != "[{1 2 false true}]" {
		t.Errorf("after Interrupted, pending = %s; want the same messages and no interrupt", got)
	}
	// Three attempts were each given a message: one crashed before its CLI
	// started, one crashed after, one ended well. Only the first is read
	// by nobody.
	tx(t, s, func(x *Tx) error {
		_ = x.Deliver(live.ID, 2, 0)
		for i, c := range []struct {
			outcome string
			pid     int
		}{{"crash", 0}, {"crash", 41}, {"ok", 42}} {
			a, err := x.StartAttempt(Attempt{Task: live.ID, Provider: "fake"})
			if err != nil {
				return err
			}
			if _, err := x.Send(Message{To: live.ID, Sender: "owner", Body: fmt.Sprint("m", i)}); err != nil {
				return err
			}
			msgs, _ := x.Pending(live.ID)
			_ = x.Deliver(live.ID, msgs[0].ID, a)
			_ = x.PutAttempt(Attempt{ID: a, PID: c.pid})
			if _, err := x.EndAttempt(a, c.outcome, ""); err != nil {
				return err
			}
		}
		if err := x.Requeue(live.ID); err != nil {
			return err
		}
		if got := said(t, x, live.ID); got != "owner/message: m0" {
			t.Errorf("after Requeue the undelivered messages are %q; want only the one whose CLI never started", got)
		}
		return nil
	})
}
