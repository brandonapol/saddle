package engine

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/brandonapol/saddle/internal/core"
	"github.com/brandonapol/saddle/internal/store"
)

// failedEvents are the action_failed events that name key.
func failedEvents(snap store.Snapshot, key string) (out []string) {
	for _, e := range snap.Events {
		if e.Kind == "action_failed" && strings.Contains(e.Data, key) {
			out = append(out, e.Data)
		}
	}
	return out
}

// The first failure of a run is on record with its error, and the success
// that follows deletes the retry but not the event (#1052).
func TestAFailedActionWritesOneEventAndSuccessKeepsIt(t *testing.T) {
	p := newPub(t, nil)
	a := core.Action{Do: core.DoStartTurn, Task: p.id, Inputs: "same"}
	for i := 0; i < 3; i++ {
		if err := p.e.settle(bg, a, errors.New("git rebase: boom")); err != nil {
			t.Fatal(err)
		}
	}
	if got := failedEvents(p.snap(), a.Key()); len(got) != 1 || !strings.Contains(got[0], "git rebase: boom") {
		t.Fatalf("events after three failures = %q; want one with the error", got)
	}
	if err := p.e.settle(bg, a, nil); err != nil {
		t.Fatal(err)
	}
	if len(p.snap().Retries) != 0 || len(failedEvents(p.snap(), a.Key())) != 1 {
		t.Errorf("after success: retries %v, events %q; want no retry and the event kept", p.snap().Retries, failedEvents(p.snap(), a.Key()))
	}
	a.Inputs = "other" // a new run
	_ = p.e.settle(bg, a, errors.New("again"))
	if got := failedEvents(p.snap(), a.Key()); len(got) != 2 {
		t.Errorf("a new run wrote %d events in all; want 2", len(got))
	}
}

// An action that fails past the threshold tells the owner once and wakes the
// orchestrator once; failing again with the same inputs does neither.
func TestAnActionFailingPastTheThresholdNotifiesAndWakesOnce(t *testing.T) {
	var posts atomic.Int32
	hook := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { posts.Add(1) }))
	defer hook.Close()
	p := newPub(t, func(o *Options) {
		o.Config.Limits.ActionFailures = 0
		o.Config.Notify.Webhook = hook.URL
	})
	var orch int64
	p.tx(func(x *store.Tx) error {
		task, err := x.Orchestrator()
		orch = task.ID
		return err
	})
	wakes := func() (n int) {
		for _, m := range p.msgs(orch) {
			if m.Kind == "failing" {
				n++
			}
		}
		return n
	}
	a := core.Action{Do: core.DoStartTurn, Task: p.id, Inputs: "same"}
	fail := func() {
		t.Helper()
		if err := p.e.settle(bg, a, errors.New("boom")); err != nil {
			t.Fatal(err)
		}
		if err := p.e.notifyOwner(bg, core.Action{Do: core.DoNotifyOwner}); err != nil {
			t.Fatal(err)
		}
	}
	fail() // the first failure: not long enough
	p.clock.advance(5 * time.Minute)
	fail()
	if posts.Load() != 0 || wakes() != 0 {
		t.Fatalf("after 5 minutes: %d notices, %d wakes; want none", posts.Load(), wakes())
	}
	p.clock.advance(6 * time.Minute)
	fail()
	if posts.Load() != 1 || wakes() != 1 {
		t.Fatalf("after 11 minutes: %d notices, %d wakes; want one each", posts.Load(), wakes())
	}
	p.clock.advance(time.Hour)
	fail()
	if posts.Load() != 1 || wakes() != 1 {
		t.Errorf("a later failure of the same run: %d notices, %d wakes; want still one each", posts.Load(), wakes())
	}
}

// msgs are the undelivered messages of a task.
func (p *pub) msgs(task int64) (out []store.Message) {
	p.tx(func(x *store.Tx) (err error) {
		out, err = x.Pending(task)
		return err
	})
	return out
}
