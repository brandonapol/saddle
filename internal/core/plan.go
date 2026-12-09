package core

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
)

// Do names what an action does. The set is closed: the engine has exactly
// one apply function for each, and a test fails when one is missing.
type Do string

// The actions. The ones that keep PRs moving are in merge.go and the modes'
// are in modes.go. Later tickets add RemoveWorktree, Label and FireLoop here
// and plan them in Plan.
const (
	DoStartTurn        Do = "start_turn"         // give a ready task its slot; start, or start again, a turn's wrapper
	DoCloseDeadAttempt Do = "close_dead_attempt" // end an attempt whose wrapper died
	DoCreateWorktree   Do = "create_worktree"    // make the task's branch and worktree, and store them on its row
	DoPublish          Do = "publish"            // check, rebase, validate, push, open the PR
	DoSetReason        Do = "set_reason"         // store why a ready task is not starting; Arg is the reason
	DoProvidersOut     Do = "providers_out"      // record, once, that every provider is out; Arg is the first reset
)

// Dos is every action Plan may return.
var Dos = []Do{DoStartTurn, DoCloseDeadAttempt, DoCreateWorktree, DoPublish, DoSetReason, DoProvidersOut,
	DoDeliver, DoInterrupt, DoNotifyOwner, DoObservePR, DoRequestMerge, DoCancelMerge, DoUpdateBranch,
	DoRetryFix, DoUnlabel, DoCleanUp, DoAutopilot, DoWakeOrchestrator, DoFireLoop, DoTriage}

// GivesUp reports whether a task whose action keeps failing is blocked
// rather than retried for ever. The actions that wait on the forge or the
// network are not in it: an outage ends, and would block every task.
func GivesUp(d Do) bool {
	return d == DoStartTurn || d == DoCreateWorktree || d == DoPublish
}

// Action is one thing the engine must do. It is data: Plan returns the same
// action for as long as the stored state still calls for it, so applying
// one twice, or after a restart, must be harmless.
type Action struct {
	Do      Do
	Task    int64 // the task it is for; 0 when it is for none
	Attempt int64 // the attempt to close, or the attempt whose wrapper never started
	Arg     string
	// Inputs is what the action was planned from. A failed action's retry
	// backs off only while its inputs stay the same.
	Inputs string
	// After is when a retry of this action is due, in Unix milliseconds. An
	// action is applied once After is not later than the observation's Now.
	After int64
}

// Key names the action in the retries table: one row per action and task.
func (a Action) Key() string {
	if a.Task == 0 {
		return string(a.Do)
	}
	return fmt.Sprintf("%s:t%d", a.Do, a.Task)
}

// Hash is the hash of the action's inputs, as the retries table stores it.
func (a Action) Hash() string {
	sum := sha256.Sum256([]byte(a.Inputs))
	return hex.EncodeToString(sum[:8])
}

// Backoff is how long a failed action waits before it is applied again, in
// milliseconds, after it has failed attempts times in a row: one second,
// doubling to five minutes. There is no last attempt.
func Backoff(attempts int) int64 {
	const first, most = 1000, 5 * 60 * 1000
	if attempts > 9 {
		return most
	}
	return min(int64(first)<<max(attempts-1, 0), most)
}

// ObservedTask is a live task as Plan sees it.
type ObservedTask struct {
	Task
	ID       int64
	Title    string
	Since    int64  // when it entered its state and reason
	Worktree string // "" until one was created and stored
	Touches  []string
	After    []int64
	Route    RouteTask

	Pending   int64 // the id of its newest undelivered message; 0 if it has none
	Interrupt bool  // one of them asks for the running turn to be stopped
	Others    bool  // one of them is from someone other than saddle: the owner, the orchestrator, a loop

	Attached bool // a human is attached to its session: no turn starts
	// PRClosed: saddle knows its PR is closed, from when the task was. A task
	// that was retried since publishes to that PR again, which reopens it.
	PRClosed bool
}

// ObservedAttempt is an attempt with no outcome yet.
type ObservedAttempt struct {
	ID, Task int64
	Alive    bool // its wrapper is running
	Started  bool // a wrapper has run for it: one that is not alive died
}

