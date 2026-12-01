package core

import (
	"slices"
	"strings"
	"testing"
)

func worker(id int64, state State, touches ...string) ObservedTask {
	return ObservedTask{ID: id, Task: Task{Role: "worker", State: state}, Touches: touches}
}

// autopilot is Autopilot, with the tickets it chose by id.
func autopilot(o Observation) (ids []string, decision string) {
	spawn, decision := Autopilot(o)
	for _, k := range spawn {
		ids = append(ids, k.ID)
	}
	return ids, decision
}

func dos(o Observation) (out []string) {
	for _, a := range Plan(o) {
		out = append(out, a.Key())
	}
	return out
}

// Autopilot makes tasks in the order the tickets come, while slots are free,
// skipping one whose Touches overlap a live task or a ticket chosen before
// it, and says what the rest wait for.
func TestAutopilotFillsTheFreeSlotsInOrder(t *testing.T) {
	ready := []ReadyTicket{{ID: "3"}, {ID: "5", Touches: []string{"pkg/a.go"}}, {ID: "7", Touches: []string{"docs/**"}},
		{ID: "8", Touches: []string{"docs/x.md"}}, {ID: "9"}, {ID: "10"}}
	o := Observation{Slots: 4, Modes: Modes{Autopilot: true, Ready: ready}, Tasks: []ObservedTask{
		worker(1, Working, "pkg/**"), worker(2, PROpen, "web/**"), worker(3, Blocked, "docs/**"),
		{ID: 4, Task: Task{Role: Orchestrator, State: Ready}}}}
	spawn, decision := autopilot(o)
	if want := []string{"3", "7", "9"}; !slices.Equal(spawn, want) {
		t.Errorf("autopilot makes %v; want %v: three slots are free, #5 overlaps t1 and #8 overlaps #7", spawn, want)
	}
	if want := "3 ready, 2 waiting on overlap, 1 waiting for a slot"; decision != want {
		t.Errorf("decision = %q; want %q", decision, want)
	}
	if got := dos(o); !slices.Contains(got, "autopilot") {
		t.Errorf("Plan returned %v; want autopilot", got)
	}
	// Nothing to make and the decision already stored: nothing to do.
	o.Slots, o.Modes.Decision = 1, "0 ready, 1 waiting on overlap, 5 waiting for a slot"
	if got := dos(o); slices.Contains(got, "autopilot") {
		t.Errorf("Plan returned %v with the decision stored; want no autopilot action", got)
	}
	o.Modes.Autopilot = false
	o.Slots, o.Modes.Decision = 4, ""
	if got := dos(o); slices.Contains(got, "autopilot") {
		t.Errorf("Plan returned %v with autopilot off; want no autopilot action", got)
	}
}

func TestTheTasksBudgetStopsAutopilotAndRaisingItResumes(t *testing.T) {
	o := Observation{Slots: 4, Modes: Modes{Autopilot: true, Tasks: 3, Made: 2, Ready: []ReadyTicket{{ID: "1"}, {ID: "2"}}}}
	if spawn, decision := autopilot(o); !slices.Equal(spawn, []string{"1"}) || decision != "1 ready, 0 waiting on overlap, 1 waiting for a slot" {
		t.Errorf("one short of the budget autopilot makes %v (%s); want only #1", spawn, decision)
	}
	o.Modes.Made = 3
	spawn, decision := autopilot(o)
	if key, text := o.Modes.Budget(0); len(spawn) != 0 || key != "budget:tasks:3" || !strings.Contains(text, "saddle2 mode budget.tasks") || !strings.Contains(decision, "budget.tasks is reached") {
		t.Errorf("at the budget autopilot makes %v (%s), key %q, text %q", spawn, decision, key, text)
	}
	// The budget is a notice: the owner is told once, and it is forgotten when the budget is raised.
	if n := Notices(o); len(n) != 1 || n[0].Key != "budget:tasks:3" {
		t.Errorf("the notices are %+v; want the budget", n)
	}
	if got := dos(o); slices.Contains(got, "notify_owner") {
		t.Errorf("Plan returned %v with no way to notify; want no notice", got)
	}
	o.Notify = true
	if got := dos(o); !slices.Contains(got, "notify_owner") {
		t.Errorf("Plan returned %v; want the owner told", got)
	}
	o.Notified = map[string]bool{"budget:tasks:3": true}
	if got := dos(o); slices.Contains(got, "notify_owner") {
		t.Errorf("Plan returned %v; the owner was told already", got)
	}
	o.Modes.Tasks = 5
	if spawn, _ := autopilot(o); !slices.Equal(spawn, []string{"1", "2"}) {
		t.Errorf("with the budget raised autopilot makes %v; want both", spawn)
	}
	if got := dos(o); !slices.Contains(got, "notify_owner") {
		t.Errorf("Plan returned %v; want the notice of the budget forgotten", got)
	}
}

