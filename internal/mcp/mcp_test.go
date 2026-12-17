package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/brandonapol/saddle/internal/core"
	"github.com/brandonapol/saddle/internal/driver"
	_ "github.com/brandonapol/saddle/internal/driver/codex" // a spawn may name it
	"github.com/brandonapol/saddle/internal/driver/fake"
	"github.com/brandonapol/saddle/internal/store"
	"github.com/brandonapol/saddle/internal/turn"
)

// Built once: the fake CLI and saddle, whose mcp command is the server.
var fakeBin, saddleBin string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "mcp-test")
	if err != nil {
		panic(err)
	}
	fakeBin, saddleBin = filepath.Join(dir, "saddle-fake"), filepath.Join(dir, "saddle")
	const module = "github.com/brandonapol/saddle/"
	for bin, pkg := range map[string]string{fakeBin: "internal/driver/fake/saddle-fake", saddleBin: "cmd/saddle"} {
		if out, err := exec.Command("go", "build", "-o", bin, module+pkg).CombinedOutput(); err != nil {
			panic(fmt.Sprintf("go build %s: %v\n%s", pkg, err, out))
		}
	}
	driver.Register(fake.Driver{Bin: fakeBin, Script: fake.Finishes()})
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// world is a temp store with the orchestrator's task.
type world struct {
	t     *testing.T
	s     *store.Store
	state string
	orch  Caller
}

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{t: t, state: filepath.Join(t.TempDir(), ".saddle")}
	s, err := store.Open(w.state)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	w.s = s
	w.tx(func(x *store.Tx) error {
		task, err := x.CreateTask(store.Task{Role: core.Orchestrator, Title: "orchestrator"})
		w.orch = Caller{Role: core.Orchestrator, Task: task.ID}
		return err
	})
	return w
}

func (w *world) tx(fn func(*store.Tx) error) {
	w.t.Helper()
	if err := w.s.Tx(context.Background(), fn); err != nil {
		w.t.Fatal(err)
	}
}

// task creates a task and applies events to it, and returns its worker.
func (w *world) task(task store.Task, events ...core.Event) Caller {
	w.t.Helper()
	w.tx(func(x *store.Tx) error {
		created, err := x.CreateTask(task)
		for _, e := range events {
			if err == nil {
				_, _, err = x.Transition(created.ID, e)
			}
		}
		task = created
		return err
	})
	return Caller{Role: "worker", Task: task.ID}
}

// working is a worker whose first turn is running.
func (w *world) working(title string) Caller {
	w.t.Helper()
	return w.task(store.Task{Title: title}, core.Event{Kind: core.SlotGranted})
}

func (w *world) do(c Caller, name string, a Args) Result {
	w.t.Helper()
	r, err := Do(context.Background(), w.s, c, name, a)
	if err != nil {
		w.t.Fatalf("%s %v: %v", name, a, err)
	}
	if r.Summary == "" || strings.Contains(r.Summary, "\n") {
		w.t.Errorf("%s: the summary should be one line, got %q", name, r.Summary)
	}
	return r
}

// refused calls a tool that must fail with an error that says want, and
// checks it wrote nothing.
func (w *world) refused(c Caller, name string, a Args, want string) {
	w.t.Helper()
	before := w.snap().Cursor
	_, err := Do(context.Background(), w.s, c, name, a)
	if err == nil || !strings.Contains(err.Error(), want) {
		w.t.Errorf("%s %v: err = %v, want a refusal saying %q", name, a, err, want)
	}
	if after := w.snap().Cursor; after != before {
		w.t.Errorf("%s %v was refused but wrote %d events", name, a, after-before)
	}
}

func (w *world) snap() store.Snapshot {
	w.t.Helper()
	snap, err := w.s.Snapshot(context.Background(), 0)
	if err != nil {
		w.t.Fatal(err)
	}
	return snap
}

// is checks a task's state and reason.
func (w *world) is(c Caller, want string) store.Task {
	w.t.Helper()
	var task store.Task
	w.tx(func(x *store.Tx) (err error) {
		task, err = x.Task(c.Task)
		return err
	})
	if got := where(task); got != want {
		w.t.Errorf("%s is %s, want %s", task.Name(), got, want)
	}
	return task
}

func (w *world) pending(c Caller) (msgs []store.Message) {
	w.t.Helper()
	w.tx(func(x *store.Tx) (err error) {
		msgs, err = x.Pending(c.Task)
		return err
	})
	return msgs
}

func name(c Caller) string { return fmt.Sprintf("t%d", c.Task) }