// ObservedRetry is a row of the retries table.
type ObservedRetry struct {
	Key, Hash string
	NextAt    int64
	Attempts  int    // failures in a row with the same inputs
	Since     int64  // when that run began; 0 if not known
	LastError string // the newest failure's error, as it was
}

// Observation is everything Plan decides from: the database, the running
// turns, the forge and the time, as the engine read them for one tick.
type Observation struct {
	Now      int64          // Unix milliseconds: Plan reads no clock
	Slots    int            // how many workers may be working at once: the workers setting, else [limits] workers
	Config   string         // identifies the config: a change resets every backoff
	Tasks    []ObservedTask // live tasks, oldest first
	Closed   []ObservedTask // closed tasks that still have a worktree
	Attempts []ObservedAttempt
	Retries  []ObservedRetry
	// AlertAfter is how long an action may fail before the owner is told, in
	// milliseconds; 0 = never.
	AlertAfter int64
	// What the scheduler routes by, and the reset last recorded for every
	// provider being out.
	Providers []Provider
	Routes    Routes
	OutTold   string

	Questions     []ObservedQuestion // unanswered, oldest first
	EscalateAfter int64              // [questions] escalate_after, in milliseconds
	Notify        bool               // [notify] names a way to tell the owner
	Notified      map[string]bool    // the notices already sent: settings.notified
	Triage        bool               // Jev has a key: it is asked about each worker's question, once

	Forge     ForgeRead // the last read of the forge
	Automerge bool      // the automerge setting: saddle asks the forge to merge
	Modes     Modes     // the mode settings and budgets
	Connected int64     // until when the owner's own session has the orchestrator's inbox: settings.connected

	Loops      []Loop // active, oldest first
	BaseChecks string // the base.checks setting, green, red or pending: the checks on base's head; "" is not known yet
}

// NotBefore is when a's retry is due, or 0 if it is not backing off: it
// never failed, or its inputs changed since it did.
func (o Observation) NotBefore(a Action) int64 {
	for _, r := range o.Retries {
		if r.Key == a.Key() && r.Hash == a.Hash() {
			return r.NextAt
		}
	}
	return 0
}

// wantsTurn reports whether a task's state says a turn should be running.
func wantsTurn(t ObservedTask) bool { return t.State == Working && t.Reason != "publishing" }

