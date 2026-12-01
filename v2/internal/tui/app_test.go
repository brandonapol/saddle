package tui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/brandonapol/saddle/v2/internal/core"
	"github.com/brandonapol/saddle/v2/internal/store"
)

// counting is a Source that counts every call into the store. Snapshot
// waits for hold to close when hold is set.
type counting struct {
	*store.Store
	reads, watches, writes atomic.Int64
	hold                   chan struct{}
}

func (c *counting) Watch(ctx context.Context, every time.Duration) (<-chan struct{}, error) {
	c.watches.Add(1)
	return c.Store.Watch(ctx, every)
}

func (c *counting) Snapshot(ctx context.Context, since int64) (store.Snapshot, error) {
	if c.hold != nil {
		select {
		case <-c.hold:
		case <-ctx.Done():
			return store.Snapshot{}, ctx.Err()
		}
	}
	c.reads.Add(1)
	return c.Store.Snapshot(ctx, since)
}

func (c *counting) Tx(ctx context.Context, fn func(*store.Tx) error) error {
	c.writes.Add(1)
	return c.Store.Tx(ctx, fn)
}

func (c *counting) calls() int64 { return c.reads.Load() + c.watches.Load() + c.writes.Load() }

// seed opens a store in a temporary directory holding n worker tasks.
func seed(t testing.TB, n int) *counting {
	t.Helper()
	s, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	write(t, s, func(tx *store.Tx) error {
		for i := 1; i <= n; i++ {
			if _, err := tx.CreateTask(store.Task{Title: fmt.Sprintf("task number %d", i)}); err != nil {
				return err
			}
		}
		return nil
	})
	return &counting{Store: s}
}

func write(t testing.TB, s *store.Store, fn func(*store.Tx) error) {
	t.Helper()
	if err := s.Tx(context.Background(), fn); err != nil {
		t.Fatal(err)
	}
}

