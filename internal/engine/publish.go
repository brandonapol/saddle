package engine

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/brandonapol/saddle/internal/core"
	"github.com/brandonapol/saddle/internal/forge"
	"github.com/brandonapol/saddle/internal/git"
	"github.com/brandonapol/saddle/internal/rules"
	"github.com/brandonapol/saddle/internal/store"
)

// checkPassed is the setting that lists what passed [repo] check: a hash of
// the command and the tree for each of the last keepPassed, newest last.
const (
	checkPassed = "check.passed"
	keepPassed  = 50
)

// machineKilled matches the output of a check that the machine stopped. Such
// a check says nothing about the branch.
var machineKilled = regexp.MustCompile(`(?i)no space left on device|signal: killed|out of memory|cannot allocate memory`)

// publish is the Publish action, steps 1 to 4 of "Publishing": check,
// rebase, validate, push, open the PR. Asking the forge to merge is merge.go.
//
// A step that fails because of the branch sends the task back to its worker
// with a message and the matching reason, in one transaction, and nothing
// is pushed. Anything else (git, the forge, a check the machine killed) is
// returned, and the action runs again later.
//
// It is safe to run again after being cut short anywhere, because every
// step looks before it acts: a tree that passed the check is not checked
// again, a rebased branch rebases to itself, pushing a pushed branch does
// nothing, and the PR is looked for by its branch before one is opened.
func (e *Engine) publish(ctx context.Context, a core.Action) error {
	if e.o.Forge == nil {
		return errors.New(`publishing needs a forge and [forge] cli is "none": the work is on the task's branch, in its worktree`)
	}
	var t store.Task
	var f store.Finish
	err := e.s.Tx(ctx, func(x *store.Tx) (err error) {
		if t, err = x.Task(a.Task); err == nil {
			f, _, err = x.Finish(a.Task)
		}
		return err
	})
	if err != nil || t.State != string(core.Working) || t.Reason != "publishing" {
		return err
	}
	rs, err := e.rules(ctx)
	if err != nil {
		return err
	}
	repo, w := e.repo(), git.Worktree{Branch: t.Branch, Dir: t.Worktree}
	head, err := repo.Head(ctx, w)
	if err != nil {
		return err
	}
	// The check and the push are of commits, so uncommitted work would be
	// neither checked nor published. It is refused here and not in the
	// finish tool, which runs in a database transaction and calls no git.
	if head.Branch != w.Branch {
		return e.sendBack(ctx, t, "check", fmt.Sprintf("Your worktree has %s checked out, not the task's branch %s. Check out %s with your work on it, then call finish again.", head.Branch, w.Branch, w.Branch))
	}
	if len(head.Dirty) > 0 {
		return e.sendBack(ctx, t, "check", "finish(done) was refused: the worktree has work that is not committed. Commit it, or remove it, then call finish again. `git status --porcelain` says:\n"+strings.Join(head.Dirty, "\n"))
	}
	noChange := func() (bool, error) {
		files, err := repo.ChangedFiles(ctx, w)
		if err != nil || len(files) > 0 {
			return false, err
		}
		return true, e.sendBack(ctx, t, "no_change", "")
	}
	if done, err := noChange(); done || err != nil {
		return err
	}
	red, err := e.check(ctx, w.Dir, head.Tree)
	if err != nil {
		return err
	}
	if red != "" {
		return e.sendBack(ctx, t, "check", fmt.Sprintf("The repo's check, `%s`, failed on your branch, so nothing was pushed. Fix it, commit, and call finish again. Its output ended:\n%s", e.cfg().Repo.Check, red))
	}
	e.step("checked")
	conflicts, err := repo.Rebase(ctx, w)
	if err != nil {
		return err
	}
	base := cmp.Or(repo.Base, "main")
	if len(conflicts) > 0 {
		return e.sendBack(ctx, t, "conflict", fmt.Sprintf("Your branch conflicts with origin/%s, so nothing was pushed. Run `git fetch origin && git rebase origin/%s` in your worktree, resolve the conflicts, and call finish again. The files:\n%s", base, base, strings.Join(conflicts, "\n")))
	}
	e.step("rebased")
	if done, err := noChange(); done || err != nil { // base already has the work
		return err
	}
	if head, err = repo.Head(ctx, w); err != nil {
		return err
	}
	ticket, _ := strconv.ParseInt(t.Ticket, 10, 64)
	if vs := rules.Validate(rs, rules.PR{Title: f.PRTitle, Body: f.PRBody, Commits: head.Commits, Ticket: ticket}); len(vs) > 0 {
		body := "Your PR breaks the repo's rules, so nothing was pushed. Fix each one and call finish again with the corrected pr_title and pr_body:"
		for _, v := range vs {
			body += "\n- " + v.String()
		}
		return e.sendBack(ctx, t, "rules", body)
	}
	if err := repo.Push(ctx, w); err != nil {
		return err
	}
	e.step("pushed")
	n, err := e.openPR(ctx, t, f, base)
	if err != nil {
		return err
	}
	e.step("pr opened")
	defer e.forgeChanged() // the last read has no such PR, or its old head
	return e.s.Tx(ctx, func(x *store.Tx) error {
		_, _, err := x.Transition(t.ID, core.Event{Kind: core.Published, PR: n})
		return stillPublishing(err)
	})
}

