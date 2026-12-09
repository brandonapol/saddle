package engine

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/brandonapol/saddle/internal/core"
	"github.com/brandonapol/saddle/internal/driver/fake"
	"github.com/brandonapol/saddle/internal/forge"
	"github.com/brandonapol/saddle/internal/git"
	"github.com/brandonapol/saddle/internal/store"
)

// published makes a task with a real worktree and one pushed commit, and
// its PR on the forge.
func (m *merges) published(title string) (id, pr int64, wt git.Worktree) {
	m.t.Helper()
	m.tx(func(x *store.Tx) error {
		task, err := x.CreateTask(store.Task{Title: title, Provider: "fake"})
		id = task.ID
		return err
	})
	wt, err := m.o.Repo.Create(bg, id, title)
	if err != nil {
		m.t.Fatal(err)
	}
	sh(m.t, wt.Dir, "echo b > "+wt.Branch[len("saddle/"):]+".txt && git add . && git commit -q -m work")
	if err := m.o.Repo.Push(bg, wt); err != nil {
		m.t.Fatal(err)
	}
	return id, m.publish(id, wt.Branch, wt.Dir), wt
}

func (m *merges) gone(wt git.Worktree) {
	m.t.Helper()
	if _, err := os.Stat(wt.Dir); !errors.Is(err, os.ErrNotExist) {
		m.t.Errorf("the worktree %s is still there: %v", wt.Dir, err)
	}
	if out := sh(m.t, m.o.Repo.Dir, "git branch --list "+wt.Branch); out != "" {
		m.t.Errorf("the local branch is still there: %s", out)
	}
	if sh(m.t, m.o.Repo.Dir, "git ls-remote origin "+wt.Branch) == "" {
		m.t.Errorf("the branch %s is gone from origin: that one is not saddle's to delete", wt.Branch)
	}
}

// A task that ends closed leaves nothing behind (#1029): the worktree and
// the local branch go, and a killed task's PR is closed with one comment.
// A new engine finishes a cleanup the last one began.
func TestAKilledTaskIsCleanedUpAndItsPRClosed(t *testing.T) {
	m := newMerges(t, required(), nil)
	id, pr, wt := m.published("Add b")
	m.run()
	m.event(id, core.Event{Kind: core.Kill})
	died := false
	m.e.o.Step = func(name string) {
		if name == "pr closed" && !died {
			died = true
			panic("the engine dies between closing the PR and removing the worktree")
		}
	}
	func() {
		defer func() { _ = recover() }()
		m.run()
	}()
	if !died || m.pr(pr).State != forge.Closed {
		t.Fatalf("died %v with PR #%d %s; want the engine dead with the PR closed", died, pr, m.pr(pr).State)
	}
	if did := m.run(); !slices.Equal(did, []string{"clean_up:t1()"}) {
		t.Errorf("the next engine did %v; want it to finish the cleanup", did)
	}
	m.gone(wt)
	if got := task(m.snap(), id); got.Worktree != "" || got.Branch != wt.Branch || m.calls("ClosePR") != 1 || m.calls("Comment") != 1 {
		t.Errorf("worktree %q, branch %q, %d closes, %d comments; want the worktree forgotten, the branch kept, and one of each",
			got.Worktree, got.Branch, m.calls("ClosePR"), m.calls("Comment"))
	}
	if did := m.read(); len(did) != 0 {
		t.Errorf("a later read did %v; want nothing left to do", did)
	}
}

// A PR someone closed, and a worker's no_change, close the task: its
// worktree goes too, and nobody's PR is closed for it.
func TestATaskWhosePRWasClosedOrThatChangedNothingIsCleanedUp(t *testing.T) {
	m := newMerges(t, required(), nil)
	byHand, pr, wt := m.published("Closed by hand")
	var nothing int64
	m.tx(func(x *store.Tx) error {
		made, err := x.CreateTask(store.Task{Title: "Changes nothing", Provider: "fake"})
		nothing = made.ID
		return err
	})
	wt2, err := m.o.Repo.Create(bg, nothing, "Changes nothing")
	if err != nil {
		t.Fatal(err)
	}
	m.tx(func(x *store.Tx) error {
		for _, e := range []core.Event{{Kind: core.SlotGranted}, {Kind: core.Finished, Arg: "no_change"}} {
			if _, _, err := x.Transition(nothing, e); err != nil {
				return err
			}
		}
		made, err := x.Task(nothing)
		if err != nil {
			return err
		}
		made.Branch, made.Worktree = wt2.Branch, wt2.Dir
		return x.PutTask(made, "worktree", wt2.Dir)
	})
	m.run()
	m.f.Close(pr)
	m.read()
	m.want(byHand, "closed: pr_closed")
	m.want(nothing, "closed: no_change")
	m.gone(wt)
	for _, dir := range []string{wt.Dir, wt2.Dir} {
		if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the worktree %s is still there: %v", dir, err)
		}
	}
	if task(m.snap(), byHand).Worktree != "" || task(m.snap(), nothing).Worktree != "" || m.calls("ClosePR") != 0 || m.calls("Comment") != 0 {
		t.Errorf("worktrees %q and %q, %d PRs closed by saddle; want both forgotten and no PR touched",
			task(m.snap(), byHand).Worktree, task(m.snap(), nothing).Worktree, m.calls("ClosePR"))
	}
}

