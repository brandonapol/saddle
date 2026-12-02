package core

import "testing"

func attached(t ObservedTask) ObservedTask {
	t.Attached = true
	return t
}

// mailed is an attached task with an undelivered message that interrupts.
func mailed(t ObservedTask) ObservedTask {
	t.Attached, t.Pending, t.Interrupt = true, 5, true
	return t
}

// While a human is attached to a task no turn starts for it: not from a free
// slot, not because it is working, not for an attempt whose wrapper never
// started. Everything that is not a turn carries on, and so does every
// other task.
func TestPlanStartsNoTurnForAnAttachedTask(t *testing.T) {
	for _, c := range []struct {
		name string
		o    Observation
		want string
	}{
		{"a ready task keeps waiting, and the slot goes to the next",
			Observation{Slots: 1, Tasks: []ObservedTask{attached(task(1, "ready:slot", false)), task(2, "ready:slot", false)}},
			"start_turn:t2"},
		{"a working task gets no turn, with a message waiting or not",
			Observation{Tasks: []ObservedTask{attached(task(1, "working:message", true)), attached(orchestrator(2, "working:message"))}}, ""},
		{"an attempt whose wrapper never started is left for later",
			Observation{Tasks: []ObservedTask{attached(task(1, "working:new", true))},
				Attempts: []ObservedAttempt{{ID: 7, Task: 1}}}, ""},
		{"a running turn is left alone: attach stops it itself",
			Observation{Tasks: []ObservedTask{attached(task(1, "working:new", true))},
				Attempts: []ObservedAttempt{{ID: 7, Task: 1, Alive: true, Started: true}}}, ""},
		{"an attempt whose wrapper died is still closed",
			Observation{Tasks: []ObservedTask{attached(task(1, "working:new", true))},
				Attempts: []ObservedAttempt{{ID: 7, Task: 1, Started: true}}}, "close_dead_attempt:t1(a7)"},
		{"its messages wait: nothing is delivered, the orchestrator is not woken, the turn is not interrupted",
			Observation{Tasks: []ObservedTask{mailed(task(1, "blocked:question", true)), mailed(orchestrator(2, "ready:wake")),
				mailed(task(3, "working:new", true))},
				Attempts: []ObservedAttempt{{ID: 7, Task: 3, Alive: true, Started: true}}}, ""},
		{"a worktree is still made and a finished task still published",
			Observation{Tasks: []ObservedTask{attached(task(1, "working:new", false)), attached(task(2, "working:publishing", true))}},
			"create_worktree:t1 publish:t2"},
	} {
		if got := brief(Plan(c.o)); got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
	}
}
