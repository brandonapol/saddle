package store

import (
	"testing"
	"time"

	"github.com/brandonapol/saddle/v2/internal/core"
)

// The orchestrator's task is made by whoever uses it first, once. Until
// then a task that ends has nobody to tell.
func TestTheOrchestratorIsMadeOnFirstUseAndOnce(t *testing.T) {
	s := open(t)
	tx(t, s, func(x *Tx) error {
		w, _ := x.CreateTask(Task{Title: "Before"})
		if _, _, err := x.Transition(w.ID, core.Event{Kind: core.Kill}); err != nil {
			return err
		}
		first, err := x.Orchestrator()
		if err != nil || first.Role != core.Orchestrator || first.State != "ready" || first.Reason != "wake" || first.Worktree != "" {
			t.Errorf("the orchestrator is %+v, %v; want a ready: wake task with no worktree", first, err)
		}
		if again, err := x.Orchestrator(); err != nil || again.ID != first.ID {
			t.Errorf("a second use gave t%d, %v; want t%d again", again.ID, err, first.ID)
		}
		if got := said(t, x, first.ID); got != "" {
			t.Errorf("its inbox starts with %q; want nothing from before it was made", got)
		}
		return nil
	})
}

// Reread readies the inbox for the next turn: the messages of a turn that
// was cut short (quota, crash, timeout, auth) are undelivered again, those
// of a turn that ended well or was interrupted for a message are not, every
// old digest is gone, and it says when the last turn started.
func TestRereadGivesBackTheMessagesOfATurnThatWasCutShort(t *testing.T) {
	s := open(t)
	now := int64(1000)
	s.Now = func() time.Time { return time.UnixMilli(now) }
	var orch Task
	tx(t, s, func(x *Tx) (err error) {
		orch, err = x.Orchestrator()
		if last, err := x.Reread(orch.ID); err != nil || last != 0 {
			t.Errorf("before any turn Reread = %d, %v; want 0", last, err)
		}
		return err
	})
	for i, outcome := range []string{"ok", "quota", "interrupted", "crash"} {
		now += 1000
		tx(t, s, func(x *Tx) error {
			for _, m := range []Message{{Sender: "saddle", Kind: core.DigestKind, Body: "digest of " + outcome}, {Sender: "owner", Body: "read by " + outcome}} {
				m.To = orch.ID
				if _, err := x.Send(m); err != nil {
					return err
				}
			}
			a, err := x.StartAttempt(Attempt{Task: orch.ID, Provider: "fake"})
			if err != nil {
				return err
			}
			if err := x.PutAttempt(Attempt{ID: a, PID: 100 + i}); err != nil {
				return err
			}
			if err := x.Deliver(orch.ID, int64(2*i+2), a); err != nil {
				return err
			}
			_, err = x.EndAttempt(a, outcome, "")
			return err
		})
	}
	tx(t, s, func(x *Tx) error {
		last, err := x.Reread(orch.ID)
		if err != nil || last != now {
			t.Errorf("Reread = %d, %v; want %d, when the last turn started", last, err, now)
		}
		if got, want := said(t, x, orch.ID), "owner/message: read by quota\nowner/message: read by crash"; got != want {
			t.Errorf("after Reread the inbox is\n%s\nwant\n%s", got, want)
		}
		return nil
	})
}