func TestFinishDoneStoresThePRAndStartsPublishing(t *testing.T) {
	w := newWorld(t)
	me := w.working("a change")
	w.refused(me, "finish", Args{"status": "done", "summary": "did it"}, "pr_title and pr_body")
	w.refused(me, "finish", Args{"status": "shipped"}, `status is "shipped"`)
	w.refused(me, "finish", Args{}, "finish needs status")
	r := w.do(me, "finish", Args{"status": "done", "summary": "did it", "pr_title": "A change", "pr_body": "What changed."})
	if !strings.Contains(r.Summary, "working: publishing") || !strings.Contains(r.Summary, "End your turn") {
		t.Errorf("summary = %q, want where the task is and that the turn should end", r.Summary)
	}
	w.is(me, "working: publishing")
	w.tx(func(x *store.Tx) error {
		f, ok, err := x.Finish(me.Task)
		if want := (store.Finish{Task: me.Task, Status: "done", Summary: "did it", PRTitle: "A change", PRBody: "What changed."}); !ok || f != want {
			t.Errorf("stored finish = %+v (%v), want %+v", f, ok, want)
		}
		return err
	})
	w.refused(me, "finish", Args{"status": "done", "pr_title": "x", "pr_body": "y"}, "not legal for a task that is working: publishing")
}

func TestFinishNoChangeClosesAndBlockedAsks(t *testing.T) {
	w := newWorld(t)
	idle := w.working("nothing to do")
	w.refused(idle, "finish", Args{"status": "no_change"}, "no_change with a summary")
	w.do(idle, "finish", Args{"status": "no_change", "summary": "already done on main"})
	w.is(idle, "closed: no_change")

	stuck := w.working("stuck")
	w.refused(stuck, "finish", Args{"status": "blocked", "summary": "stuck"}, "blocked with a question")
	r := w.do(stuck, "finish", Args{"status": "blocked", "question": "Which API?", "options": []any{"v1", "v2"}})
	w.is(stuck, "blocked: question")
	qs := w.snap().Questions
	if len(qs) != 1 || qs[0].ID != r.ID || qs[0].Task != stuck.Task || qs[0].Body != "Which API?" || !slices.Equal(qs[0].Options, []string{"v1", "v2"}) {
		t.Errorf("open questions = %+v, want the one finish asked (id %d)", qs, r.ID)
	}
}

func TestAskBlocksTheWorkerAndAnswerPutsTheAnswerInItsInbox(t *testing.T) {
	w := newWorld(t)
	me := w.working("a change")
	w.refused(me, "ask", Args{}, "ask needs question")
	asked := w.do(me, "ask", Args{"question": "Tabs or spaces?", "options": []any{"tabs", "spaces"}})
	w.is(me, "blocked: question")
	w.refused(me, "ask", Args{"question": "again?"}, "not legal")

	w.refused(w.orch, "answer", Args{"question": 99, "answer": "tabs"}, "not the id of an open question")
	w.refused(w.orch, "answer", Args{"question": asked.ID}, "answer needs answer")
	// A JSON number, as a client sends it.
	r := w.do(w.orch, "answer", Args{"question": float64(asked.ID), "answer": "tabs"})
	if !strings.Contains(r.Summary, name(me)) {
		t.Errorf("summary = %q, want it to name the asker", r.Summary)
	}
	w.is(me, "working: message")
	msgs := w.pending(me)
	if len(msgs) != 1 || msgs[0].Sender != "orchestrator" || msgs[0].Kind != "answer" || !strings.Contains(msgs[0].Body, "Tabs or spaces?") || !strings.Contains(msgs[0].Body, "tabs") {
		t.Errorf("the asker's inbox = %+v, want the question and its answer from the orchestrator", msgs)
	}
	if qs := w.snap().Questions; len(qs) != 0 {
		t.Errorf("still open: %+v", qs)
	}
	w.refused(w.orch, "answer", Args{"question": asked.ID, "answer": "spaces"}, "not the id of an open question")
}

func TestAnAnswerToATaskThatMovedOnStillReachesItsInbox(t *testing.T) {
	w := newWorld(t)
	me := w.working("a change")
	asked := w.do(me, "ask", Args{"question": "Go on?"})
	w.do(w.orch, "retry", Args{"task": name(me)}) // blocked -> ready: answered is no longer legal
	w.do(w.orch, "answer", Args{"question": asked.ID, "answer": "yes"})
	w.is(me, "ready: slot")
	if msgs := w.pending(me); len(msgs) != 1 {
		t.Errorf("inbox = %+v, want the answer", msgs)
	}
}

