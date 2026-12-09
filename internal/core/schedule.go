package core

import (
	"cmp"
	"fmt"
	"slices"
)

// Start is what the scheduler decided for one ready task, or for one whose
// PR waits for a fix.
type Start struct {
	Task int64
	// Reason is empty when the task starts now. Otherwise it is why the
	// task stays where it is: held, after:t12, overlap:t9, no_provider or
	// slot. A fix that waits keeps its own reason, conflict or ci: this one
	// only says why.
	Reason string
}

// Schedule decides which tasks start a turn now. tasks are the live tasks,
// oldest first; slots is how many workers may be working at once.
//
// Every turn but the orchestrator's and one a message starts takes a slot.
// Fixes go first: a task whose PR waits for a fix (WaitsForFix) is closer
// to merging than a new one. They go oldest PR first, so the PR nearest
// the front is rebased first and the fixes after it rebase onto it once it
// merges, not all onto the same base at once (#1055). A fix starts when it
// is not attached, a provider can take its turn and a slot is free.
//
// A ready worker starts when it is not held, no task it comes after is
// still live (one that merged or was closed no longer blocks), its Touches
// overlap no working or pr_open task's nor those of a task started before
// it here, a provider can take its turn, and a slot is free. The first of
// these that fails is its reason. Slots go to the oldest tasks that can
// start: one that waits never holds back a younger one that can run.
// The orchestrator takes no slot and between turns waits for a wake: it is
// started here only after it lost its provider.
func Schedule(tasks []ObservedTask, slots int, providers []Provider, routes Routes, now int64) []Start {
	live := map[int64]bool{}
	var active, fixes []ObservedTask // tasks whose Touches a task starting now must not overlap; PRs waiting for a fix
	for _, t := range tasks {
		live[t.ID] = true
		if t.Role == Orchestrator {
			continue
		}
		if t.State == Working {
			slots--
		}
		if t.State == Working || t.State == PROpen {
			active = append(active, t)
		}
		if WaitsForFix(t.Task) && !t.Held && !t.Attached {
			fixes = append(fixes, t)
		}
	}
	slices.SortStableFunc(fixes, func(a, b ObservedTask) int { return cmp.Compare(a.PR, b.PR) })
	var out []Start
	for _, t := range fixes {
		reason := ""
		switch provider, _, _ := Route(t.Route, providers, routes, now); {
		case provider == "":
			reason = "no_provider"
		case slots <= 0:
			reason = "slot"
		default:
			slots--
		}
		out = append(out, Start{Task: t.ID, Reason: reason})
	}
	for _, t := range tasks {
		if t.State != Ready || t.Attached || (t.Role == Orchestrator && (t.Reason != "no_provider" || t.Held)) {
			continue
		}
		reason := ""
		if t.Role != Orchestrator {
			reason = blocked(t, live, active)
		}
		if provider, _, _ := Route(t.Route, providers, routes, now); reason == "" && provider == "" {
			reason = "no_provider"
		}
		switch {
		case t.Role == Orchestrator:
		case reason == "" && slots <= 0:
			reason = "slot"
		case reason == "":
			slots--
			active = append(active, t)
		}
		out = append(out, Start{Task: t.ID, Reason: reason})
	}
	return out
}

// blocked is why a ready worker cannot start whatever slots and providers
// there are, or "".
func blocked(t ObservedTask, live map[int64]bool, active []ObservedTask) string {
	if t.Held {
		return "held"
	}
	for _, id := range t.After {
		if live[id] && id != t.ID {
			return fmt.Sprintf("after:t%d", id)
		}
	}
	for _, a := range active {
		if TouchesOverlap(t.Touches, a.Touches) {
			return fmt.Sprintf("overlap:t%d", a.ID)
		}
	}
	return ""
}
