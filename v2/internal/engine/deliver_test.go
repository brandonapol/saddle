package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/brandonapol/saddle/v2/internal/core"
	"github.com/brandonapol/saddle/v2/internal/driver/fake"
	"github.com/brandonapol/saddle/v2/internal/mcp"
	"github.com/brandonapol/saddle/v2/internal/store"
)

// make creates a task that plays the fake CLI's default turn, which ends
// without finish, and applies events to it.
func (w *world) make(t store.Task, events ...core.Kind) int64 {
	w.t.Helper()
	t.Provider = "fake"
	w.tx(func(x *store.Tx) (err error) {
		if t, err = x.CreateTask(t); err != nil {
			return err
		}
		for _, k := range events {
			if _, _, err = x.Transition(t.ID, core.Event{Kind: k}); err != nil {
				return err
			}
		}
		return nil
	})
	return t.ID
}

// asker is a worker blocked on a question.
func (w *world) asker() int64 {
	return w.make(store.Task{Title: "Add a thing"}, core.SlotGranted, core.Asked)
}

func (w *world) send(msgs ...store.Message) (sent []bool) {
	w.t.Helper()
	w.tx(func(x *store.Tx) error {
		for _, m := range msgs {
			ok, err := x.Send(m)
			if err != nil {
				return err
			}
			sent = append(sent, ok)
		}
		return nil
	})
	return sent
}

// turns is what each attempt of a task was started to deliver, in order:
// "outcome[sender: body | sender: body]" for each.
func (w *world) turns(task int64) (out []string) {
	w.t.Helper()
	w.tx(func(x *store.Tx) error {
		for id := int64(1); ; id++ {
			a, err := x.Attempt(id)
			if errors.Is(err, store.ErrNotFound) {
				return nil
			} else if err != nil || a.Task != task {
				continue
			}
			msgs, err := x.Delivered(id)
			if err != nil {
				return err
			}
			var said []string
			for _, m := range msgs {
				if m.Kind != core.DigestKind { // every orchestrator turn has one: orchestrator_test.go reads them
					said = append(said, m.Sender+": "+strings.ReplaceAll(m.Body, core.Unfinished, "UNFINISHED"))
				}
			}
			out = append(out, a.Outcome+"["+strings.Join(said, " | ")+"]")
		}
	})
	return out
}

func rests(id int64, state, reason string) func(store.Snapshot) bool {
	return func(snap store.Snapshot) bool {
		t := task(snap, id)
		return t.State == state && t.Reason == reason && len(snap.Running) == 0
	}
}

func (w *world) wantTurns(id int64, want ...string) {
	w.t.Helper()
	if got := w.turns(id); fmt.Sprint(got) != fmt.Sprint(want) {
		w.t.Errorf("the turns of t%d were\n %q\nwant\n %q", id, got, want)
	}
}

// dieAt runs an engine that is killed the first time it reaches a step, and
// returns how to wait for it to have gone.
func (w *world) dieAt(step string) (gone func()) {
	ctx, cancel := context.WithCancel(bg)
	o := w.o
	var mu sync.Mutex
	hit := false
	o.step = func(name string) {
		mu.Lock()
		first := name == step && !hit
		hit = hit || first
		mu.Unlock()
		if first {
			cancel()
			runtime.Goexit()
		}
	}
	done := make(chan error, 1)
	go func() { done <- Run(ctx, w.s, o) }()
	w.t.Cleanup(cancel)
	return func() {
		w.t.Helper()
		if err := <-done; err != nil {
			w.t.Fatalf("the engine killed at %q returned %v", step, err)
		}
	}
}

