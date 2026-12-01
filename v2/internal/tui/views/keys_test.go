package views

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/brandonapol/saddle/v2/internal/core"
	"github.com/brandonapol/saddle/v2/internal/store"
	"github.com/brandonapol/saddle/v2/internal/tui"
)

// press types keys at the screen and returns the writes it asked for.
func press(m *tui.Model, scr *Screen, keys ...string) (acts []tui.Action) {
	for _, k := range keys {
		_, a := scr.Update(m.S, key(k))
		acts = append(acts, a...)
	}
	return acts
}

func TestKeysAskForTheRightWrites(t *testing.T) {
	for _, c := range []struct {
		name string
		keys []string
		want []tui.Action
	}{
		{"message the selected task", []string{"m", "h", "i", "enter"}, []tui.Action{{Do: tui.Message, Task: 14, Text: "hi"}}},
		{"an empty message is not sent", []string{"m", "enter"}, nil},
		{"esc closes the box", []string{"m", "h", "esc", "enter"}, []tui.Action{{Do: tui.Attach, Task: 14}}},
		{"interrupt and message", []string{"j", "M", "x", "enter"}, []tui.Action{{Do: tui.Message, Task: 15, Text: "x", Interrupt: true}}},
		{"kill asks first", []string{"x", "n"}, nil},
		{"kill after y", []string{"x", "y"}, []tui.Action{{Do: tui.Command, Task: 14, Event: core.Kill}}},
		{"retry and hold", []string{"r", "h"}, []tui.Action{{Do: tui.Command, Task: 14, Event: core.Retry}, {Do: tui.Command, Task: 14, Event: core.Hold}}},
		{"enter attaches", []string{"k", "j", "j", "enter"}, []tui.Action{{Do: tui.Attach, Task: 17}}},
		{"o opens the PR", []string{"o", "j", "o"}, []tui.Action{{Do: tui.OpenPR, Task: 15, Question: 1002}}},
		{"modes turn the other way", []string{"a", "i", "g", "p"}, []tui.Action{{Do: tui.Mode, Key: "autopilot", Text: "off"},
			{Do: tui.Mode, Key: "infinite", Text: "on"}, {Do: tui.Mode, Key: "automerge", Text: "off"}, {Do: tui.Mode, Key: "pause", Text: "on"}}},
		{"slots", []string{"+", "-"}, []tui.Action{{Do: tui.Mode, Key: store.Workers, Text: "5"}, {Do: tui.Mode, Key: store.Workers, Text: "3"}}},
		{"an option answers a question", []string{"3", "2", "enter"}, []tui.Action{{Do: tui.Answer, Task: 16, Question: 7, Text: "No, pass it with -c flags only"}}},
		{"a typed answer", []string{"3", "e", "o", "k", "enter"}, []tui.Action{{Do: tui.Answer, Task: 16, Question: 7, Text: "ok"}}},
		{"a review card is its task", []string{"3", "j", "o", "enter"}, []tui.Action{{Do: tui.OpenPR, Task: 13, Question: 1001}, {Do: tui.Attach, Task: 13}}},
		{"the chat sends to the orchestrator and stays open", []string{"tab", "g", "o", "enter", "q", "enter"},
			[]tui.Action{{Do: tui.Message, Task: 1, Text: "go"}, {Do: tui.Message, Task: 1, Text: "q"}}},
		{"tab leaves the chat", []string{"4", "tab", "r"}, []tui.Action{{Do: tui.Command, Task: 14, Event: core.Retry}}},
	} {
		m, scr := app(t, tui.Plain(), 120, 36)
		if got := press(m, scr, c.keys...); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: keys %q asked for %+v; want %+v", c.name, c.keys, got, c.want)
		}
	}
	m, scr := app(t, tui.Plain(), 120, 36)
	press(m, scr, "x")
	if frame := ansi.Strip(m.View().Content); !strings.Contains(frame, "kill t14 and close its PR? y kills it") {
		t.Errorf("x did not ask before killing:\n%s", frame)
	}
	press(m, scr, "o")
	if press(m, scr, "o"); !strings.Contains(ansi.Strip(m.View().Content), "t14 has no PR yet") {
		t.Error("o on a task with no PR should say so")
	}
	if used, _ := scr.Update(m.S, key("ctrl+c")); used {
		t.Error("ctrl+c is the update loop's: it quits whatever box is open")
	}
}