func TestAskOwner(t *testing.T) {
	w := newWorld(t)
	// The owner's own session: the orchestrator's task has no turn.
	r := w.do(w.orch, "ask_owner", Args{"question": "Ship on Friday?"})
	w.is(w.orch, "ready: wake")
	// The built-in orchestrator, mid-turn, is blocked on its question.
	w.tx(func(x *store.Tx) error {
		_, _, err := x.Transition(w.orch.Task, core.Event{Kind: core.SlotGranted})
		return err
	})
	w.do(w.orch, "ask_owner", Args{"question": "And Saturday?"})
	w.is(w.orch, "blocked: question")
	if qs := w.snap().Questions; len(qs) != 2 || qs[0].ID != r.ID || qs[0].Task != w.orch.Task || qs[1].Body != "And Saturday?" {
		t.Errorf("open questions = %+v, want both from the orchestrator's task", qs)
	}
	w.refused(Caller{Role: core.Orchestrator}, "ask_owner", Args{"question": "who am I?"}, "needs the orchestrator's task")
}

func TestAToolForTheOtherRoleIsRefused(t *testing.T) {
	w := newWorld(t)
	me, other := w.working("mine"), w.working("another")
	for _, tl := range tools {
		a := Args{"task": name(other), "body": "stop", "prompt": "do more", "title": "more", "question": "1", "answer": "x",
			"name": "autopilot", "value": "on", "status": "no_change", "summary": "nothing"}
		switch tl.role {
		case core.Orchestrator:
			w.refused(me, tl.name, a, tl.name+" is not a tool the worker has. A worker has finish, ask and status, and cannot spawn")
		case "worker":
			w.refused(w.orch, tl.name, a, tl.name+" is not a tool the orchestrator has")
		}
	}
	w.refused(me, "deploy", Args{}, "deploy is not a tool")
	w.is(other, "working: new")
	if n := len(w.snap().Live); n != 3 {
		t.Errorf("%d live tasks, want the orchestrator and the two workers: a worker spawned", n)
	}

	listed := func(role string) (names []string) {
		for _, tl := range list(role) {
			names = append(names, tl["name"].(string))
		}
		return names
	}
	if got := listed("worker"); !slices.Equal(got, []string{"finish", "ask", "status"}) {
		t.Errorf("a worker is offered %v, want finish, ask and status", got)
	}
	want := []string{"status", "tickets", "spawn", "message", "answer", "kill", "retry", "hold", "release", "mode", "loop", "ask_owner", "wait"}
	if got := listed(core.Orchestrator); !slices.Equal(got, want) {
		t.Errorf("the orchestrator is offered %v, want %v", got, want)
	}
}

func TestEveryToolSaysWhenToUseItAndHasAnObjectSchema(t *testing.T) {
	for _, tl := range slices.Concat(list("worker"), list(core.Orchestrator)) {
		data, err := json.Marshal(tl)
		if err != nil {
			t.Fatal(err)
		}
		var got struct {
			Name, Description string
			InputSchema       struct {
				Type       string
				Properties map[string]struct{ Type string }
				Required   []string
			}
		}
		if err := json.Unmarshal(data, &got); err != nil {
			t.Fatal(err)
		}
		if len(got.Description) < 20 || len(got.Description) > 420 || got.InputSchema.Type != "object" {
			t.Errorf("%s: description of %d chars, schema type %q; want a short description and an object", got.Name, len(got.Description), got.InputSchema.Type)
		}
		for arg, p := range got.InputSchema.Properties {
			if p.Type == "" {
				t.Errorf("%s: argument %s has no type", got.Name, arg)
			}
		}
		for _, arg := range got.InputSchema.Required {
			if _, ok := got.InputSchema.Properties[arg]; !ok {
				t.Errorf("%s requires %s, which it does not take", got.Name, arg)
			}
		}
	}
}