// retry of a closed task picks up where it stopped: the worktree is made
// again from the branch on origin, nothing closes the task again for its
// closed PR, and publishing reopens that PR. The task never has a second.
func TestRetryOfAClosedTaskReopensItsPR(t *testing.T) {
	for _, how := range []string{"killed", "pr_closed"} {
		t.Run(how, func(t *testing.T) {
			m := newMerges(t, required(), nil)
			id, pr, wt := m.published("Add b")
			m.run()
			if how == "killed" {
				m.event(id, core.Event{Kind: core.Kill})
			} else {
				m.f.Close(pr)
			}
			m.read()
			m.want(id, "closed: "+how)
			m.gone(wt)
			m.event(id, core.Event{Kind: core.Retry})
			if did := m.read(); len(did) != 0 {
				t.Fatalf("after retry the engine did %v; want the task left ready, not closed again for its closed PR", did)
			}
			m.event(id, core.Event{Kind: core.SlotGranted})
			if err := m.e.createWorktree(bg, core.Action{Do: core.DoCreateWorktree, Task: id}); err != nil {
				t.Fatal(err)
			}
			again := task(m.snap(), id)
			if _, err := os.Stat(filepath.Join(again.Worktree, strings.TrimPrefix(wt.Branch, "saddle/")+".txt")); err != nil || again.Branch != wt.Branch {
				t.Fatalf("the worktree made again is %q on %q, without the work that is on origin: %v", again.Worktree, again.Branch, err)
			}
			sh(t, again.Worktree, "echo more > more.txt && git add . && git commit -q -m more")
			m.tx(func(x *store.Tx) error {
				if _, _, err := x.Transition(id, core.Event{Kind: core.Finished, Arg: "done"}); err != nil {
					return err
				}
				return x.PutFinish(store.Finish{Task: id, Status: "done", Summary: "s", PRTitle: "Add b, again", PRBody: "body"})
			})
			if err := m.e.publish(bg, core.Action{Do: core.DoPublish, Task: id}); err != nil {
				t.Fatal(err)
			}
			m.want(id, "pr_open: checks")
			if got := m.pr(pr); got.State != forge.Open || got.Title != "Add b, again" || task(m.snap(), id).PR != pr || m.calls("CreatePR") != 1 || m.calls("ReopenPR") != 1 {
				t.Errorf("PR #%d is %s %q, the task has #%d, %d PRs were opened; want the one PR open again with the new title",
					pr, got.State, got.Title, task(m.snap(), id).PR, m.calls("CreatePR"))
			}
			// Closed again by hand, it closes the task again: what saddle knew is not what it goes by now.
			m.run()
			m.f.Close(pr)
			m.read()
			m.want(id, "closed: pr_closed")
		})
	}
}

// A killed task's running turn is stopped: nothing runs for a task that is
// closed, and then its worktree goes.
func TestAKilledTasksTurnIsStopped(t *testing.T) {
	w := newWorld(t)
	id := w.spawn("Hang", fake.Hangs())
	w.start(w.o)
	w.until("the turn's CLI is running", func(snap store.Snapshot) bool {
		return len(snap.Running) == 1 && snap.Running[0].PID > 0 && task(snap, id).Session != ""
	})
	dir := task(w.snap(), id).Worktree
	w.tx(func(x *store.Tx) error {
		_, _, err := x.Transition(id, core.Event{Kind: core.Kill})
		return err
	})
	w.until("the turn has stopped", func(snap store.Snapshot) bool { return len(snap.Running) == 0 })
	if a := w.attempt(1); a.Outcome != "interrupted" {
		t.Errorf("the attempt ended %q; want interrupted", a.Outcome)
	}
	w.clock.advance(5 * time.Second) // the cleanup failed while the turn was stopping, and is due again
	w.until("the worktree is gone", func(snap store.Snapshot) bool { return task(snap, id).Worktree == "" })
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the worktree %s is still there: %v", dir, err)
	}
	if got := task(w.snap(), id); got.State != "closed" || got.Reason != "killed" {
		t.Errorf("the task is %s: %s; want closed: killed", got.State, got.Reason)
	}
}

// A worker's finish(no_change) on a task with a PR leaves the PR with its
// task (#1053): the task goes back to pr_open with its worktree, and when the
// PR merges it ends merged, and a task that comes after it is not told it
// closed without merging.
func TestFinishNoChangeOnATaskWithAPRLeavesItWatched(t *testing.T) {
	m := newMerges(t, required(), nil)
	id, pr, wt := m.published("Add b")
	m.run()
	m.event(id, core.Event{Kind: core.Message})
	m.want(id, "working: message")
	m.event(id, core.Event{Kind: core.Finished, Arg: "no_change"})
	m.want(id, "pr_open: checks")
	if _, err := os.Stat(wt.Dir); err != nil {
		t.Errorf("the worktree is gone: %v", err)
	}
	m.f.MergeByHand(pr)
	m.read()
	m.want(id, "merged")
	m.gone(wt)
	var next int64
	m.tx(func(x *store.Tx) error {
		made, err := x.CreateTask(store.Task{Title: "comes after", Provider: "fake", After: []int64{id}})
		next = made.ID
		return err
	})
	m.run()
	if got := m.inbox(next); strings.Contains(got, "closed without merging") {
		t.Errorf("the task that comes after is told %q; want nothing about a close", got)
	}
}