// Pause and the time budget start no turn, whatever the task's state; other
// actions carry on.
func TestPauseAndTheTimeBudgetStartNoTurn(t *testing.T) {
	publishing := worker(3, Working)
	publishing.Reason = "publishing"
	between := worker(2, Working)
	between.Worktree = "/w"
	o := Observation{Now: 1000, Slots: 4, Providers: []Provider{{Name: "claude", Verified: true}}, Tasks: []ObservedTask{worker(1, Ready), between, publishing}}
	if got, want := dos(o), []string{"start_turn:t1", "start_turn:t2", "publish:t3"}; !slices.Equal(got, want) {
		t.Fatalf("Plan returned %v; want %v", got, want)
	}
	for name, m := range map[string]Modes{"pause": {Pause: true}, "until": {Until: 1000}} {
		o.Modes = m
		if got, want := dos(o), []string{"publish:t3"}; !slices.Equal(got, want) {
			t.Errorf("%s: Plan returned %v; want %v", name, got, want)
		}
	}
	o.Modes = Modes{Until: 1001}
	if got := dos(o); len(got) != 3 {
		t.Errorf("before the budget's time Plan returned %v; want all three", got)
	}
	if key, text := (Modes{Until: 1000}).Budget(1000); key != "budget:until:1000" || !strings.Contains(text, "1970-01-01T00:00:01Z") {
		t.Errorf("the time budget's notice is %q, %q", key, text)
	}
	if key, text := (Modes{Share: 0.8, Over: []string{"claude", "codex"}}).Budget(0); key != "budget:share:0.8:claude,codex" || !strings.Contains(text, "80%") {
		t.Errorf("the share budget's notice is %q, %q", key, text)
	}
}

// Infinite mode wakes the orchestrator when autopilot has run dry, at most
// once per Every, and half as often after each wake that filed nothing.
func TestInfiniteModeWakesTheOrchestratorAndBacksOff(t *testing.T) {
	orchestrator := ObservedTask{ID: 7, Task: Task{Role: Orchestrator, State: Ready, Reason: "wake"}}
	dry := Observation{Now: 5000, Tasks: []ObservedTask{orchestrator, worker(1, PROpen)},
		Modes: Modes{Autopilot: true, Infinite: true, Every: 1000, Decision: "0 ready, 0 waiting on overlap, 0 waiting for a slot"}}
	wakes := func(o Observation) (a Action, ok bool) {
		for _, a := range Plan(o) {
			if a.Do == DoWakeOrchestrator {
				return a, true
			}
		}
		return a, false
	}
	if a, ok := wakes(dry); !ok || a.After != 0 || a.Arg != "7 0 0" {
		t.Errorf("the first wake is %+v, %v; want it now, for t7, with no wake before it", a, ok)
	}
	for name, change := range map[string]func(*Observation){
		"infinite off":        func(o *Observation) { o.Modes.Infinite = false },
		"autopilot off":       func(o *Observation) { o.Modes.Autopilot = false },
		"a ticket is ready":   func(o *Observation) { o.Modes.Ready = []ReadyTicket{{ID: "1"}} },
		"a worker is working": func(o *Observation) { o.Tasks = append(o.Tasks[:1:1], worker(1, Working)) },
		"no orchestrator":     func(o *Observation) { o.Tasks = o.Tasks[1:] },
		"orchestrator working": func(o *Observation) {
			o.Tasks = []ObservedTask{{ID: 7, Task: Task{Role: Orchestrator, State: Working}}}
		},
		"paused":               func(o *Observation) { o.Modes.Pause = true },
		"past the time budget": func(o *Observation) { o.Modes.Until = 4000 },
		"tasks budget reached": func(o *Observation) { o.Modes.Tasks, o.Modes.Made = 2, 2 },
	} {
		o := dry
		change(&o)
		if a, ok := wakes(o); ok {
			t.Errorf("%s: Plan returned %+v; want no wake", name, a)
		}
	}
	for _, c := range []struct {
		woke, lastMade   int64
		fruitless        int
		wantAfter        int64
		wantNewFruitless string
	}{
		{4500, 0, 0, 5500, "1"},     // one Every after a first wake
		{4500, 0, 1, 6500, "2"},     // twice that after a wake that filed nothing
		{4500, 0, 9, 20500, "10"},   // and at most sixteen times
		{4500, 4800, 3, 12500, "0"}, // a task was made since: the count starts again
	} {
		o := dry
		o.Modes.Woke, o.Modes.LastMade, o.Modes.Fruitless = c.woke, c.lastMade, c.fruitless
		a, ok := wakes(o)
		if !ok || a.After != c.wantAfter || !strings.HasSuffix(a.Arg, " "+c.wantNewFruitless) {
			t.Errorf("woke %d, %d fruitless, made %d: wake is %+v, %v; want after %d with %s", c.woke, c.fruitless, c.lastMade, a, ok, c.wantAfter, c.wantNewFruitless)
		}
	}
}

func TestFindWorkNamesTheLabelTheModeApprovesWith(t *testing.T) {
	if p := FindWork("saddle:ready", ""); !strings.Contains(p, "label each `saddle:ready`") || !strings.Contains(p, "Find the next work in the tracker") || strings.Contains(p, "saddle:proposed") {
		t.Errorf("the prompt is %q; want the approving label", p)
	}
	if p := FindWork("saddle:ready", "owner"); !strings.Contains(p, "label each `saddle:proposed`, never `saddle:ready`") {
		t.Errorf("with approve = owner the prompt is %q; want saddle:proposed", p)
	}
}

func TestBudgetValue(t *testing.T) {
	for _, c := range []struct {
		name, value string
		want        float64
		bad         bool
	}{
		{BudgetUntil, "1970-01-01T00:00:02Z", 2000, false}, {BudgetUntil, "off", 0, false}, {BudgetUntil, "tomorrow", 0, true},
		{BudgetTasks, "20", 20, false}, {BudgetTasks, "2.5", 0, true}, {BudgetTasks, "-1", 0, true}, {BudgetTasks, "", 0, false},
		{BudgetShare, "0.8", 0.8, false}, {BudgetShare, "1.5", 0, true}, {BudgetShare, "lots", 0, true},
	} {
		if got, err := BudgetValue(c.name, c.value); (err == nil && got != c.want) || (err != nil) != c.bad {
			t.Errorf("BudgetValue(%s, %q) = %v, %v; want %v, error %t", c.name, c.value, got, err, c.want, c.bad)
		}
	}
}