func TestSpawnFromAPrompt(t *testing.T) {
	w := newWorld(t)
	first := w.working("first")
	w.refused(w.orch, "spawn", Args{}, "a ticket or a prompt")
	w.refused(w.orch, "spawn", Args{"prompt": "do it", "ticket": "12"}, "not both")
	w.refused(w.orch, "spawn", Args{"prompt": "do it"}, "needs a title")
	w.refused(w.orch, "spawn", Args{"prompt": "do it", "title": "It", "difficulty": "easy"}, "hard, standard or mechanical")
	w.refused(w.orch, "spawn", Args{"prompt": "do it", "title": "It", "provider": "agy"}, `no provider "agy"`) // the CLI's name, not the provider's
	w.refused(w.orch, "spawn", Args{"prompt": "do it", "title": "It", "after": []any{"t99"}}, "t99")
	w.refused(w.orch, "spawn", Args{"prompt": "do it", "title": "It", "after": []any{"soon"}}, "not a task")

	r := w.do(w.orch, "spawn", Args{"prompt": "Add the flag.", "title": "Add a flag", "touches": []any{"cmd/**"},
		"after": []any{name(first)}, "difficulty": "mechanical", "provider": "codex", "model": "luna"})
	got := w.is(Caller{Task: r.ID}, "ready: slot")
	want := store.Task{Title: "Add a flag", Prompt: "Add the flag.", Touches: []string{"cmd/**"}, After: []int64{first.Task},
		Difficulty: "mechanical", Provider: "codex", Model: "luna"}
	if got.Title != want.Title || got.Prompt != want.Prompt || !slices.Equal(got.Touches, want.Touches) || !slices.Equal(got.After, want.After) ||
		got.Difficulty != want.Difficulty || got.Provider != want.Provider || got.Model != want.Model || got.Role != "worker" {
		t.Errorf("spawned %+v, want %+v", got, want)
	}
	if !strings.Contains(r.Summary, got.Name()) {
		t.Errorf("summary = %q, want the new task's name", r.Summary)
	}
}

func TestTicketsAndSpawnFromATicket(t *testing.T) {
	w := newWorld(t)
	w.tx(func(x *store.Tx) error {
		var err error
		for _, k := range []store.Ticket{
			{ForgeID: "969", Title: "The MCP server", Body: "Build it.", Difficulty: "standard", Touches: []string{"v2/internal/mcp/**"}, After: []int64{958}, State: "open"},
			{ForgeID: "970", Title: "Inbox", State: "open"},
			{ForgeID: "971", Title: "Not approved", State: "skipped", Reason: "labelled by someone without write access"},
		} {
			if err == nil {
				err = x.PutTicket(k)
			}
		}
		return err
	})
	r := w.do(w.orch, "tickets", Args{})
	if len(r.Rows) != 2 || !strings.Contains(r.Rows[0], `ticket 969 [standard] "The MCP server" touches [v2/internal/mcp/**] after [958]`) || !strings.Contains(r.Rows[1], "ticket 970") {
		t.Errorf("tickets = %q", r.Rows)
	}

	w.refused(w.orch, "spawn", Args{"ticket": "12"}, "12 is not an approved open ticket")
	w.refused(w.orch, "spawn", Args{"ticket": "971"}, "971 is not an approved open ticket")
	spawned := w.do(w.orch, "spawn", Args{"ticket": "#969"})
	got := w.is(Caller{Task: spawned.ID}, "ready: slot")
	if got.Ticket != "969" || got.Title != "The MCP server" || got.Prompt != "The MCP server\n\nBuild it." || got.Difficulty != "standard" || !slices.Equal(got.Touches, []string{"v2/internal/mcp/**"}) {
		t.Errorf("spawned %+v, want the ticket's title, body, difficulty and touches", got)
	}
	w.refused(w.orch, "spawn", Args{"ticket": 969}, "ticket 969 already has a task: "+got.Name())
	if rows := w.do(w.orch, "status", Args{}).Rows; !slices.ContainsFunc(rows, func(l string) bool { return strings.Contains(l, `ticket="969"`) }) {
		t.Errorf("status = %q, want the task to name its ticket", rows)
	}

	// The caller's own title and difficulty win over the ticket's.
	own := w.do(w.orch, "spawn", Args{"ticket": "970", "title": "Inbox, part one", "difficulty": "hard"})
	if got := w.is(Caller{Task: own.ID}, "ready: slot"); got.Title != "Inbox, part one" || got.Difficulty != "hard" {
		t.Errorf("spawned %+v, want the caller's title and difficulty", got)
	}
}

func merged(w *world) Caller {
	return w.task(store.Task{Title: "landed"}, core.Event{Kind: core.SlotGranted}, core.Event{Kind: core.Finished, Arg: "done"},
		core.Event{Kind: core.Published, PR: 7}, core.Event{Kind: core.PRObserved, Arg: "merged"})
}