func TestAttachSaysItIsNotAvailableYet(t *testing.T) {
	m, scr := app(t, tui.Plain(), 120, 36)
	acts := press(m, scr, "enter")
	// The writer answers an Attach with no attach function like this.
	m.Update(tui.ResultMsg{Action: acts[0], Err: tui.Unavailable("attach is not available yet")})
	lines := strings.Split(ansi.Strip(m.View().Content), "\n")
	if got := strings.TrimSpace(lines[len(lines)-1]); got != "attach is not available yet" {
		t.Errorf("the status line reads %q", got)
	}
}

func TestMouseSelectsScrollsAndSwitchesViews(t *testing.T) {
	m, scr := app(t, tui.Plain(), 120, 36)
	click := func(x, y int) { m.Update(tea.MouseClickMsg{X: x, Y: y, Button: tea.MouseLeft}) }
	click(3, 5) // the board's fourth row: header, t14, t15, t17
	if sel, _ := m.S.Task(); sel.ID != 17 {
		t.Errorf("a click on t17's row selected t%d", sel.ID)
	}
	m.Update(tea.MouseWheelMsg{X: 3, Y: 5, Button: tea.MouseWheelUp})
	if sel, _ := m.S.Task(); sel.ID != 15 {
		t.Errorf("the wheel moved the selection to t%d; want t15", sel.ID)
	}
	header := strings.Split(ansi.Strip(m.View().Content), "\n")[0]
	click(len([]rune(header[:strings.Index(header, "2 detail")])), 0)
	if scr.view != viewDetail || !strings.Contains(ansi.Strip(m.View().Content), "t15 · claude driver") {
		t.Errorf("a click on the header's detail tab left view %d", scr.view)
	}
	click(len([]rune(header[:strings.Index(header, "3 needs")])), 0)
	m.View()
	click(10, 16) // the review card, under the question's
	if sel, _ := m.S.Task(); scr.view != viewNeeds || sel.ID != 13 {
		t.Errorf("a click on the review card selected t%d in view %d", sel.ID, scr.view)
	}
	click(len([]rune(header[:strings.Index(header, "1 board")])), 0)
	m.View()
	click(90, 10)
	if scr.box != boxChat {
		t.Error("a click on the chat should put the keys in its box")
	}
	press(m, scr, "esc", "space")
	click(3, 20) // the merged header, now open
	if scr.expanded {
		t.Error("a click on the merged header should close the ended tasks again")
	}
}

func TestLogLinesAreReadableAndOneLinePerToolCall(t *testing.T) {
	readable := Readable(time.UTC)
	var got []string
	for _, raw := range workerLog {
		got = append(got, readable(raw)...)
	}
	text := strings.ReplaceAll(strings.Join(got, "\n"), sep, "|")
	for _, want := range []string{"rule|", "|turn ended · ok · finish(done)", "|turn started · 16:42", "text|", "tool|", "|read|v2/internal/driver/claude/parse.go",
		"|run|make -C v2 check", "|finish|done"} {
		if !strings.Contains(text, want) {
			t.Errorf("the readable log lacks %q:\n%s", want, text)
		}
	}
	if len(got) != 8 { // 2 rules, 2 texts, 4 tools and no line for session, usage or bare output
		t.Errorf("%d readable lines from %d log lines; want 8:\n%s", len(got), len(workerLog), text)
	}
	if n := readable("not json at all"); len(n) != 1 || !strings.HasPrefix(n[0], "note") {
		t.Errorf("a line that is not JSON should show as it is: %q", n)
	}
	m, _ := app(t, tui.Plain(), 120, 36, "j", "2")
	frame := ansi.Strip(m.View().Content)
	for _, want := range []string{"▸ read v2/internal/driver/claude/parse.go", "▸ run make -C v2 check", "following ▼", "✕ lint ✓ test ✓ build", "fixes    1 of 2"} {
		if !strings.Contains(frame, want) {
			t.Errorf("the detail view lacks %q", want)
		}
	}
	more := make([]string, 100)
	for i := range more {
		more[i] = "text" + sep + "0" + sep + fmt.Sprintf("and line %d", i)
	}
	m.Update(tui.LogMsg{Task: 15, Lines: more})
	m.Update(key("["))
	if frame := ansi.Strip(m.View().Content); !strings.Contains(frame, "scrolled back") || !strings.Contains(frame, "turn started · 16:42") {
		t.Errorf("[ should scroll back to the turn's start:\n%s", frame)
	}
	m.Update(key("G"))
	if !m.S.Log.Following() {
		t.Error("G should follow the tail again")
	}
}

// counting is a Source the update loop must never call.
type counting struct{ calls atomic.Int64 }

func (c *counting) Watch(context.Context, time.Duration) (<-chan struct{}, error) {
	c.calls.Add(1)
	return nil, nil
}

func (c *counting) Snapshot(context.Context, int64) (store.Snapshot, error) {
	c.calls.Add(1)
	return store.Snapshot{}, nil
}

