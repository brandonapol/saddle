package engine

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/brandonapol/saddle/v2/internal/core"
	"github.com/brandonapol/saddle/v2/internal/store"
	"github.com/brandonapol/saddle/v2/internal/triage"
)

const jevKey = "jev-test-key-0123456789"

// fakeJev is Jev: it answers every call with reply and keeps what it was asked.
type fakeJev struct {
	mu           sync.Mutex
	keys, states []string
	reply        func(key string) (triage.Answer, error)
}

func (j *fakeJev) Ask(_ context.Context, key, state, _ string, _ map[string]string) (triage.Answer, int64, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.keys, j.states = append(j.keys, key), append(j.states, state)
	a, err := j.reply(key)
	return a, 440, err
}

func (j *fakeJev) asked() []string {
	j.mu.Lock()
	defer j.mu.Unlock()
	return append([]string{}, j.keys...)
}

// lockedBuffer is the engine's log, which its goroutines write.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

// triageWorld is a held orchestrator, a worker blocked on a question it
// asked, an engine that tells the owner by desktop notification and asks
// jev, and an environment with the given key in JEV_TOKEN ("" is none) and
// an empty credentials directory. told is what the owner was told so far.
func triageWorld(t *testing.T, key string, reply func(string) (triage.Answer, error)) (w *world, jev *fakeJev, log *lockedBuffer, told func() string) {
	t.Helper()
	for k, v := range map[string]string{"XDG_CONFIG_HOME": t.TempDir(), "JEV_TOKEN": key, "TYPESAFE_API_KEY": ""} {
		t.Setenv(k, v)
	}
	w, jev, log = newWorld(t), &fakeJev{reply: reply}, &lockedBuffer{}
	var mu sync.Mutex
	var said []string
	o := w.o
	o.Jev, o.Log, o.Config.Notify.Desktop = jev, log, true
	o.desktop = func(_ context.Context, text string) error {
		mu.Lock()
		defer mu.Unlock()
		said = append(said, text)
		return nil
	}
	w.make(store.Task{Title: "orchestrator", Role: core.Orchestrator}, core.Hold)
	worker := w.make(store.Task{Title: "Add a rate limiter"}, core.SlotGranted, core.Asked)
	w.tx(func(x *store.Tx) error {
		_, err := x.Ask(worker, "May I drop the old uploads table?", []string{"yes", "no"})
		return err
	})
	w.o = o
	w.start(o)
	return w, jev, log, func() string {
		mu.Lock()
		defer mu.Unlock()
		return strings.Join(said, " | ")
	}
}

func (w *world) calls() []store.TriageCall {
	w.t.Helper()
	calls, err := w.s.TriageCalls(bg, 0)
	if err != nil {
		w.t.Fatal(err)
	}
	return calls
}

func notifiedOf(key string) func(store.Snapshot) bool {
	return func(snap store.Snapshot) bool { return strings.Contains(snap.Settings[notified].Value, key) }
}

// A worker's question that Jev is sure only the owner can answer is the
// owner's at once: they are told with no time passing. Jev is asked once,
// about the worker's question and not the orchestrator's own, and the call
// is one row.
func TestASureOwnerAnswerMakesAWorkersQuestionTheOwnersAtOnce(t *testing.T) {
	w, jev, _, told := triageWorld(t, jevKey, func(string) (triage.Answer, error) {
		return triage.Answer{Choice: triage.Owner, Confidence: 0.9}, nil
	})
	w.until("the owner is told of the question", notifiedOf("question:1"))
	if got := told(); got != "Question 1 from t2: May I drop the old uploads table?" {
		t.Errorf("the owner was told %q", got)
	}
	w.tx(func(x *store.Tx) error {
		_, err := x.Ask(1, "Merge it?", nil) // the orchestrator's own: the owner's already
		return err
	})
	w.until("the owner is told of the orchestrator's question", notifiedOf("question:2"))
	w.clock.advance(time.Hour)
	if n := w.settled(); n != 0 {
		t.Errorf("an hour on the engine applied %d actions", n)
	}
	want := store.TriageCall{At: w.calls()[0].At, Purpose: "question", Task: 2, Verdict: "owner", Confidence: 0.9, Route: "owner", TokensIn: 440}
	if calls := w.calls(); len(calls) != 1 || calls[0] != want || want.At == 0 {
		t.Errorf("the calls are %+v, want one: %+v", calls, want)
	}
	state := "A coding agent working alone on the task \"Add a rate limiter\" stopped to ask:\n\nMay I drop the old uploads table?\nOptions: yes | no"
	if fmt.Sprint(jev.asked()) != fmt.Sprint([]string{jevKey}) || jev.states[0] != state {
		t.Errorf("Jev was asked %d times, first about %q", len(jev.asked()), jev.states)
	}
	if q := w.snap().Questions; len(q) != 2 || q[0].Triage != "owner" || q[1].Triage != "" {
		t.Errorf("the open questions are %+v", q)
	}
}