func TestMessage(t *testing.T) {
	w := newWorld(t)
	me := w.working("a change")
	w.refused(w.orch, "message", Args{"task": name(me)}, "message needs body")
	w.refused(w.orch, "message", Args{"body": "hi"}, "message needs task")
	w.refused(w.orch, "message", Args{"task": "t99", "body": "hi"}, "t99")
	w.refused(w.orch, "message", Args{"task": name(merged(w)), "body": "hi"}, "not legal for a task that is merged")

	r := w.do(w.orch, "message", Args{"task": name(me), "body": "Use the new API."})
	if !strings.Contains(r.Summary, "when the current turn ends") {
		t.Errorf("summary = %q, want when it is delivered", r.Summary)
	}
	w.do(w.orch, "message", Args{"task": float64(me.Task), "body": "Stop: wrong branch.", "interrupt": true})
	msgs := w.pending(me)
	if len(msgs) != 2 || msgs[0].Kind != "message" || msgs[0].Body != "Use the new API." || msgs[0].Sender != "orchestrator" || msgs[1].Kind != "interrupt" {
		t.Errorf("inbox = %+v, want a message and then an interrupt, from the orchestrator", msgs)
	}
	w.is(me, "working: new")

	// A message to a blocked task sends it back to work.
	asker := w.working("asker")
	w.do(asker, "ask", Args{"question": "?"})
	w.do(Caller{Role: "owner"}, "message", Args{"task": name(asker), "body": "Carry on."})
	w.is(asker, "working: message")
	if msgs := w.pending(asker); len(msgs) != 1 || msgs[0].Sender != "owner" {
		t.Errorf("inbox = %+v, want one message from the owner", msgs)
	}
}

func TestKillRetryHoldRelease(t *testing.T) {
	w := newWorld(t)
	me := w.task(store.Task{Title: "a change"})
	w.refused(w.orch, "hold", Args{}, "hold needs task")
	w.refused(w.orch, "hold", Args{"task": "fourteen"}, "not a task")
	w.refused(w.orch, "kill", Args{"task": "t99"}, "t99")
	w.refused(w.orch, "retry", Args{"task": name(me)}, "retry is not legal for a task that is ready: slot")

	if r := w.do(w.orch, "hold", Args{"task": name(me)}); !strings.Contains(r.Summary, "ready: held") {
		t.Errorf("summary = %q, want where the task is now", r.Summary)
	}
	if task := w.is(me, "ready: held"); !task.Held {
		t.Error("hold did not hold the task")
	}
	w.do(w.orch, "release", Args{"task": name(me)})
	w.is(me, "ready: slot")
	w.do(w.orch, "kill", Args{"task": name(me)})
	w.is(me, "closed: killed")
	w.do(w.orch, "retry", Args{"task": name(me)})
	w.is(me, "ready: slot")
}

func TestMode(t *testing.T) {
	w := newWorld(t)
	w.refused(w.orch, "mode", Args{"name": "turbo", "value": "on"}, "one of automerge, autopilot, infinite, pause")
	w.refused(w.orch, "mode", Args{"name": "autopilot", "value": "maybe"}, "on or off")
	if r := w.do(w.orch, "mode", Args{"name": "autopilot", "value": "on"}); r.Summary != "autopilot is on" {
		t.Errorf("summary = %q", r.Summary)
	}
	if got := w.snap().Settings["autopilot"]; got.Value != "on" || got.UpdatedBy != "orchestrator" {
		t.Errorf("setting = %+v, want on, set by the orchestrator", got)
	}
	// A budget is a setting too: a value of its kind, or off.
	w.refused(w.orch, "mode", Args{"name": "budget.tasks", "value": "on"}, "for budget.tasks a count of tasks")
	w.refused(w.orch, "mode", Args{"name": "budget.until", "value": "soon"}, "a time such as 2027")
	for name, value := range map[string]string{"budget.tasks": "20", "budget.share": "0.8", "budget.until": "2027-01-01T18:00:00Z"} {
		w.do(w.orch, "mode", Args{"name": name, "value": value})
		if got := w.snap().Settings[name]; got.Value != value || got.UpdatedBy != "orchestrator" {
			t.Errorf("%s = %+v, want %s, set by the orchestrator", name, got, value)
		}
	}
	if r := w.do(w.orch, "mode", Args{"name": "budget.tasks", "value": "off"}); r.Summary != "budget.tasks is off" {
		t.Errorf("summary = %q", r.Summary)
	}
}

func TestStatusForAWorker(t *testing.T) {
	w := newWorld(t)
	clock := time.Unix(1_800_000_000, 0)
	w.s.Now = func() time.Time { return clock }
	before := merged(w)
	clock = clock.Add(time.Minute)
	dep := w.working("the dependency")
	me := w.task(store.Task{Title: "mine", After: []int64{dep.Task}}, core.Event{Kind: core.SlotGranted})

	r := w.do(me, "status", Args{})
	want := []string{"you: " + name(me) + ` working: new "mine" ticket="" pr=0 held=false`, "after: " + name(dep) + ` working: new "the dependency" ticket="" pr=0 held=false`}
	if !slices.Equal(r.Rows, want) || !strings.Contains(r.Summary, "0 tasks merged into base since") {
		t.Errorf("status = %q %q, want %q and no merge: %s merged before this task was created", r.Summary, r.Rows, want, name(before))
	}

	clock = clock.Add(time.Minute)
	later := merged(w)
	r = w.do(me, "status", Args{})
	if len(r.Rows) != 3 || !strings.HasPrefix(r.Rows[2], "merged since you were created: "+name(later)+" merged") || !strings.Contains(r.Summary, "1 tasks merged into base since") {
		t.Errorf("status = %q %q, want the task that merged under it", r.Summary, r.Rows)
	}
}