func (c *counting) Tx(context.Context, func(*store.Tx) error) error {
	c.calls.Add(1)
	return nil
}

func fifty() store.Snapshot {
	snap := store.Snapshot{At: at}
	for id := int64(1); id <= 50; id++ {
		snap.Live = append(snap.Live, store.Task{ID: id, Title: fmt.Sprintf("task number %d", id), Role: "worker", State: "working", Reason: "new", Since: ago(id)})
	}
	return snap
}

// The foundation's render budgets, held by the real views. A terminal of
// 120 by 45 gives the board 38 rows: the body less the line about the
// selected task.
func TestBudgetsHoldWithTheRealViews(t *testing.T) {
	src, scr := &counting{}, New(testConfig(tui.NewTheme(tui.Dark)))
	m := tui.New(tui.Config{Source: src, Screen: scr})
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 45})
	snap := fifty()
	m.Update(tui.NewSnapshotMsg(snap))
	m.View()
	if scr.List.Renders != 38 {
		t.Fatalf("the first frame drew %d rows; want only the 38 on screen, of 51", scr.List.Renders)
	}
	frames, rows := m.Frames, scr.List.Renders
	_, cmd := m.Update(key("down"))
	m.View()
	if cmd != nil || m.Frames-frames != 1 {
		t.Errorf("moving the selection: a command %v and %d frames; want none and 1", cmd != nil, m.Frames-frames)
	}
	if got := scr.List.Renders - rows; got != 2 {
		t.Errorf("moving the selection drew %d rows; want 2, the row left and the row entered", got)
	}
	change := func(id int) int {
		snap.Live = append([]store.Task(nil), snap.Live...)
		snap.Live[id-1].Reason = "message"
		rows := scr.List.Renders
		m.Update(tui.NewSnapshotMsg(snap))
		m.View()
		return scr.List.Renders - rows
	}
	if got := change(7); got != 1 {
		t.Errorf("one task on screen changed and %d rows were drawn; want 1", got)
	}
	if got := change(48); got != 0 {
		t.Errorf("a task off screen changed and %d rows were drawn; want 0", got)
	}

	m.Update(key("2"))
	batch := make([]string, 50)
	for n := 0; n < 10_000; {
		for i := range batch {
			n++
			batch[i] = "text" + sep + "0" + sep + fmt.Sprintf("line %d of the log", n)
		}
		m.Update(tui.LogMsg{Task: 2, Lines: append([]string(nil), batch...)})
	}
	if m.S.Log.Renders != 0 {
		t.Fatalf("appending drew %d log lines; want 0 until a frame is drawn", m.S.Log.Renders)
	}
	frame := ansi.Strip(m.View().Content)
	if got := m.S.Log.Renders; got < 20 || got > 40 || !strings.Contains(frame, "line 10000 of the log") {
		t.Errorf("10,000 lines appended and %d drawn; want the 30 or so on screen", got)
	}
	drawn := m.S.Log.Renders
	m.Update(tui.LogMsg{Task: 2, Lines: []string{"text" + sep + "0" + sep + "one more"}})
	m.View()
	if got := m.S.Log.Renders - drawn; got != 1 {
		t.Errorf("one more line and %d drawn; want 1", got)
	}
	if n := src.calls.Load(); n != 0 {
		t.Errorf("the update loop called the store %d times; want 0", n)
	}
}

// TestSlotsAreTheSettingTheSchedulerReads: the strip shows store.Workers,
// or config's [limits] workers when it is unset or zero, and + counts on
// from what it shows.
func TestSlotsAreTheSettingTheSchedulerReads(t *testing.T) {
	for value, want := range map[string]string{"": "slots 3/4", "0": "slots 3/4", "7": "slots 3/7"} {
		scr := New(testConfig(tui.Plain()))
		m := tui.New(tui.Config{Screen: scr})
		snap := canvas()
		if value != "" {
			snap.Settings[store.Workers] = store.Setting{Key: store.Workers, Value: value}
		}
		m.Update(tea.WindowSizeMsg{Width: 120, Height: 36})
		m.Update(tui.NewSnapshotMsg(snap))
		if frame := ansi.Strip(m.View().Content); !strings.Contains(frame, want) {
			t.Errorf("with the setting %q the strip lacks %q", value, want)
		}
		next := map[string]string{"": "5", "0": "5", "7": "8"}[value]
		if got := press(m, scr, "+"); len(got) != 1 || got[0] != (tui.Action{Do: tui.Mode, Key: store.Workers, Text: next}) {
			t.Errorf("with the setting %q, + asked for %+v; want %s = %s", value, got, store.Workers, next)
		}
	}
}
