package engine

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/brandonapol/saddle/v2/internal/core"
	"github.com/brandonapol/saddle/v2/internal/rules"
	"github.com/brandonapol/saddle/v2/internal/store"
	"github.com/brandonapol/saddle/v2/internal/turn"
)

// applier is how one action is applied. Every function here may be run
// again after it succeeded, or after it was cut short at any point, and must
// then finish what is missing and repeat nothing. Each one either changes
// the stored state its action was planned from or returns an error:
// otherwise Plan would return the same action for ever.
type applier struct {
	fn       func(*Engine, context.Context, core.Action) error
	deadline time.Duration
}

// doObserveForge is the engine's own read of the forge. Plan never returns
// it: it is an action only so that it shares the deadline and the backoff.
const doObserveForge core.Do = "observe_forge"

// appliers has one entry for each of core.Dos. A new action is a constant
// and a case in core.Plan, a function in this package and a row here.
var appliers = map[core.Do]applier{
	core.DoStartTurn:        {(*Engine).startTurn, time.Minute},
	core.DoCloseDeadAttempt: {(*Engine).closeDeadAttempt, time.Minute},
	core.DoCreateWorktree:   {(*Engine).createWorktree, 30 * time.Minute}, // it runs [worktree] setup
	core.DoPublish:          {(*Engine).publish, 30 * time.Minute},
	doObserveForge:          {(*Engine).observeForge, time.Minute},
}

// step marks a point between two steps of an action, where a test kills the
// engine.
func (e *Engine) step(name string) {
	if e.o.step != nil {
		e.o.step(name)
	}
}

// startTurn gives a ready task its slot and starts one turn for a working
// task. What makes it safe to repeat: the slot is a transition, legal once;
// the attempt row is made only when the task has none without an outcome, in
// the transaction that marks its messages delivered; and a wrapper is
// started only for an attempt whose log shows none ever ran, under the log's
// lock, which Spawn hands to the wrapper.
func (e *Engine) startTurn(ctx context.Context, a core.Action) error {
	var attempt int64
	var rs rules.Rules
	var err error
	if e.o.Forge != nil { // without a forge there is no PR to have rules
		if rs, err = e.rules(ctx); err != nil {
			return err
		}
	}
	err = e.s.Tx(ctx, func(x *store.Tx) error {
		t, err := x.Task(a.Task)
		if err != nil {
			return err
		}
		if t.State == string(core.Ready) {
			if t, _, err = x.Transition(a.Task, core.Event{Kind: core.SlotGranted}); err != nil {
				return err
			}
		}
		if t.State != string(core.Working) || t.Reason == "publishing" {
			return nil // it moved on since the plan
		}
		running, err := x.Running()
		if err != nil {
			return err
		}
		for _, r := range running {
			if r.Task == a.Task {
				attempt = r.ID
				return nil
			}
		}
		if t.Role != core.Orchestrator && t.Worktree == "" {
			return nil // CreateWorktree comes first
		}
		provider, model := e.route(t)
		if attempt, err = x.StartAttempt(store.Attempt{Task: a.Task, Provider: provider, Model: model}); err != nil {
			return err
		}
		if e.o.Forge != nil && t.Role != core.Orchestrator {
			if err := sendRules(x, t, rs); err != nil {
				return err
			}
		}
		pending, err := x.Pending(a.Task)
		if err != nil || len(pending) == 0 {
			return err
		}
		return x.Deliver(a.Task, pending[len(pending)-1].ID, attempt)
	})
	if err != nil || attempt == 0 {
		return err
	}
	e.step("attempt recorded")
	e.logMu.Lock()
	defer e.logMu.Unlock()
	if alive, started := probe(turn.LogPath(e.o.StateDir, a.Task, attempt)); alive || started {
		return nil // a wrapper has it, or had it: CloseDeadAttempt's business
	}
	_, err = turn.Spawn(e.o.Exe, e.o.StateDir, a.Task, attempt, e.turnFlags()...)
	e.step("turn started")
	if err == nil && e.spawned[attempt] {
		// So that a wrapper that cannot even write to its log backs off.
		err = fmt.Errorf("the wrapper of attempt %d exited without a word; it was started again", attempt)
	}
	e.spawned[attempt] = true
	return err
}

