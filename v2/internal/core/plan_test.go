package core

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// task builds an observed worker: "working:new" is its state and reason.
func task(id int64, at string, worktree bool) ObservedTask {
	state, reason, _ := strings.Cut(at, ":")
	t := ObservedTask{ID: id, Title: fmt.Sprintf("task %d", id), Since: 100 * id,
		Task: Task{Role: "worker", State: State(state), Reason: reason}, Route: RouteTask{Provider: "fake"}}
	if worktree {
		t.Worktree = fmt.Sprintf("/w/t%d", id)
	}
	return t
}

func orchestrator(id int64, at string) ObservedTask {
	t := task(id, at, false)
	t.Role = Orchestrator
	return t
}

func held(t ObservedTask) ObservedTask {
	t.Held = true
	return t
}

// brief prints a plan as "start_turn:t1 create_worktree:t2".
func brief(plan []Action) string {
	var out []string
	for _, a := range plan {
		s := a.Key()
		if a.Attempt != 0 {
			s += fmt.Sprintf("(a%d)", a.Attempt)
		}
		out = append(out, s)
	}
	return strings.Join(out, " ")
}

func TestPlan(t *testing.T) {
	dead := ObservedAttempt{ID: 7, Task: 1, Started: true}
	for _, c := range []struct {
		name string
		o    Observation
		want string
	}{
		{"nothing to do", Observation{Slots: 4}, ""},
		{"a ready worker starts when a slot is free",
			Observation{Slots: 1, Tasks: []ObservedTask{task(1, "ready:slot", false)}}, "start_turn:t1"},
		{"the oldest ready workers take the free slots",
			Observation{Slots: 3, Tasks: []ObservedTask{task(1, "working:new", true), task(2, "ready:slot", false),
				task(3, "ready:slot", false), task(4, "ready:slot", false)},
				Attempts: []ObservedAttempt{{ID: 1, Task: 1, Alive: true, Started: true}}},
			"start_turn:t2 start_turn:t3"},
		{"no slot, no start",
			Observation{Slots: 1, Tasks: []ObservedTask{task(1, "working:publishing", true), task(2, "ready:slot", false)},
				Attempts: []ObservedAttempt{{ID: 1, Task: 1, Alive: true, Started: true}}}, ""},
		{"a held task does not start, and holds no one back",
			Observation{Slots: 1, Tasks: []ObservedTask{held(task(1, "ready:held", false)), task(2, "ready:slot", false)}},
			"start_turn:t2"},
		{"the orchestrator is not started by a free slot",
			Observation{Slots: 4, Tasks: []ObservedTask{orchestrator(1, "ready:wake")}}, ""},
		{"the orchestrator needs no worktree and no slot",
			Observation{Slots: 0, Tasks: []ObservedTask{orchestrator(1, "working:message")}}, "start_turn:t1"},
		{"a working task with no worktree gets one first",
			Observation{Tasks: []ObservedTask{task(1, "working:new", false)}}, "create_worktree:t1"},
		{"a working task with a worktree and no turn gets a turn",
			Observation{Tasks: []ObservedTask{task(1, "working:new", true), task(2, "working:unfinished", true),
				task(3, "working:ci", true)}}, "start_turn:t1 start_turn:t2 start_turn:t3"},
		{"a running turn is left alone",
			Observation{Tasks: []ObservedTask{task(1, "working:new", true)},
				Attempts: []ObservedAttempt{{ID: 7, Task: 1, Alive: true, Started: true}}}, ""},
		{"an attempt whose wrapper never started is started, not made again",
			Observation{Tasks: []ObservedTask{task(1, "working:new", true)},
				Attempts: []ObservedAttempt{{ID: 7, Task: 1}}}, "start_turn:t1(a7)"},
		{"an attempt whose wrapper died is closed",
			Observation{Tasks: []ObservedTask{task(1, "working:new", true)}, Attempts: []ObservedAttempt{dead}},
			"close_dead_attempt:t1(a7)"},
		{"a never-started attempt of a task that no longer wants a turn is closed",
			Observation{Tasks: []ObservedTask{task(1, "blocked:question", true)},
				Attempts: []ObservedAttempt{{ID: 7, Task: 1}}}, "close_dead_attempt:t1(a7)"},
		{"a dead attempt of a task that has ended is closed",
			Observation{Attempts: []ObservedAttempt{dead}}, "close_dead_attempt:t1(a7)"},
		{"a finished task is published once its turn has ended",
			Observation{Tasks: []ObservedTask{task(1, "working:publishing", true), task(2, "working:publishing", true)},
				Attempts: []ObservedAttempt{{ID: 7, Task: 1, Alive: true, Started: true}}}, "publish:t2"},
		{"blocked and pr_open tasks wait for someone else",
			Observation{Slots: 4, Tasks: []ObservedTask{task(1, "blocked:question", true), task(2, "pr_open:checks", true)}}, ""},
	} {
		if got := brief(Plan(c.o)); got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
	}
}

