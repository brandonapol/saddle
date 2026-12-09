package store

import (
	"context"
	"database/sql"

	"github.com/brandonapol/saddle/internal/core"
)

// Bounds on what one snapshot reads, whatever the database holds.
const (
	MaxLive   = 500  // live tasks
	MaxEnded  = 50   // most recent merged or closed tasks
	MaxOpen   = 200  // open questions, retries
	MaxEvents = 1000 // events after the cursor
)

// Snapshot is everything `status` and the TUI show, read in one
// transaction so it is consistent. It is a value: nothing in it changes
// after it is returned.
type Snapshot struct {
	At        int64        // when it was read, Unix milliseconds
	Live      []Task       // not merged or closed, oldest first
	Ended     []Task       // merged or closed, most recent first
	Closed    []Task       // closed and still with a worktree: not cleaned up yet, oldest first
	Questions []Question   // unanswered, oldest first
	PRs       []PR         // the live tasks' PRs, as the forge last described them
	Turns     []Turns      // the live tasks' attempts, counted
	Chat      []Message    // the orchestrator's inbox, newest first
	Usage     []core.Usage // the last UsageSpan, a minute of one provider each, newest first
	Settings  map[string]Setting
	Providers []Provider
	Needs     map[string][]string // a ticket's Needs, for each ticket that has any
	Retries   []Retry
	Running   []Attempt   // attempts with no outcome yet, oldest first
	Pending   []Pending   // the live tasks with undelivered messages
	Loops     []core.Loop // the active loops, oldest first
	Events    []Event     // after the cursor, oldest first
	// Cursor is the id to pass as since next time.
	Cursor int64
	// Gap is true when events after the cursor were not all returned,
	// because they were pruned or there were more than MaxEvents. The
	// reader must then treat everything it remembers as stale.
	Gap bool
}

// The snapshot's queries. Each must use an index: TestSnapshotQueriesUseIndexes
// runs EXPLAIN QUERY PLAN on every one.
var snapshotQueries = map[string]string{
	"live":      "SELECT " + taskCols + " FROM tasks WHERE state NOT IN ('merged','closed') ORDER BY id LIMIT ?",
	"ended":     "SELECT " + taskCols + " FROM tasks WHERE state IN ('merged','closed') ORDER BY since DESC LIMIT ?",
	"cleanup":   "SELECT " + taskCols + " FROM tasks WHERE state = 'closed' AND worktree <> '' ORDER BY id LIMIT ?",
	"questions": "SELECT id, task, body, options, asked, triage FROM questions WHERE answer IS NULL ORDER BY id LIMIT ?",
	"events":    "SELECT id, ts, task, kind, data FROM events WHERE id > ? ORDER BY id LIMIT ?",
	"oldest":    "SELECT COALESCE(MIN(id), 0), COALESCE(MAX(id), 0) FROM events",
	"pending":   pendingQuery,
	"inbox":     undeliveredQuery,
	"running":   runningQuery,
	"prs":       prsQuery,
	"turns":     turnsQuery,
	"chat":      chatQuery,
	"usage":     usageQuery,
}

