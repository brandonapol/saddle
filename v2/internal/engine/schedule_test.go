package engine

import (
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/brandonapol/saddle/v2/internal/config"
	"github.com/brandonapol/saddle/v2/internal/core"
	"github.com/brandonapol/saddle/v2/internal/driver/fake"
	"github.com/brandonapol/saddle/v2/internal/store"
)

// create makes a task as it is given and returns its id.
func (w *world) create(task store.Task) (id int64) {
	w.t.Helper()
	w.tx(func(x *store.Tx) error {
		made, err := x.CreateTask(task)
		id = made.ID
		return err
	})
	return id
}

// events counts a task's events of one kind whose data starts with prefix.
func (w *world) events(task int64, kind, prefix string) (n int) {
	for _, e := range w.snap().Events {
		if e.Task == task && e.Kind == kind && strings.HasPrefix(e.Data, prefix) {
			n++
		}
	}
	return n
}

// delivered is the bodies of the messages an attempt was started with.
func (w *world) delivered(attempt int64) (bodies string) {
	w.tx(func(x *store.Tx) error {
		msgs, err := x.Delivered(attempt)
		for _, m := range msgs {
			bodies += m.Sender + ": " + m.Body + "\n"
		}
		return err
	})
	return bodies
}

// firstAttempt is the id of a task's first attempt, or 0.
func (w *world) firstAttempt(task int64) int64 {
	for id := int64(1); w.attempt(id).ID != 0; id++ {
		if w.attempt(id).Task == task {
			return id
		}
	}
	return 0
}

func at(id int64, state, reason string) func(store.Snapshot) bool {
	return func(snap store.Snapshot) bool { t := task(snap, id); return t.State == state && t.Reason == reason }
}

// The scheduler's reason is stored on each task that waits, once, and each
// starts when what it waited for is gone: a slot, an overlap, a task it
// comes after. The slot count is the workers setting when there is one.
func TestAReadyTaskCarriesTheSchedulersReasonAndStartsWhenItCan(t *testing.T) {
	w := newWorld(t)
	hangs := fake.Hangs().Prompt()
	first := w.create(store.Task{Title: "first", Prompt: hangs, Provider: "fake", Touches: []string{"pkg/**"}})
	overlaps := w.create(store.Task{Title: "overlaps", Prompt: hangs, Provider: "fake", Touches: []string{"pkg/a.go"}})
	comesAfter := w.create(store.Task{Title: "comes after", Prompt: hangs, Provider: "fake", After: []int64{first}})
	w.tx(func(x *store.Tx) error { return x.Set(store.Workers, "1", "owner") })
	last := w.create(store.Task{Title: "last", Prompt: hangs, Provider: "fake"})
	w.start(w.o)
	w.until("the three that wait say why", func(snap store.Snapshot) bool {
		return len(snap.Running) == 1 && at(overlaps, "ready", "overlap:t1")(snap) && at(comesAfter, "ready", "after:t1")(snap) &&
			at(last, "ready", "slot")(snap)
	})
	w.settled()
	if n := w.settled(); n != 0 {
		t.Errorf("with every reason stored a tick applied %d actions; want none", n)
	}
	if n := w.events(overlaps, "waiting", ""); n != 1 {
		t.Errorf("%d waiting events for the task that overlaps; want its reason stored once", n)
	}
	// The owner raises the slot count while saddle runs.
	w.tx(func(x *store.Tx) error { return x.Set(store.Workers, "4", "owner") })
	w.until("the task that waited for a slot is working", func(snap store.Snapshot) bool { return task(snap, last).State == "working" })
	if snap := w.snap(); !at(overlaps, "ready", "overlap:t1")(snap) || !at(comesAfter, "ready", "after:t1")(snap) {
		t.Errorf("a free slot started a task that waits for t1: %+v", snap.Live)
	}
	// The first task ends closed: it blocks neither any more, and the one
	// that came after it is told its dependency did not merge.
	w.tx(func(x *store.Tx) error {
		_, _, err := x.Transition(first, core.Event{Kind: core.Kill})
		return err
	})
	w.until("both have a turn", func(store.Snapshot) bool {
		return w.firstAttempt(overlaps) != 0 && w.firstAttempt(comesAfter) != 0
	})
	told := w.delivered(w.firstAttempt(comesAfter))
	if !strings.Contains(told, `saddle: t1 (first), which this task comes after, was closed without merging`) {
		t.Errorf("the task that came after t1 was started with %q; want to be told t1 did not merge", told)
	}
}

