package core

import (
	"fmt"
	"strings"
	"testing"
)

func TestOverlap(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"pkg/billing", "pkg/billing", true},
		{"pkg/billing", "pkg/billing/invoice.go", true}, // a plain path covers what is under it
		{"pkg/billing/", "./pkg/billing/x.go", true},
		{"pkg/billing", "pkg/billing2", false},
		{"pkg/billing/**", "pkg/billing/a/b.go", true},
		{"pkg/billing/**", "pkg/auth/**", false},
		{"pkg/**", "pkg/auth/*.go", true},
		{"**/*.go", "docs/*.md", false},
		{"**/*.go", "docs/readme.md", true}, // a plain path may be a directory
		{"**/*.go", "pkg/a/b.go", true},
		{"**", "anything/at/all", true},
		{".", "anything/at/all", true},
		{"docs/*.md", "docs/a.md", true},
		{"docs/*.md", "docs/sub/a.md", false},
		{"docs/*.md", "docs/*.txt", false},
		{"docs/a*.md", "docs/*b.md", true}, // ab.md
		{"docs/a*", "docs/b*", false},
		{"v2/internal/core/schedule*.go", "v2/internal/core/route*.go", false},
		{"v2/internal/core/schedule*.go", "v2/internal/core/schedule_test.go", true},
		{"v2/internal/core/*.go", "v2/internal/core/route*.go", true},
		{"a/**/z.go", "a/b/c/z.go", true},
		{"a/**/z.go", "a/z.go", true},
		{"a/**/z.go", "b/**/z.go", false},
		{"a/?.go", "a/b.go", true},
		{"a/[bc].go", "a/d.go", false},
		{"pkg/{a,b}/**", "pkg/a/x.go", true}, // alternatives: by what comes before them
		{"pkg/{a,b}/**", "cmd/x.go", false},
		{"cmd/{a,b}.go", "cmd", true},
		{"", "pkg", false},
		{`pkg\billing`, "pkg/billing/x.go", true},
	} {
		if got := Overlap(c.a, c.b); got != c.want {
			t.Errorf("Overlap(%q, %q) = %v; want %v", c.a, c.b, got, c.want)
		}
		if got := Overlap(c.b, c.a); got != c.want {
			t.Errorf("Overlap(%q, %q) = %v; want %v: it must not depend on the order", c.b, c.a, got, c.want)
		}
	}
	if TouchesOverlap(nil, []string{"**"}) || TouchesOverlap([]string{"a"}, nil) {
		t.Error("a task with no Touches overlaps something")
	}
	if !TouchesOverlap([]string{"docs", "pkg/a"}, []string{"cmd", "pkg/a/x.go"}) {
		t.Error("two lists that share pkg/a/x.go do not overlap")
	}
}

// touching builds an observed worker with Touches, and after makes it wait
// for other tasks.
func touching(id int64, at string, touches ...string) ObservedTask {
	t := task(id, at, false)
	t.Touches = touches
	return t
}

func after(t ObservedTask, ids ...int64) ObservedTask {
	t.After = ids
	return t
}

func routed(t ObservedTask, r RouteTask) ObservedTask {
	t.Route = r
	return t
}

// decisions prints a schedule as "t2:start t3:after:t1".
func decisions(starts []Start) string {
	var out []string
	for _, s := range starts {
		out = append(out, fmt.Sprintf("t%d:%s", s.Task, map[bool]string{true: "start", false: s.Reason}[s.Reason == ""]))
	}
	return strings.Join(out, " ")
}

var (
	claude = Provider{Name: "claude", Verified: true}
	codex  = Provider{Name: "codex", Verified: true}
	grok   = Provider{Name: "grok"}
	listed = Routes{"hard": {"claude:opus", "codex:sol"}, "standard": {"claude:sonnet", "grok", "codex:sol"},
		"mechanical": {"codex:luna", "grok", "claude:haiku"}}
)

func out(p Provider, until int64) Provider {
	p.Out, p.OutUntil = true, until
	return p
}

