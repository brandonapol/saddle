package soak

import (
	"fmt"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/brandonapol/saddle/v2/internal/core"
)

func env(name string, otherwise int) int {
	if n, err := strconv.Atoi(os.Getenv(name)); err == nil && n > 0 {
		return n
	}
	return otherwise
}

// TestSoak takes each seed's tickets to main through the real engine. The
// short run, in make check, is three seeds of ten tickets. SOAK_LONG=1 is the
// nightly run: SOAK_SEEDS seeds (five) of SOAK_TICKETS tickets (a hundred),
// starting at SOAK_FROM (one hundred). SOAK_SEED=n runs that seed alone, at
// SOAK_TICKETS tickets (ten), which is how a failure says to replay it.
func TestSoak(t *testing.T) {
	from, seeds, tickets := 1, 3, 10
	if os.Getenv("SOAK_LONG") != "" {
		from, seeds, tickets = env("SOAK_FROM", 100), env("SOAK_SEEDS", 5), 100
	}
	if seed := env("SOAK_SEED", 0); seed > 0 {
		from, seeds = seed, 1
	}
	tickets = env("SOAK_TICKETS", tickets)
	for seed := from; seed < from+seeds; seed++ {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, generate(int64(seed), tickets))
			if err := h.run(); err != nil {
				t.Fatal(err)
			}
			st := h.stats
			var ends []string
			for final, n := range st.final {
				ends = append(ends, fmt.Sprintf("%d %s", n, final))
			}
			slices.Sort(ends)
			t.Logf("seed %d: %d tickets in mode %s ended %s; %d rounds, %d turns, %d merges, the engine killed %d times and %d more with an index.lock left\nevents %v\nforge calls %v%s",
				seed, tickets, h.sc.Mode, strings.Join(ends, ", "), st.rounds, st.turns, st.merges, st.kills, st.locks, st.events, st.calls, st.trails)
		})
	}
}

// The same seed is the same scenario, and the short run's seeds deal every
// fault in the deck.
func TestASeedIsOneScenarioAndTheShortRunDealsEveryFault(t *testing.T) {
	dealt := map[string]bool{}
	for seed := int64(1); seed <= 3; seed++ {
		sc := generate(seed, 10)
		if again := generate(seed, 10); !reflect.DeepEqual(sc, again) {
			t.Errorf("seed %d gave two scenarios:\n%+v\n%+v", seed, sc, again)
		}
		for _, tk := range sc.Tickets {
			dealt[tk.Fault] = true
		}
	}
	for _, fault := range deck {
		if !dealt[fault] && skipped[fault] == "" {
			t.Errorf("no ticket of seeds 1 to 3 is dealt %q", fault)
		}
	}
	for fault, why := range skipped {
		t.Logf("the fault %q is left out: %s", fault, why)
	}
}

// The harness itself: a transition broken so that it latches is caught by
// the stuck-task invariant. Here a red PR parks its task in blocked:
// question, where nobody asked anything and so nobody will answer.
func TestALatchIsCaughtByTheStuckInvariant(t *testing.T) {
	i := slices.IndexFunc(core.Table, func(r core.Rule) bool { return r.From == core.PROpen && r.On == core.PRObserved && r.Arg == "red" })
	if i < 0 {
		t.Fatal("the table has no rule for a red PR")
	}
	was := core.Table[i]
	core.Table[i] = core.Rule{From: core.PROpen, On: core.PRObserved, Arg: "red", To: core.Blocked, Reason: "question"}
	sc := scenario{Seed: 1, Mode: "required", Workers: 2, Patience: 1, Tickets: []ticket{
		{N: 1, Fault: "red", Touches: []string{"soak/t1/**"}, CI: []string{"fail"}},
		{N: 2, Fault: "none", Touches: []string{"soak/t2/**"}},
	}}
	h := newHarness(t, sc)
	err := h.run()
	h.stop() // before the table is whole again: the engine reads it
	core.Table[i] = was
	if err == nil {
		t.Fatal("the run ended with a task latched in blocked: question")
	}
	for _, want := range []string{"stuck: t1 (ticket 1) has been blocked: question", "SOAK_SEED=1"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the failure lacks %q:\n%v", want, err)
		}
	}
	if spent := h.clock.Now().Sub(h.began); spent > 2*bound {
		t.Errorf("the latch was caught only after %s; the bound is %s", spent, bound)
	}
}
