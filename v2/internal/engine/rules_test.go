package engine

import (
	"errors"
	"strings"
	"testing"

	"github.com/brandonapol/saddle/v2/internal/store"
)

// An engine that starts while the forge is unreachable has the rules the
// last engine cached: it starts turns with them, says so in rules_cached,
// which status shows, and reads them from the forge again when it answers
// (#1029; the soak's seed 207 started no turn through a forge outage).
func TestRulesComeFromTheCacheWhileTheForgeIsUnreachable(t *testing.T) {
	m := newMerges(t, required(), nil)
	first, err := m.e.rules(bg)
	if err != nil {
		t.Fatal(err)
	}
	cached := func() string { return m.snap().Settings[store.RulesCached].Value }
	// A new engine: it has read nothing yet.
	m.e = &Engine{s: m.s, o: m.e.o, wake: make(chan struct{}, 1), busy: map[string]bool{}, spawned: map[int64]bool{}}
	m.f.Fail("RepoSettings", errors.New("gh: request timed out"))
	got, err := m.e.rules(bg)
	if err != nil || got.Hash != first.Hash || got.Hash == "" {
		t.Fatalf("with the forge down rules gave %+v, %v; want the cached rules", got, err)
	}
	if !strings.Contains(cached(), "request timed out") {
		t.Errorf("%s = %q; want why the rules are the cached ones", store.RulesCached, cached())
	}
	m.f.Fail("RepoSettings", nil)
	calls := m.calls("RepoSettings")
	if _, err := m.e.rules(bg); err != nil || m.calls("RepoSettings") != calls+1 || cached() != "" {
		t.Errorf("with the forge back: %v, %d more reads, %s = %q; want one read of the forge and the note gone",
			err, m.calls("RepoSettings")-calls, store.RulesCached, cached())
	}
	if _, err := m.e.rules(bg); err != nil || m.calls("RepoSettings") != calls+1 {
		t.Errorf("an engine that has read the forge read it again: %v", err)
	}
	// With nothing cached there is nothing to fall back on.
	m.tx(func(x *store.Tx) error { return x.Set("rules", "", "test") })
	m.e.rulesRead = false
	m.f.Fail("RepoSettings", errors.New("gh: request timed out"))
	if _, err := m.e.rules(bg); err == nil {
		t.Error("rules with no cache and no forge gave no error")
	}
}