func TestScheduleGivesEveryReason(t *testing.T) {
	const now = 1000
	for _, c := range []struct {
		name  string
		slots int
		tasks []ObservedTask
		want  string
	}{
		{"nothing is ready", 4, []ObservedTask{task(1, "working:new", true), task(2, "pr_open:checks", true)}, ""},
		{"a ready task starts when a slot is free", 1, []ObservedTask{task(1, "ready:slot", false)}, "t1:start"},
		{"slot: the oldest take the free slots", 3,
			[]ObservedTask{task(1, "working:new", true), task(2, "ready:slot", false), task(3, "ready:slot", false),
				task(4, "ready:slot", false)}, "t2:start t3:start t4:slot"},
		{"slot: pr_open and blocked tasks hold none", 1,
			[]ObservedTask{task(1, "pr_open:checks", true), task(2, "blocked:question", true), task(3, "ready:slot", false)},
			"t3:start"},
		{"held", 4, []ObservedTask{held(task(1, "ready:held", false)), task(2, "ready:slot", false)}, "t1:held t2:start"},
		{"after: a task waits for one that is ready, working, blocked or pr_open", 9,
			[]ObservedTask{task(1, "working:new", true), task(2, "pr_open:review", true), task(3, "blocked:question", true),
				after(task(4, "ready:slot", false), 1), after(task(5, "ready:slot", false), 2),
				after(task(6, "ready:slot", false), 3), after(task(7, "ready:slot", false), 6)},
			"t4:after:t1 t5:after:t2 t6:after:t3 t7:after:t6"},
		{"after: the first one still live is named", 4,
			[]ObservedTask{task(2, "working:new", true), task(3, "working:new", true), after(task(4, "ready:slot", false), 1, 3, 2)},
			"t4:after:t3"},
		{"after: one that merged or was closed is no longer live and no longer blocks", 4,
			[]ObservedTask{after(task(4, "ready:after:t1", false), 1, 2)}, "t4:start"},
		{"overlap: with a working task and with a pr_open one", 4,
			[]ObservedTask{touching(1, "working:new", "pkg/a/**"), touching(2, "pr_open:checks", "docs"),
				touching(3, "ready:slot", "pkg/a/x.go"), touching(4, "ready:slot", "cmd", "docs/a.md"),
				touching(5, "ready:slot", "cmd")}, "t3:overlap:t1 t4:overlap:t2 t5:start"},
		{"overlap: not with a blocked task, and not without Touches", 4,
			[]ObservedTask{touching(1, "blocked:question", "pkg"), touching(2, "working:new", "pkg"),
				touching(3, "ready:slot", "docs"), task(4, "ready:slot", false)}, "t3:start t4:start"},
		{"overlap: of two ready tasks the older starts and the younger waits for it", 4,
			[]ObservedTask{touching(1, "ready:slot", "pkg"), touching(2, "ready:slot", "pkg/a")}, "t1:start t2:overlap:t1"},
		{"overlap: a task that waits claims nothing", 4,
			[]ObservedTask{touching(1, "working:new", "pkg"), touching(2, "ready:slot", "pkg", "docs"),
				touching(3, "ready:slot", "docs")}, "t2:overlap:t1 t3:start"},
		{"no_provider: the provider named on the spawn is out", 4,
			[]ObservedTask{routed(task(1, "ready:slot", false), RouteTask{Provider: "claude"}), task(2, "ready:slot", false)},
			"t1:no_provider t2:start"},
		{"no_provider: it takes no slot from a younger task", 1,
			[]ObservedTask{routed(task(1, "ready:slot", false), RouteTask{Provider: "claude"}), task(2, "ready:slot", false)},
			"t1:no_provider t2:start"},
		{"the reasons in order: held, after, overlap, no_provider, slot", 0,
			[]ObservedTask{touching(1, "working:new", "pkg"),
				held(after(routed(touching(2, "ready:held", "pkg"), RouteTask{Provider: "claude"}), 1)),
				after(routed(touching(3, "ready:slot", "pkg"), RouteTask{Provider: "claude"}), 1),
				routed(touching(4, "ready:slot", "pkg"), RouteTask{Provider: "claude"}),
				routed(task(5, "ready:slot", false), RouteTask{Provider: "claude"}), task(6, "ready:slot", false)},
			"t2:held t3:after:t1 t4:overlap:t1 t5:no_provider t6:slot"},
		{"the orchestrator between turns is not the scheduler's", 4, []ObservedTask{orchestrator(1, "ready:wake")}, ""},
		{"the orchestrator takes no slot, and one that lost its provider starts when one is back", 1,
			[]ObservedTask{orchestrator(1, "working:message"), orchestrator(2, "ready:no_provider"),
				routed(orchestrator(3, "ready:no_provider"), RouteTask{Provider: "claude"}), task(4, "ready:slot", false)},
			"t2:start t3:no_provider t4:start"},
	} {
		got := decisions(Schedule(c.tasks, c.slots, []Provider{out(claude, now+1), codex}, nil, now))
		if got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
	}
}

