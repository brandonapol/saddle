package mcp

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/brandonapol/saddle/internal/core"
	"github.com/brandonapol/saddle/internal/driver"
	"github.com/brandonapol/saddle/internal/store"
)

// Caller is an agent's role and its task. The command line is the role "owner", with no task.
type Caller struct {
	Role string
	Task int64
	// Connected is the owner's own session (saddle connect): an orchestrator
	// that names no task. Its task is the orchestrator's, made on first use.
	Connected bool
}

// Args are a tool's arguments as JSON decodes them: a list is a []any, a task "t14" or 14.
type Args map[string]any

func (a Args) str(k string) string {
	if a[k] == nil {
		return ""
	}
	return fmt.Sprint(a[k])
}

func (a Args) list(k string) (out []string) {
	l, _ := a[k].([]any)
	for _, v := range l {
		out = append(out, fmt.Sprint(v))
	}
	return out
}

// Result is what a tool returns. ID is of the task or question it made.
type Result struct {
	Summary string   `json:"summary"`
	ID      int64    `json:"id,omitempty"`
	Rows    []string `json:"rows,omitempty"`
}

// call is one tool call inside its transaction.
type call struct {
	c    Caller
	a    Args
	task int64          // the task argument, if the tool takes one
	snap store.Snapshot // read just before the transaction
}

// Modes are the settings the mode tool turns on and off.
var Modes = []string{"automerge", "autopilot", "infinite", "pause"}

func taskID(ref string) (int64, error) {
	id, err := strconv.ParseInt(strings.TrimPrefix(ref, "t"), 10, 64)
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("%q is not a task: want a name like t14", ref)
	}
	return id, nil
}

func where(t store.Task) string { return strings.TrimSuffix(t.State+": "+t.Reason, ": ") }

func line(t store.Task) string {
	return fmt.Sprintf("%s %s %q ticket=%q pr=%d held=%t", t.Name(), where(t), t.Title, t.Ticket, t.PR, t.Held)
}

// moved drops the error of an event the task's state does not take.
func moved(err error) error {
	if _, ok := errors.AsType[*core.IllegalError](err); ok {
		return nil
	}
	return err
}

// finish stores what the worker said, for publishing, and moves its task on.
func finish(x *store.Tx, q *call) (r Result, err error) {
	f := store.Finish{Task: q.c.Task, Status: q.a.str("status"), Summary: q.a.str("summary"), PRTitle: q.a.str("pr_title"), PRBody: q.a.str("pr_body")}
	lacks, ok := map[string]bool{"done": f.PRTitle == "" || f.PRBody == "", "no_change": f.Summary == "", "blocked": q.a.str("question") == ""}[f.Status]
	if !ok || lacks {
		return r, fmt.Errorf("finish needs status done with pr_title and pr_body, no_change with a summary, or blocked with a question; status is %q", f.Status)
	}
	task, _, err := x.Transition(f.Task, core.Event{Kind: core.Finished, Arg: f.Status})
	if err == nil && f.Status == "blocked" {
		r.ID, err = x.Ask(f.Task, q.a.str("question"), q.a.list("options"))
	}
	if err != nil {
		return r, err
	}
	r.Summary = fmt.Sprintf("%s is %s. End your turn now: saddle takes it from here, and anything it needs from you arrives as a message.", task.Name(), where(task))
	return r, x.PutFinish(f)
}

// ask is the worker's ask and the orchestrator's ask_owner.
func ask(x *store.Tx, q *call) (r Result, err error) {
	_, _, err = x.Transition(q.c.Task, core.Event{Kind: core.Asked})
	if q.c.Role != worker { // the owner's own session asks while its task has no turn
		err = moved(err)
	}
	if err == nil {
		r.ID, err = x.Ask(q.c.Task, q.a.str("question"), q.a.list("options"))
	}
	r.Summary = fmt.Sprintf("question %d is recorded. End your turn now: the answer arrives as a message.", r.ID)
	return r, err
}

// answer answers an open question and puts the answer in the asker's inbox.
func answer(x *store.Tx, q *call) (r Result, err error) {
	id, _ := strconv.ParseInt(q.a.str("question"), 10, 64)
	i := slices.IndexFunc(q.snap.Questions, func(o store.Question) bool { return o.ID == id })
	if i < 0 {
		return r, fmt.Errorf("%q is not the id of an open question: status lists them", q.a.str("question"))
	}
	asked := q.snap.Questions[i]
	fresh, err := x.Answer(id, q.a.str("answer"), q.c.Role)
	if err == nil && fresh {
		_, err = x.Send(store.Message{To: asked.Task, Sender: q.c.Role, Kind: "answer", Body: "You asked: " + asked.Body + "\nThe answer: " + q.a.str("answer")})
	}
	if err == nil {
		_, _, err = x.Transition(asked.Task, core.Event{Kind: core.Answered})
	}
	r.Summary = fmt.Sprintf("question %d is answered: t%d gets the answer as its next prompt", id, asked.Task)
	return r, moved(err)
}

