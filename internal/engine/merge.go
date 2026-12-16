package engine

import (
	"context"
	"fmt"
	"slices"

	"github.com/brandonapol/saddle/internal/core"
	"github.com/brandonapol/saddle/internal/forge"
	"github.com/brandonapol/saddle/internal/git"
	"github.com/brandonapol/saddle/internal/rules"
	"github.com/brandonapol/saddle/internal/store"
)

// forgeChanged forgets the last forge read, because saddle just changed
// what it says: a PR was opened, or the forge was asked something about one.
// The forge is read again at once, and Plan leaves PRs alone until then, so
// nothing is decided from what saddle expects the forge to say.
func (e *Engine) forgeChanged() {
	e.mu.Lock()
	e.read.At, e.changes = 0, e.changes+1
	e.mu.Unlock()
}

// observeForge reads every open PR on saddle's branches in one request, and
// with any open, base's checks and the files each branch changed (from git,
// with no network). The result is kept in memory only: the forge owns these
// facts, and a new engine reads them again.
//
// Which checks count is [ci] required: its names, else the checks the forge
// requires, else, where it requires none, all of them (#996).
func (e *Engine) observeForge(ctx context.Context, _ core.Action) error {
	e.mu.Lock()
	changes := e.changes
	e.mu.Unlock()
	prs, err := e.o.Forge.OpenPRs(ctx)
	if err != nil {
		return err
	}
	read := core.ForgeRead{At: e.o.Clock.Now().UnixMilli()}
	if len(prs) > 0 {
		rs, err := e.rules(ctx)
		if err != nil {
			return err
		}
		ci, set := e.cfg().CI.Required, rs.Repo
		names := ci.Names
		if len(names) == 0 {
			names = set.RequiredChecks
		}
		all := len(names) == 0 && !ci.Forge
		read.Direct = len(set.RequiredChecks) == 0 && !set.MergeQueue && !ci.Forge
		read.Serial = set.UpToDate && !set.MergeQueue
		base, err := e.o.Forge.BaseChecks(ctx)
		if err != nil {
			return err
		}
		state, _ := forge.Counted(base, names, all)
		read.BaseRed = state == forge.Failed
		if err := e.display(ctx, prs, state); err != nil {
			return err
		}
		for _, pr := range prs {
			state, failed := forge.Counted(pr.Checks, names, all)
			if len(pr.QueueFailed) > 0 { // the queue's answer is the newer one, and the head's checks did not see it coming
				state, failed = forge.Failed, nil
				for _, c := range pr.QueueFailed {
					failed = append(failed, c.Name)
				}
			}
			files, _ := e.repo().ChangedFiles(ctx, git.Worktree{Branch: pr.Head}) // none for a branch this checkout lacks
			read.PRs = append(read.PRs, core.ObservedPR{Number: pr.Number, Branch: pr.Head, HeadSHA: pr.HeadSHA,
				Checks: string(state), Failed: failed, Rejected: len(pr.QueueFailed) > 0, Conflicting: pr.Mergeable == forge.Conflicting, Behind: pr.Behind,
				Review:    pr.Draft || pr.Review == forge.ReviewRequired || pr.Review == forge.ChangesRequested,
				AutoMerge: pr.AutoMerge, InQueue: pr.InQueue, Files: files, NeedsHuman: slices.Contains(pr.Labels, core.NeedsHuman)})
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.changes == changes { // else it may be from before the change: read again
		e.read = read
	}
	return nil
}

// planned reads the task an action is for, and its PR as the forge last
// reported it. open is false when the task is no longer pr_open with that
// PR open: it moved on since the plan, and the action has nothing to do.
func (e *Engine) planned(ctx context.Context, a core.Action) (t store.Task, pr core.ObservedPR, open bool, err error) {
	err = e.s.Tx(ctx, func(x *store.Tx) (err error) {
		t, err = x.Task(a.Task)
		return err
	})
	e.mu.Lock()
	defer e.mu.Unlock()
	i := slices.IndexFunc(e.read.PRs, func(p core.ObservedPR) bool { return p.Number == t.PR })
	if err != nil || i < 0 || t.State != string(core.PROpen) {
		return t, pr, false, err
	}
	return t, e.read.PRs[i], true, nil
}

// askForge is RequestMerge, CancelMerge and UpdateBranch: one request to the
// forge about the task's PR. Each is safe to repeat, because the forge
// already is where a second request would put it: auto-merge is on or off,
// the branch is up to date, and a merge names the head it is for. Whatever
// the forge answers, it is read again before anything more is decided.
func (e *Engine) askForge(ctx context.Context, a core.Action) error {
	t, pr, open, err := e.planned(ctx, a)
	if !open || (a.Do == core.DoRequestMerge && t.Held) {
		return err
	}
	defer e.forgeChanged()
	switch a.Do {
	case core.DoCancelMerge:
		return e.o.Forge.DisableAutoMerge(ctx, pr.Number)
	case core.DoUpdateBranch:
		return e.o.Forge.UpdateBranch(ctx, pr.Number, true)
	}
	rs, err := e.rules(ctx)
	if err != nil {
		return err
	}
	if a.Arg == "now" {
		return e.o.Forge.Merge(ctx, pr.Number, pr.HeadSHA, rules.MergeMethod(rs))
	}
	return e.o.Forge.EnableAutoMerge(ctx, pr.Number, pr.HeadSHA, rules.MergeMethod(rs))
}

// observePR applies what the forge says about a task's PR as one
// pr_observed event. A PR that left the open ones is read by itself to learn
// which way it went. A merged task's worktree and local branch are removed
// before the task is marked merged, so an engine that dies in between finds
// the task still live and finishes; the forge closes the ticket's issue and
// tickets.Sync closes it if the forge did not.
//
// A red or conflicting PR goes back to its task with the message fix wrote,
// in the transaction that moves it: the event is legal once, so the message
// is sent once.
func (e *Engine) observePR(ctx context.Context, a core.Action) error {
	t, pr, _, err := e.planned(ctx, a)
	if err != nil || t.PR == 0 {
		return err
	}
	arg := a.Arg
	if arg == "" {
		now, err := e.o.Forge.PR(ctx, t.PR)
		if err != nil {
			return err
		}
		switch now.State {
		case forge.Open:
			return fmt.Errorf("PR #%d is open, and was not among the open PRs just read", t.PR)
		case forge.Closed:
			arg = "closed"
		default:
			arg = "merged"
			if err := e.repo().Remove(ctx, git.Worktree{Branch: t.Branch, Dir: t.Worktree}); t.Branch != "" && err != nil {
				return err
			}
			e.step("worktree removed")
		}
	}
	var msg store.Message
	if arg == "red" || arg == "conflicting" {
		if msg, err = e.fix(ctx, t, pr, arg); err != nil || msg.Body == "" {
			return err
		}
	}
	return e.s.Tx(ctx, func(x *store.Tx) error {
		after, _, err := x.Transition(t.ID, core.Event{Kind: core.PRObserved, Arg: arg, FixCap: e.cfg().Merge.FixAttempts})
		if err == nil && arg == "closed" { // what a retry of the task goes by
			err = x.PutPR(store.PR{Task: t.ID, Number: t.PR, State: string(forge.Closed)})
		}
		fix := core.WaitsForFix(core.Task{State: core.State(after.State), Reason: after.Reason}) // the message waits with it for its slot
		if err != nil || (after.State != string(core.Working) && !fix) {
			return stillPublishing(err) // it moved on, or it is merged, closed, waiting, or gave up
		}
		msg.To, msg.Sender = t.ID, "saddle"
		_, err = x.Send(msg)
		return err
	})
}

// baseChecks is the setting the TUI's header reads: "green", "red" or
// "pending", the checks that count on base's head.
const baseChecks = "base.checks"

// display writes what the screens show of a forge read: each task's PR in
// the prs table and base's checks in settings. Nothing is decided from
// either: every decision reads the forge again.
func (e *Engine) display(ctx context.Context, prs []forge.PR, base forge.CheckState) error {
	word := map[forge.CheckState]string{forge.Passed: "pass", forge.Skipped: "pass", forge.Failed: "fail", forge.Pending: "pending"}
	snap, err := e.s.Snapshot(ctx, 0)
	if err != nil {
		return err
	}
	return e.s.Tx(ctx, func(x *store.Tx) error {
		for _, t := range snap.Live {
			i := slices.IndexFunc(prs, func(pr forge.PR) bool { return pr.Number == t.PR })
			if i < 0 {
				continue
			}
			row := store.PR{Task: t.ID, Number: t.PR, HeadSHA: prs[i].HeadSHA, State: string(prs[i].State),
				Mergeable: string(prs[i].Mergeable), Review: string(prs[i].Review)}
			for _, c := range prs[i].Checks {
				row.Checks = append(row.Checks, store.Check{Name: c.Name, State: word[c.State]})
			}
			if err := x.PutPR(row); err != nil {
				return err
			}
		}
		now := map[forge.CheckState]string{forge.Passed: "green", forge.Failed: "red"}[base]
		if now == "" {
			now = "pending"
		}
		if snap.Settings[baseChecks].Value == now {
			return nil
		}
		return x.Set(baseChecks, now, "engine")
	})
}
