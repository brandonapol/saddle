package tui

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/brandonapol/saddle/v2/internal/core"
	"github.com/brandonapol/saddle/v2/internal/store"
)

// reading runs a reader over c until the test ends and returns what it sends.
func reading(t *testing.T, c *counting, logPath func(int64) string) (*Reader, <-chan tea.Msg) {
	t.Helper()
	r := &Reader{src: c, logPath: logPath}
	ctx, cancel := context.WithCancel(context.Background())
	msgs := make(chan tea.Msg, 256)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := r.Run(ctx, func(m tea.Msg) { msgs <- m }); err != nil {
			t.Error(err)
		}
	}()
	t.Cleanup(func() { cancel(); <-done })
	return r, msgs
}

// next waits for the reader's next message of type T.
func next[T tea.Msg](t *testing.T, msgs <-chan tea.Msg) T {
	t.Helper()
	timeout := time.After(20 * time.Second)
	for {
		select {
		case m := <-msgs:
			if v, ok := m.(T); ok {
				return v
			}
		case <-timeout:
			var zero T
			t.Fatalf("the reader sent no %T", zero)
			return zero
		}
	}
}

func TestReaderSendsASnapshotAtOnceAndAfterEachChange(t *testing.T) {
	c := seed(t, 3)
	_, msgs := reading(t, c, nil)
	first := next[SnapshotMsg](t, msgs)
	if len(first.Tasks) != 3 || len(first.Rows) != 3 || first.Rows[1].Key != 2 {
		t.Fatalf("first snapshot: %d tasks, rows %+v; want t1..t3", len(first.Tasks), first.Rows)
	}

	write(t, c.Store, func(tx *store.Tx) error {
		_, _, err := tx.Transition(2, core.Event{Kind: core.SlotGranted})
		return err
	})
	second := next[SnapshotMsg](t, msgs)
	if second.Tasks[1].State != "working" || len(second.Snap.Events) != 1 {
		t.Fatalf("second snapshot: t2 is %s with %d new events; want working, 1", second.Tasks[1].State, len(second.Snap.Events))
	}
	for i := range first.Rows {
		if changed := first.Rows[i].Version != second.Rows[i].Version; changed != (i == 1) {
			t.Errorf("row %d: version changed = %v; only t2 changed", i, changed)
		}
	}
	if first.Tasks[1].State != "ready" {
		t.Error("the first snapshot changed after it was sent")
	}

	// Nothing changed: the reader must not read again.
	reads := c.reads.Load()
	time.Sleep(4 * Poll)
	if got := c.reads.Load(); got != reads {
		t.Errorf("%d snapshots read while nothing changed", got-reads)
	}
}

func TestReaderStartsAgainAfterAGap(t *testing.T) {
	c := seed(t, 2)
	_, msgs := reading(t, c, nil)
	next[SnapshotMsg](t, msgs)
	// More events than one snapshot returns: the reader can't have seen them all.
	write(t, c.Store, func(tx *store.Tx) error {
		for range store.MaxEvents + 1 {
			if err := tx.AddEvent(1, "noise", ""); err != nil {
				return err
			}
		}
		return nil
	})
	gap := next[SnapshotMsg](t, msgs)
	if !gap.Snap.Gap || len(gap.Tasks) != 2 {
		t.Fatalf("gap %v with %d tasks; want a gap that still holds the whole state", gap.Snap.Gap, len(gap.Tasks))
	}
	m := New(Config{Source: c})
	m.Update(gap)
	if m.S.Gaps != 1 {
		t.Errorf("State.Gaps = %d after a snapshot with a gap", m.S.Gaps)
	}

	write(t, c.Store, func(tx *store.Tx) error { return tx.AddEvent(1, "after", "") })
	after := next[SnapshotMsg](t, msgs)
	if after.Snap.Gap || len(after.Snap.Events) != 1 || after.Snap.Events[0].Kind != "after" {
		t.Fatalf("after the gap: gap %v, events %+v; want the cursor to have moved past it", after.Snap.Gap, after.Snap.Events)
	}
}

func TestReaderTailsTheFollowedLogBySize(t *testing.T) {
	c := seed(t, 2)
	dir := t.TempDir()
	logPath := NewestLog(dir)
	file := func(task, name string) string {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(dir, task), 0o700); err != nil {
			t.Fatal(err)
		}
		return filepath.Join(dir, task, name)
	}
	add := func(path, text string) {
		t.Helper()
		f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if _, err := f.WriteString(text); err != nil {
			t.Fatal(err)
		}
	}
	// lines gathers log messages for task until it has n lines.
	r, msgs := reading(t, c, logPath)
	lines := func(task int64, n int) (got []string, reset bool) {
		t.Helper()
		for len(got) < n {
			m := next[LogMsg](t, msgs)
			if m.Task != task {
				continue
			}
			if m.Reset {
				got, reset = nil, true
			}
			got = append(got, m.Lines...)
		}
		return got, reset
	}

	one := file("t1", "1.jsonl")
	add(one, "first\nsecond\nhalf a")
	r.Follow(1)
	if got, _ := lines(1, 2); strings.Join(got, "|") != "first|second" {
		t.Fatalf("got %q; want the two whole lines, and the half line held back", got)
	}
	add(one, " line\nthird\n")
	if got, _ := lines(1, 2); strings.Join(got, "|") != "half a line|third" {
		t.Fatalf("got %q; want the finished line and the next", got)
	}

	// Another task: its log from the start, after a reset.
	add(file("t2", "1.jsonl"), "other\n")
	r.Follow(2)
	if got, reset := lines(2, 1); !reset || got[0] != "other" {
		t.Fatalf("after following t2: %q, reset %v; want its log after a reset", got, reset)
	}

	// A file cut short is read again from its start.
	r.Follow(1)
	lines(1, 3)
	if err := os.WriteFile(one, []byte("again\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, reset := lines(1, 1); !reset || got[0] != "again" {
		t.Fatalf("after the log was cut short: %q, reset %v; want it read again", got, reset)
	}

	// A newer attempt's log is picked up without being asked.
	two := file("t1", "2.jsonl")
	add(two, "second attempt\n")
	if err := os.Chtimes(two, time.Now().Add(time.Hour), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got, _ := lines(1, 1); got[0] != "second attempt" {
		t.Fatalf("got %q; want the newer attempt's first line", got)
	}
	if c.writes.Load() != 0 {
		t.Error("the reader wrote to the store")
	}
}

func TestTailTakesOnlyTheEndOfALargeLog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "big.jsonl")
	line := strings.Repeat("x", 99) + "\n"
	if err := os.WriteFile(path, []byte(strings.Repeat(line, 3*logChunk/100)+"the end\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var tl tail
	msg, ok := tl.poll(1, func(int64) string { return path })
	if !ok || !msg.Reset || len(msg.Lines) > logChunk/100+1 || msg.Lines[len(msg.Lines)-1] != "the end" {
		t.Fatalf("first poll: ok %v, reset %v, %d lines; want at most a chunk, ending at the file's end", ok, msg.Reset, len(msg.Lines))
	}
	if len(msg.Lines[0]) != 99 {
		t.Errorf("the first line is %d bytes: a line cut in half was sent", len(msg.Lines[0]))
	}
	if _, ok := tl.poll(1, func(int64) string { return path }); ok {
		t.Error("a second poll of an unchanged file sent something")
	}
}