// message's kind "interrupt" tells the engine to stop the running turn to deliver it.
func message(x *store.Tx, q *call) (r Result, err error) {
	kind, when := "message", "it is delivered when the current turn ends"
	if q.a["interrupt"] == true {
		kind, when = "interrupt", "the running turn is stopped to deliver it"
	}
	task, _, err := x.Transition(q.task, core.Event{Kind: core.Message})
	if err == nil {
		_, err = x.Send(store.Message{To: q.task, Sender: q.c.Role, Kind: kind, Body: q.a.str("body")})
	}
	r.Summary = fmt.Sprintf("message queued for %s (%s): %s", task.Name(), where(task), when)
	return r, err
}

// command is kill, retry, hold or release on a task.
func command(kind core.Kind) func(*store.Tx, *call) (Result, error) {
	return func(x *store.Tx, q *call) (Result, error) {
		task, _, err := x.Transition(q.task, core.Event{Kind: kind})
		return Result{Summary: fmt.Sprintf("%s by %s: %s", kind, q.c.Role, line(task))}, err
	}
}

// mode sets a mode on or off, or a budget to a value: both are settings.
func mode(x *store.Tx, q *call) (Result, error) {
	name, value := q.a.str("name"), q.a.str("value")
	if slices.Contains(core.Budgets, name) {
		if _, err := core.BudgetValue(name, value); err != nil {
			return Result{}, err
		}
	} else if !slices.Contains(Modes, name) || (value != "on" && value != "off") {
		return Result{}, fmt.Errorf("mode needs name, one of %s, and value, on or off; or a budget, one of %s, and its value or off",
			strings.Join(Modes, ", "), strings.Join(core.Budgets, ", "))
	}
	return Result{Summary: name + " is " + value}, x.Set(name, value, q.c.Role)
}

// loop starts a loop, whose first run is at once, ends one (stop), or lists the active ones.
func loop(x *store.Tx, q *call) (r Result, err error) {
	i := slices.IndexFunc(q.snap.Loops, func(l core.Loop) bool { return fmt.Sprint(l.ID) == q.a.str("stop") })
	switch {
	case q.a.str("stop") != "" && i < 0:
		return r, fmt.Errorf("%q is not the id of an active loop: loop with no arguments lists them", q.a.str("stop"))
	case i >= 0:
		l := q.snap.Loops[i]
		l.Ended = "stopped by the " + q.c.Role
		r.Summary = fmt.Sprintf("Loop %d ended: %s", l.ID, l.Ended)
		_, err = x.PutLoop(l)
		return r, errors.Join(err, x.AddEvent(0, "loop_ended", r.Summary))
	case q.a.str("prompt") == "" && q.a.str("every") == "":
		for _, l := range q.snap.Loops {
			r.Rows = append(r.Rows, l.Line())
		}
		r.Summary = fmt.Sprintf("%d active loops", len(r.Rows))
		return r, nil
	}
	every, err := time.ParseDuration(q.a.str("every"))
	runs, merr := strconv.Atoi(cmp.Or(q.a.str("max"), "0"))
	l := core.Loop{Prompt: q.a.str("prompt"), Target: cmp.Or(q.a.str("to"), orch), Every: every.Milliseconds(), Until: q.a.str("until"), Max: runs, NextAt: x.Now()}
	if err = errors.Join(err, merr, core.CheckUntil(l.Until)); l.Target != orch {
		id, terr := taskID(l.Target)
		to, xerr := x.Task(id)
		l.Target, err = to.Name(), errors.Join(err, terr, xerr)
	}
	if err != nil || l.Prompt == "" || every < time.Minute || runs < 0 {
		return r, errors.Join(errors.New("loop needs a prompt, every (30m; a minute or more), and if given: to, a task; max, a count; and until, a condition"), err)
	}
	r.ID, err = x.PutLoop(l)
	r.Summary = fmt.Sprintf("loop %d: every %s to %s, starting now", r.ID, every, l.Target)
	return r, errors.Join(err, x.AddEvent(0, "loop", r.Summary))
}

// status reads rows only: "base moved" is a task merged since the worker's was created.
func status(x *store.Tx, q *call) (r Result, err error) {
	if q.c.Role == worker {
		me, err := x.Task(q.c.Task)
		r.Rows = []string{"you: " + line(me)}
		for _, id := range me.After {
			if t, err := x.Task(id); err == nil {
				r.Rows = append(r.Rows, "after: "+line(t))
			}
		}
		n := 0
		for _, t := range q.snap.Ended {
			if t.State == string(core.Merged) && t.Since > me.Created {
				r.Rows, n = append(r.Rows, "merged since you were created: "+line(t)), n+1
			}
		}
		r.Summary = fmt.Sprintf("%s is %s. %d tasks merged into base since it was created; saddle rebases when it publishes.", me.Name(), where(me), n)
		return r, err
	}
	for _, t := range q.snap.Live {
		if t.Role != orch {
			l := "task " + line(t)
			if n := q.snap.NoTurn(t); n != "" {
				l += " " + n
			}
			r.Rows = append(r.Rows, l)
		}
	}
	r.Summary = fmt.Sprintf("%d live tasks, %d open questions", len(r.Rows), len(q.snap.Questions))
	for _, o := range q.snap.Questions {
		r.Rows = append(r.Rows, fmt.Sprintf("question %d from t%d: %s %v", o.ID, o.Task, o.Body, o.Options))
	}
	for _, f := range q.snap.ObservedRetries() {
		r.Rows = append(r.Rows, "failing action "+f.Line(q.snap.At))
	}
	if v := q.snap.Settings[store.ConfigError].Value; v != "" {
		r.Rows = append(r.Rows, "config.toml did not load, so the last good one is in use: "+v)
	}
	if v := q.snap.Settings[store.RulesCached].Value; v != "" {
		r.Rows = append(r.Rows, "the repo's rules are the cached ones, because the forge did not answer: "+v)
	}
	for _, m := range Modes {
		if v, ok := q.snap.Settings[m]; ok {
			r.Rows = append(r.Rows, "mode "+m+" "+v.Value)
		}
	}
	return r, nil
}