// openPR returns the number of the task's PR with the worker's title and
// body on it. An open PR on the branch is the task's, whether or not its
// number reached the task's row: that is what keeps a crash between opening
// the PR and recording it from opening a second one.
func (e *Engine) openPR(ctx context.Context, t store.Task, f store.Finish, base string) (int64, error) {
	prs, err := e.o.Forge.OpenPRs(ctx)
	if err != nil {
		return 0, err
	}
	for _, pr := range prs {
		if pr.Head == t.Branch {
			return pr.Number, e.o.Forge.EditPR(ctx, pr.Number, f.PRTitle, f.PRBody)
		}
	}
	// A task that was closed and retried has its PR closed, and knows: it is
	// opened again. One closed or merged since is the next forge read's to say.
	if snap, err := e.s.Snapshot(ctx, 0); err != nil {
		return 0, err
	} else if t.PR != 0 && prClosed(snap, t.ID) {
		if err := e.o.Forge.ReopenPR(ctx, t.PR); err != nil {
			return 0, err
		}
		return t.PR, e.o.Forge.EditPR(ctx, t.PR, f.PRTitle, f.PRBody)
	}
	if t.PR != 0 {
		return 0, fmt.Errorf("PR #%d of %s is no longer open and a task never gets a second PR: the forge says whether it was merged or closed", t.PR, t.Name())
	}
	return e.o.Forge.CreatePR(ctx, forge.NewPR{Head: t.Branch, Base: base, Title: f.PRTitle, Body: f.PRBody})
}

// sendBack ends publishing without a PR: the task goes to working with the
// reason and its worker gets body as a message, or with no_change it is
// closed. The message needs no dedup key: it is written in the transaction
// that takes the task out of publishing, which happens once per finish.
func (e *Engine) sendBack(ctx context.Context, t store.Task, reason, body string) error {
	return e.s.Tx(ctx, func(x *store.Tx) error {
		_, _, err := x.Transition(t.ID, core.Event{Kind: core.PublishFailed, Arg: reason, FixCap: e.cfg().Merge.FixAttempts})
		if err != nil || body == "" {
			return stillPublishing(err)
		}
		_, err = x.Send(store.Message{To: t.ID, Sender: "saddle", Kind: reason, Body: body})
		return err
	})
}

// stillPublishing drops the error of a task that left publishing while it
// was being published: it was killed, or the forge said its PR had merged.
func stillPublishing(err error) error {
	if _, ok := errors.AsType[*core.IllegalError](err); ok {
		return nil
	}
	return err
}

