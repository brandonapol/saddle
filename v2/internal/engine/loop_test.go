package engine

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/brandonapol/saddle/v2/internal/core"
	"github.com/brandonapol/saddle/v2/internal/mcp"
	"github.com/brandonapol/saddle/v2/internal/store"
)

// loop adds a loop to the orchestrator, every half hour, unless l says
// otherwise. Its first run is due at once, as the loop tool makes it.
func (w *world) loop(l core.Loop) int64 {
	w.t.Helper()
	w.tx(func(x *store.Tx) (err error) {
		if l.Target == "" {
			l.Target = core.Orchestrator
		}
		l.Every, l.NextAt = 30*time.Minute.Milliseconds(), x.Now()
		l.ID, err = x.PutLoop(l)
		return err
	})
	return l.ID
}

// mail is a task's undelivered messages, as "sender: body | ...".
func (w *world) mail(task int64) string {
	w.t.Helper()
	var out []string
	w.tx(func(x *store.Tx) error {
		msgs, err := x.Pending(task)
		for _, m := range msgs {
			out = append(out, m.Sender+": "+m.Body)
		}
		return err
	})
	return strings.Join(out, " | ")
}

// read marks a task's messages delivered, as its agent's wait does.
func (w *world) read(task int64) {
	w.t.Helper()
	w.tx(func(x *store.Tx) error { return x.Deliver(task, 1<<40, 0) })
}

// ran is the condition that the active loops have run this often, in order.
func ran(runs ...int) func(store.Snapshot) bool {
	return func(snap store.Snapshot) bool {
		var got []int
		for _, l := range snap.Loops {
			got = append(got, l.Runs)
		}
		return slices.Equal(got, runs)
	}
}

// A held orchestrator starts no turn, so its inbox is what the loop put there.
func heldOrchestrator(w *world) int64 {
	return w.make(store.Task{Title: "orchestrator", Role: core.Orchestrator}, core.Hold)
}

func TestALoopRunsOnItsIntervalAndNeverStacksUp(t *testing.T) {
	w := newWorld(t)
	orch := heldOrchestrator(w)
	w.loop(core.Loop{Prompt: "look at the open PRs"})
	w.start(w.o)
	w.until("the loop's first run, at once", ran(1))
	if got := w.mail(orch); got != "loop 1: look at the open PRs" {
		t.Fatalf("the orchestrator's inbox is %q", got)
	}
	// Its target has not read that one: however long passes, no second is sent.
	for range 3 {
		w.clock.advance(time.Hour)
		if n := w.settled(); n != 0 || !ran(1)(w.snap()) {
			t.Fatalf("with its message undelivered, %d actions were applied and the loops are %+v", n, w.snap().Loops)
		}
	}
	if got := w.mail(orch); got != "loop 1: look at the open PRs" {
		t.Fatalf("messages stacked up behind a busy target: %q", got)
	}
	// Read, and long overdue: the next goes at once, and only one.
	w.read(orch)
	w.until("the second run", ran(2))
	w.read(orch)
	// From then it is half an hour to the next, which the engine's own timer wakes it for.
	w.clock.advance(30*time.Minute - time.Millisecond)
	if n := w.settled(); n != 0 || w.mail(orch) != "" {
		t.Fatalf("1ms before the loop is due: %d actions applied, inbox %q", n, w.mail(orch))
	}
	w.clock.advance(time.Millisecond) // nothing is written
	w.until("the third run, on the interval", ran(3))
	if got, next := w.mail(orch), w.snap().Loops[0].NextAt; got != "loop 1: look at the open PRs" || next != w.clock.Now().Add(30*time.Minute).UnixMilli() {
		t.Errorf("after the third run the inbox is %q and the next is due at %d", got, next)
	}
}

