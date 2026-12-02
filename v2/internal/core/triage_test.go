package core

import "testing"

// Triage is planned for the oldest live worker's question that has no
// advice yet, when Jev has a key: on no task, so it holds no task's lane.
// The orchestrator's own question, a triaged one, and one whose task has
// ended are not put to Jev.
func TestTriageIsPlannedOncePerUntriagedWorkerQuestion(t *testing.T) {
	o := Observation{Triage: true, Notified: map[string]bool{},
		Tasks: []ObservedTask{orchestrator(1, "ready:held"), task(2, "blocked:question", true), task(3, "blocked:question", true)},
		Questions: []ObservedQuestion{{ID: 4, Task: 1}, {ID: 5, Task: 9}, {ID: 6, Task: 2, Triage: "orchestrator"},
			{ID: 7, Task: 3}, {ID: 8, Task: 2}}}
	planned := func(o Observation) (out []Action) {
		for _, a := range Plan(o) {
			if a.Do == DoTriage {
				out = append(out, a)
			}
		}
		return out
	}
	if got := planned(o); len(got) != 1 || got[0].Arg != "7" || got[0].Task != 0 || got[0].Key() != "triage" {
		t.Errorf("planned %+v; want one triage, of question 7, on no task", got)
	}
	o.Questions[3].Triage = TriageOwner
	if got := planned(o); len(got) != 1 || got[0].Arg != "8" {
		t.Errorf("with 7 triaged, planned %+v; want question 8", got)
	}
	o.Triage = false
	if got := planned(o); len(got) != 0 {
		t.Errorf("with no key, planned %+v", got)
	}
}

// Advice of "owner" makes a worker's question the owner's from when it was
// asked. Any other advice, and none, leave escalate_after in place.
func TestOnlyOwnerAdviceMakesAQuestionTheOwnersAtOnce(t *testing.T) {
	const after = 600_000
	for advice, want := range map[string]int64{"": 1000 + after, "orchestrator": 1000 + after, TriageOwner: 1000} {
		q := ObservedQuestion{ID: 5, Task: 2, Asked: 1000, Body: "Which API?", Triage: advice}
		o := Observation{Now: 1000, EscalateAfter: after, Notify: true, Notified: map[string]bool{},
			Tasks: []ObservedTask{orchestrator(1, "ready:held"), task(2, "blocked:question", true)}, Questions: []ObservedQuestion{q}}
		due, next := Unsent(o)
		if at := q.OwnersAt("worker", after); at != want || (len(due) == 1) != (want == 1000) || (next == want) != (want != 1000) {
			t.Errorf("advice %q: the owner's at %d, due now %v, next %d; want %d", advice, at, due, next, want)
		}
	}
}