// The test the ticket turns on. A blocked task has three messages; the
// engine is killed after its n-th step, for every n, and a new engine
// carries on. Whatever the step, one turn is given the three, oldest first,
// each with its sender; the follow-up turn is given only the engine's note
// that the turn ended without finish; and nothing is delivered twice.
func TestMessagesAreDeliveredInOrderAndOnceAcrossACrashAtEveryStep(t *testing.T) {
	var seen []string
	for n := 1; ; n++ {
		w := newWorld(t)
		id := w.asker()
		w.send(store.Message{To: id, Sender: "owner", Body: "one"}, store.Message{To: id, Sender: "orchestrator", Body: "two"},
			store.Message{To: id, Sender: "engine", Dedup: "ci:abc", Body: "three"})
		done := rests(id, "blocked", "turn_failed")
		ctx, cancel := context.WithCancel(bg)
		killed := make(chan string, 1)
		var mu sync.Mutex
		steps := 0
		o := w.o
		o.step = func(name string) {
			if strings.Contains(name, "close") {
				return // a turn that ends as it is observed is closed, or not: not a step of this sequence
			}
			mu.Lock()
			steps++
			hit := steps == n
			mu.Unlock()
			if hit {
				killed <- name
				cancel()
				runtime.Goexit()
			}
		}
		ended := make(chan error, 1)
		go func() { ended <- Run(ctx, w.s, o) }()
		var where string
		for where == "" {
			select {
			case where = <-killed:
			case <-time.After(5 * time.Millisecond):
				if done(w.snap()) {
					where = "never"
				}
			}
		}
		cancel()
		if err := <-ended; err != nil {
			t.Fatalf("kill %d (%s): the engine returned %v", n, where, err)
		}
		if where != "never" {
			seen = append(seen, where)
			w.start(w.o)
			w.until(fmt.Sprintf("both turns have ended after a kill at step %d (%s)", n, where), done)
		}
		w.wantTurns(id, "ok[owner: one | orchestrator: two | engine: three]", "ok[saddle: UNFINISHED]")
		moved := 0
		for _, e := range w.snap().Events {
			if e.Task == id && e.Kind == string(core.Message) {
				moved++
			}
		}
		if moved != 1 {
			t.Errorf("the task was sent back to work %d times; want once", moved)
		}
		if t.Failed() {
			t.Fatalf("after a kill at step %d (%s)", n, where)
		}
		if where == "never" {
			break
		}
	}
	turn := []string{"attempt recorded", "turn started", "applied start_turn:t1"}
	want := append([]string{"applied deliver:t1", "worktree made", "worktree stored", "applied create_worktree:t1"}, append(turn, turn...)...)
	if fmt.Sprint(seen) != fmt.Sprint(want) {
		t.Errorf("killed at\n %q\nwant every step:\n %q", seen, want)
	}
}

// A message waits for the running turn to end; an interrupt stops it, and
// the next turn is given both. It is so even when the engine dies between
// stopping the turn and recording that it did.
func TestAnInterruptStopsTheRunningTurnAndTheNextTurnHasTheMessages(t *testing.T) {
	for _, crash := range []bool{false, true} {
		w := newWorld(t)
		id := w.spawn("Hang", fake.Hangs())
		gone := func() {}
		if crash {
			gone = w.dieAt("turn interrupted")
		} else {
			w.start(w.o)
		}
		w.until("the turn's CLI is running", func(snap store.Snapshot) bool {
			return len(snap.Running) == 1 && snap.Running[0].PID > 0
		})
		owner, name := mcp.Caller{Role: "owner"}, fmt.Sprintf("t%d", id)
		if _, err := mcp.Do(bg, w.s, owner, "message", mcp.Args{"task": name, "body": "later"}); err != nil {
			t.Fatal(err)
		}
		if !crash {
			if n := w.settled(); n != 0 || w.attempt(1).Ended != 0 {
				t.Fatalf("a message without interrupt: %d actions applied, attempt 1 = %+v; want the turn left running", n, w.attempt(1))
			}
		}
		if _, err := mcp.Do(bg, w.s, owner, "message", mcp.Args{"task": name, "body": "stop", "interrupt": true}); err != nil {
			t.Fatal(err)
		}
		if gone(); crash {
			w.start(w.o)
		}
		w.until("the interrupted turn and its two successors have ended", rests(id, "blocked", "turn_failed"))
		w.wantTurns(id, "interrupted[]", "ok[owner: later | owner: stop]", "ok[saddle: UNFINISHED]")
	}
}

