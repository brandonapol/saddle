package engine

import (
	"strings"
	"testing"

	"github.com/brandonapol/saddle/v2/internal/forge"
	"github.com/brandonapol/saddle/v2/internal/store"
)

// The running engine, not the test, ticks here: a published task is asked
// to merge, the forge is read again at once because saddle changed it, and
// then only once per interval. Nothing loops while the PR waits.
func TestTheEngineAsksOnceReadsAgainAndThenWaits(t *testing.T) {
	m := newMerges(t, required(), nil)
	id, pr := m.open()
	count := func(method string) (n int) {
		for _, c := range m.f.Calls() {
			if strings.HasPrefix(c, method+"[") {
				n++
			}
		}
		return n
	}
	m.start(m.e.o)
	m.until("auto-merge is asked for and the forge read again", func(store.Snapshot) bool {
		return count("EnableAutoMerge") == 1 && count("OpenPRs") == 2
	})
	for range 3 {
		m.settled()
	}
	if count("EnableAutoMerge") != 1 || count("OpenPRs") != 2 {
		t.Fatalf("%d requests and %d reads while the PR waits; want 1 and 2", count("EnableAutoMerge"), count("OpenPRs"))
	}
	m.f.SetCheck(pr, "ci", forge.Passed) // the forge merges
	m.clock.advance(m.o.Config.Forge.Interval)
	snap := m.until("the task is merged", func(snap store.Snapshot) bool { return task(snap, id).State == "merged" })
	if len(snap.Retries) != 0 || count("EnableAutoMerge") != 1 {
		t.Errorf("retries %+v, %d requests; want none and one", snap.Retries, count("EnableAutoMerge"))
	}
}
