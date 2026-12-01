package tui

import (
	"context"
	"fmt"
	"io"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/brandonapol/saddle/v2/internal/core"
	"github.com/brandonapol/saddle/v2/internal/store"
)

// Write is a kind of row write the owner can ask for from the TUI.
type Write int

// The writes.
const (
	Message Write = iota // put Text in Task's inbox
	Answer               // answer Question, which Task asked, with Text
	Command              // apply Event (kill, retry, hold, release) to Task
	Mode                 // set the setting Key to Text
)

// Action is one write, as data. A pane returns it from Update; the writer
// goroutine does it and the result comes back as a ResultMsg.
type Action struct {
	Do       Write
	Task     int64
	Question int64
	Event    core.Kind
	Key      string
	Text     string
}

func (a Action) String() string {
	switch a.Do {
	case Message:
		return fmt.Sprintf("message t%d", a.Task)
	case Answer:
		return fmt.Sprintf("answer t%d", a.Task)
	case Command:
		return fmt.Sprintf("%s t%d", a.Event, a.Task)
	}
	return fmt.Sprintf("%s = %s", a.Key, a.Text)
}

// ResultMsg says how a write went.
type ResultMsg struct {
	Action Action
	Err    error
}

func (r ResultMsg) String() string {
	if r.Err != nil {
		return r.Action.String() + " failed: " + r.Err.Error()
	}
	return r.Action.String() + ": done"
}

// writeLoop is the writer goroutine: one transaction per action, in order.
func writeLoop(ctx context.Context, src Source, in <-chan Action, send func(tea.Msg)) {
	for {
		select {
		case <-ctx.Done():
			return
		case a := <-in:
			err := src.Tx(ctx, func(tx *store.Tx) error { return apply(tx, a) })
			send(ResultMsg{Action: a, Err: err})
		}
	}
}

const owner = "owner"

// apply is the rows of one action. Each changes the task's state through
// its transition, in the same transaction.
func apply(tx *store.Tx, a Action) error {
	event := core.Event{Kind: a.Event}
	switch a.Do {
	case Message:
		if _, err := tx.Send(store.Message{To: a.Task, Sender: owner, Body: a.Text}); err != nil {
			return err
		}
		event.Kind = core.Message
	case Answer:
		if fresh, err := tx.Answer(a.Question, a.Text, owner); err != nil || !fresh {
			return err // answered already: nothing more to do
		}
		event.Kind = core.Answered
	case Mode:
		return tx.Set(a.Key, a.Text, owner)
	}
	_, _, err := tx.Transition(a.Task, event)
	return err
}

// tracer times frames for `saddle2 up --trace`. The update loop only puts
// numbers on a channel; run writes them out on its own goroutine.
type tracer struct {
	ch     chan frameTime
	n      int
	msgs   int
	update time.Duration
}

type frameTime struct {
	n, msgs      int
	at           time.Time
	update, view time.Duration
}

// updated adds one message's handling time to the coming frame.
func (t *tracer) updated(start time.Time) {
	if t != nil {
		t.msgs++
		t.update += time.Since(start)
	}
}

// frame records a frame that began drawing at start.
func (t *tracer) frame(start time.Time) {
	if t == nil {
		return
	}
	t.n++
	select {
	case t.ch <- frameTime{t.n, t.msgs, start, t.update, time.Since(start)}:
	default: // the trace is behind: drop the line, never the frame
	}
	t.msgs, t.update = 0, 0
}

// run writes one line per frame: its number, when it was drawn, how many
// messages it took in, and the microseconds spent handling them and drawing.
func (t *tracer) run(ctx context.Context, w io.Writer) {
	fmt.Fprintln(w, "frame\tunix_ms\tmessages\tupdate_us\tview_us")
	line := func(f frameTime) {
		fmt.Fprintf(w, "%d\t%d\t%d\t%d\t%d\n", f.n, f.at.UnixMilli(), f.msgs, f.update.Microseconds(), f.view.Microseconds())
	}
	for {
		select {
		case f := <-t.ch:
			line(f)
		case <-ctx.Done():
			for {
				select {
				case f := <-t.ch:
					line(f)
				default:
					return
				}
			}
		}
	}
}