// Two engine messages about one cause are one message, before it is
// delivered and after.
func TestAnEngineMessageAboutOneCauseIsDeliveredOnce(t *testing.T) {
	w := newWorld(t)
	id := w.asker()
	ci := store.Message{To: id, Sender: "engine", Dedup: "ci:abc", Body: "CI is red on abc"}
	if sent := w.send(ci, ci); !sent[0] || sent[1] {
		t.Fatalf("sent = %v; want the second message with the same key dropped", sent)
	}
	w.start(w.o)
	w.until("both turns have ended", rests(id, "blocked", "turn_failed"))
	if sent := w.send(ci); sent[0] {
		t.Error("the cause was sent again after it was delivered")
	}
	if n := w.settled(); n != 0 {
		t.Errorf("a message that was dropped made the engine apply %d actions", n)
	}
	w.wantTurns(id, "ok[engine: CI is red on abc]", "ok[saddle: UNFINISHED]")
	// Another cause is another message.
	ci.Dedup, ci.Body = "ci:def", "CI is red on def"
	w.send(ci)
	w.until("the new cause's turn has started", func(store.Snapshot) bool { return len(w.turns(id)) >= 3 })
	if got := w.turns(id)[2]; !strings.HasSuffix(got, "[engine: CI is red on def]") {
		t.Errorf("the third turn was %s; want it given the new cause", got)
	}
}

// The messages of a turn whose CLI never started were read by nobody: the
// next turn is given them again.
func TestMessagesOfATurnWhoseCLINeverStartedAreDeliveredAgain(t *testing.T) {
	w := newWorld(t)
	var id int64
	w.tx(func(x *store.Tx) error {
		task, err := x.CreateTask(store.Task{Title: "Add a thing", Provider: "no-such-cli"})
		id = task.ID
		return err
	})
	w.send(store.Message{To: id, Sender: "owner", Body: "one"})
	w.start(w.o)
	w.until("both turns have crashed", rests(id, "blocked", "turn_failed"))
	w.wantTurns(id, "crash[]", "crash[owner: one | saddle: UNFINISHED]")
}

// The orchestrator is started by nothing but a message: a worker's
// question, a task that ended or blocked, the owner. Each wake is one turn
// given what arrived, and an answer reaches the task that asked.
func TestAMessageWakesTheOrchestrator(t *testing.T) {
	w := newWorld(t)
	orch := w.make(store.Task{Title: "orchestrator", Role: core.Orchestrator})
	w.start(w.o)
	if n := w.settled(); n != 0 || len(w.turns(orch)) != 0 {
		t.Fatalf("with an empty inbox %d actions were applied and the orchestrator had %v turns", n, w.turns(orch))
	}
	var worker, question int64
	w.tx(func(x *store.Tx) (err error) {
		task, _ := x.CreateTask(store.Task{Title: "Add a thing", Provider: "fake"})
		worker = task.ID
		for _, k := range []core.Kind{core.SlotGranted, core.Asked} {
			if _, _, err = x.Transition(worker, core.Event{Kind: k}); err != nil {
				return err
			}
		}
		question, err = x.Ask(worker, "Which API?", nil)
		return err
	})
	asleep := func(turns int) func(store.Snapshot) bool {
		return func(store.Snapshot) bool { // its last turn has ended: the attempt ends and the task moves in one transaction
			got := w.turns(orch)
			return len(got) == turns && !strings.HasPrefix(got[turns-1], "[")
		}
	}
	w.until("the orchestrator's turn on the question has ended", asleep(1))
	asked := fmt.Sprintf(`ok[t2: t2 "Add a thing" is now blocked: question. | t2: Question %d: Which API?`, question)
	if got := w.turns(orch)[0]; !strings.HasPrefix(got, asked) {
		t.Errorf("the orchestrator's first turn was %s\nwant it given %s", got, asked)
	}
	if n := w.settled(); n != 0 {
		t.Errorf("with its inbox empty again the engine applied %d actions", n)
	}
	owner := mcp.Caller{Role: "owner"}
	if _, err := mcp.Do(bg, w.s, owner, "message", mcp.Args{"task": "t1", "body": "How is it going?"}); err != nil {
		t.Fatal(err)
	}
	w.until("the orchestrator's turn on the owner's message has ended", asleep(2))
	if got := w.turns(orch)[1]; got != "ok[owner: How is it going?]" {
		t.Errorf("the orchestrator's second turn was %s", got)
	}
	// The owner answers. The worker's turn is given the answer; it ends
	// without finish twice, and the task blocking wakes the orchestrator.
	if _, err := mcp.Do(bg, w.s, owner, "answer", mcp.Args{"question": fmt.Sprint(question), "answer": "v2"}); err != nil {
		t.Fatal(err)
	}
	w.until("the worker blocked and the orchestrator heard", func(snap store.Snapshot) bool {
		return rests(worker, "blocked", "turn_failed")(snap) && asleep(3)(snap)
	})
	w.wantTurns(worker, "ok[owner: You asked: Which API?\nThe answer: v2]", "ok[saddle: UNFINISHED]")
	if got := w.turns(orch)[2]; got != `ok[t2: t2 "Add a thing" is now blocked: turn_failed.]` {
		t.Errorf("the orchestrator's third turn was %s", got)
	}
}