// snapshot reads the store directly, past the counters, as the reader would.
func snapshot(t testing.TB, c *counting) SnapshotMsg {
	t.Helper()
	snap, err := c.Store.Snapshot(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	return NewSnapshotMsg(snap)
}

// started is a model with the two default panes, sized and holding a first
// snapshot, with that first frame already drawn.
func started(t testing.TB, c *counting, width, height int) (*Model, *TaskPane) {
	t.Helper()
	tasks := &TaskPane{}
	m := New(Config{Source: c, Panes: []Pane{tasks, LogPane{}}})
	m.Update(tea.WindowSizeMsg{Width: width, Height: height})
	m.Update(snapshot(t, c))
	m.View()
	return m, tasks
}

func key(s string) tea.KeyPressMsg {
	switch s {
	case "down":
		return tea.KeyPressMsg{Code: tea.KeyDown}
	case "tab":
		return tea.KeyPressMsg{Code: tea.KeyTab}
	case "enter":
		return tea.KeyPressMsg{Code: tea.KeyEnter}
	case "backspace":
		return tea.KeyPressMsg{Code: tea.KeyBackspace}
	}
	return tea.KeyPressMsg{Code: []rune(s)[0], Text: s}
}

func TestWideShowsBothPanesAndNarrowShowsOne(t *testing.T) {
	m, _ := started(t, seed(t, 3), 120, 30)
	m.Update(LogMsg{Task: 1, Lines: []string{"a line of log"}})
	wide := m.View().Content
	if !strings.Contains(wide, "task number 2") || !strings.Contains(wide, "a line of log") {
		t.Fatalf("at 120 columns the frame should show the tasks and the log:\n%s", wide)
	}
	if n := strings.Count(wide, "\n") + 1; n != 30 {
		t.Errorf("the frame has %d lines, want the terminal's 30", n)
	}

	m.Update(tea.WindowSizeMsg{Width: 79, Height: 30})
	narrow := m.View().Content
	if !strings.Contains(narrow, "task number 2") || strings.Contains(narrow, "a line of log") {
		t.Fatalf("at 79 columns only the focused pane, the tasks, should show:\n%s", narrow)
	}
	m.Update(key("tab"))
	narrow = m.View().Content
	if strings.Contains(narrow, "task number 2") || !strings.Contains(narrow, "a line of log") {
		t.Fatalf("after tab only the log should show:\n%s", narrow)
	}
}

func TestSelectionStaysOnItsTaskWhenTheSnapshotChanges(t *testing.T) {
	c := seed(t, 5)
	m, _ := started(t, c, 120, 30)
	m.Update(key("down"))
	m.Update(key("down")) // t3
	write(t, c.Store, func(tx *store.Tx) error {
		for _, id := range []int64{1, 2} {
			if _, _, err := tx.Transition(id, core.Event{Kind: core.Kill}); err != nil {
				return err
			}
		}
		return nil
	})
	m.Update(snapshot(t, c)) // t1 and t2 are now ended, so they sort after the live ones
	if got, _ := m.S.Task(); got.ID != 3 {
		t.Fatalf("selection moved to t%d; want it to stay on t3", got.ID)
	}
	if m.S.Seq != 2 {
		t.Errorf("Seq = %d after two snapshots", m.S.Seq)
	}
}

func TestAClickSelectsARowAndFocusesItsPane(t *testing.T) {
	m, _ := started(t, seed(t, 5), 120, 30)
	m.Update(key("tab"))
	// Row 0 of a pane's body is screen line 2, under the header and titles.
	m.Update(tea.MouseClickMsg{X: 4, Y: 2 + 3, Button: tea.MouseLeft})
	if got, _ := m.S.Task(); got.ID != 4 || m.S.Focus != 0 {
		t.Fatalf("after a click on the fourth row: selected t%d, focus %d; want t4, 0", got.ID, m.S.Focus)
	}
	m.Update(tea.MouseWheelMsg{X: 100, Y: 10, Button: tea.MouseWheelUp})
	if m.S.Focus != 0 {
		t.Error("a wheel turn over the log moved the focus")
	}
}

func TestTypingAMessageQueuesOneWriteAndTheWriterDoesIt(t *testing.T) {
	c := seed(t, 2)
	m, _ := started(t, c, 120, 30)
	before := c.calls()
	for _, k := range []string{"m", "q", "x", "backspace", " ", "h", "i", "enter"} {
		if _, cmd := m.Update(key(k)); cmd != nil {
			t.Fatalf("key %q returned a command: q must not quit while typing", k)
		}
	}
	if c.calls() != before {
		t.Fatal("typing reached the store from the update loop")
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	results := make(chan tea.Msg, 4)
	go writeLoop(ctx, Config{Source: c}, m.writes, func(msg tea.Msg) { results <- msg })
	res := (<-results).(ResultMsg)
	if res.Err != nil || res.Action != (Action{Do: Message, Task: 1, Text: "q hi"}) {
		t.Fatalf("result %+v; want message t1 %q done", res, "q hi")
	}
	write(t, c.Store, func(tx *store.Tx) error {
		msgs, err := tx.Pending(1)
		if err == nil && (len(msgs) != 1 || msgs[0].Body != "q hi" || msgs[0].Sender != "owner") {
			err = fmt.Errorf("inbox of t1 holds %+v", msgs)
		}
		return err
	})
	m.Update(res)
	if !strings.Contains(m.View().Content, "message t1: done") {
		t.Error("the result is not shown in the frame")
	}
}

func TestTheWriterDoesEveryKindOfAction(t *testing.T) {
	c := seed(t, 3)
	var question int64
	write(t, c.Store, func(tx *store.Tx) error {
		for _, e := range []core.Kind{core.SlotGranted, core.Asked} {
			if _, _, err := tx.Transition(2, core.Event{Kind: e}); err != nil {
				return err
			}
		}
		var err error
		question, err = tx.Ask(2, "which?", nil)
		return err
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	in, results := make(chan Action, 8), make(chan tea.Msg, 8)
	go writeLoop(ctx, Config{Source: c}, in, func(msg tea.Msg) { results <- msg })
	do := func(a Action) error {
		in <- a
		return (<-results).(ResultMsg).Err
	}
	for _, a := range []Action{
		{Do: Answer, Task: 2, Question: question, Text: "the first"},
		{Do: Command, Task: 1, Event: core.Kill},
		{Do: Mode, Key: "autopilot", Text: "on"},
	} {
		if err := do(a); err != nil {
			t.Fatalf("%s: %v", a, err)
		}
	}
	if err := do(Action{Do: Message, Task: 1, Text: "too late"}); err == nil {
		t.Error("a message to a closed task should fail, and the result should say so")
	}
	snap := snapshot(t, c).Snap
	state := map[int64]string{}
	for _, task := range append(snap.Live, snap.Ended...) {
		state[task.ID] = task.State + ":" + task.Reason
	}
	if state[1] != "closed:killed" || state[2] != "working:message" {
		t.Errorf("states %v; want t1 closed:killed and t2 working:message", state)
	}
	if len(snap.Questions) != 0 || snap.Settings["autopilot"].Value != "on" {
		t.Errorf("open questions %d, autopilot %q; want 0 and on", len(snap.Questions), snap.Settings["autopilot"].Value)
	}
}

func TestAFailedReadIsShownAndKeepsTheLastSnapshot(t *testing.T) {
	m, _ := started(t, seed(t, 2), 120, 30)
	m.Update(SnapshotMsg{Err: errors.New("disk on fire")})
	frame := m.View().Content
	if !strings.Contains(frame, "disk on fire") || !strings.Contains(frame, "task number 2") {
		t.Fatalf("frame should show the error and the tasks it had:\n%s", frame)
	}
}

// buffer is an io.Writer two goroutines can use.
type buffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *buffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *buffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

func TestTraceWritesOneLinePerFrame(t *testing.T) {
	var out buffer
	c := seed(t, 2)
	m := New(Config{Source: c, Trace: &out})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { m.trace.run(ctx, &out); close(done) }()
	m.Update(snapshot(t, c))
	m.Update(key("down"))
	m.View()
	m.View()
	cancel()
	<-done
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 3 || lines[0] != "frame\tunix_ms\tmessages\tupdate_us\tview_us" {
		t.Fatalf("trace:\n%s\nwant a header and two frames", out.String())
	}
	var n, at, msgs, update, view int
	if _, err := fmt.Sscan(lines[1], &n, &at, &msgs, &update, &view); err != nil || n != 1 || msgs != 2 {
		t.Errorf("first frame line %q: frame %d took in %d messages (err %v); want frame 1, 2 messages", lines[1], n, msgs, err)
	}
}

// TestTheWriterRunsToolsAndSaysWhatIsNotAvailable: a write that has a tool
// runs it, as the command line would; slots, which has none, is a row
// written here; attach and open say they wait on another ticket.
func TestTheWriterRunsToolsAndSaysWhatIsNotAvailable(t *testing.T) {
	c := seed(t, 1)
	var ran []string
	cfg := Config{Source: c, Tool: func(_ context.Context, name string, args map[string]any) (string, error) {
		ran = append(ran, fmt.Sprint(name, " ", args))
		return name + " ran", nil
	}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	in, results := make(chan Action, 8), make(chan tea.Msg, 8)
	go writeLoop(ctx, cfg, in, func(msg tea.Msg) { results <- msg })
	for _, k := range []struct {
		a    Action
		want string
	}{
		{Action{Do: Message, Task: 1, Text: "hi", Interrupt: true}, "message ran"},
		{Action{Do: Answer, Task: 1, Question: 7, Text: "yes"}, "answer ran"},
		{Action{Do: Command, Task: 1, Event: core.Hold}, "hold ran"},
		{Action{Do: Mode, Key: "pause", Text: "on"}, "mode ran"},
		{Action{Do: Mode, Key: store.Workers, Text: "5"}, "workers = 5: done"},
		{Action{Do: Attach, Task: 1}, "attach is not available yet"},
		{Action{Do: OpenPR, Task: 1, Question: 12}, "opening a PR in the browser is not available yet"},
	} {
		in <- k.a
		if got := (<-results).(ResultMsg).String(); got != k.want {
			t.Errorf("%s: the result reads %q; want %q", k.a, got, k.want)
		}
	}
	want := []string{"message map[body:hi interrupt:true task:t1]", "answer map[answer:yes question:7]", "hold map[task:t1]", "mode map[name:pause value:on]"}
	if fmt.Sprint(ran) != fmt.Sprint(want) {
		t.Errorf("the tools ran as %q; want %q", ran, want)
	}
	if v := snapshot(t, c).Snap.Settings[store.Workers]; v.Value != "5" || v.UpdatedBy != "owner" {
		t.Errorf("the slots setting is %+v", v)
	}
	attached := make(chan int64, 1)
	cfg.Attach = func(_ context.Context, task int64) error { attached <- task; return nil }
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	in2 := make(chan Action, 1)
	go writeLoop(ctx2, cfg, in2, func(msg tea.Msg) { results <- msg })
	in2 <- Action{Do: Attach, Task: 1}
	if r := (<-results).(ResultMsg); r.Err != nil || <-attached != 1 {
		t.Errorf("attach with a function: %+v", r)
	}
}

// TestTheReaderMakesLogsReadableFollowsASecondLogAndSendsTheClock: what
// the views need of the reader beyond the foundation.
func TestTheReaderMakesLogsReadableFollowsASecondLogAndSendsTheClock(t *testing.T) {
	c := seed(t, 2)
	dir := t.TempDir()
	for task, text := range map[int]string{1: "selected\nskip me\n", 2: "second\n"} {
		path := filepath.Join(dir, fmt.Sprintf("t%d", task))
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(path, "1.jsonl"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	m := New(Config{Source: c, LogPath: NewestLog(dir), Readable: func(raw string) []string {
		if raw == "skip me" {
			return nil
		}
		return []string{"read: " + raw}
	}})
	m.reader.Follow(1)
	m.S.Also(2)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	got := make(chan tea.Msg, 64)
	go func() { _ = m.reader.Run(ctx, func(msg tea.Msg) { got <- msg }) }()
	seen := map[string]bool{}
	for !seen["1 [read: selected]"] || !seen["2 [read: second]"] || !seen["clock"] {
		select {
		case <-ctx.Done():
			t.Fatalf("the reader sent only %v", seen)
		case msg := <-got:
			switch msg := msg.(type) {
			case LogMsg:
				seen[fmt.Sprint(msg.Task, " ", msg.Lines)] = true
			case ClockMsg:
				seen["clock"] = msg.At > 0
			}
		}
	}
}
