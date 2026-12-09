package engine

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/brandonapol/saddle/internal/core"
	"github.com/brandonapol/saddle/internal/store"
)

// rewritten makes a task with its commit pushed and its PR open, then has
// someone amend the commit on origin: the forge's view of #1051.
func rewritten(t *testing.T, mine func(p *pub)) *pub {
	t.Helper()
	p := newPub(t, func(o *Options) { o.Exe = "/bin/true" })
	p.commit("b.txt", "two", "Add b")
	p.finish("Add b", body)
	if err := p.publish(); err != nil {
		t.Fatal(err)
	}
	sh(t, t.TempDir(), fmt.Sprintf("git clone -q %s . && git checkout -q %s && echo theirs > b.txt && git add . && git commit -q --amend -m amended && git push -q --force origin %s",
		p.origin, p.wt.Branch, p.wt.Branch))
	if mine != nil {
		mine(p)
	}
	p.tx(func(x *store.Tx) error {
		_, _, err := x.Transition(p.id, core.Event{Kind: core.PRObserved, Arg: "conflicting"})
		return err
	})
	return p
}

func attempts(p *pub) (n int) {
	p.tx(func(x *store.Tx) error {
		running, err := x.Running()
		n = len(running)
		return err
	})
	return n
}

// A branch someone rewrote on origin, with a conflicting PR, starts its turn
// on origin's copy: one attempt, and the worktree is on origin's head.
func TestATurnStartsOnABranchSomeoneRewrote(t *testing.T) {
	p := rewritten(t, nil)
	if err := p.e.startTurn(bg, core.Action{Do: core.DoStartTurn, Task: p.id}); err != nil {
		t.Fatal(err)
	}
	if local := sh(t, p.wt.Dir, "git rev-parse HEAD"); local != p.pushed(p.wt.Branch) {
		t.Errorf("the worktree is at %s; want origin's head %s", local, p.pushed(p.wt.Branch))
	}
	if n := attempts(p); n != 1 || p.task().State != "working" {
		t.Errorf("%d attempts, task %s; want one attempt on a working task", n, p.task().State)
	}
}

// With work of its own, the worktree is left as it is, and the worker is told
// that origin's branch was rewritten and by what heads.
func TestATurnOnADivergedBranchTellsTheWorker(t *testing.T) {
	p := rewritten(t, func(p *pub) { p.commit("c.txt", "mine", "Unpushed") })
	mine := sh(t, p.wt.Dir, "git rev-parse HEAD")
	if err := p.e.startTurn(bg, core.Action{Do: core.DoStartTurn, Task: p.id}); err != nil {
		t.Fatal(err)
	}
	if sh(t, p.wt.Dir, "git rev-parse HEAD") != mine || attempts(p) != 1 {
		t.Errorf("the worktree moved or %d attempts were recorded", attempts(p))
	}
	var got string
	p.tx(func(x *store.Tx) error {
		running, err := x.Running()
		if err != nil || len(running) != 1 {
			return err
		}
		msgs, err := x.Delivered(running[0].ID)
		for _, m := range msgs {
			got += m.Body + "\n"
		}
		return err
	})
	for _, want := range []string{"rewritten by someone else", mine, p.pushed(p.wt.Branch)} {
		if !strings.Contains(got, want) {
			t.Errorf("the worker's message lacks %q:\n%s", want, got)
		}
	}
}

// An action that keeps failing with the same inputs gives the slot back:
// the task is blocked, the error is in an event, and retry clears it.
func TestAnActionThatKeepsFailingBlocksTheTask(t *testing.T) {
	p := newPub(t, func(o *Options) { o.Config.Limits.ActionFailures = 3 })
	a := core.Action{Do: core.DoStartTurn, Task: p.id, Inputs: "same"}
	for i := 1; i <= 3; i++ {
		if got := p.task().State; got != "working" {
			t.Fatalf("after %d failures the task is %s; want it still working", i-1, got)
		}
		if err := p.e.settle(bg, a, errors.New("boom")); err != nil {
			t.Fatal(err)
		}
	}
	if got := p.task(); got.State != "blocked" || got.Reason != "action_failed" {
		t.Fatalf("task is %s: %s; want blocked: action_failed", got.State, got.Reason)
	}
	var found bool
	for _, e := range p.snap().Events {
		found = found || (e.Task == p.id && e.Kind == "action_failed" && strings.Contains(e.Data, "start_turn:") && strings.Contains(e.Data, "boom"))
	}
	if !found {
		t.Error("no event names the failing action and its error")
	}
	p.tx(func(x *store.Tx) error {
		_, _, err := x.Transition(p.id, core.Event{Kind: core.Retry})
		return err
	})
	if got := p.task().State; got != "ready" {
		t.Errorf("after retry the task is %s; want ready", got)
	}
}
