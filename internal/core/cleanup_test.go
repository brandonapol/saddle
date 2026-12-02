package core

import "testing"

// A closed task that still has a worktree is cleaned up, and so is a task
// that ended with its turn still running: the turn is stopped first, and a
// dead attempt is closed first. A task that was retried is not closed again
// for a PR saddle knows is closed (#1029).
func TestPlanCleansUpWhatEndedTasksLeft(t *testing.T) {
	closed := func(id int64) ObservedTask { return task(id, "closed:killed", true) }
	for _, c := range []struct {
		name string
		o    Observation
		want string
	}{
		{"a closed task with a worktree", Observation{Closed: []ObservedTask{closed(1)}}, "clean_up:t1"},
		{"its turn still runs", Observation{Closed: []ObservedTask{closed(1)},
			Attempts: []ObservedAttempt{{ID: 7, Task: 1, Alive: true, Started: true}}}, "clean_up:t1"},
		{"its wrapper died", Observation{Closed: []ObservedTask{closed(1)},
			Attempts: []ObservedAttempt{{ID: 7, Task: 1, Started: true}}}, "close_dead_attempt:t1(a7)"},
		{"a merged task whose turn still runs", Observation{Attempts: []ObservedAttempt{{ID: 7, Task: 3, Alive: true, Started: true}}}, "clean_up:t3"},
		{"a live task's turn is left alone", Observation{Tasks: []ObservedTask{task(1, "working:new", true)},
			Attempts: []ObservedAttempt{{ID: 7, Task: 1, Alive: true, Started: true}}}, ""},
	} {
		if got := brief(Plan(c.o)); got != c.want {
			t.Errorf("%s: the plan is %q; want %q", c.name, got, c.want)
		}
	}
	retried := task(1, "ready:held", true)
	retried.Held, retried.PR = true, 7
	o := Observation{Tasks: []ObservedTask{retried}, Forge: ForgeRead{At: 1}}
	if got := brief(Plan(o)); got != "observe_pr:t1" {
		t.Errorf("a task whose PR left the open ones: the plan is %q; want the forge asked what became of it", got)
	}
	o.Tasks[0].PRClosed = true
	if got := brief(Plan(o)); got != "" {
		t.Errorf("a retried task whose PR saddle knows is closed: the plan is %q; want it left alone until it publishes", got)
	}
	o.Tasks[0].State, o.Tasks[0].Reason = PROpen, "held"
	if got := brief(Plan(o)); got != "observe_pr:t1" {
		t.Errorf("a published task whose PR is not open: the plan is %q; want the forge asked, whatever saddle knew", got)
	}
}