// route picks the provider and model of a task's next turn. It stands in
// for core.Route (#971): the task's own choice, else the first entry of
// [route] standard, else claude.
func (e *Engine) route(t store.Task) (provider, model string) {
	if t.Provider != "" {
		return t.Provider, t.Model
	}
	if standard := e.o.Config.Route.Standard; len(standard) > 0 {
		provider, model, _ = strings.Cut(standard[0], ":")
		return provider, model
	}
	return "claude", ""
}

// turnFlags is what the engine tells each turn's wrapper. It is the one
// place a turn's command is shaped by the engine. The wrapper does not yet
// take a turn's extra arguments or its allow and deny lists; when it does,
// they are added here: [providers.<name>] args, --strict-mcp-config for
// claude (#961), --add-dir <the repo's common directory> for codex (#962),
// and "edit and run inside the worktree, never push" (#961).
func (e *Engine) turnFlags() (flags []string) {
	if t := e.o.Config.Turn; t.IdleTimeout > 0 && t.Grace > 0 {
		flags = []string{"-idle=" + t.IdleTimeout.String(), "-grace=" + t.Grace.String()}
	}
	return flags
}

// closeDeadAttempt ends an attempt whose wrapper died. turn.Alive does it:
// under the log's lock it ends the attempt as a crash and applies
// turn_ended in one transaction, once, and kills what is left of the CLI.
func (e *Engine) closeDeadAttempt(ctx context.Context, a core.Action) error {
	e.logMu.Lock()
	defer e.logMu.Unlock()
	_, err := turn.Alive(ctx, e.s, e.o.StateDir, a.Attempt)
	e.step("attempt closed")
	return err
}

// createWorktree makes the task's branch and worktree and stores them on
// its row. Repo.Create finds a worktree it made before, so a crash before
// the row is written makes no second one; once the row has a worktree the
// action is never planned again, so Create runs once per task.
func (e *Engine) createWorktree(ctx context.Context, a core.Action) error {
	var t store.Task
	err := e.s.Tx(ctx, func(x *store.Tx) (err error) {
		t, err = x.Task(a.Task)
		return err
	})
	if err != nil || t.Worktree != "" || t.State != string(core.Working) {
		return err
	}
	w, err := e.o.Repo.Create(ctx, t.ID, t.Title)
	if err != nil {
		return err
	}
	e.step("worktree made")
	err = e.s.Tx(ctx, func(x *store.Tx) error {
		// Stored whatever became of the task meanwhile, so that whoever
		// removes worktrees finds this one.
		if t, err = x.Task(a.Task); err != nil {
			return err
		}
		t.Branch, t.Worktree = w.Branch, w.Dir
		return x.PutTask(t, "worktree", w.Dir)
	})
	e.step("worktree stored")
	return err
}

// observeForge reads every open PR on saddle's branches in one request. The
// result is kept in memory only: the forge owns these facts, and a new
// engine reads them again.
func (e *Engine) observeForge(ctx context.Context, _ core.Action) error {
	prs, err := e.o.Forge.OpenPRs(ctx)
	if err != nil {
		return err
	}
	observed := make([]core.ObservedPR, len(prs))
	for i, pr := range prs {
		observed[i] = core.ObservedPR{Number: pr.Number, Branch: pr.Head, HeadSHA: pr.HeadSHA}
	}
	e.mu.Lock()
	e.prs, e.forgeAt = observed, e.o.Clock.Now().UnixMilli()
	e.mu.Unlock()
	return nil
}

// forgeRead is the action that reads the forge, due once per forge
// interval: four times longer when no task is live or the forge's rate
// limit is low, and later still while a failed read backs off.
func (e *Engine) forgeRead(o core.Observation) core.Action {
	every := e.o.Config.Forge.Interval
	if len(o.Tasks) == 0 || e.o.Forge.Rate().Low() {
		every *= 4
	}
	a := core.Action{Do: doObserveForge, Inputs: e.config}
	e.mu.Lock()
	a.After = max(e.forgeAt+every.Milliseconds(), o.NotBefore(a))
	e.mu.Unlock()
	return a
}
