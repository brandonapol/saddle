package tui

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/brandonapol/saddle/v2/internal/core"
	"github.com/brandonapol/saddle/v2/internal/store"
)

// The render budgets (docs/v2/ARCHITECTURE.md, "TUI"). Each counts
// operations: frames drawn, calls into the store, rows and log lines
// drawn. None reads a clock.

// A terminal of 120 by 43 gives each pane a body of 40 rows.
const benchW, benchH, benchRows = 120, 43, 40

func TestBudgetMovingTheSelection(t *testing.T) {
	c := seed(t, 50)
	m, tasks := started(t, c, benchW, benchH)
	if tasks.List.Renders != benchRows {
		t.Fatalf("the first frame with a snapshot drew %d rows; want only the %d on screen, of 50", tasks.List.Renders, benchRows)
	}
	frames, calls, rows, lines := m.Frames, c.calls(), tasks.List.Renders, m.S.Log.Renders

	_, cmd := m.Update(key("down"))
	m.View()

	if cmd != nil {
		t.Error("the keypress returned a command, so more than one frame follows it")
	}
	if got := m.Frames - frames; got != 1 {
		t.Errorf("%d frames; want 1", got)
	}
	if got := c.calls() - calls; got != 0 {
		t.Errorf("%d calls into the store; want 0", got)
	}
	if got := tasks.List.Renders - rows; got != 2 {
		t.Errorf("%d rows drawn; want 2, the row left and the row entered", got)
	}
	if got := m.S.Log.Renders - lines; got != 0 {
		t.Errorf("%d log lines drawn; want 0", got)
	}
	if id, _ := m.S.Task(); id.ID != 2 {
		t.Errorf("selected t%d; want t2", id.ID)
	}
}

func TestBudgetOneChangedTaskOfFifty(t *testing.T) {
	c := seed(t, 50)
	m, tasks := started(t, c, benchW, benchH)
	change := func(id int64) int {
		write(t, c.Store, func(tx *store.Tx) error {
			_, _, err := tx.Transition(id, core.Event{Kind: core.SlotGranted})
			return err
		})
		msg := snapshot(t, c)
		calls, rows := c.calls(), tasks.List.Renders
		m.Update(msg)
		m.View()
		if got := c.calls() - calls; got != 0 {
			t.Errorf("taking a snapshot made %d calls into the store from the update loop; want 0", got)
		}
		return tasks.List.Renders - rows
	}
	if got := change(7); got != 1 {
		t.Errorf("one task on screen changed and %d rows were drawn; want 1", got)
	}
	if got := change(48); got != 0 {
		t.Errorf("a task off screen changed and %d rows were drawn; want 0", got)
	}
}

func TestBudgetTenThousandLogLines(t *testing.T) {
	c := seed(t, 50)
	m, _ := started(t, c, benchW, benchH)
	batch := make([]string, 50)
	n := 0
	for range 200 { // as the reader sends them: a batch per poll
		for i := range batch {
			n++
			batch[i] = fmt.Sprintf(`{"n":%d,"text":"line %d of the log"}`, n, n)
		}
		m.Update(LogMsg{Task: 1, Lines: append([]string(nil), batch...)})
	}
	if m.S.Log.Renders != 0 {
		t.Fatalf("appending drew %d lines; want 0 until a frame is drawn", m.S.Log.Renders)
	}
	frame := m.View().Content
	if got := m.S.Log.Renders; got != benchRows {
		t.Errorf("10,000 lines appended and %d drawn; want the %d on screen", got, benchRows)
	}
	if !strings.Contains(frame, "line 10000 of") || strings.Contains(frame, "line 9960 of") {
		t.Error("the frame should show lines 9961 to 10000")
	}
	m.Update(LogMsg{Task: 1, Lines: []string{"one more"}})
	m.View()
	if got := m.S.Log.Renders; got != benchRows+1 {
		t.Errorf("one more line and %d more drawn; want 1: lines already drawn are kept", got-benchRows)
	}
	m.Update(LogMsg{Task: 2, Lines: []string{"from a task no longer followed"}})
	if strings.Contains(m.View().Content, "no longer followed") {
		t.Error("lines for a task that is not selected reached the log")
	}
}

