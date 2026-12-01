package core

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
)

// Do names what an action does. The set is closed: the engine has exactly
// one apply function for each, and a test fails when one is missing.
type Do string

// The actions. Later tickets add RequestMerge, UpdateBranch,
// ApplyPRObservation, RemoveWorktree, Label, NotifyOwner, WakeOrchestrator,
// SyncTickets and FireLoop here and plan them in Plan.
const (
	DoStartTurn        Do = "start_turn"         // give a ready task its slot; start, or start again, a turn's wrapper
	DoCloseDeadAttempt Do = "close_dead_attempt" // end an attempt whose wrapper died
	DoCreateWorktree   Do = "create_worktree"    // make the task's branch and worktree, and store them on its row
	DoPublish          Do = "publish"            // check, rebase, validate, push, open the PR (#972)
)

// Dos is every action Plan may return.
var Dos = []Do{DoStartTurn, DoCloseDeadAttempt, DoCreateWorktree, DoPublish}

// Action is one thing the engine must do. It is data: Plan returns the same
// action for as long as the stored state still calls for it, so applying
// one twice, or after a restart, must be harmless.
type Action struct {
	Do      Do
	Task    int64 // the task it is for; 0 when it is for none
	Attempt int64 // the attempt to close, or the attempt whose wrapper never started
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
}

// ObservedPR is an open PR on one of saddle's branches. Plan does not read
// them yet: #973 does.
type ObservedPR struct {
	Number  int64
	Branch  string
	HeadSHA string
}

// Observation is everything Plan decides from: the database, the running
// turns, the forge and the time, as the engine read them for one tick.
type Observation struct {
	Now      int64          // Unix milliseconds: Plan reads no clock
	Slots    int            // [limits] workers: how many workers may be working at once
	Config   string         // identifies the config: a change resets every backoff
	Tasks    []ObservedTask // live tasks, oldest first
	Attempts []ObservedAttempt
	Retries  []ObservedRetry
	PRs      []ObservedPR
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
// Until the scheduler (#971), a ready worker that is not held starts as soon
// as a slot is free, oldest first. The orchestrator starts only when
// something moved it to working.
func Plan(o Observation) []Action {
	var out []Action
	add := func(a Action, inputs ...any) {
		a.Inputs = fmt.Sprint(append([]any{o.Config}, inputs...)...)
		a.After = o.NotBefore(a)
		out = append(out, a)
	}
	tasks := map[int64]ObservedTask{}
	slots := o.Slots
	for _, t := range o.Tasks {
		tasks[t.ID] = t
		if t.State == Working && t.Role != Orchestrator {
			slots--
		}
	}
	has := map[int64]bool{} // tasks with an attempt that has not ended
	for _, a := range o.Attempts {
		has[a.Task] = true
		switch t := tasks[a.Task]; {
		case a.Alive:
		case !a.Started && wantsTurn(t): // the engine died before it started the wrapper
			add(Action{Do: DoStartTurn, Task: a.Task, Attempt: a.ID}, t.Reason, t.Since)
		default:
			add(Action{Do: DoCloseDeadAttempt, Task: a.Task, Attempt: a.ID}, a.ID)
		}
	}
	for _, t := range o.Tasks {
		worker := t.Role != Orchestrator
		switch {
		case has[t.ID]: // nothing more for it until that attempt ends
		case t.State == Working && t.Reason == "publishing":
			add(Action{Do: DoPublish, Task: t.ID}, t.Since)
		case wantsTurn(t) && worker && t.Worktree == "":
			add(Action{Do: DoCreateWorktree, Task: t.ID}, t.Title)
		case wantsTurn(t):
			add(Action{Do: DoStartTurn, Task: t.ID}, t.Reason, t.Since)
		case t.State == Ready && worker && !t.Held && slots > 0:
			slots--
			add(Action{Do: DoStartTurn, Task: t.ID}, t.Reason, t.Since)
		}
	}
	return out
}
