package engine

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/brandonapol/saddle/v2/internal/config"
	"github.com/brandonapol/saddle/v2/internal/core"
	"github.com/brandonapol/saddle/v2/internal/driver"
	"github.com/brandonapol/saddle/v2/internal/driver/fake"
	"github.com/brandonapol/saddle/v2/internal/mcp"
	"github.com/brandonapol/saddle/v2/internal/store"
)

var owner = mcp.Caller{Role: "owner"}

// chat is the owner's message to the orchestrator, whose task is made on
// first use. It returns that task's id.
func (w *world) chat(body string) int64 {
	w.t.Helper()
	if _, err := mcp.Do(bg, w.s, owner, "message", mcp.Args{"task": core.Orchestrator, "body": body}); err != nil {
		w.t.Fatal(err)
	}
	var id int64
	w.tx(func(x *store.Tx) error {
		t, err := x.Orchestrator()
		id = t.ID
		return err
	})
	return id
}

// orchTurn is one of the orchestrator's turns: its attempt, its digest and
// the other messages it was started with.
type orchTurn struct {
	store.Attempt
	digests []string
	said    string
}

func (w *world) orchTurns(task int64) (out []orchTurn) {
	w.t.Helper()
	w.tx(func(x *store.Tx) error {
		for id := int64(1); ; id++ {
			a, err := x.Attempt(id)
			if err != nil {
				return nil // no more attempts
			} else if a.Task != task {
				continue
			}
			turn := orchTurn{Attempt: a}
			msgs, err := x.Delivered(id)
			for _, m := range msgs {
				if m.Kind == core.DigestKind {
					turn.digests = append(turn.digests, m.Body)
				} else {
					turn.said += m.Sender + ": " + m.Body + "\n"
				}
			}
			if out = append(out, turn); err != nil {
				return err
			}
		}
	})
	return out
}

// slept waits until the orchestrator has had n turns and the last has ended.
func (w *world) slept(task int64, n int) []orchTurn {
	w.t.Helper()
	w.until(fmt.Sprintf("the orchestrator's turn %d has ended", n), func(snap store.Snapshot) bool {
		got := w.orchTurns(task)
		return len(got) == n && got[n-1].Outcome != "" && len(snap.Running) == 0
	})
	return w.orchTurns(task)
}

// The orchestrator's task is made by the owner's first message. Its new
// session's prompt is the brief; every turn is given one digest, made when
// the turn starts, and the one before is gone.
func TestEveryOrchestratorTurnIsGivenADigestOfTheStateItStartsIn(t *testing.T) {
	w := newWorld(t)
	w.twoProviders("")
	if live := w.snap().Live; len(live) != 0 {
		t.Fatalf("before anyone used it there are tasks: %+v", live)
	}
	orch := w.chat("work on the two flaky tests")
	if again := w.chat("and say when they are done"); again != orch {
		t.Fatalf("a second message made a second orchestrator: t%d and t%d", orch, again)
	}
	w.start(w.o)
	turns := w.slept(orch, 1)
	first := turns[0]
	if len(first.digests) != 1 || !strings.HasPrefix(first.digests[0], "## Saddle digest\n") || !strings.Contains(first.digests[0], "This is your first turn here.") {
		t.Fatalf("the first turn's digests are %q; want one, of a first turn", first.digests)
	}
	if first.said != "owner: work on the two flaky tests\nowner: and say when they are done\n" {
		t.Errorf("the first turn was given %q; want both messages, in order", first.said)
	}
	if argv := strings.Join(first.Argv, " "); !strings.Contains(argv, "--allow read") || !strings.Contains(argv, "--deny edit") || strings.Contains(argv, "--allow edit") {
		t.Errorf("the turn's command is %q; want the orchestrator's role from the driver's Permit: read, and no edits", argv)
	}
	got := task(w.snap(), orch)
	if got.Prompt != core.Brief() || got.Worktree != "" || got.State != "ready" || got.Reason != "wake" {
		t.Errorf("the orchestrator is %s: %s in %q with a prompt of %d bytes; want ready: wake, no worktree, and the brief", got.State, got.Reason, got.Worktree, len(got.Prompt))
	}
	worker := w.asker() // a task blocks on a question while the orchestrator sleeps
	w.tx(func(x *store.Tx) error {
		_, err := x.Ask(worker, "Which API?", nil)
		return err
	})
	second := w.slept(orch, 2)[1]
	for _, want := range []string{fmt.Sprintf("- t%d blocked: question for 0m on fake: Add a thing", worker), "Open questions, 1:", "No task changed state since your last turn started"} {
		if len(second.digests) != 1 || !strings.Contains(second.digests[0], want) {
			t.Errorf("the second turn's digests are %q; want one that says %q", second.digests, want)
		}
	}
	if !strings.Contains(second.said, "Which API?") || !slices.Contains(second.Argv, "--resume") {
		t.Errorf("the second turn was given %q with %v; want the question, in the session the first turn started", second.said, second.Argv)
	}
	if old := w.orchTurns(orch)[0].digests; len(old) != 0 {
		t.Errorf("the first turn's digest is still in the inbox: %q", old)
	}
}