// A plan depends on the observation alone: the same one gives the same plan.
func TestPlanIsAFunctionOfTheObservation(t *testing.T) {
	o := Observation{Now: 5, Slots: 2, Tasks: []ObservedTask{task(1, "ready:slot", false), task(2, "working:new", false)},
		Attempts: []ObservedAttempt{{ID: 3, Task: 9, Started: true}}}
	if a, b := Plan(o), Plan(o); !reflect.DeepEqual(a, b) || len(a) != 3 {
		t.Errorf("two plans from one observation differ, or are not 3 actions:\n%v\n%v", a, b)
	}
}

func TestPlanBacksOffAFailedActionUntilItsInputsChange(t *testing.T) {
	o := Observation{Now: 10_000, Config: "c1", Tasks: []ObservedTask{task(1, "working:new", false)}}
	first := Plan(o)[0]
	if first.After != 0 {
		t.Fatalf("an action that never failed has After %d; want 0", first.After)
	}
	o.Retries = []ObservedRetry{{Key: first.Key(), Hash: first.Hash(), NextAt: 12_000}}
	if got := Plan(o)[0].After; got != 12_000 {
		t.Errorf("a failed action is due at %d; want its retry's 12000", got)
	}
	o.Now = 12_000
	if a := Plan(o)[0]; a.After > o.Now {
		t.Errorf("at its retry time the action is still waiting (After %d, Now %d)", a.After, o.Now)
	}
	for name, change := range map[string]func(*Observation){
		"the task's title": func(o *Observation) { o.Tasks[0].Title = "another title" },
		"the config":       func(o *Observation) { o.Config = "c2" },
	} {
		changed := o
		changed.Now, changed.Tasks = 10_000, []ObservedTask{o.Tasks[0]}
		change(&changed)
		if a := Plan(changed)[0]; a.After != 0 || a.Hash() == first.Hash() {
			t.Errorf("after %s changed the action still backs off (After %d)", name, a.After)
		}
	}
	// Another action's retry, and another task's, are not this one's.
	o.Retries = []ObservedRetry{{Key: "start_turn:t1", Hash: first.Hash(), NextAt: 99_000},
		{Key: "create_worktree:t2", Hash: first.Hash(), NextAt: 99_000}}
	if got := Plan(o)[0].After; got != 0 {
		t.Errorf("a retry of another action delays this one until %d", got)
	}
}

// A task's turn backs off as one action whether or not its attempt row was
// already made, so a wrapper that cannot be started is not retried at once.
func TestPlanKeepsOneBackoffAcrossAnAttemptThatNeverStarted(t *testing.T) {
	o := Observation{Tasks: []ObservedTask{task(1, "working:new", true)}}
	before := Plan(o)[0]
	o.Attempts = []ObservedAttempt{{ID: 4, Task: 1}}
	after := Plan(o)[0]
	if before.Key() != after.Key() || before.Hash() != after.Hash() {
		t.Errorf("the retry row changed: %s/%s then %s/%s", before.Key(), before.Hash(), after.Key(), after.Hash())
	}
}

func TestBackoffDoublesToFiveMinutesAndNeverEnds(t *testing.T) {
	want := []int64{1000, 2000, 4000, 8000, 16000, 32000, 64000, 128000, 256000, 300000, 300000}
	for i, w := range want {
		if got := Backoff(i + 1); got != w {
			t.Errorf("Backoff(%d) = %d; want %d", i+1, got, w)
		}
	}
	if got := Backoff(1 << 40); got != 300000 {
		t.Errorf("Backoff of a huge count = %d; want the cap", got)
	}
	if got := Backoff(0); got != 1000 {
		t.Errorf("Backoff(0) = %d; want 1000", got)
	}
}

func TestEveryActionHasItsOwnKey(t *testing.T) {
	seen := map[string]bool{}
	for _, d := range Dos {
		for _, task := range []int64{0, 3} {
			k := Action{Do: d, Task: task}.Key()
			if seen[k] {
				t.Errorf("two actions share the key %q", k)
			}
			seen[k] = true
		}
	}
}