func TestEachUntilAMaxAndAGoneTargetEndALoopAndSayWhy(t *testing.T) {
	w := newWorld(t)
	var mu sync.Mutex
	var told []string
	o := w.o
	o.Config.Notify.Desktop = true
	o.desktop = func(_ context.Context, text string) error {
		mu.Lock()
		defer mu.Unlock()
		told = append(told, text)
		return nil
	}
	orch := heldOrchestrator(w)
	worker := w.make(store.Task{Title: "Add a thing"}, core.Hold)
	ticket := func(id, state string) {
		w.tx(func(x *store.Tx) error {
			return x.PutTicket(store.Ticket{ForgeID: id, Title: "Issue " + id, State: state})
		})
	}
	ticket("12", "open")
	ticket("13", "open")
	at := w.clock.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	for _, until := range []string{fmt.Sprintf("merged:t%d", worker), "merged:#12", "closed:#13", "main-green", "idle", "time:" + at} {
		w.loop(core.Loop{Prompt: "look", Until: until})
	}
	w.loop(core.Loop{Prompt: "look", Max: 2})
	w.loop(core.Loop{Prompt: "are you stuck?", Target: fmt.Sprintf("t%d", worker)})
	w.start(o)
	w.until("every loop's first run", ran(1, 1, 1, 1, 1, 1, 1, 1))
	// ended waits for exactly these loops to have ended, each with its reason told once.
	var want []string
	ended := func(reasons ...string) {
		t.Helper()
		want = append(want, reasons...)
		slices.Sort(want)
		w.until(fmt.Sprintf("%d loops have ended: %q", len(want), reasons), func(snap store.Snapshot) bool {
			mu.Lock()
			defer mu.Unlock()
			slices.Sort(told)
			return slices.Equal(told, want) && len(snap.Loops) == 8-len(want)
		})
		var events []string
		for _, e := range w.snap().Events {
			if e.Kind == "loop_ended" {
				events = append(events, e.Data)
			}
		}
		if slices.Sort(events); !slices.Equal(events, want) {
			t.Fatalf("the loop_ended events are %q; want %q", events, want)
		}
		if n := w.settled(); n != 0 {
			t.Fatalf("after %q, %d more actions were applied", reasons, n)
		}
	}
	ended() // none yet: base's checks are not known, which is not green
	w.tx(func(x *store.Tx) error { return x.Set("base.checks", "pending", "engine") })
	ended()
	w.tx(func(x *store.Tx) error { return x.Set("base.checks", "green", "engine") })
	ended("Loop 4 ended: its until, main-green, is true")
	ticket("12", "done")
	ended("Loop 2 ended: its until, merged:#12, is true")
	ticket("13", "done")
	ended("Loop 3 ended: its until, closed:#13, is true")
	w.clock.advance(time.Hour - time.Second)
	ended()
	w.clock.advance(time.Second)
	ended("Loop 6 ended: its until, time:" + at + ", is true")
	// The worker's PR merges: the loop that waited for it ends, the loop
	// that was for it ends, and with no ticket open and no worker left there
	// is nothing ready and nothing running.
	w.tx(func(x *store.Tx) error {
		_, _, err := x.Transition(worker, core.Event{Kind: core.PRObserved, Arg: "merged"})
		return err
	})
	ended(fmt.Sprintf("Loop 1 ended: its until, merged:t%d, is true", worker), "Loop 5 ended: its until, idle, is true",
		fmt.Sprintf("Loop 8 ended: t%d ended", worker))
	// The last loop has run once of its two: its second goes when the first is read, and then it is over.
	w.read(orch)
	ended("Loop 7 ended: it ran 2 times, its max")
	if got := w.mail(orch); got != "loop 7: look" {
		t.Errorf("the orchestrator's inbox is %q; want the capped loop's second run", got)
	}
}

func TestALoopSurvivesAnEngineRestartAndStopsWhenStopped(t *testing.T) {
	w := newWorld(t)
	orch := heldOrchestrator(w)
	w.loop(core.Loop{Prompt: "look at the open PRs"})
	stop := w.start(w.o)
	w.until("the first run", ran(1))
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	// While no engine runs the message is read and the loop comes due: the
	// next engine knows it from the row alone.
	w.read(orch)
	w.clock.advance(30 * time.Minute)
	stop = w.start(w.o)
	w.until("the second run, by a new engine", ran(2))
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	// An engine killed as it fires the third: the one after it sends no second copy.
	w.read(orch)
	w.clock.advance(30 * time.Minute)
	w.dieAt("loops fired")()
	w.start(w.o)
	if n := w.settled(); n != 0 || !ran(3)(w.snap()) || w.mail(orch) != "loop 1: look at the open PRs" {
		t.Fatalf("after a kill mid-fire: %d actions applied, loops %+v, inbox %q; want one third run", n, w.snap().Loops, w.mail(orch))
	}
	// Stopped, it never runs again.
	if _, err := mcp.Do(bg, w.s, mcp.Caller{Role: "owner"}, "loop", mcp.Args{"stop": "1"}); err != nil {
		t.Fatal(err)
	}
	w.read(orch)
	w.clock.advance(2 * time.Hour)
	if n := w.settled(); n != 0 || len(w.snap().Loops) != 0 || w.mail(orch) != "" {
		t.Errorf("after stop: %d actions applied, loops %+v, inbox %q", n, w.snap().Loops, w.mail(orch))
	}
}
