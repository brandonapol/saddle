package core

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

const halfHour = 30 * 60 * 1000

// steps prints what Loops returns as "fire 1>t9, end 2: why; next 500".
func steps(o Observation) string {
	got, next := Loops(o)
	var out []string
	for _, s := range got {
		if s.End != "" {
			out = append(out, fmt.Sprintf("end %d: %s", s.ID, s.End))
		} else {
			out = append(out, fmt.Sprintf("fire %d>t%d", s.ID, s.To))
		}
	}
	return fmt.Sprintf("%s; next %d", strings.Join(out, ", "), next)
}

func TestLoopsRunOnTheirIntervalAndNeverStack(t *testing.T) {
	orch := []ObservedTask{task(4, "ready:slot", false), held(orchestrator(9, "ready:held"))}
	for _, c := range []struct {
		name string
		o    Observation
		want string
	}{
		{"a loop that is due runs, to the orchestrator",
			Observation{Now: 1000, Tasks: orch, Loops: []Loop{{ID: 1, Target: Orchestrator, NextAt: 1000}}}, "fire 1>t9; next 0"},
		{"or to the task it names",
			Observation{Now: 1000, Tasks: orch, Loops: []Loop{{ID: 1, Target: "t4", NextAt: 900}}}, "fire 1>t4; next 0"},
		{"one that is not due waits, and says when it is",
			Observation{Now: 1000, Tasks: orch, Loops: []Loop{{ID: 1, Target: Orchestrator, NextAt: 1001}, {ID: 2, Target: "t4", NextAt: 5000},
				{ID: 3, Target: "t4", NextAt: 4000}}}, "; next 1001"},
		{"one whose last message is undelivered does not run however late it is, and asks for no wake",
			Observation{Now: 9 * halfHour, Tasks: orch, Loops: []Loop{{ID: 1, Target: Orchestrator, NextAt: 1000, Waiting: true}}}, "; next 0"},
		{"a budget that has stopped turns fires no loops",
			Observation{Now: 1000, Tasks: orch, Modes: Modes{Until: 1000}, Loops: []Loop{{ID: 1, Target: Orchestrator, NextAt: 1000},
				{ID: 2, Target: "t4", NextAt: 2000}}}, "; next 0"},
		{"nor does pause, but a loop that is over still ends",
			Observation{Now: 1000, Tasks: orch, Modes: Modes{Pause: true}, Loops: []Loop{{ID: 1, Target: Orchestrator, NextAt: 1000, Max: 2, Runs: 2}}},
			"end 1: it ran 2 times, its max; next 0"},
		{"with no orchestrator there is nobody to send to: the loop waits",
			Observation{Now: 1000, Tasks: orch[:1], Loops: []Loop{{ID: 1, Target: Orchestrator, NextAt: 1000}}}, "; next 0"},
		{"a loop for a task that ended ends",
			Observation{Now: 1000, Tasks: orch, Loops: []Loop{{ID: 1, Target: "t5", NextAt: 1000}}}, "end 1: t5 ended; next 0"},
		{"a loop under its max runs, and at it ends, due or not",
			Observation{Now: 1000, Tasks: orch, Loops: []Loop{{ID: 1, Target: Orchestrator, NextAt: 1000, Max: 3, Runs: 2},
				{ID: 2, Target: Orchestrator, NextAt: 9000, Max: 3, Runs: 3, Waiting: true}}}, "fire 1>t9, end 2: it ran 3 times, its max; next 0"},
	} {
		if got := steps(c.o); got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
	}
}