// A task that has waited a long time starts on the first call after what it
// waited for is gone, ahead of every younger task, and while it waits it
// holds no younger task back.
func TestALongBlockedTaskStartsAsSoonAsItCan(t *testing.T) {
	old := after(touching(2, "ready:after:t1", "pkg"), 1)
	young := []ObservedTask{touching(3, "ready:slot", "docs"), touching(4, "ready:slot", "pkg"), task(5, "ready:slot", false)}
	schedule := func(slots int, tasks ...ObservedTask) string {
		return decisions(Schedule(tasks, slots, []Provider{claude}, nil, 0))
	}
	waiting := append([]ObservedTask{task(1, "working:new", true), old}, young...)
	if got, want := schedule(3, waiting...), "t2:after:t1 t3:start t4:start t5:slot"; got != want {
		t.Errorf("while t2 waits:\n got %q\nwant %q", got, want)
	}
	// t1 merged. t2 is the oldest: it gets the one slot, and its Touches.
	if got, want := schedule(1, append([]ObservedTask{old}, young...)...), "t2:start t3:slot t4:overlap:t2 t5:slot"; got != want {
		t.Errorf("once t1 has merged:\n got %q\nwant %q", got, want)
	}
	// It waited on an overlap instead: the same, when that task merges.
	old = touching(2, "ready:overlap:t1", "pkg")
	if got, want := schedule(2, touching(1, "pr_open:queue", "pkg/a"), old, young[1]), "t2:overlap:t1 t4:overlap:t1"; got != want {
		t.Errorf("while t1's PR is open:\n got %q\nwant %q", got, want)
	}
	if got, want := schedule(1, old, young[1], young[2]), "t2:start t4:overlap:t2 t5:slot"; got != want {
		t.Errorf("once t1's PR has merged:\n got %q\nwant %q", got, want)
	}
}

func TestPlanStoresAReadyTasksReasonOnceAndStartsWhatTheSchedulerStarts(t *testing.T) {
	const now = 5000
	blocker := touching(1, "working:new", "pkg")
	blocker.Worktree = "/w/t1"
	running := []ObservedAttempt{{ID: 1, Task: 1, Alive: true, Started: true}}
	for _, c := range []struct {
		name string
		o    Observation
		want string
	}{
		{"a new reason is stored",
			Observation{Slots: 4, Tasks: []ObservedTask{blocker, touching(2, "ready:slot", "pkg"),
				after(task(3, "ready:slot", false), 1), task(4, "ready:slot", false)}, Attempts: running},
			"set_reason:t2=overlap:t1 set_reason:t3=after:t1 start_turn:t4"},
		{"a reason that is already stored is no action: nothing is planned in a loop",
			Observation{Slots: 1, Tasks: []ObservedTask{blocker, touching(2, "ready:overlap:t1", "pkg"),
				after(task(3, "ready:after:t1", false), 1), task(4, "ready:slot", false),
				held(task(5, "ready:held", false))}, Attempts: running}, ""},
		{"a reason that changed is stored again",
			Observation{Slots: 1, Tasks: []ObservedTask{blocker, after(touching(2, "ready:after:t9", "pkg"), 9)}, Attempts: running},
			"set_reason:t2=overlap:t1"},
		{"a task whose provider is out waits, and with one provider left the owner is not told",
			Observation{Slots: 4, Providers: []Provider{out(claude, now+60_000), codex},
				Tasks: []ObservedTask{routed(task(1, "ready:slot", false), RouteTask{Provider: "claude"})}},
			"set_reason:t1=no_provider"},
		{"with every provider out nothing starts and the first reset is recorded",
			Observation{Slots: 4, Providers: []Provider{out(claude, now+60_000), out(codex, now+30_000), grok},
				Tasks: []ObservedTask{routed(task(1, "ready:slot", false), RouteTask{}), routed(task(2, "ready:no_provider", false), RouteTask{})}},
			"providers_out=35000 set_reason:t1=no_provider"},
		{"the owner is told once: the reset already recorded is not recorded again",
			Observation{Slots: 4, Providers: []Provider{out(claude, now+60_000), out(codex, now+30_000)}, OutTold: "35000",
				Tasks: []ObservedTask{routed(task(2, "ready:no_provider", false), RouteTask{})}}, ""},
		{"every provider out and no task waiting for one: nothing to tell",
			Observation{Slots: 4, Providers: []Provider{out(claude, now+60_000), out(codex, 0)},
				Tasks: []ObservedTask{held(task(1, "ready:held", false))}}, ""},
		{"a provider whose reset has passed is available again",
			Observation{Slots: 4, Providers: []Provider{out(claude, now)},
				Tasks: []ObservedTask{routed(task(1, "ready:no_provider", false), RouteTask{})}}, "start_turn:t1"},
	} {
		c.o.Now = now
		var got []string
		for _, a := range Plan(c.o) {
			got = append(got, strings.TrimSuffix(a.Key()+"="+a.Arg, "="))
		}
		if strings.Join(got, " ") != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, strings.Join(got, " "), c.want)
		}
	}
}