func TestStatusForTheOrchestrator(t *testing.T) {
	w := newWorld(t)
	a, b := w.working("first"), w.task(store.Task{Title: "second"})
	w.do(a, "ask", Args{"question": "Which?", "options": []any{"x", "y"}})
	w.do(w.orch, "mode", Args{"name": "pause", "value": "on"})
	r := w.do(w.orch, "status", Args{})
	want := []string{
		"task " + name(a) + ` blocked: question "first" ticket="" pr=0 held=false`,
		"task " + name(b) + ` ready: slot "second" ticket="" pr=0 held=false`,
		fmt.Sprintf("question 1 from %s: Which? [x y]", name(a)),
		"mode pause on",
	}
	if !slices.Equal(r.Rows, want) || r.Summary != "2 live tasks, 1 open questions" {
		t.Errorf("status = %q\n%q\nwant\n%q", r.Summary, r.Rows, want)
	}
	data, _ := json.Marshal(r)
	if !strings.HasPrefix(string(data), `{"summary":"2 live tasks`) || strings.Contains(string(data), "\n") {
		t.Errorf("a result should be compact JSON with the summary first: %s", data)
	}
}

func TestWaitTimesOut(t *testing.T) {
	w := newWorld(t)
	start := time.Now()
	r := w.do(w.orch, "wait", Args{"timeout": float64(1)})
	if took := time.Since(start); took < time.Second || took > 5*time.Second || !strings.Contains(r.Summary, "nothing needed you in 1s") || len(r.Rows) != 0 {
		t.Errorf("wait returned %+v after %s, want nothing after its 1s timeout", r, took)
	}
	w.refused(Caller{Role: core.Orchestrator}, "wait", Args{}, "wait needs the orchestrator's task")
}

func TestWaitReturnsMessagesAlreadyWaitingAndMarksThemDelivered(t *testing.T) {
	w := newWorld(t)
	w.tx(func(x *store.Tx) error {
		_, err := x.Send(store.Message{To: w.orch.Task, Sender: "t4", Kind: "question", Body: "Which API?"})
		return err
	})
	r := w.do(w.orch, "wait", Args{})
	if !slices.Equal(r.Rows, []string{"from t4 (question): Which API?"}) || r.Summary != "1 new messages" {
		t.Errorf("wait = %+v, want the waiting message", r)
	}
	if msgs := w.pending(w.orch); len(msgs) != 0 {
		t.Errorf("still undelivered after wait returned them: %+v", msgs)
	}
}

// client speaks MCP to a server over its stdin and stdout.
type client struct {
	t   *testing.T
	in  io.Writer
	out *bufio.Scanner
	id  int
}

func (c *client) send(method string, params any) int {
	c.t.Helper()
	c.id++
	line, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": c.id, "method": method, "params": params})
	if _, err := c.in.Write(append(line, '\n')); err != nil {
		c.t.Fatal(err)
	}
	return c.id
}

type response struct {
	ID     int
	Result struct {
		ProtocolVersion string
		ServerInfo      struct{ Name string }
		Tools           []struct{ Name string }
		Content         []struct{ Type, Text string }
		IsError         bool
	}
	Error *struct {
		Code    int
		Message string
	}
}

// next reads the next response, whichever request it answers.
func (c *client) next() (r response) {
	c.t.Helper()
	if !c.out.Scan() {
		c.t.Fatalf("the server stopped: %v", c.out.Err())
	}
	if err := json.Unmarshal(c.out.Bytes(), &r); err != nil || !strings.Contains(c.out.Text(), `"jsonrpc":"2.0"`) {
		c.t.Fatalf("not a JSON-RPC response: %s", c.out.Text())
	}
	return r
}

func (c *client) call(tool string, args Args) response {
	c.t.Helper()
	id := c.send("tools/call", map[string]any{"name": tool, "arguments": args})
	r := c.next()
	if r.ID != id || r.Error != nil || len(r.Result.Content) != 1 || r.Result.Content[0].Type != "text" {
		c.t.Fatalf("%s: response %+v, want one text block for request %d", tool, r, id)
	}
	return r
}

