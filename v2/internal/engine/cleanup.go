package engine

import (
	"context"
	"fmt"
	"slices"
	"syscall"

	"github.com/brandonapol/saddle/v2/internal/core"
	"github.com/brandonapol/saddle/v2/internal/forge"
	"github.com/brandonapol/saddle/v2/internal/git"
	"github.com/brandonapol/saddle/v2/internal/store"
	"github.com/brandonapol/saddle/v2/internal/turn"
)

// prClosed reports whether saddle recorded that a task's PR is closed.
func prClosed(snap store.Snapshot, task int64) bool {
	return slices.ContainsFunc(snap.PRs, func(p store.PR) bool { return p.Task == task && p.State == string(forge.Closed) })
}

// cleanUp finishes a task that ended (#1029). Its running turn is told to
// stop; the action fails until it has, so the rest waits for it. For a
// closed task, a killed one's PR is then closed on the forge with one
// comment, the worktree and the local branch are removed, and the row's
// worktree is cleared, which is what stops the action being planned. The
// branch on origin stays: a retry makes the worktree again from it.
//
// It is planned from stored state, so a new engine finishes it, and every
// step looks before it acts: a PR that is closed gets no second comment,
// and removing what is gone succeeds.
func (e *Engine) cleanUp(ctx context.Context, a core.Action) error {
	var t store.Task
	var turns []store.Attempt
	err := e.s.Tx(ctx, func(x *store.Tx) (err error) {
		if t, err = x.Task(a.Task); err == nil {
			turns, err = x.Running()
		}
		return err
	})
	if err != nil || (t.State != string(core.Closed) && t.State != string(core.Merged)) {
		return err // it was retried since the plan
	}
	for _, r := range turns {
		e.logMu.Lock()
		alive, _ := probe(turn.LogPath(e.o.StateDir, r.Task, r.ID))
		if alive = alive && r.Task == t.ID; alive && r.PID > 0 {
			_ = syscall.Kill(r.PID, syscall.SIGTERM)
		}
		e.logMu.Unlock()
		if alive {
			return fmt.Errorf("the turn of attempt %d is stopping", r.ID)
		}
	}
	if t.State != string(core.Closed) || t.Worktree == "" {
		return nil
	}
	closed := false
	if t.Reason == "killed" && t.PR != 0 && e.o.Forge != nil {
		pr, err := e.o.Forge.PR(ctx, t.PR)
		if err != nil {
			return err
		}
		if closed = pr.State != forge.Merged; pr.State == forge.Open {
			defer e.forgeChanged()
			// The comment first: an engine that dies between the two says it
			// twice, which is better than a PR closed without a word.
			if err := e.o.Forge.Comment(ctx, t.PR, core.Killed(t.Name())); err != nil {
				return err
			}
			if err := e.o.Forge.ClosePR(ctx, t.PR); err != nil {
				return err
			}
			e.step("pr closed")
		}
	}
	if err := e.repo().Remove(ctx, git.Worktree{Branch: t.Branch, Dir: t.Worktree}); err != nil {
		return err
	}
	e.step("worktree removed")
	return e.s.Tx(ctx, func(x *store.Tx) error {
		if closed {
			if err := x.PutPR(store.PR{Task: t.ID, Number: t.PR, State: string(forge.Closed)}); err != nil {
				return err
			}
		}
		if t, err = x.Task(t.ID); err != nil {
			return err
		}
		t.Worktree = ""
		return x.PutTask(t, "worktree", "")
	})
}
