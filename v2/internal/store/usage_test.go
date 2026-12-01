package store

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/brandonapol/saddle/v2/internal/core"
)

// usageWorld is a store on a fake clock with one task.
type usageWorld struct {
	t    *testing.T
	s    *Store
	now  time.Time
	task int64
}

func newUsageWorld(t *testing.T) *usageWorld {
	w := &usageWorld{t: t, s: open(t), now: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)}
	w.s.Now = func() time.Time { return w.now }
	tx(t, w.s, func(x *Tx) error {
		task, err := x.CreateTask(Task{Title: "a task"})
		w.task = task.ID
		return err
	})
	return w
}

func (w *usageWorld) attempt(provider, model string) (id int64) {
	w.t.Helper()
	tx(w.t, w.s, func(x *Tx) (err error) {
		id, err = x.StartAttempt(Attempt{Task: w.task, Provider: provider, Model: model})
		return err
	})
	return id
}

func (w *usageWorld) session(id string) {
	w.t.Helper()
	tx(w.t, w.s, func(x *Tx) error {
		task, err := x.Task(w.task)
		if err != nil {
			return err
		}
		task.Session = id
		return x.PutTask(task, "session", id)
	})
}

func (w *usageWorld) add(attempt, in, out int64, cost float64, total bool) {
	w.t.Helper()
	tx(w.t, w.s, func(x *Tx) error { return x.AddUsage(attempt, in, out, cost, total) })
}

func (w *usageWorld) tokens(attempt int64) (in, out int64) {
	w.t.Helper()
	tx(w.t, w.s, func(x *Tx) error {
		a, err := x.Attempt(attempt)
		in, out = a.TokensIn, a.TokensOut
		return err
	})
	return in, out
}

func (w *usageWorld) rows(since time.Time) []core.Usage {
	w.t.Helper()
	rows, err := w.s.Usage(context.Background(), since.UnixMilli())
	if err != nil {
		w.t.Fatal(err)
	}
	return rows
}

func TestUsageIsBucketedPerMinuteTaskProviderAndModel(t *testing.T) {
	w := newUsageWorld(t)
	start := w.now
	m := start.Unix() / 60
	a := w.attempt("claude", "opus")
	w.add(a, 100, 10, 0.25, false)
	w.now = start.Add(59 * time.Second) // the same minute
	w.add(a, 50, 5, 0.25, false)
	w.now = start.Add(60 * time.Second) // the next one
	w.add(a, 7, 1, 0.5, false)
	b := w.attempt("claude", "haiku") // another model, the same minute
	w.add(b, 3, 2, 0.125, false)
	w.add(b, 0, 0, 0, false) // nothing reported: no row
	c := w.attempt("codex", "")
	w.now = start.Add(3 * time.Minute)
	w.add(c, 1000, 20, 0, false)

	want := []core.Usage{
		{Minute: m, Task: w.task, Provider: "claude", Model: "opus", In: 150, Out: 15, Cost: 0.5},
		{Minute: m + 1, Task: w.task, Provider: "claude", Model: "haiku", In: 3, Out: 2, Cost: 0.125},
		{Minute: m + 1, Task: w.task, Provider: "claude", Model: "opus", In: 7, Out: 1, Cost: 0.5},
		{Minute: m + 3, Task: w.task, Provider: "codex", In: 1000, Out: 20},
	}
	if got := w.rows(start); !reflect.DeepEqual(got, want) {
		t.Errorf("usage rows:\n got %+v\nwant %+v", got, want)
	}
	// since is rounded down to its minute, and nothing before it is read.
	if got := w.rows(start.Add(90 * time.Second)); !reflect.DeepEqual(got, want[1:]) {
		t.Errorf("usage since the second minute:\n got %+v\nwant %+v", got, want[1:])
	}
	if got := w.rows(start.Add(time.Hour)); len(got) != 0 {
		t.Errorf("usage since later = %+v, want none", got)
	}
	// The attempt holds its own total.
	if in, out := w.tokens(a); in != 157 || out != 16 {
		t.Errorf("attempt totals = %d in, %d out; want 157 and 16", in, out)
	}
	err := w.s.Tx(context.Background(), func(x *Tx) error { return x.AddUsage(c+1, 1, 1, 0, false) })
	if !errors.Is(err, ErrNotFound) {
		t.Errorf("usage for a missing attempt: %v, want ErrNotFound", err)
	}
}

func TestARunningTotalCountsOnlyWhatIsNewInItsSession(t *testing.T) {
	w := newUsageWorld(t)
	start := w.now
	// Before the CLI has named its session, a total is the attempt's own.
	first := w.attempt("codex", "")
	w.add(first, 40, 4, 0, true)
	w.session("s1")
	w.add(first, 100, 10, 0, true)
	if in, out := w.tokens(first); in != 100 || out != 10 {
		t.Errorf("first turn = %d in, %d out; want the total, 100 and 10", in, out)
	}
	// A turn that died before reporting holds nothing; the next one counts its tokens.
	w.attempt("codex", "")
	w.now = start.Add(10 * time.Minute)
	third := w.attempt("codex", "")
	w.add(third, 250, 25, 0, true)
	if in, out := w.tokens(third); in != 150 || out != 15 {
		t.Errorf("third turn = %d in, %d out; want what is new, 150 and 15", in, out)
	}
	// A total below what is held (it never should be) takes nothing away.
	w.add(third, 200, 30, 0, true)
	if in, out := w.tokens(third); in != 150 || out != 20 {
		t.Errorf("after a lower total = %d in, %d out; want 150 and 20", in, out)
	}
	// A fresh session starts from zero.
	w.session("s2")
	w.now = start.Add(20 * time.Minute)
	fresh := w.attempt("codex", "")
	w.add(fresh, 30, 3, 0, true)
	if in, out := w.tokens(fresh); in != 30 || out != 3 {
		t.Errorf("fresh session = %d in, %d out; want 30 and 3", in, out)
	}
	var in, out int64
	for _, r := range w.rows(start) {
		in, out = in+r.In, out+r.Out
	}
	if in != 280 || out != 33 {
		t.Errorf("usage rows sum to %d in, %d out; want both sessions' totals, 280 and 33", in, out)
	}
}