// Wakes that arrive while the orchestrator's turn runs start nothing, and
// are one turn together when it has ended.
func TestWakesThatArriveDuringATurnAreBatchedIntoTheNext(t *testing.T) {
	clockFile := filepath.Join(t.TempDir(), "clock")
	if err := os.WriteFile(clockFile, []byte("0"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SADDLE_FAKE_CLOCK", clockFile)
	w := newWorld(t)
	w.twoProviders("")
	long := fake.Script{fake.Emit(driver.Event{Kind: driver.Session, Session: "s1"}), fake.Sleep(time.Minute), fake.Emit(driver.Event{Kind: driver.End})}
	orch := w.chat(long.Prompt())
	w.start(w.o)
	w.until("the orchestrator's turn is running", func(snap store.Snapshot) bool {
		return len(snap.Running) == 1 && snap.Running[0].PID > 0
	})
	w.chat("first")
	worker := w.asker()
	w.tx(func(x *store.Tx) error {
		_, err := x.Ask(worker, "Which API?", nil)
		return err
	})
	w.chat("last")
	findWork := core.FindWork("saddle:ready", "") // infinite mode's wake is a row in the same inbox
	w.send(store.Message{To: orch, Sender: "saddle", Dedup: "infinite:1", Body: findWork})
	if n := w.settled(); n != 0 || len(w.orchTurns(orch)) != 1 {
		t.Fatalf("with its turn running, five wakes applied %d actions and it has %d turns; want them to wait", n, len(w.orchTurns(orch)))
	}
	if err := os.WriteFile(clockFile, []byte("60000"), 0o600); err != nil {
		t.Fatal(err)
	}
	turns := w.slept(orch, 2)
	want := fmt.Sprintf("owner: first\nt%[1]d: t%[1]d \"Add a thing\" is now blocked: question.\nt%[1]d: Question 1: Which API?\nAnswer it with answer, or pass it to the owner with ask_owner.\nowner: last\nsaddle: ", worker) + findWork + "\n"
	if turns[0].Outcome != "ok" || turns[1].said != want {
		t.Errorf("the first turn ended %s and the second was given\n%q\nwant\n%q", turns[0].Outcome, turns[1].said, want)
	}
	if n := w.settled(); n != 0 || len(w.orchTurns(orch)) != 2 {
		t.Errorf("after the batch %d more actions were applied and it has %d turns; want two turns in all", n, len(w.orchTurns(orch)))
	}
}

func (w *world) twoProviders(first string) {
	w.t.Setenv("ENGINE_TEST_SECOND", "fake2")
	w.o.Config.Providers = map[string]config.Provider{}
	if w.o.Config.Orchestrator.Provider = first; first == "" {
		w.o.Config.Providers["fake"] = config.Provider{Verified: true}
		return
	}
	w.o.Config.Orchestrator.Model = "small"
	w.o.Config.Route.Standard = []string{"fake:mid", "fake2:big"}
	w.o.Config.Providers["fake"], w.o.Config.Providers["fake2"] = config.Provider{Verified: true}, config.Provider{Verified: true}
}

// A turn that meets its provider's quota is followed by one on the next
// provider, in a new session, given a digest and the messages the first
// turn was cut short on.
func TestOnQuotaTheOrchestratorMovesToTheNextProviderAndTheDigestCarriesIt(t *testing.T) {
	w := newWorld(t)
	w.twoProviders("fake")
	worker := w.asker()
	orch := w.chat(fake.QuotaError(0).Prompt())
	w.start(w.o)
	// The second turn plays the same message, so it meets its quota too,
	// and with both providers out nothing more starts.
	turns := w.slept(orch, 2)
	if a := turns[0]; a.Provider != "fake" || a.Model != "small" || a.Outcome != "quota" {
		t.Fatalf("the first turn ran on %s:%s and ended %s; want [orchestrator] provider and model, ending on quota", a.Provider, a.Model, a.Outcome)
	}
	second := turns[1]
	if second.Provider != "fake2" || second.Model != "big" || slices.Contains(second.Argv, "--resume") {
		t.Errorf("the second turn ran on %s:%s with %v; want the next in [route] standard, in a new session", second.Provider, second.Model, second.Argv)
	}
	if len(second.digests) != 1 || !strings.Contains(second.digests[0], "Providers out: fake (back in ") ||
		!strings.Contains(second.digests[0], fmt.Sprintf("- t%d blocked: question", worker)) {
		t.Errorf("the second turn's digests are %q; want one that says fake is out and what is live", second.digests)
	}
	if second.said != "owner: "+fake.QuotaError(0).Prompt()+"\n" {
		t.Errorf("the second turn was given %q; want the owner's message again", second.said)
	}
	got := task(w.snap(), orch)
	if !strings.HasPrefix(got.Why, "fake2: first in the orchestrator list with quota") || got.State != "ready" || got.Reason != "no_provider" {
		t.Errorf("the orchestrator is %s: %s, routed %q; want it waiting for a provider, having been routed down its own list", got.State, got.Reason, got.Why)
	}
}

// The owner changes [orchestrator] provider while saddle runs: the next
// turn is on the new provider, in a new session that has the brief and the
// digest. Until then the turns share one session.
func TestChangingTheOrchestratorsProviderStartsANewSessionFromTheDigest(t *testing.T) {
	w := newWorld(t)
	w.twoProviders("fake")
	orch := w.chat("one")
	stop := w.start(w.o)
	w.slept(orch, 1)
	w.chat("two")
	turns := w.slept(orch, 2)
	if a := turns[1]; a.Provider != "fake" || !slices.Contains(a.Argv, "--resume") {
		t.Fatalf("the second turn ran on %s with %v; want the first turn's provider and session", a.Provider, a.Argv)
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	w.twoProviders("fake2")
	w.start(w.o)
	w.chat("three")
	third := w.slept(orch, 3)[2]
	if third.Provider != "fake2" || third.Model != "small" || slices.Contains(third.Argv, "--resume") {
		t.Errorf("the third turn ran on %s:%s with %v; want fake2:small, in a new session", third.Provider, third.Model, third.Argv)
	}
	if len(third.digests) != 1 || third.said != "owner: three\n" {
		t.Errorf("the third turn was given digests %q and %q; want one digest and the new message only", third.digests, third.said)
	}
}

// While the owner's own session is active (it called a tool in the last few
// minutes) no orchestrator turn is started: that session takes the messages
// with wait. When it has gone quiet the engine's own orchestrator has them.
func TestNoOrchestratorTurnStartsWhileTheOwnersOwnSessionIsActive(t *testing.T) {
	w := newWorld(t)
	w.twoProviders("")
	session := mcp.Caller{Role: core.Orchestrator, Connected: true}
	if _, err := mcp.Do(bg, w.s, session, "status", nil); err != nil {
		t.Fatal(err)
	}
	orch := w.chat("for the owner's session")
	w.start(w.o)
	if n := w.settled(); n != 0 || len(w.orchTurns(orch)) != 0 {
		t.Fatalf("with the owner's session active %d actions were applied and %d turns started; want none", n, len(w.orchTurns(orch)))
	}
	r, err := mcp.Do(bg, w.s, session, "wait", mcp.Args{"timeout": 5})
	if err != nil || len(r.Rows) != 1 || !strings.Contains(r.Rows[0], "for the owner's session") {
		t.Fatalf("wait returned %+v, %v; want the owner's message", r, err)
	}
	w.chat("for whoever is there")
	if n := w.settled(); n != 0 {
		t.Fatalf("a message just after the session's wait applied %d actions; want it left for the session", n)
	}
	w.clock.advance(mcp.ActiveFor + time.Second)
	turns := w.slept(orch, 1)
	if turns[0].said != "owner: for whoever is there\n" {
		t.Errorf("once the session had gone quiet the turn was given %q; want the message it left", turns[0].said)
	}
}