// TestBudgetFirstFrameBeforeAnySnapshot runs the real program against a
// store whose snapshot does not return, and waits for a frame.
func TestBudgetFirstFrameBeforeAnySnapshot(t *testing.T) {
	c := seed(t, 3)
	c.hold = make(chan struct{})
	var out buffer
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, Config{Source: c}, tea.WithInput(nil), tea.WithOutput(&out),
			tea.WithWindowSize(benchW, benchH), tea.WithoutSignals())
	}()
	wait := func(want string) {
		t.Helper()
		for deadline := time.Now().Add(20 * time.Second); !strings.Contains(out.String(), want); {
			if time.Now().After(deadline) {
				t.Fatalf("no frame showing %q", want)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	wait("reading the database")
	if got := c.reads.Load(); got != 0 {
		t.Fatalf("a frame was drawn after %d snapshots; want it before any", got)
	}
	close(c.hold)
	wait("task number 3")
	cancel()
	<-done
}

// BenchmarkFrameUnderLoad is one frame of the ticket's load at 20 frames a
// second: 50 new log lines for the selected task (1,000 a second), a
// snapshot in which all 50 tasks changed state, and one key typed into the
// input box. ns/op is the cost of that frame in the update loop.
func BenchmarkFrameUnderLoad(b *testing.B) {
	c := seed(b, 50)
	m, _ := started(b, c, benchW, benchH)
	snaps := [2]SnapshotMsg{snapshot(b, c)}
	write(b, c.Store, func(tx *store.Tx) error {
		for id := int64(1); id <= 50; id++ {
			if _, _, err := tx.Transition(id, core.Event{Kind: core.SlotGranted}); err != nil {
				return err
			}
		}
		return nil
	})
	snaps[1] = snapshot(b, c)
	lines := make([]string, 50)
	for i := range lines {
		lines[i] = fmt.Sprintf(`{"type":"text","text":"line %d of a turn, about as long as a real one is"}`, i)
	}
	m.Update(key("m"))
	b.ReportAllocs()
	for i := 0; b.Loop(); i++ {
		m.Update(LogMsg{Task: 1, Lines: lines})
		m.Update(snaps[i%2])
		m.Update(key("x"))
		if i%40 == 39 {
			m.Update(key("enter")) // keep the draft short
			<-m.writes
			m.Update(key("m"))
		}
		m.View()
	}
}

// TestLoad is the ticket's "done when", measured on the real program: a
// real store, the reader, the writer and Bubble Tea's renderer, with 1,000
// lines a second going into the selected task's log, 50 tasks changing
// state every second and a key typed into the input box every 50 ms. It
// prints the trace's frame times. It measures and asserts nothing about
// time, so it runs only when asked: SADDLE_TUI_LOAD=5s go test -run TestLoad -v
func TestLoad(t *testing.T) {
	length, err := time.ParseDuration(os.Getenv("SADDLE_TUI_LOAD"))
	if err != nil {
		t.Skip("set SADDLE_TUI_LOAD to a duration, such as 5s, to run the load")
	}
	c := seed(t, 50)
	logs := t.TempDir()
	if err := os.Mkdir(filepath.Join(logs, "t1"), 0o700); err != nil {
		t.Fatal(err)
	}
	log, err := os.Create(filepath.Join(logs, "t1", "1.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	var trace, out buffer
	ctx, cancel := context.WithTimeout(context.Background(), length)
	defer cancel()
	sent := make(chan tea.Msg) // keys go in through a filter, as input would
	go func() {
		tick := time.NewTicker(time.Millisecond)
		defer tick.Stop()
		for n := 1; ; n++ {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			fmt.Fprintf(log, `{"type":"text","text":"line %d of the turn, about as long as a real one is"}`+"\n", n)
			if n%20 == 0 { // 50 tasks a second, each going round ready and working
				id := int64(n/20%50 + 1)
				_ = c.Store.Tx(ctx, func(tx *store.Tx) error {
					if _, _, err := tx.Transition(id, core.Event{Kind: core.SlotGranted}); err != nil {
						_, _, err = tx.Transition(id, core.Event{Kind: core.TurnEnded, Arg: "interrupted"})
						return err
					}
					return nil
				})
			}
			if n%50 == 0 {
				k := key("m") // the first after a snapshot opens the box; the rest type into it
				if n%1000 == 0 {
					k = key("enter") // and once a second the message is sent
				}
				select {
				case sent <- k:
				case <-ctx.Done():
				}
			}
		}
	}()
	m := New(Config{Source: c, LogPath: NewestLog(logs), Trace: &trace})
	p := tea.NewProgram(m, tea.WithContext(ctx), tea.WithInput(nil), tea.WithOutput(&out),
		tea.WithWindowSize(benchW, benchH), tea.WithoutSignals())
	go func() { _ = m.reader.Run(ctx, p.Send) }()
	go writeLoop(ctx, Config{Source: c}, m.writes, p.Send)
	go m.trace.run(ctx, &trace)
	go func() {
		for msg := range sent {
			p.Send(msg)
		}
	}()
	_, _ = p.Run()
	time.Sleep(50 * time.Millisecond) // let the trace drain

	// The program has stopped, so its state is safe to read.
	if m.S.Seq < 2 || m.S.Log.Len() == 0 || m.S.Status == "" {
		t.Fatalf("the load did not arrive: %d snapshots, %d log lines held, status %q", m.S.Seq, m.S.Log.Len(), m.S.Status)
	}
	t.Logf("%d snapshots taken, %d log lines held, last write: %s", m.S.Seq, m.S.Log.Len(), m.S.Status)

	var update, view, total []int
	for _, line := range strings.Split(trace.String(), "\n")[1:] {
		var n, at, msgs, u, v int
		if _, err := fmt.Sscan(line, &n, &at, &msgs, &u, &v); err == nil {
			update, view, total = append(update, u), append(view, v), append(total, u+v)
		}
	}
	if len(total) == 0 {
		t.Fatal("the trace holds no frames")
	}
	pct := func(xs []int, p int) int { sort.Ints(xs); return xs[(len(xs)-1)*p/100] }
	t.Logf("%s of load: %d frames (%.0f a second), %d bytes drawn", length, len(total), float64(len(total))/length.Seconds(), len(out.String()))
	t.Logf("microseconds per frame     p50    p99    max")
	t.Logf("  handling its messages  %5d  %5d  %5d", pct(update, 50), pct(update, 99), pct(update, 100))
	t.Logf("  drawing                %5d  %5d  %5d", pct(view, 50), pct(view, 99), pct(view, 100))
	t.Logf("  both                   %5d  %5d  %5d", pct(total, 50), pct(total, 99), pct(total, 100))
}