// serve runs the server in this process and returns a client for it.
func serve(t *testing.T, w *world, c Caller) *client {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- Serve(context.Background(), w.s, c, "test", inR, outW)
		_ = outW.Close()
	}()
	t.Cleanup(func() {
		_ = inW.Close()
		if err := <-done; err != nil {
			t.Errorf("Serve: %v", err)
		}
	})
	return &client{t: t, in: inW, out: bufio.NewScanner(outR)}
}

func TestServeSpeaksMCP(t *testing.T) {
	w := newWorld(t)
	me := w.working("a change")
	c := serve(t, w, me)

	c.send("initialize", map[string]any{"protocolVersion": "2025-03-26", "capabilities": map[string]any{}})
	if r := c.next(); r.Result.ProtocolVersion != "2025-03-26" || r.Result.ServerInfo.Name != "saddle" {
		t.Errorf("initialize = %+v, want the client's version and the server's name", r)
	}
	if _, err := c.in.Write([]byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}` + "\nnot json\n")); err != nil {
		t.Fatal(err)
	}
	c.send("initialize", map[string]any{"protocolVersion": "2099-01-01"})
	if r := c.next(); r.Result.ProtocolVersion != "2025-06-18" {
		t.Errorf("a version the server does not know was answered with %q", r.Result.ProtocolVersion)
	}
	id := c.send("ping", nil)
	if r := c.next(); r.ID != id || r.Error != nil {
		t.Errorf("ping = %+v: the notification and the bad line should have had no reply", r)
	}
	c.send("tools/list", nil)
	if r := c.next(); len(r.Result.Tools) != 3 || r.Result.Tools[0].Name != "finish" {
		t.Errorf("tools/list = %+v, want the worker's three", r.Result.Tools)
	}
	c.send("resources/list", nil)
	if r := c.next(); r.Error == nil || r.Error.Code != -32601 {
		t.Errorf("an unknown method = %+v, want error -32601", r)
	}

	if r := c.call("spawn", Args{"prompt": "more", "title": "more"}); !r.Result.IsError || !strings.Contains(r.Result.Content[0].Text, "cannot spawn") {
		t.Errorf("a worker's spawn = %+v, want a refusal as a tool error", r.Result)
	}
	if r := c.call("status", nil); r.Result.IsError || !strings.HasPrefix(r.Result.Content[0].Text, `{"summary":"`+name(me)+" is working: new") {
		t.Errorf("status = %+v, want compact JSON with the summary first", r.Result)
	}
	if r := c.call("finish", Args{"status": "done", "summary": "did it", "pr_title": "A change", "pr_body": "What changed."}); r.Result.IsError {
		t.Errorf("finish = %+v", r.Result)
	}
	w.is(me, "working: publishing")
}

func TestAWaitDoesNotHoldUpOtherCallsAndStopsWhenCancelled(t *testing.T) {
	w := newWorld(t)
	c := serve(t, w, w.orch)
	waiting := c.send("tools/call", map[string]any{"name": "wait", "arguments": Args{"timeout": 60}})
	ping := c.send("ping", nil)
	if r := c.next(); r.ID != ping {
		t.Fatalf("the first reply was to request %d, want the ping's while wait blocks", r.ID)
	}
	start := time.Now()
	line, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": "notifications/cancelled", "params": map[string]any{"requestId": waiting}})
	if _, err := c.in.Write(append(line, '\n')); err != nil {
		t.Fatal(err)
	}
	if r := c.next(); r.ID != waiting || time.Since(start) > 10*time.Second {
		t.Errorf("the cancelled wait answered request %d after %s", r.ID, time.Since(start))
	}
	// A message that arrives after the cancel is still there for the next wait.
	w.tx(func(x *store.Tx) error {
		_, err := x.Send(store.Message{To: w.orch.Task, Sender: "owner", Body: "hello"})
		return err
	})
	if r := c.call("wait", Args{"timeout": 5}); !strings.Contains(r.Result.Content[0].Text, "from owner (message): hello") {
		t.Errorf("wait after a cancelled wait = %s, want the message", r.Result.Content[0].Text)
	}
}