// Plan is what is left to do, decided from stored state alone: it remembers
// nothing between calls, so a new engine plans what the last one had not
// finished. It returns at most one action per task. An action still backing
// off is returned with After in the future.
//
// Schedule says which ready tasks start, and which fixes a PR waits for
// (#1055). One that stays ready gets an action only when its stored reason
// is not the scheduler's, so a task that waits is written once and then
// left alone; a fix that waits keeps its reason and gets none.
//
// A task with undelivered messages and no turn gets one (#970): a blocked or
// published task goes back to work, and the orchestrator is woken. That
// turn takes no slot: what the owner or the orchestrator says is not kept
// waiting behind fixes. A PR's fix, which saddle itself sends, waits for one. Messages
// that arrive during its turn are one wake when it ends, and a wake waits
// while the owner's own session is there to take them with wait (#978).
// While pause is on or the time budget has passed no turn is started.
//
// Triage (#992) is advice: a worker's question that has none yet is put to
// Jev when there is a key, and only TriageOwner changes anything.
func Plan(o Observation) []Action {
	var out []Action
	add := func(a Action, inputs ...any) {
		a.Inputs = fmt.Sprint(append([]any{o.Config}, inputs...)...)
		a.After = max(a.After, o.NotBefore(a))
		out = append(out, a)
	}
	tasks := map[int64]ObservedTask{}
	for _, t := range o.Tasks {
		tasks[t.ID] = t
	}
	starts, waits := map[int64]Start{}, false
	for _, s := range Schedule(o.Tasks, o.Slots, o.Providers, o.Routes, o.Now) {
		starts[s.Task] = s
		waits = waits || s.Reason == "no_provider"
	}
	if all, reset := AllOut(o.Providers, o.Now); waits && all && fmt.Sprint(reset) != o.OutTold {
		add(Action{Do: DoProvidersOut, Arg: fmt.Sprint(reset)}, reset)
	}
	has := map[int64]bool{} // tasks with an attempt that has not ended
	for _, a := range o.Attempts {
		has[a.Task] = true
		switch t, live := tasks[a.Task]; {
		case a.Alive && !live: // its task was killed, or its PR merged or was closed under it
			add(Action{Do: DoCleanUp, Task: a.Task}, a.ID)
		case a.Alive && t.Interrupt && !t.Attached: // attach stops the turn itself
			add(Action{Do: DoInterrupt, Task: a.Task, Attempt: a.ID}, a.ID)
		case a.Alive, !a.Started && t.Attached: // an attached task's turn waits
		case !a.Started && wantsTurn(t): // the engine died before it started the wrapper
			add(Action{Do: DoStartTurn, Task: a.Task, Attempt: a.ID}, t.Reason, t.Since)
		default:
			add(Action{Do: DoCloseDeadAttempt, Task: a.Task, Attempt: a.ID}, a.ID)
		}
	}
	for _, t := range o.Closed {
		if !has[t.ID] { // once its turn has stopped and its attempt is closed
			add(Action{Do: DoCleanUp, Task: t.ID}, t.Worktree)
		}
	}
	prs := o.prActions()
	for _, t := range o.Tasks {
		worker := t.Role != Orchestrator
		do, mail := inbox(t)
		switch {
		case has[t.ID]: // nothing more for it until that attempt ends
		case mail && !t.Attached:
			wake := map[bool]int64{true: o.Connected}[do == DoStartTurn] // not while the owner's own session has the inbox
			add(Action{Do: do, Task: t.ID, After: wake}, t.Reason, t.Since)
		case prs[t.ID].Do != "":
			add(prs[t.ID], prs[t.ID].Do, prs[t.ID].Arg, prs[t.ID].Inputs)
		case t.State == Working && t.Reason == "publishing":
			add(Action{Do: DoPublish, Task: t.ID}, t.Since)
		case wantsTurn(t) && worker && t.Worktree == "":
			add(Action{Do: DoCreateWorktree, Task: t.ID}, t.Title)
		case t.Attached: // a human has its session, and its messages wait
		case wantsTurn(t):
			add(Action{Do: DoStartTurn, Task: t.ID}, t.Reason, t.Since)
		case WaitsForFix(t.Task) && starts[t.ID] == Start{Task: t.ID}:
			add(Action{Do: DoStartTurn, Task: t.ID}, t.Reason, t.Since)
		case t.State != Ready:
		case starts[t.ID] == Start{Task: t.ID}:
			add(Action{Do: DoStartTurn, Task: t.ID}, t.Reason, t.Since)
		case starts[t.ID].Reason != "" && starts[t.ID].Reason != t.Reason:
			add(Action{Do: DoSetReason, Task: t.ID, Arg: starts[t.ID].Reason}, starts[t.ID].Reason)
		}
	}
	// Base is green again: the notice that it was red is forgotten, so the next time is told too.
	forget := (o.Notified["base_red"] && o.Forge.At != 0 && !o.Forge.BaseRed) || o.staleBudget()
	if due, next := Unsent(o); o.Notify && (len(due) > 0 || next > 0 || forget) {
		add(Action{Do: DoNotifyOwner}, due)
		if len(due) == 0 { // nothing yet: it is planned so that the engine wakes when something is
			out[len(out)-1].After = next
		}
	}
	for _, q := range o.Questions { // one at a time, on no task's lane: nothing waits for the advice
		if t, live := tasks[q.Task]; o.Triage && q.Triage == "" && live && t.Role != Orchestrator {
			add(Action{Do: DoTriage, Arg: fmt.Sprint(q.ID)}, q.ID)
			break
		}
	}
	if steps, next := Loops(o); len(steps) > 0 {
		add(Action{Do: DoFireLoop}, steps)
	} else if next > 0 { // planned so that the engine wakes when a loop is due
		out = append(out, Action{Do: DoFireLoop, After: next})
	}
	for _, a := range modes(o) {
		add(a, a.Arg)
	}
	if o.Modes.Stopped(o.Now) != "" {
		out = slices.DeleteFunc(out, func(a Action) bool { return a.Do == DoStartTurn })
	}
	return out
}