// check runs [repo] check in the worktree and returns the end of its output
// when it is red, "" when it is green, was green for this tree before, or
// the repo has none. It holds one of the machine's check slots while the
// command runs. A check that did not run to its own end is an error, not a
// red check.
func (e *Engine) check(ctx context.Context, dir, tree string) (red string, err error) {
	command := e.cfg().Repo.Check
	if command == "" {
		return "", nil
	}
	sum := sha256.Sum256([]byte(command + "\x00" + tree))
	key := hex.EncodeToString(sum[:8])
	passed := func(x *store.Tx) ([]string, error) {
		v, _, err := x.Setting(checkPassed)
		return strings.Fields(v.Value), err
	}
	var before []string
	if err := e.s.Tx(ctx, func(x *store.Tx) (err error) { before, err = passed(x); return err }); err != nil || slices.Contains(before, key) {
		return "", err
	}
	release, err := store.CheckSlot(ctx, e.o.CheckSlots, e.cfg().Limits.Checks)
	if err != nil {
		return "", err
	}
	defer release()
	cmd := exec.CommandContext(ctx, "sh", "-c", command)
	cmd.Dir, cmd.WaitDelay = dir, 5*time.Second
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // so that a cancelled check takes its children with it
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	out, err := cmd.CombinedOutput()
	end := strings.TrimSpace(string(out[max(0, len(out)-4000):]))
	exit, _ := errors.AsType[*exec.ExitError](err)
	switch {
	case err == nil:
		return "", e.s.Tx(ctx, func(x *store.Tx) error {
			now, err := passed(x)
			if err != nil {
				return err
			}
			now = append(now, key)
			return x.Set(checkPassed, strings.Join(now[max(0, len(now)-keepPassed):], " "), "engine")
		})
	case ctx.Err() != nil:
		return "", ctx.Err()
	case exit == nil || !exit.Exited() || exit.ExitCode() == 128+int(syscall.SIGKILL) || machineKilled.MatchString(end):
		return "", fmt.Errorf("the check `%s` did not run to its end (%w), which says nothing about the branch: %s", command, err, end)
	}
	return strings.TrimSpace(err.Error() + "\n" + end), nil
}

// rules reads the repo's rules: again from the forge the first time this
// engine asks, from the settings cache after that. While the forge does not
// answer, the cache serves: the rules_cached setting says why, and each call
// asks the forge again until it has answered once.
func (e *Engine) rules(ctx context.Context) (rules.Rules, error) {
	c := e.cfg()
	e.mu.Lock()
	reload := !e.rulesRead
	e.mu.Unlock()
	current := func(reload bool) (rules.Rules, error) {
		return rules.Current(ctx, e.s, e.repo().Dir, e.o.Forge, rules.Config{Attribution: c.Repo.Attribution,
			CommitConvention: c.Repo.CommitConvention, TitleConvention: c.Repo.TitleConvention, MergeMethod: forge.Method(c.Merge.Method)}, reload)
	}
	rs, err := current(reload)
	if !reload {
		return rs, err
	}
	why := ""
	if cached, cerr := current(false); err != nil && cerr == nil {
		rs, why, err = cached, err.Error(), nil
	}
	e.mu.Lock()
	e.rulesRead = e.rulesRead || (err == nil && why == "")
	e.mu.Unlock()
	if err != nil {
		return rs, err
	}
	return rs, e.s.Tx(ctx, func(x *store.Tx) error {
		if v, _, err := x.Setting(store.RulesCached); err != nil || v.Value == why {
			return err
		}
		return x.Set(store.RulesCached, why, "engine")
	})
}

// sendRules puts the rules section of a worker's brief in its inbox: the
// repo's rules for its PR and the ticket it must close. The dedup key makes
// it once per task and provider, so it reaches the first turn, after the
// task's prompt, and again the first turn of a provider that takes over.
// The rest of the brief is #978's.
func sendRules(x *store.Tx, t store.Task, rs rules.Rules) error {
	body := core.WorkerTurns + rules.Brief(rs)
	if n, _ := strconv.ParseInt(t.Ticket, 10, 64); n > 0 {
		body += fmt.Sprintf("\nYour task does ticket #%d: the PR body says `Closes #%d`.\n", n, n)
	}
	_, err := x.Send(store.Message{To: t.ID, Sender: "saddle", Kind: "rules", Dedup: "rules:" + t.Provider, Body: body})
	return err
}
