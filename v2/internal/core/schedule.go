package core

import "fmt"

// Start is what the scheduler decided for one ready task.
type Start struct {
	Task int64
	// Reason is empty when the task starts now. Otherwise it is why the
	// task stays ready: held, after:t12, overlap:t9, no_provider or slot.
	Reason string
}

// Schedule decides which ready tasks start now. tasks are the live tasks,
// oldest first; slots is how many workers may be working at once.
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
	var active []ObservedTask // tasks whose Touches a task starting now must not overlap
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
	}
	var out []Start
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
