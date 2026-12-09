package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/brandonapol/saddle/internal/core"
	"github.com/brandonapol/saddle/internal/driver"
	"github.com/brandonapol/saddle/internal/git"
	"github.com/brandonapol/saddle/internal/rules"
	"github.com/brandonapol/saddle/internal/store"
	"github.com/brandonapol/saddle/internal/turn"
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
	core.DoSetReason:        {(*Engine).setReason, time.Minute},
	core.DoProvidersOut:     {(*Engine).providersOut, time.Minute},
	core.DoDeliver:          {(*Engine).deliver, time.Minute},
	core.DoInterrupt:        {(*Engine).interrupt, time.Minute},
	core.DoNotifyOwner:      {(*Engine).notifyOwner, time.Minute},
	core.DoTriage:           {(*Engine).triage, time.Minute},
	core.DoObservePR:        {(*Engine).observePR, 5 * time.Minute},
	core.DoRequestMerge:     {(*Engine).askForge, time.Minute},
	core.DoCancelMerge:      {(*Engine).askForge, time.Minute},
	core.DoUpdateBranch:     {(*Engine).askForge, time.Minute},
	core.DoRetryFix:         {(*Engine).retryFix, time.Minute},
	core.DoUnlabel:          {(*Engine).retryFix, time.Minute},
	core.DoCleanUp:          {(*Engine).cleanUp, 5 * time.Minute},
	core.DoFireLoop:         {(*Engine).fireLoop, time.Minute},
	doObserveForge:          {(*Engine).observeForge, time.Minute},
	core.DoAutopilot:        {(*Engine).autopilot, time.Minute},
	core.DoWakeOrchestrator: {(*Engine).wakeOrchestrator, time.Minute},
	doSyncTickets:           {(*Engine).syncTickets, 5 * time.Minute},
}

// step marks a point between two steps of an action, where a test kills the
// engine.
func (e *Engine) step(name string) {
	if e.o.Step != nil {
		e.o.Step(name)
	}
}