func TestEachUntilEndsItsLoop(t *testing.T) {
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	quiet := []ObservedTask{orchestrator(9, "working:new"), task(4, "blocked:question", true), task(5, "pr_open:checks", true)}
	for _, c := range []struct {
		name   string
		o      Observation
		until  string
		target string // the state of what until names
		over   bool
	}{
		{"a task that merged", Observation{}, "merged:t3", "merged", true},
		{"a task that is not merged yet", Observation{}, "merged:t3", "pr_open", false},
		{"a task that was closed did not merge", Observation{}, "merged:t3", "closed", false},
		{"an issue whose ticket is done", Observation{}, "merged:#12", "done", true},
		{"an issue whose ticket is open", Observation{}, "merged:#12", "open", false},
		{"an issue saddle has no ticket for", Observation{}, "merged:#12", "", false},
		{"a closed issue", Observation{}, "closed:#12", "done", true},
		{"an open issue", Observation{}, "closed:#12", "open", false},
		{"an issue saddle has no ticket for is not known to be closed", Observation{}, "closed:#12", "", false},
		{"base's checks passed", Observation{BaseChecks: "green"}, "main-green", "", true},
		{"base's checks are pending", Observation{BaseChecks: "pending"}, "main-green", "", false},
		{"base's checks failed", Observation{BaseChecks: "red"}, "main-green", "", false},
		{"base's checks are not known yet: that is not green", Observation{}, "main-green", "", false},
		{"no ready tickets and nothing running", Observation{Tasks: quiet}, "idle", "", true},
		{"a ticket nobody has begun", Observation{Tasks: quiet}, "idle", "open", false},
		{"a worker at work", Observation{Tasks: append(quiet[:2:2], task(6, "working:new", true))}, "idle", "", false},
		{"a worker waiting for a slot", Observation{Tasks: append(quiet[:2:2], task(6, "ready:slot", false))}, "idle", "", false},
		{"the time has come", Observation{Now: at.UnixMilli()}, "time:2026-12-01T11:00:00+01:00", "", true},
		{"the time has not come", Observation{Now: at.UnixMilli() - 1}, "time:2026-12-01T10:00:00Z", "", false},
		{"nor has a time that is not one", Observation{Now: at.UnixMilli()}, "time:soon", "", false},
		{"no until never ends it", Observation{Now: at.UnixMilli(), BaseChecks: "green"}, "", "done", false},
	} {
		if err := CheckUntil(c.until); err != nil && c.until != "time:soon" {
			t.Errorf("%s: %v", c.name, err)
		}
		c.o.Tasks = append(c.o.Tasks, orchestrator(1, "ready:held"))
		// Not due and its last message undelivered: an until ends a loop whenever it is true.
		c.o.Loops = []Loop{{ID: 7, Target: Orchestrator, Until: c.until, Subject: c.target, NextAt: c.o.Now + 1, Waiting: true}}
		want := "; next 0"
		if c.over {
			want = "end 7: its until, " + c.until + ", is true; next 0"
		} else if c.name == "the time has not come" { // the engine is woken when it does: nothing is written then
			want = fmt.Sprintf("; next %d", at.UnixMilli())
		}
		if got := steps(c.o); got != want {
			t.Errorf("%s (%s):\n got %q\nwant %q", c.name, c.until, got, want)
		}
	}
	for _, bad := range []string{"merged", "merged:", "merged:12", "merged:t0", "closed:t3", "closed:#", "main-green:now", "idle:", "time:tomorrow",
		"time:", "green", "merged:#12 or idle", "2026-12-01T10:00:00Z"} {
		if err := CheckUntil(bad); err == nil || !strings.Contains(err.Error(), "want merged:<task|#issue>, closed:#issue, main-green, idle or time:<RFC 3339>") {
			t.Errorf("CheckUntil(%q) = %v; want it refused, with the conditions there are", bad, err)
		}
	}
}

func TestPlanFiresLoopsAndWakesForTheNextOne(t *testing.T) {
	o := Observation{Now: 1000, Tasks: []ObservedTask{held(orchestrator(9, "ready:held"))},
		Loops: []Loop{{ID: 1, Target: Orchestrator, NextAt: 1000}, {ID: 2, Target: Orchestrator, NextAt: 1000 + halfHour}}}
	plan := Plan(o)
	if brief(plan) != "fire_loop" || plan[0].After != 0 {
		t.Fatalf("a due loop: the plan is %+v; want fire_loop, now", plan)
	}
	// A failed fire backs off for as long as the same loops are due.
	o.Retries = []ObservedRetry{{Key: plan[0].Key(), Hash: plan[0].Hash(), NextAt: 3000}}
	if plan = Plan(o); plan[0].After != 3000 {
		t.Errorf("after a failure: After = %d; want the retry's 3000", plan[0].After)
	}
	o.Loops[0].Runs = 1
	if plan = Plan(o); plan[0].After != 0 {
		t.Errorf("after a failure, once the loops moved: After = %d; want 0", plan[0].After)
	}
	// Nothing due: the action is planned for when the next loop is, so the engine's timer wakes it.
	o.Loops[0].NextAt = 1000 + 2*halfHour
	if plan = Plan(o); brief(plan) != "fire_loop" || plan[0].After != 1000+halfHour {
		t.Errorf("nothing due: the plan is %+v; want fire_loop at the next loop's time", plan)
	}
	// Nothing to wait for but a write: nothing is planned, so the engine does not spin.
	o.Loops[0].Waiting, o.Loops[1].Waiting = true, true
	if plan = Plan(o); len(plan) != 0 {
		t.Errorf("every loop waits on its target: the plan is %+v; want none", plan)
	}
}

func TestALoopsLine(t *testing.T) {
	l := Loop{ID: 3, Prompt: "look at the PRs", Target: "t4", Every: halfHour, Until: "merged:#12", Max: 20, Runs: 2}
	if got, want := l.Line(), `loop 3: every 30m0s to t4, until "merged:#12", max 20, run 2 times: look at the PRs`; got != want {
		t.Errorf("Line() = %q\nwant %q", got, want)
	}
}