// Snapshot reads the current state and the events after since. Pass 0 the
// first time: no events are returned then, only the cursor to start from.
func (s *Store) Snapshot(ctx context.Context, since int64) (Snapshot, error) {
	snap := Snapshot{At: s.nowMS(), Settings: map[string]Setting{}, Needs: map[string][]string{}}
	tx, err := s.r.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return snap, err
	}
	defer func() { _ = tx.Rollback() }()

	rows, err := tx.QueryContext(ctx, snapshotQueries["live"], MaxLive)
	if err != nil {
		return snap, err
	}
	if snap.Live, err = scanTasks(rows); err != nil {
		return snap, err
	}
	if rows, err = tx.QueryContext(ctx, snapshotQueries["ended"], MaxEnded); err != nil {
		return snap, err
	}
	if snap.Ended, err = scanTasks(rows); err != nil {
		return snap, err
	}
	if rows, err = tx.QueryContext(ctx, snapshotQueries["cleanup"], MaxOpen); err != nil {
		return snap, err
	}
	if snap.Closed, err = scanTasks(rows); err != nil {
		return snap, err
	}

	if rows, err = tx.QueryContext(ctx, snapshotQueries["questions"], MaxOpen); err != nil {
		return snap, err
	}
	for rows.Next() {
		var q Question
		var opts string
		if err := rows.Scan(&q.ID, &q.Task, &q.Body, &opts, &q.Asked, &q.Triage); err != nil {
			rows.Close()
			return snap, err
		}
		if q.Options, err = fromJSON[string](opts, "questions.options"); err != nil {
			rows.Close()
			return snap, err
		}
		snap.Questions = append(snap.Questions, q)
	}
	if err := closeRows(rows); err != nil {
		return snap, err
	}

	if err := snap.display(ctx, tx); err != nil {
		return snap, err
	}

	// settings, providers and retries are small by construction: one row
	// per key, provider or failing action.
	if rows, err = tx.QueryContext(ctx, "SELECT key, value, updated, updated_by FROM settings"); err != nil {
		return snap, err
	}
	for rows.Next() {
		var st Setting
		if err := rows.Scan(&st.Key, &st.Value, &st.Updated, &st.UpdatedBy); err != nil {
			rows.Close()
			return snap, err
		}
		snap.Settings[st.Key] = st
	}
	if err := closeRows(rows); err != nil {
		return snap, err
	}
	if rows, err = tx.QueryContext(ctx, "SELECT name, available, out_until, detail FROM providers ORDER BY name"); err != nil {
		return snap, err
	}
	for rows.Next() {
		var p Provider
		if err := rows.Scan(&p.Name, &p.Available, &p.OutUntil, &p.Detail); err != nil {
			rows.Close()
			return snap, err
		}
		snap.Providers = append(snap.Providers, p)
	}
	if err := closeRows(rows); err != nil {
		return snap, err
	}
	if rows, err = tx.QueryContext(ctx, "SELECT forge_id, needs FROM tickets WHERE needs <> '[]'"); err != nil {
		return snap, err
	}
	for rows.Next() {
		var id, needs string
		err := rows.Scan(&id, &needs)
		if err == nil {
			snap.Needs[id], err = fromJSON[string](needs, "tickets.needs")
		}
		if err != nil {
			rows.Close()
			return snap, err
		}
	}
	if err := closeRows(rows); err != nil {
		return snap, err
	}
	if rows, err = tx.QueryContext(ctx, "SELECT key, inputs_hash, attempts, next_at, last_error, since FROM retries ORDER BY key LIMIT ?", MaxOpen); err != nil {
		return snap, err
	}
	for rows.Next() {
		var r Retry
		if err := rows.Scan(&r.Key, &r.InputsHash, &r.Attempts, &r.NextAt, &r.LastError, &r.Since); err != nil {
			rows.Close()
			return snap, err
		}
		snap.Retries = append(snap.Retries, r)
	}
	if err := closeRows(rows); err != nil {
		return snap, err
	}

	if snap.Running, err = scanAttempts(tx.QueryContext(ctx, snapshotQueries["running"])); err != nil {
		return snap, err
	}

	if snap.Pending, err = scanPending(tx.QueryContext(ctx, snapshotQueries["inbox"], MaxLive)); err != nil {
		return snap, err
	}
	if snap.Loops, err = scanLoops(tx.QueryContext(ctx, loopsQuery, MaxOpen)); err != nil {
		return snap, err
	}

	var oldest, newest int64
	if err := tx.QueryRowContext(ctx, snapshotQueries["oldest"]).Scan(&oldest, &newest); err != nil {
		return snap, err
	}
	snap.Cursor = newest
	if since <= 0 {
		return snap, nil
	}
	if since > newest {
		// The cursor is from another database, or events were deleted.
		snap.Gap = true
		return snap, nil
	}
	// Events (since, oldest) were pruned before this reader saw them.
	if oldest > since+1 {
		snap.Gap = true
	}
	if rows, err = tx.QueryContext(ctx, snapshotQueries["events"], since, MaxEvents+1); err != nil {
		return snap, err
	}
	for rows.Next() {
		var e Event
		if err := rows.Scan(&e.ID, &e.TS, &e.Task, &e.Kind, &e.Data); err != nil {
			rows.Close()
			return snap, err
		}
		snap.Events = append(snap.Events, e)
	}
	if err := closeRows(rows); err != nil {
		return snap, err
	}
	if len(snap.Events) > MaxEvents {
		// More than one read's worth: hand back none and say so, rather
		// than a partial history the reader might take for complete.
		snap.Events, snap.Gap = nil, true
	}
	return snap, nil
}

func closeRows(rows *sql.Rows) error {
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	return rows.Close()
}

// ObservedRetries is the failing actions as core reads them.
func (s Snapshot) ObservedRetries() (out []core.ObservedRetry) {
	for _, r := range s.Retries {
		out = append(out, core.ObservedRetry{Key: r.Key, Hash: r.InputsHash, NextAt: r.NextAt, Attempts: r.Attempts, Since: r.Since, LastError: r.LastError})
	}
	return out
}

// NoTurn says when a live task is working with no turn running, and what
// fails for it: see core.NoTurn. A turn is an attempt with no outcome yet
// or a human attached. A snapshot cannot tell a wrapper that died from one
// that runs, so this says nothing for a task between its slot and its
// attempt unless an action is failing for it: that is the case it is for.
func (s Snapshot) NoTurn(t Task) string {
	has := s.Attached(t.ID)
	for _, a := range s.Running {
		has = has || a.Task == t.ID
	}
	if n := core.NoTurn(t.ID, core.State(t.State), t.Reason, has, s.ObservedRetries()); n != "no turn" {
		return n
	}
	return ""
}
