package core

import (
	"cmp"
	"fmt"
	"slices"
	"sort"
	"strings"
)

// The actions that keep PRs moving. Saddle asks; the forge merges.
const (
	// DoObservePR applies what the forge says about a task's PR. Arg is the
	// pr_observed argument, or "" when the PR is no longer among the open
	// ones and the forge must be asked whether it merged or was closed.
	DoObservePR Do = "observe_pr"
	// DoRequestMerge asks the forge to merge the PR: when its rules are met
	// (which queues it where there is a merge queue), or with Arg "now",
	// because base requires no checks and saddle saw them all pass.
	DoRequestMerge Do = "request_merge"
	DoCancelMerge  Do = "cancel_merge"  // take the request back: automerge is off, or the task is held
	DoUpdateBranch Do = "update_branch" // have the forge bring the one PR whose turn it is up to date with base
)

// IsPRAction reports whether key is an action's key that prActions plans,
// which it does only while the engine has a current read of the forge.
func IsPRAction(key string) bool {
	do, _, _ := strings.Cut(key, ":")
	return slices.Contains([]Do{DoObservePR, DoRequestMerge, DoCancelMerge, DoUpdateBranch, DoUnlabel, DoRetryFix}, Do(do))
}

// ObservedPR is an open PR on one of saddle's branches, as the forge last
// reported it.
type ObservedPR struct {
	Number      int64
	Branch      string
	HeadSHA     string
	Checks      string   // the checks that count, rolled up: "passed", "pending" or "failed"
	Failed      []string // the ones that failed
	Rejected    bool     // the merge queue removed it for them: they failed on base with it merged in, not on its head
	Conflicting bool
	Behind      bool     // base has commits it lacks, and the repo requires it up to date
	Review      bool     // it waits on a person: a review the repo requires, or it is a draft
	AutoMerge   bool     // the forge has been asked to merge it when its rules are met
	InQueue     bool     // it is in the forge's merge queue
	Files       []string // the files its branch changed
	NeedsHuman  bool     // it carries the label of a task that gave up
}

// ForgeRead is one read of the forge. Plan decides about PRs from it alone:
// nothing is remembered of what an earlier read said or what saddle asked.
type ForgeRead struct {
	// At is when it was read, in Unix milliseconds. It is 0 when no read is
	// current, at the start and after anything saddle did to a PR; Plan then
	// leaves every PR alone until the forge has been read again.
	At  int64
	PRs []ObservedPR
	// Direct: base requires no checks, so the forge would merge at once.
	// Saddle waits for the checks that count itself and then asks for a
	// plain merge.
	Direct bool
	// Serial: base requires PRs up to date and has no merge queue, so saddle
	// has the forge update them, one at a time.
	Serial  bool
	BaseRed bool // the checks that count are red on base's head
}

// prActions is "Keeping PRs moving": at most one action for each task that
// has a PR.
func (o Observation) prActions() map[int64]Action {
	out, f := map[int64]Action{}, o.Forge
	if f.At == 0 {
		return out
	}
	open := map[int64]ObservedPR{}
	for _, p := range f.PRs {
		open[p.Number] = p
	}
	type pair struct {
		t ObservedTask
		p ObservedPR
	}
	var pairs []pair // the tasks whose PR is open, oldest PR first
	for _, t := range o.Tasks {
		if p, ok := open[t.PR]; ok {
			pairs = append(pairs, pair{t, p})
		} else if t.PR != 0 && (t.State == PROpen || !t.PRClosed) {
			out[t.ID] = Action{Do: DoObservePR, Task: t.ID, Inputs: fmt.Sprint(t.PR)}
		}
	}
	sort.Slice(pairs, func(i, j int) bool { return pairs[i].p.Number < pairs[j].p.Number })
	// running: saddle wants the PR merged and nothing but its checks, its
	// turn, or base being behind it stands in the way.
	running := func(i int) bool {
		t, p := pairs[i].t, pairs[i].p
		overlaps := slices.ContainsFunc(pairs[:i], func(older pair) bool {
			// One that merges when a person says so holds nothing (#1072), and
			// nor does one whose task has yet to start: it may be waiting on
			// this very PR to start, and they would wait on each other (#1084).
			if (older.t.State == Blocked && older.t.Reason == "gave_up") || older.t.State == Ready {
				return false
			}
			return slices.ContainsFunc(p.Files, func(file string) bool { return slices.Contains(older.p.Files, file) })
		})
		return t.State == PROpen && o.Automerge && !t.Held && !p.Review && !p.Conflicting && p.Checks != "failed" && !f.BaseRed && !overlaps
	}
	for i, x := range pairs {
		t, p := x.t, x.p
		if t.State != PROpen {
			// The label and "gave up" go together: `saddle retry` ends the one, taking the label off ends the other.
			if gaveUp := t.State == Blocked && t.Reason == "gave_up"; gaveUp != p.NeedsHuman {
				out[t.ID] = Action{Do: map[bool]Do{true: DoUnlabel, false: DoRetryFix}[p.NeedsHuman], Task: t.ID, Inputs: p.HeadSHA}
			}
			continue
		}
		event := "queue" // green, and waiting for its turn to merge
		switch {
		case p.Conflicting:
			event = "conflicting"
		case p.Checks == "failed":
			event = "red"
		case p.Checks != "passed":
			event = "checks"
		case p.Review || !o.Automerge:
			event = "review" // green, and waiting on a person: a reviewer, or the owner with automerge off
		}
		a := Action{Task: t.ID, Inputs: p.HeadSHA}
		reason := map[string]string{"red": "ci", "conflicting": "conflict"}[event] // the reason the event leaves it with
		switch {
		case (event == "red" || event == "conflicting") && f.BaseRed: // no fix starts while base itself is red
		case !t.Held && cmp.Or(reason, event) != t.Reason: // a held task's fix waits for release
			a.Do, a.Arg = DoObservePR, event
		case p.NeedsHuman:
			a.Do = DoUnlabel
		case p.AutoMerge && (t.Held || !o.Automerge):
			a.Do = DoCancelMerge
		case !running(i):
		case f.Direct:
			// Twice green: the reason says so since before this read. One
			// read can fall between two jobs of the same CI run. A PR that
			// is behind where base must be in it is updated first, below.
			if t.Reason == "queue" && f.At > t.Since && (!f.Serial || !p.Behind) {
				a.Do, a.Arg = DoRequestMerge, "now"
			}
		case !p.AutoMerge && !p.InQueue:
			a.Do = DoRequestMerge
		}
		if a.Do != "" {
			out[t.ID] = a
		}
	}
	// One update at a time: while a PR that is up to date is running, it is
	// the next to merge and every other PR will be behind again when it
	// does. Only when there is none is the oldest green PR that is behind
	// updated, so base moving costs one CI run, not one per open PR.
	for i, x := range pairs {
		if !f.Serial || !running(i) || (x.p.Behind && x.p.Checks != "passed") {
			continue
		}
		if _, busy := out[x.t.ID]; x.p.Behind && !busy {
			out[x.t.ID] = Action{Do: DoUpdateBranch, Task: x.t.ID, Inputs: x.p.HeadSHA}
		}
		break
	}
	return out
}