// With no key, on an error, on a timeout and on an unsure answer the
// question takes the route it takes without Jev: the owner is told when
// [questions] escalate_after has passed and not before. A failed call is a
// row too, it is not made again, and it leaves no retry behind. The key is
// in nothing saddle wrote.
func TestWithoutAKeyOrOnAFailureAQuestionTakesTheDefaultRoute(t *testing.T) {
	cases := map[string]struct {
		key   string
		reply func(string) (triage.Answer, error)
		want  store.TriageCall
	}{
		"no key": {},
		"an error": {key: jevKey, reply: func(key string) (triage.Answer, error) {
			return triage.Answer{}, fmt.Errorf("jev answered 500: it broke for %s", key)
		}, want: store.TriageCall{Route: "orchestrator", Error: "jev answered 500: it broke for <key>"}},
		"a timeout": {key: jevKey, reply: func(string) (triage.Answer, error) { return triage.Answer{}, context.DeadlineExceeded },
			want: store.TriageCall{Route: "orchestrator", Error: "context deadline exceeded"}},
		"an unsure answer": {key: jevKey, reply: func(string) (triage.Answer, error) {
			return triage.Answer{Choice: triage.Owner, Confidence: 0.3}, nil
		}, want: store.TriageCall{Verdict: "owner", Confidence: 0.3, Route: "orchestrator"}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			w, jev, log, told := triageWorld(t, c.key, c.reply)
			if c.key != "" {
				w.until("the call is recorded", func(store.Snapshot) bool { return len(w.calls()) == 1 })
			}
			w.clock.advance(w.o.Config.Questions.EscalateAfter - time.Millisecond)
			if n := w.settled(); n != 0 || told() != "" {
				t.Fatalf("1ms before the question is the owner's: %d actions applied, the owner was told %q", n, told())
			}
			w.clock.advance(time.Millisecond)
			snap := w.until("the owner is told of the question", notifiedOf("question:1"))
			if got := told(); got != "Question 1 from t2: May I drop the old uploads table?" {
				t.Errorf("the owner was told %q", got)
			}
			calls := w.calls()
			if c.key == "" {
				if len(calls) != 0 || len(jev.asked()) != 0 {
					t.Errorf("with no key Jev was asked %d times and the calls are %+v", len(jev.asked()), calls)
				}
				return
			}
			c.want.At, c.want.Purpose, c.want.Task, c.want.TokensIn = calls[0].At, "question", 2, 440
			if len(calls) != 1 || calls[0] != c.want || len(jev.asked()) != 1 || len(snap.Retries) != 0 {
				t.Errorf("the calls are %+v, want one: %+v; Jev was asked %d times; retries %+v", calls, c.want, len(jev.asked()), snap.Retries)
			}
			log.mu.Lock()
			wrote := log.b.String() + fmt.Sprintf("%+v", snap)
			log.mu.Unlock()
			_ = filepath.WalkDir(w.state, func(path string, d os.DirEntry, _ error) error {
				if data, err := os.ReadFile(path); err == nil && !d.IsDir() {
					wrote += string(data)
				}
				return nil
			})
			if !strings.Contains(wrote, "triage: done") || strings.Contains(wrote, jevKey) {
				t.Errorf("the log, the snapshot and the state directory hold the key, or the log has no triage line:\n%s", log.b.String())
			}
		})
	}
}

// The engine keeps no key: one stored while it runs is used by the next
// call, and one that replaces it by the call after that.
func TestAKeyStoredWhileTheEngineRunsIsUsedByTheNextCall(t *testing.T) {
	w, jev, _, _ := triageWorld(t, "", func(string) (triage.Answer, error) {
		return triage.Answer{Choice: triage.Orchestrator, Confidence: 0.9}, nil
	})
	if n := w.settled(); n != 0 || len(jev.asked()) != 0 {
		t.Fatalf("with no key the engine applied %d actions and asked Jev %d times", n, len(jev.asked()))
	}
	for i, key := range []string{"stored-later", "stored-after-that"} {
		if err := triage.Save(key); err != nil {
			t.Fatal(err)
		}
		if i > 0 { // a second question, asked once the second key is stored
			another := w.make(store.Task{Title: "Another"}, core.SlotGranted, core.Asked)
			w.tx(func(x *store.Tx) error {
				_, err := x.Ask(another, "Which one?", nil)
				return err
			})
		}
		w.settled() // a tick: nothing told the engine of the file
		w.until("Jev is asked with the new key", func(store.Snapshot) bool { return len(w.calls()) == i+1 })
		if got := jev.asked(); len(got) != i+1 || got[i] != key {
			t.Errorf("Jev was asked with the keys %q, want the last to be %q", got, key)
		}
	}
}
