package core

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// fixable is a published worker with a worktree and its PR.
func fixable(id int64, at string, pr int64) ObservedTask {
	t := task(id, at, true)
	t.PR = pr
	return t
}

// #1055: with 4 slots and 10 PRs that all turn conflicting in one forge
// read, Plan starts at most 4 fix turns, the oldest PRs first, and starts
// the next one as each ends. Working never goes over the limit.
func TestConflictFixesTakeSlotsOldestPRFirst(t *testing.T) {
	const slots, n = 4, 10
	fake := Provider{Name: "fake", Verified: true}
	o := Observation{Now: 1000, Slots: slots, Providers: []Provider{fake}, Forge: ForgeRead{At: 1000}}
	for i := int64(1); i <= n; i++ {
		// The PR numbers run the other way from the tasks: t10 has the oldest PR.
		o.Tasks = append(o.Tasks, fixable(i, "pr_open:review", 100-i))
		o.Forge.PRs = append(o.Forge.PRs, ObservedPR{Number: 100 - i, Checks: "passed", Conflicting: true})
	}
	at := func(id int64) *ObservedTask { return &o.Tasks[id-1] }
	apply := func(id int64, e Event) {
		t.Helper()
		next, _, err := Transition(at(id).Task, e)
		if err != nil {
			t.Fatalf("t%d: %v", id, err)
		}
		at(id).Task = next
	}
	working := func() (w int) {
		for _, x := range o.Tasks {
			if x.State == Working {
				w++
			}
		}
		return w
	}
	// What the engine does with a plan: observe the forge, and give a slot.
	step := func() (started []int64) {
		for _, a := range Plan(o) {
			switch a.Do {
			case DoObservePR:
				apply(a.Task, Event{Kind: PRObserved, Arg: a.Arg})
			case DoStartTurn: // the slot, and the turn's wrapper, which runs until the fix ends
				apply(a.Task, Event{Kind: SlotGranted})
				o.Attempts = append(o.Attempts, ObservedAttempt{ID: a.Task, Task: a.Task, Alive: true, Started: true})
				started = append(started, a.Task)
			default:
				t.Fatalf("unexpected %s", a.Key())
			}
		}
		if working() > slots {
			t.Fatalf("%d working with %d slots", working(), slots)
		}
		slices.Sort(started)
		return started
	}

	if got := step(); len(got) != 0 {
		t.Fatalf("the forge read started %v at once; want the fixes to wait for slots", got)
	}
	for i := int64(1); i <= n; i++ {
		if at(i).State != PROpen || at(i).Reason != "conflict" || at(i).FixAttempts != 1 {
			t.Fatalf("t%d is %+v, want pr_open: conflict with one fix counted", i, at(i).Task)
		}
	}
	if got := step(); !slices.Equal(got, []int64{7, 8, 9, 10}) {
		t.Fatalf("started %v, want the four with the oldest PRs: [7 8 9 10]", got)
	}
	if got := step(); len(got) != 0 {
		t.Fatalf("started %v with every slot taken", got)
	}
	// Each fix that ends gives its slot to the next oldest PR.
	var order []int64
	for want := int64(6); working() > 0; want-- {
		var done int64
		for i := int64(n); i >= 1; i-- {
			if at(i).State == Working {
				done = i
				break
			}
		}
		apply(done, Event{Kind: Finished, Arg: "done"})
		o.Attempts = slices.DeleteFunc(o.Attempts, func(a ObservedAttempt) bool { return a.Task == done })
		apply(done, Event{Kind: Published, PR: at(done).PR})
		o.Forge.PRs[done-1] = ObservedPR{Number: at(done).PR, Checks: "pending"}
		order = append(order, done)
		got := step()
		if want >= 1 && !slices.Equal(got, []int64{want}) {
			t.Fatalf("after t%d's fix: started %v, want [t%d]", done, got, want)
		}
		if want < 1 && len(got) != 0 {
			t.Fatalf("after t%d's fix: started %v with no fix waiting", done, got)
		}
	}
	if len(order) != n {
		t.Errorf("%d of %d fixes ran: %v", len(order), n, order)
	}
}

// #1055: fixes share the workers limit with new work and go ahead of it,
// whatever the tasks' ages. A ready task starts when a slot is left over.
func TestFixesGoAheadOfReadyTasksAndShareTheLimit(t *testing.T) {
	providers := []Provider{{Name: "fake", Verified: true}, out(claude, 1)}
	ready, ci, conflict := task(1, "ready:slot", false), fixable(2, "pr_open:ci", 8), fixable(3, "pr_open:conflict", 7)
	for _, c := range []struct {
		name  string
		slots int
		tasks []ObservedTask
		want  string
	}{
		{"a slot left over goes to the ready task", 3, []ObservedTask{ready, ci, conflict}, "t3:start t2:start t1:start"},
		{"the fixes go first, the oldest PR first", 2, []ObservedTask{ready, ci, conflict}, "t3:start t2:start t1:slot"},
		{"a working task holds its slot", 2, []ObservedTask{task(4, "working:new", true), ready, ci, conflict}, "t3:start t2:slot t1:slot"},
		{"a held or attached fix waits", 4, []ObservedTask{ready, held(fixable(2, "pr_open:held", 8)), func() ObservedTask {
			c := conflict
			c.Attached = true
			return c
		}()}, "t1:start"},
		{"a fix whose provider is out takes no slot", 1,
			[]ObservedTask{ready, routed(conflict, RouteTask{Provider: "claude"})}, "t3:no_provider t1:start"},
	} {
		if got := decisions(Schedule(c.tasks, c.slots, providers, nil, 0)); got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
	}
}

// #1055: saddle's own fix message waits with the fix for its slot; what the
// owner or the orchestrator sends does not wait behind fixes.
func TestAFixThatWaitsIsDeliveredOnlyWhatSomeoneElseSaid(t *testing.T) {
	waiting := fixable(1, "pr_open:conflict", 5)
	waiting.Pending = 9
	o := Observation{Slots: 0, Tasks: []ObservedTask{waiting}}
	if got := brief(Plan(o)); got != "" {
		t.Errorf("with only saddle's fix message pending: %q, want nothing until a slot is free", got)
	}
	o.Tasks[0].Others = true
	if got := brief(Plan(o)); got != "deliver:t1" {
		t.Errorf("with the owner's message pending: %q, want deliver:t1", got)
	}
}

// #1055: the digest's count says why when it is over the limit.
func TestDigestSaysWhyWorkingIsOverTheLimit(t *testing.T) {
	o := Observation{Slots: 1, Tasks: []ObservedTask{task(1, "working:conflict", true)}}
	if d := Digest(o, nil, 0); !strings.Contains(d, "Slots: 1 of 1 working.\n") {
		t.Errorf("at the limit:\n%s", d)
	}
	o.Tasks = append(o.Tasks, task(2, "working:message", true))
	if d := Digest(o, nil, 0); !strings.Contains(d, fmt.Sprintf("Slots: 2 of 1 working. Over the limit: %s", "a turn for a message")) {
		t.Errorf("over the limit, and not saying why:\n%s", d)
	}
}