// startTurn gives a ready task its slot and starts one turn for a working
// task, on the provider core.Route chooses. A task no provider can take gets
// no slot, and gives back the one it has. One routed away from its last
// turn's provider keeps its worktree and starts a new session with its brief.
// What makes it safe to repeat: the slot is a transition, legal once;
// the attempt row is made only when the task has none without an outcome, in
// the transaction that marks its messages delivered; and a wrapper is
// started only for an attempt whose log shows none ever ran, under the log's
// lock, which Spawn hands to the wrapper.
func (e *Engine) startTurn(ctx context.Context, a core.Action) error {
	var attempt int64
	var role, worktree, provider string // of the turn to start, for its flags
	var rs rules.Rules
	var t store.Task
	snap, err := e.s.Snapshot(ctx, 0)
	if err != nil {
		return err
	}
	if e.o.Forge != nil { // without a forge there is no PR to have rules
		if rs, err = e.rules(ctx); err != nil {
			return err
		}
	}
	// A task with a PR takes its turn on what origin has: the forge may have
	// rebased the branch (UpdateBranch), or someone rewritten it, since the
	// worktree last saw it. It is done before the attempt is recorded, so that
	// a failure leaves no attempt without a wrapper. A worktree with work of
	// its own is left as it is, and the worker is told.
	var diverged *git.Divergence
	for _, lt := range snap.Live {
		if lt.ID == a.Task && lt.PR != 0 && lt.Worktree != "" && lt.Role != core.Orchestrator &&
			(lt.State == string(core.Working) || lt.State == string(core.Ready) || core.WaitsForFix(core.Task{State: core.State(lt.State), Reason: lt.Reason})) {
			if diverged, err = e.repo().Adopt(ctx, git.Worktree{Branch: lt.Branch, Dir: lt.Worktree}); err != nil {
				return err
			}
		}
	}
	obs, err := e.observed(ctx, snap, time.UnixMilli(snap.At)) // read here, not in the transaction: it takes the log lock
	if err != nil {
		return err
	}
	err = e.s.Tx(ctx, func(x *store.Tx) error {
		var err error
		t, err = x.Task(a.Task)
		ready := t.State == string(core.Ready)
		fix := core.WaitsForFix(core.Task{State: core.State(t.State), Reason: t.Reason}) // a PR's fix, given its slot now (#1055)
		if err != nil || (!ready && !fix && (t.State != string(core.Working) || t.Reason == "publishing")) {
			return err // it moved on since the plan
		}
		if _, attached, err := x.Attached(a.Task); err != nil || attached {
			return err // a human attached since the plan: the turn waits
		}
		role, worktree = t.Role, t.Worktree
		var model, why string
		provider, model, why = core.Route(e.routeTask(snap, t), e.providers(snap), e.routes(), x.Now())
		switch {
		case provider == "" && ready && (t.Reason == "no_provider" || t.Held):
			return errors.New(why) // the plan saw a provider this read does not
		case provider == "" && ready:
			_, _, err = x.Transition(a.Task, core.Event{Kind: core.Waiting, Arg: "no_provider"})
			return err
		case provider == "" && fix: // it waits on in pr_open, and the plan sees no provider either
			return nil
		case provider == "": // the transition a turn that met its quota makes: it gives the slot back
			_, _, err = x.Transition(a.Task, core.Event{Kind: core.TurnEnded, Arg: "quota"})
			return errors.Join(err, x.AddEvent(a.Task, "no_provider", why))
		case (fix || ready) && role != core.Orchestrator:
			// The plan may be from before another start took the last slot: a
			// start still in flight looked like a task waiting for one (#1055).
			setting, _, err := x.Setting(store.Workers)
			if err != nil {
				return err
			}
			if n, err := x.Working(); err != nil || n >= e.slots(setting.Value) {
				return err // it waits, and the next plan, made after that start, says for what
			}
		}
		if fix || ready {
			if t, _, err = x.Transition(a.Task, core.Event{Kind: core.SlotGranted}); err != nil {
				return err
			}
		}
		if ready {
			for _, id := range t.After { // one still live would have kept it ready
				if dep, _ := x.Task(id); dep.State == string(core.Closed) {
					body := fmt.Sprintf("%s (%s), which this task comes after, was closed without merging: its changes are not on the base branch.", dep.Name(), dep.Title)
					if _, err := x.Send(store.Message{To: t.ID, Sender: "saddle", Dedup: "after:" + dep.Name(), Body: body}); err != nil {
						return err
					}
				}
			}
		}
		running, err := x.Running()
		if err != nil {
			return err
		}
		for _, r := range running {
			if r.Task == a.Task {
				attempt, provider = r.ID, r.Provider
				return nil
			}
		}
		if t.Role != core.Orchestrator && t.Worktree == "" {
			return nil // CreateWorktree comes first
		}
		note, prompt, orchestrator := "", t.Prompt, t.Role == core.Orchestrator
		if orchestrator { // its brief is this build's, and its digest says where things stand
			prompt = e.orchestratorBrief(rs)
		}
		if t.Provider != "" && t.Provider != provider {
			t.Session = "" // the session was the other provider's: this turn gets the brief again
			if !orchestrator {
				note = fmt.Sprintf("You are taking over this task's branch from %s, which is out. The work so far is in this worktree: read `git log` and `git status` before you go on.", t.Provider)
			}
		} else if t.Reason == "new" && t.Session != "" && !orchestrator { // a woken orchestrator has its messages
			note = "Carry on with this task from where your last turn stopped."
		}
		if note != "" {
			_, err = x.Send(store.Message{To: t.ID, Sender: "saddle", Body: note})
		} else {
			err = freshSession(x, &t)
		}
		if err == nil && diverged != nil {
			body := fmt.Sprintf("The branch %s on origin was rewritten by someone else: it is now at %s, and this worktree is at %s, with commits or changes origin does not have. Saddle changed nothing here. Bring the two together (for example `git fetch origin && git rebase origin/%s`, or merge it), keep what both sides meant, and finish.",
				t.Branch, diverged.Remote, diverged.Local, t.Branch)
			_, err = x.Send(store.Message{To: t.ID, Sender: "saddle", Dedup: "diverged:" + diverged.Remote + ":" + diverged.Local, Body: body})
		}
		if err == nil && (t.Provider != provider || t.Model != model || t.Why != why || t.Prompt != prompt) {
			t.Provider, t.Model, t.Why, t.Prompt = provider, model, why, prompt
			err = x.PutTask(t, "routed", why)
		}
		if err != nil {
			return err
		}
		if orchestrator { // before the attempt is recorded: it says what changed since the last one
			if err := e.sendDigest(x, t.ID, obs, snap); err != nil {
				return err
			}
		}
		if attempt, err = x.StartAttempt(store.Attempt{Task: a.Task, Provider: provider, Model: model}); err != nil {
			return err
		}
		if err := brief(x, t, note == "" && !orchestrator); err != nil {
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
	flags, err := e.turnFlags(ctx, role, provider, worktree)
	if err != nil {
		return err
	}
	_, err = turn.Spawn(e.o.Exe, e.o.StateDir, a.Task, attempt, flags...)
	e.step("turn started")
	if err == nil && e.spawned[attempt] {
		// So that a wrapper that cannot even write to its log backs off.
		err = fmt.Errorf("the wrapper of attempt %d exited without a word; it was started again", attempt)
	}
	e.spawned[attempt] = true
	return err
}

// providers is what core.Route reads of each configured provider: its
// config, its row in the providers table and the turns running on it.
func (e *Engine) providers(snap store.Snapshot) []core.Provider {
	var out []core.Provider
	for _, name := range slices.Sorted(maps.Keys(e.cfg().Providers)) {
		c := e.cfg().Providers[name]
		p := core.Provider{Name: name, Capabilities: c.Capabilities, Verified: c.Verified}
		for _, row := range snap.Providers {
			if row.Name == name {
				p.Out, p.OutUntil = !row.Available, row.OutUntil
			}
		}
		for _, a := range snap.Running {
			if a.Provider == name {
				p.Turns++
			}
		}
		e.mu.Lock()
		if slices.Contains(e.over, name) { // past [budget] share: no turn starts on it, as if it were out
			p.Out, p.OutUntil = true, 0
		}
		e.mu.Unlock()
		out = append(out, p)
	}
	return out
}

// routes is [route], and the orchestrator's own list: [orchestrator] provider
// and model, then the standard list, or every provider when there is none.
func (e *Engine) routes() core.Routes {
	cfg := e.cfg()
	r := cfg.Route
	routes := core.Routes{"hard": r.Hard, "standard": r.Standard, "mechanical": r.Mechanical}
	if o := cfg.Orchestrator; o.Provider != "" {
		rest := r.Standard
		if len(rest) == 0 {
			rest = slices.Sorted(maps.Keys(cfg.Providers))
		}
		routes[core.Orchestrator] = append([]string{strings.TrimSuffix(o.Provider+":"+o.Model, ":")}, rest...)
	}
	return routes
}

// routeTask is what the router reads of a task. The orchestrator is routed
// afresh each turn down its own list: it is disposable, so it follows the config.
func (e *Engine) routeTask(snap store.Snapshot, t store.Task) core.RouteTask {
	if t.Role == core.Orchestrator && e.cfg().Orchestrator.Provider != "" {
		return core.RouteTask{Difficulty: core.Orchestrator}
	}
	return core.RouteTask{Difficulty: t.Difficulty, Needs: snap.Needs[t.Ticket], Provider: t.Provider, Model: t.Model, Why: t.Why}
}

// setReason stores why the scheduler left a ready task where it is.
func (e *Engine) setReason(ctx context.Context, a core.Action) error {
	return e.s.Tx(ctx, func(x *store.Tx) error {
		t, err := x.Task(a.Task)
		if err != nil || t.State != string(core.Ready) || t.Reason == a.Arg {
			return err
		}
		_, _, err = x.Transition(a.Task, core.Event{Kind: core.Waiting, Arg: a.Arg})
		return err
	})
}

// providersOut records that every provider is out and when the first
// returns, once per reset time: status and the TUI tell the owner from it.
func (e *Engine) providersOut(ctx context.Context, a core.Action) error {
	return e.s.Tx(ctx, func(x *store.Tx) error { return x.Set(store.ProvidersOut, a.Arg, "engine") })
}

// turnFlags is what the engine tells each turn's wrapper, as flags of
// `saddle turn`. It is the one place a turn's command is shaped by the
// engine: [turn] idle_timeout and grace, what the provider's driver says the
// task's role may do (Permit, which is given where the worktree's commits are
// written), last [providers.<name>] args, and the environment in which a
// push fails (git.NoPush): the engine's own push runs outside any turn. A
// provider with no driver gets none: its wrapper ends the turn saying so.
func (e *Engine) turnFlags(ctx context.Context, role, provider, worktree string) (flags []string, err error) {
	cfg := e.cfg()
	if t := cfg.Turn; t.IdleTimeout > 0 && t.Grace > 0 {
		flags = []string{"-idle=" + t.IdleTimeout.String(), "-grace=" + t.Grace.String()}
	}
	d, ok := driver.ByName(provider)
	if !ok {
		return flags, nil
	}
	// The rule is saddle's config alone, so a turn does not wait on the forge
	// for it; with no forge ([forge] cli = "none") it is the same.
	attribution, err := rules.AttributionFor(cfg.Repo.Attribution)
	if err != nil {
		return nil, err
	}
	flags = append(flags, "-attribution="+attribution)
	var gitDirs []string
	if worktree != "" { // the orchestrator has none, and commits nothing
		if gitDirs, err = e.repo().CommitDirs(ctx, worktree); err != nil {
			return nil, err
		}
	}
	env, err := e.repo().NoPush(ctx)
	if err != nil {
		return nil, err
	}
	allow, deny, args := d.Permit(role, gitDirs)
	for _, list := range []struct {
		flag   string
		values []string
	}{{"-arg=", slices.Concat(args, cfg.Providers[provider].Args)}, {"-allow=", allow}, {"-deny=", deny}, {"-env=", env}} {
		for _, v := range list.values {
			flags = append(flags, list.flag+v)
		}
	}
	return flags, nil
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
	w, err := e.repo().Create(ctx, t.ID, t.Title)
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

// forgeRead is the action that reads the forge, due once per forge
// interval: four times longer when no task is live or the forge's rate
// limit is low, and later still while a failed read backs off.
func (e *Engine) forgeRead(o core.Observation) core.Action {
	every := e.cfg().Forge.Interval
	if len(o.Tasks) == 0 || e.o.Forge.Rate().Low() {
		every *= 4
	}
	a := core.Action{Do: doObserveForge, Inputs: e.config}
	e.mu.Lock()
	a.After = max(e.read.At+every.Milliseconds(), o.NotBefore(a))
	e.mu.Unlock()
	return a
}
