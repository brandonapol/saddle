package tui

import (
	"bytes"
	"context"
	"fmt"
	"hash/fnv"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/brandonapol/saddle/v2/internal/store"
	"github.com/brandonapol/saddle/v2/internal/tui/render"
)

// Poll is how often the reader looks for a change in the database and in
// the followed log.
const Poll = 50 * time.Millisecond

const (
	logChunk  = 1 << 20 // the most one poll reads, and the most of an existing log's end a first read takes
	logRepath = 20      // polls between looks for a newer attempt's log
)

// Source is the database as the TUI uses it. *store.Store is one. Only the
// reader and the writer goroutines call it: a test fails if anything the
// update loop can reach does.
type Source interface {
	Watch(ctx context.Context, every time.Duration) (<-chan struct{}, error)
	Snapshot(ctx context.Context, since int64) (store.Snapshot, error)
	Tx(ctx context.Context, fn func(*store.Tx) error) error
}

// SnapshotMsg carries one snapshot to the update loop. Nothing in it
// changes after it is sent.
type SnapshotMsg struct {
	Snap  store.Snapshot
	Tasks []store.Task // Snap.Live, then Snap.Ended
	Rows  []render.Row // one per task: its id and a hash of everything in it
	Err   error        // the read failed; the rest is empty
}

// NewSnapshotMsg wraps a snapshot, working out the rows off the update loop.
func NewSnapshotMsg(snap store.Snapshot) SnapshotMsg {
	m := SnapshotMsg{Snap: snap, Tasks: make([]store.Task, 0, len(snap.Live)+len(snap.Ended))}
	m.Tasks = append(append(m.Tasks, snap.Live...), snap.Ended...)
	m.Rows = make([]render.Row, len(m.Tasks))
	for i, t := range m.Tasks {
		h := fnv.New64a()
		fmt.Fprintf(h, "%+v", t)
		m.Rows[i] = render.Row{Key: t.ID, Version: h.Sum64()}
	}
	return m
}

// LogMsg carries lines appended to the followed task's log.
type LogMsg struct {
	Task  int64
	Lines []string
	Reset bool // forget the lines held: the log is being read again from its start
}

// Reader is the one goroutine that reads for the TUI.
type Reader struct {
	src      Source
	logPath  func(task int64) string
	readable func(raw string) []string
	follow   atomic.Int64
	also     atomic.Int64 // a second log to follow: the orchestrator's
}

// ClockMsg is the time, once a second, so that ages drawn from a snapshot
// that has not changed still grow.
type ClockMsg struct{ At int64 }

// shown is a LogMsg with its lines made readable.
func (r *Reader) shown(msg LogMsg) LogMsg {
	if r.readable != nil {
		raw := msg.Lines
		msg.Lines = make([]string, 0, len(raw))
		for _, line := range raw {
			msg.Lines = append(msg.Lines, r.readable(line)...)
		}
	}
	return msg
}

// Follow says whose log to tail. The update loop calls it: it only stores
// the id, and the reader picks it up on its next poll.
func (r *Reader) Follow(task int64) { r.follow.Store(task) }

// Run reads until ctx ends: a snapshot at once and after every change, and
// the followed log's new lines every poll. send must be safe to call from
// this goroutine (tea.Program.Send is).
func (r *Reader) Run(ctx context.Context, send func(tea.Msg)) error {
	changes, err := r.src.Watch(ctx, Poll)
	if err != nil {
		return err
	}
	var cursor int64
	var log, also tail
	polls := 0
	read := func() {
		snap, err := r.src.Snapshot(ctx, cursor)
		if err != nil {
			if ctx.Err() == nil {
				send(SnapshotMsg{Err: err})
			}
			return
		}
		// A snapshot always holds the whole current state, so after a gap
		// the cursor restarts from it and the log is read again.
		cursor = snap.Cursor
		if snap.Gap {
			log, also = tail{}, tail{}
		}
		send(NewSnapshotMsg(snap))
	}
	read()
	tick := time.NewTicker(Poll)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case _, ok := <-changes:
			if !ok {
				return nil
			}
			read()
		case <-tick.C:
			if msg, ok := log.poll(r.follow.Load(), r.logPath); ok {
				send(r.shown(msg))
			}
			if task := r.also.Load(); task != 0 && task != r.follow.Load() {
				if msg, ok := also.poll(task, r.logPath); ok {
					send(r.shown(msg))
				}
			}
			if polls++; polls%int(time.Second/Poll) == 0 {
				send(ClockMsg{At: time.Now().UnixMilli()})
			}
		}
	}
}

// tail follows one task's log by its size.
type tail struct {
	task  int64
	path  string
	off   int64
	polls int
	skip  bool // started inside the file: drop the first, cut, line
}

func (t *tail) poll(task int64, pathOf func(int64) string) (LogMsg, bool) {
	msg := LogMsg{Task: task}
	if task != t.task || t.polls == 0 {
		*t = tail{task: task, polls: 1}
		msg.Reset = true
	}
	if task == 0 || pathOf == nil {
		return msg, false
	}
	if t.path == "" || t.polls%logRepath == 0 {
		if p := pathOf(task); p != t.path { // a newer attempt: carry on into its log
			t.path, t.off, t.skip = p, 0, false
		}
	}
	t.polls++
	fi, err := os.Stat(t.path)
	if err != nil {
		return msg, msg.Reset
	}
	size := fi.Size()
	if size < t.off { // cut short or replaced
		t.off, t.skip, msg.Reset = 0, false, true
	}
	if t.off == 0 && size > logChunk {
		t.off, t.skip = size-logChunk, true
	}
	if size == t.off {
		return msg, msg.Reset
	}
	f, err := os.Open(t.path)
	if err != nil {
		return msg, msg.Reset
	}
	defer f.Close()
	buf := make([]byte, min(size-t.off, logChunk))
	n, _ := f.ReadAt(buf, t.off)
	end := bytes.LastIndexByte(buf[:n], '\n')
	if end < 0 {
		if n < logChunk {
			return msg, msg.Reset // half a line: wait for the rest
		}
		end = n // a line longer than a chunk is cut here
	}
	t.off += int64(min(end+1, n))
	msg.Lines = strings.Split(string(buf[:end]), "\n")
	if t.skip {
		msg.Lines, t.skip = msg.Lines[1:], false
	}
	return msg, true
}

// NewestLog returns a Config.LogPath for attempt logs kept as
// dir/t<task>/<attempt>.jsonl: the task's most recently written one.
func NewestLog(dir string) func(task int64) string {
	return func(task int64) string {
		paths, _ := filepath.Glob(filepath.Join(dir, fmt.Sprintf("t%d", task), "*.jsonl"))
		newest, at := "", time.Time{}
		for _, p := range paths {
			if fi, err := os.Stat(p); err == nil && fi.ModTime().After(at) {
				newest, at = p, fi.ModTime()
			}
		}
		return newest
	}
}