func tickets(x *store.Tx, _ *call) (r Result, err error) {
	ks, err := x.Tickets()
	for _, k := range ks {
		if k.State == "open" {
			r.Rows = append(r.Rows, fmt.Sprintf("ticket %s [%s] %q touches %v after %v", k.ForgeID, k.Difficulty, k.Title, k.Touches, k.After))
		}
	}
	r.Summary = fmt.Sprintf("%d approved open tickets. status shows which already have a task.", len(r.Rows))
	return r, err
}

// spawn takes an approved ticket's title, body, Touches and difficulty unless the caller gave them.
func spawn(x *store.Tx, q *call) (r Result, err error) {
	a := q.a
	t := store.Task{Ticket: strings.TrimPrefix(a.str("ticket"), "#"), Title: a.str("title"), Prompt: a.str("prompt"),
		Touches: a.list("touches"), Difficulty: a.str("difficulty"), Provider: a.str("provider"), Model: a.str("model")}
	if (t.Ticket == "") == (t.Prompt == "") || !slices.Contains([]string{"", "hard", "standard", "mechanical"}, t.Difficulty) {
		return r, errors.New("spawn needs a ticket or a prompt, not both, and a difficulty, if it has one, of hard, standard or mechanical")
	}
	if _, ok := driver.ByName(t.Provider); t.Provider != "" && !ok { // a turn for it could only crash
		return r, fmt.Errorf("no provider %q: the providers are %s", t.Provider, strings.Join(driver.Names(), ", "))
	}
	for _, ref := range a.list("after") {
		id, err := taskID(ref)
		if err == nil {
			_, err = x.Task(id)
		}
		if err != nil {
			return r, err
		}
		t.After = append(t.After, id)
	}
	if t.Ticket != "" {
		for _, old := range q.snap.Live {
			if old.Ticket == t.Ticket {
				return r, fmt.Errorf("ticket %s already has a task: %s", t.Ticket, line(old))
			}
		}
		ks, err := x.Tickets()
		i := slices.IndexFunc(ks, func(k store.Ticket) bool { return k.ForgeID == t.Ticket && k.State == "open" })
		if err != nil || i < 0 {
			return r, errors.Join(err, fmt.Errorf("%s is not an approved open ticket: tickets lists them", t.Ticket))
		}
		t.Prompt = ks[i].Title + "\n\n" + ks[i].Body
		t.Title, t.Difficulty = cmp.Or(t.Title, ks[i].Title), cmp.Or(t.Difficulty, ks[i].Difficulty)
		if t.Touches == nil {
			t.Touches = ks[i].Touches
		}
	}
	t, err = x.CreateTask(t)
	return Result{ID: t.ID, Summary: "spawned " + line(t) + ": it starts when a slot is free"}, err
}

const maxWait = 10 * time.Minute // under the agent CLIs' tool timeouts

// wait blocks until the caller's task has undelivered messages or the timeout
// passes. It marks the messages it returns delivered, to no attempt.
func wait(ctx context.Context, s *store.Store, q *call) (r Result, err error) {
	secs, _ := strconv.Atoi(q.a.str("timeout"))
	d := time.Duration(secs) * time.Second
	if d <= 0 || d > maxWait {
		d = maxWait
	}
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	changed, err := s.Watch(ctx, 200*time.Millisecond)
	for err == nil && ctx.Err() == nil {
		err = s.Tx(context.WithoutCancel(ctx), func(x *store.Tx) error {
			msgs, err := x.Pending(q.c.Task)
			if err != nil || len(msgs) == 0 {
				return err
			}
			for _, m := range msgs {
				r.Rows = append(r.Rows, fmt.Sprintf("from %s (%s): %s", m.Sender, m.Kind, m.Body))
			}
			r.Summary = fmt.Sprintf("%d new messages", len(msgs))
			return x.Deliver(q.c.Task, msgs[len(msgs)-1].ID, 0)
		})
		if err != nil || len(r.Rows) > 0 {
			return r, err
		}
		select {
		case <-ctx.Done():
		case <-changed:
		}
	}
	return Result{Summary: fmt.Sprintf("nothing needed you in %s: call wait again", d)}, err
}