// The server is saddle itself, as an agent CLI starts it; the row comes from
// this process.
func TestWaitReturnsOnAnInboxRowFromAnotherProcess(t *testing.T) {
	w := newWorld(t)
	cmd := exec.Command(saddleBin, "mcp")
	cmd.Env = append(os.Environ(), "SADDLE_ROLE=orchestrator", "SADDLE_TASK="+strconv.FormatInt(w.orch.Task, 10), "SADDLE_STATE="+w.state)
	cmd.Stderr = os.Stderr
	in, _ := cmd.StdinPipe()
	out, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = in.Close()
		if err := cmd.Wait(); err != nil {
			t.Errorf("saddle mcp: %v", err)
		}
	})
	c := &client{t: t, in: in, out: bufio.NewScanner(out)}
	c.send("initialize", map[string]any{"protocolVersion": "2025-06-18"})
	c.next()

	waiting := c.send("tools/call", map[string]any{"name": "wait", "arguments": Args{"timeout": 120}})
	c.send("ping", nil)
	c.next() // the server has read the wait, which now blocks
	time.Sleep(300 * time.Millisecond)
	start := time.Now()
	w.do(Caller{Role: "worker", Task: w.working("asker").Task}, "ask", Args{"question": "unrelated: no inbox row for the orchestrator"})
	w.tx(func(x *store.Tx) error {
		_, err := x.Send(store.Message{To: w.orch.Task, Sender: "t2", Kind: "question", Body: "Which API?"})
		return err
	})
	r := c.next()
	if r.ID != waiting || r.Result.IsError || !strings.Contains(r.Result.Content[0].Text, "from t2 (question): Which API?") {
		t.Errorf("wait = %+v, want the new message", r)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("wait took %s to see the row, want well under its timeout", took)
	}
	if msgs := w.pending(w.orch); len(msgs) != 0 {
		t.Errorf("still undelivered: %+v", msgs)
	}
}

func TestMainRefusesABadRoleOrAWorkerWithNoTask(t *testing.T) {
	w := newWorld(t)
	for _, env := range []map[string]string{{"SADDLE_ROLE": ""}, {"SADDLE_ROLE": "owner", "SADDLE_TASK": "1"}, {"SADDLE_ROLE": "worker"}} {
		env["SADDLE_STATE"] = w.state
		var errb strings.Builder
		code := Main(context.Background(), func(k string) string { return env[k] }, "test", strings.NewReader(""), io.Discard, &errb)
		if code != 1 || !strings.Contains(errb.String(), "want orchestrator, or worker and its task's id") {
			t.Errorf("%v: exit %d, stderr %q; want a refusal", env, code, errb.String())
		}
	}
}

// The ticket's "done when": the fake driver's agent calls finish through the
// server the turn wrapper gave it, and the task moves on.
func TestTheFakeDriverCallsFinishAndTheTaskMovesOn(t *testing.T) {
	w := newWorld(t)
	worktree := filepath.Join(filepath.Dir(w.state), "worktree")
	if err := os.Mkdir(worktree, 0o700); err != nil {
		t.Fatal(err)
	}
	me := w.task(store.Task{Title: "a change", Provider: "fake", Worktree: worktree}, core.Event{Kind: core.SlotGranted})
	var attempt int64
	w.tx(func(x *store.Tx) (err error) {
		attempt, err = x.StartAttempt(store.Attempt{Task: me.Task, Provider: "fake"})
		return err
	})
	if err := turn.Run(context.Background(), w.s, attempt, turn.Options{StateDir: w.state, MCP: []string{saddleBin, "mcp"}}); err != nil {
		t.Fatal(err)
	}
	w.is(me, "working: publishing")
	w.tx(func(x *store.Tx) error {
		att, err := x.Attempt(attempt)
		if err != nil {
			return err
		}
		f, ok, err := x.Finish(me.Task)
		if want := (store.Finish{Task: me.Task, Status: "done", Summary: "did it", PRTitle: "A change", PRBody: "What changed."}); !ok || f != want || att.Outcome != "ok" {
			t.Errorf("stored finish = %+v (%v), outcome %q; want %+v and ok", f, ok, att.Outcome, want)
		}
		return err
	})
}

// The orchestrator's status lists failing actions, with their errors, and
// says which working task has no turn because of one.
func TestStatusListsFailingActions(t *testing.T) {
	w := newWorld(t)
	worker := w.task(store.Task{Title: "Rebase it"}, core.Event{Kind: core.SlotGranted})
	w.tx(func(x *store.Tx) error {
		return x.PutRetry(store.Retry{Key: fmt.Sprintf("start_turn:t%d", worker.Task), InputsHash: "h", Attempts: 36, NextAt: 1, Since: 1, LastError: "git rebase: conflict in a.go\nsecond line"})
	})
	rows := strings.Join(w.do(w.orch, "status", nil).Rows, "\n")
	for _, want := range []string{"failing action start_turn:t", "36 tries", "git rebase: conflict in a.go / second line", "no turn: start_turn failing 36 times"} {
		if !strings.Contains(rows, want) {
			t.Errorf("status lacks %q:\n%s", want, rows)
		}
	}
}
