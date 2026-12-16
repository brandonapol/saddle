package engine

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/brandonapol/saddle/internal/core"
	"github.com/brandonapol/saddle/internal/git"
	"github.com/brandonapol/saddle/internal/rules"
	"github.com/brandonapol/saddle/internal/store"
)

const (
	reran     = "fix.reran" // the setting that lists the "<pr>:<head>" whose flaky checks were rerun, newest last
	keepReran = 50
	logTail   = 4000 // bytes of a failed job's log that a worker is given
)

// fix is what observePR does before a red or conflicting PR goes back to
// its task. It returns the message for the worker, which observePR sends in
// the transaction that moves the task; its dedup key is the cause, so one
// cause is said once. An empty message means the task stays where it is:
// every failed check is in [ci] flaky and was rerun, once per head.
//
// A task that has used up its fixes is about to give up. Its PR gets one
// comment and the needs-human label first, so an engine that dies in
// between labels again and comments no second time.
func (e *Engine) fix(ctx context.Context, t store.Task, pr core.ObservedPR, arg string) (msg store.Message, err error) {
	now, err := e.o.Forge.PR(ctx, pr.Number)
	if err != nil {
		return msg, err
	}
	what := "it conflicts with base"
	if arg == "red" {
		what = "the checks " + strings.Join(pr.Failed, ", ")
		if first, err := e.rerunOnce(ctx, pr); err != nil || first {
			return msg, err
		}
		var checks []core.FailedCheck
		ran := now.Checks
		if pr.Rejected {
			what, ran = "the merge queue's checks "+strings.Join(pr.Failed, ", "), now.QueueFailed
		}
		for _, c := range ran {
			if slices.Contains(pr.Failed, c.Name) {
				log, _ := e.o.Forge.FailedCheckLog(ctx, pr.Number, c.Name, logTail) // none for a check the forge's CI did not run
				checks = append(checks, core.FailedCheck{Name: c.Name, URL: c.URL, Log: log})
			}
		}
		msg = store.Message{Kind: "ci", Dedup: "ci:" + pr.HeadSHA, Body: core.CIMessage(pr.Number, pr.HeadSHA, checks)}
		if pr.Rejected {
			msg.Dedup, msg.Body = "queue:"+pr.HeadSHA, core.QueueMessage(pr.Number, e.cfg().Repo.Base, checks)
		}
	} else {
		// The forge says it conflicts. Which files is git's to say, when this checkout has the branch.
		base, files, _ := e.repo().Conflicts(ctx, git.Worktree{Branch: t.Branch, Dir: t.Worktree})
		msg = store.Message{Kind: "conflict", Body: core.ConflictMessage(pr.Number, e.cfg().Repo.Base, files)}
		if base != "" {
			msg.Dedup = "conflict:" + base
		}
	}
	fixCap := e.cfg().Merge.FixAttempts
	if fixCap <= 0 {
		fixCap = core.DefaultFixCap
	}
	if t.FixAttempts < fixCap {
		return msg, nil
	}
	defer e.forgeChanged()
	if !slices.Contains(now.Labels, core.NeedsHuman) {
		if err := e.o.Forge.Comment(ctx, pr.Number, core.GaveUp(t.Name(), t.FixAttempts, what)); err != nil {
			return msg, err
		}
	}
	return msg, e.o.Forge.AddLabel(ctx, pr.Number, core.NeedsHuman)
}

// rerunOnce reruns the failed checks of a PR when [ci] flaky names every
// one of them and this head's were not rerun before. The head is recorded
// first: a rerun the forge refuses is not tried again, and the failure is
// then the task's. Checks that failed in the merge queue rerun when the PR
// is queued again, so for them the merge is asked for once more.
func (e *Engine) rerunOnce(ctx context.Context, pr core.ObservedPR) (first bool, err error) {
	if !core.Flaky(pr.Failed, e.cfg().CI.Flaky) {
		return false, nil
	}
	key := fmt.Sprintf("%d:%s", pr.Number, pr.HeadSHA)
	err = e.s.Tx(ctx, func(x *store.Tx) error {
		v, _, err := x.Setting(reran)
		keys := strings.Fields(v.Value)
		if first = !slices.Contains(keys, key); err != nil || !first {
			return err
		}
		keys = append(keys, key)
		return x.Set(reran, strings.Join(keys[max(0, len(keys)-keepReran):], " "), "engine")
	})
	if err != nil || !first {
		return false, err
	}
	defer e.forgeChanged()
	if pr.Rejected {
		rs, err := e.rules(ctx)
		if err == nil {
			err = e.o.Forge.EnableAutoMerge(ctx, pr.Number, pr.HeadSHA, rules.MergeMethod(rs))
		}
		return err == nil, nil
	}
	for _, name := range pr.Failed {
		if err := e.o.Forge.RerunCheck(ctx, pr.Number, name); err != nil {
			return false, nil // it cannot be rerun: the task's to fix
		}
	}
	return true, nil
}

// retryFix sends a task that gave up back to work because someone took the
// needs-human label off its PR: the same event as `saddle retry`, legal
// once. unlabel is the other way round: the task was retried, so the label
// goes. Removing a label that is gone succeeds.
func (e *Engine) retryFix(ctx context.Context, a core.Action) error {
	if a.Do == core.DoUnlabel {
		t, _, _, err := e.planned(ctx, a)
		if err != nil || t.PR == 0 {
			return err
		}
		defer e.forgeChanged()
		return e.o.Forge.RemoveLabel(ctx, t.PR, core.NeedsHuman)
	}
	return e.s.Tx(ctx, func(x *store.Tx) error {
		t, err := x.Task(a.Task)
		if err != nil || t.State != string(core.Blocked) || t.Reason != "gave_up" {
			return err
		}
		if _, _, err = x.Transition(a.Task, core.Event{Kind: core.Retry}); err != nil {
			return err
		}
		_, err = x.Send(store.Message{To: t.ID, Sender: "saddle", Kind: "retry",
			Body: fmt.Sprintf("The %s label was taken off your PR #%d: carry on. See what is red or conflicting on it, fix it, and call finish again.", core.NeedsHuman, t.PR)})
		return err
	})
}

// freshSession is for a task with a PR whose last turn crashed while resuming a
// session: the provider may no longer have it. The next turn starts a new
// session in the same worktree, which gets the task's brief again, the
// messages the crashed turn was given (the reason it is working), and a
// pointer to the work so far.
func freshSession(x *store.Tx, t *store.Task) error {
	last, err := x.LastAttempt(t.ID)
	if err != nil || last.Outcome != "crash" || t.Session == "" || t.PR == 0 {
		return err
	}
	msgs, err := x.Delivered(last.ID)
	if err != nil {
		return err
	}
	msgs = append(msgs, store.Message{Body: "Your earlier session could not be resumed, so this is a new one in the same worktree. " +
		"Your brief and the last messages are above. Read `git log` and `git status` for the work so far before you go on."})
	for _, m := range msgs {
		if _, err := x.Send(store.Message{To: t.ID, Sender: cmp.Or(m.Sender, "saddle"), Kind: m.Kind, Body: m.Body}); err != nil {
			return err
		}
	}
	t.Session = ""
	return x.PutTask(*t, "session", "")
}