// A worker's question is the owner's once the orchestrator has left it
// unanswered for [questions] escalate_after: the owner is told then, by
// each way [notify] names, once. The engine wakes for it by its own timer.
func TestTheOwnerIsToldOnceOfAnEscalatedQuestionAndABlockedTask(t *testing.T) {
	w := newWorld(t)
	var mu sync.Mutex
	var desktop, hooked []string
	hook := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var said struct{ Text string }
		_ = json.Unmarshal(body, &said)
		mu.Lock()
		hooked = append(hooked, said.Text)
		mu.Unlock()
	}))
	defer hook.Close()
	told := func() string {
		mu.Lock()
		defer mu.Unlock()
		if fmt.Sprint(desktop) != fmt.Sprint(hooked) {
			return fmt.Sprintf("desktop %q but webhook %q", desktop, hooked)
		}
		return strings.Join(desktop, " | ")
	}
	o := w.o
	o.Config.Notify.Desktop, o.Config.Notify.Webhook = true, hook.URL
	o.desktop = func(_ context.Context, text string) error {
		mu.Lock()
		defer mu.Unlock()
		desktop = append(desktop, text)
		return nil
	}
	// The orchestrator is held, so it answers nothing.
	orch := w.make(store.Task{Title: "orchestrator", Role: core.Orchestrator}, core.Hold)
	worker := w.asker()
	w.tx(func(x *store.Tx) error {
		_, err := x.Ask(worker, "Which API?", nil)
		return err
	})
	w.start(o)
	w.clock.advance(o.Config.Questions.EscalateAfter - time.Millisecond)
	if n := w.settled(); n != 0 || told() != "" {
		t.Fatalf("1ms before the question is the owner's: %d actions applied, the owner was told %q", n, told())
	}
	w.clock.advance(time.Millisecond) // nothing is written: the engine's own timer wakes it
	sent := func(key string) func(store.Snapshot) bool {
		return func(snap store.Snapshot) bool { return strings.Contains(snap.Settings[notified].Value, key) }
	}
	w.until("the owner is told of the question", sent("question:1"))
	if got := told(); got != "Question 1 from t2: Which API?" {
		t.Errorf("the owner was told %q", got)
	}
	w.clock.advance(time.Hour)
	if n := w.settled(); n != 0 || told() != "Question 1 from t2: Which API?" {
		t.Errorf("an hour on: %d actions applied, the owner was told %q; want the one notification", n, told())
	}
	// The orchestrator's own question, and a task blocked on no question,
	// are the owner's at once.
	blocked := w.make(store.Task{Title: "Stuck"}, core.SlotGranted)
	w.tx(func(x *store.Tx) error {
		for range 2 { // two turns that ended without finish
			if _, _, err := x.Transition(blocked, core.Event{Kind: core.TurnEnded, Arg: "ok"}); err != nil {
				return err
			}
		}
		_, err := x.Ask(orch, "Merge it?", nil)
		return err
	})
	w.until("the owner is told of both", func(snap store.Snapshot) bool {
		return sent("question:2")(snap) && sent(fmt.Sprintf("blocked:t%d:", blocked))(snap)
	})
	if got := told(); got != `Question 1 from t2: Which API? | t3 "Stuck" is blocked: turn_failed | Question 2 from t1: Merge it?` {
		t.Errorf("the owner was told %q", got)
	}
	if n := w.settled(); n != 0 {
		t.Errorf("with everything sent the engine applied %d actions", n)
	}
}