// Failover: a task whose provider ran out of quota half-way is routed to the
// next provider on its next turn. It keeps its worktree, starts a new
// session with its brief, and is told it is taking over a branch.
func TestATaskWhoseProviderIsOutTakesOverItsOwnWorktreeOnTheNextProvider(t *testing.T) {
	w := newWorld(t)
	w.o.Config.Route.Standard = []string{"fake", "fake2:big"}
	w.o.Config.Providers["fake"], w.o.Config.Providers["fake2"] = config.Provider{Verified: true}, config.Provider{Verified: true}
	id := w.create(store.Task{Title: "Half done", Prompt: fake.QuotaError(0).Prompt()})
	w.start(w.o)
	w.until("the first turn met the quota", func(store.Snapshot) bool { return w.attempt(1).Outcome == "quota" })
	snap := w.snap()
	if p := snap.Providers; len(p) != 1 || p[0].Name != "fake" || p[0].Available {
		t.Fatalf("providers = %+v; want fake out", p)
	}
	worktree := task(snap, id).Worktree
	if a := w.attempt(1); a.Provider != "fake" || worktree == "" {
		t.Fatalf("attempt 1 = %+v in %q; want the first of the standard list, in a worktree", a, worktree)
	}
	w.until("a second turn was started", func(store.Snapshot) bool { return w.attempt(2).ID != 0 })
	if a := w.attempt(2); a.Provider != "fake2" || a.Model != "big" {
		t.Errorf("attempt 2 ran on %s:%s; want the next in the list, fake2:big", a.Provider, a.Model)
	}
	got := task(w.snap(), id)
	if got.Worktree != worktree || got.Provider != "fake2" || got.Model != "big" || !strings.HasSuffix(got.Why, "taking over from fake") {
		t.Errorf("task = %+v; want the same worktree %s, on fake2:big, saying it took over", got, worktree)
	}
	if _, err := os.Stat(worktree); err != nil {
		t.Errorf("the worktree is gone: %v", err)
	}
	if entries, _ := os.ReadDir(w.o.Repo.Worktrees); len(entries) != 1 {
		t.Errorf("%d directories under worktrees; want the one it had", len(entries))
	}
	if told := w.delivered(2); !strings.Contains(told, "saddle: You are taking over this task's branch from fake") {
		t.Errorf("attempt 2 was started with %q; want to be told it takes over a branch", told)
	}
	if n := w.events(id, "session", ""); n != 1 {
		t.Errorf("%d session events; want only the first provider's: the second starts a new one from the brief", n)
	}
}

// With every provider out nothing starts, the first reset is recorded once,
// and the task carries on when its provider is back.
func TestWithEveryProviderOutNothingStartsUntilTheFirstReset(t *testing.T) {
	w := newWorld(t)
	w.o.Config.Route.Standard = []string{"fake"}
	w.o.Config.Providers = map[string]config.Provider{"fake": {Verified: true}}
	reset := w.clock.Now().Add(10 * time.Minute)
	id := w.create(store.Task{Title: "Half done", Prompt: fake.QuotaError(reset.Unix()).Prompt()})
	other := w.create(store.Task{Title: "Not started", Prompt: fake.Hangs().Prompt()})
	w.tx(func(x *store.Tx) error { return x.Set(store.Workers, "1", "owner") })
	w.start(w.o)
	told := func(snap store.Snapshot) bool { return snap.Settings[store.ProvidersOut].Value != "" }
	snap := w.until("the outage is recorded", func(snap store.Snapshot) bool {
		return told(snap) && at(id, "ready", "no_provider")(snap) && at(other, "ready", "no_provider")(snap)
	})
	if got, want := snap.Settings[store.ProvidersOut].Value, reset.UnixMilli(); got != strconv.FormatInt(want, 10) {
		t.Errorf("providers_out = %s; want the first reset, %d", got, want)
	}
	w.settled()
	if n := w.settled(); n != 0 || w.attempt(2).ID != 0 {
		t.Errorf("with every provider out a tick applied %d actions and attempt 2 is %+v; want nothing started", n, w.attempt(2))
	}
	if n := w.events(0, "setting", store.ProvidersOut+"="); n != 1 {
		t.Errorf("the outage was recorded %d times; want once", n)
	}
	w.clock.advance(10 * time.Minute)
	w.until("the oldest task has a turn again", func(store.Snapshot) bool { return w.attempt(2).ID != 0 })
	if a := w.attempt(2); a.Task != id || a.Provider != "fake" {
		t.Errorf("attempt 2 = %+v; want the half-done task back on fake", a)
	}
	if got := w.delivered(2); !strings.Contains(got, "saddle: Carry on with this task") {
		t.Errorf("attempt 2 was started with %q; want to be told to carry on", got)
	}
}
