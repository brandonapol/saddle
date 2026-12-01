package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/brandonapol/saddle/v2/internal/core"
)

// What a snapshot reads only to show it. Nothing decides anything from it.
const (
	MaxChat   = 100            // the orchestrator's most recent inbox rows
	MaxUsage  = 5000           // usage rows: a minute of one provider each
	UsageSpan = 24 * time.Hour // how far back a snapshot's usage goes
)

// Check is one check on a PR's head. State is "pass", "fail" or "pending".
type Check struct {
	Name  string `json:"name"`
	State string `json:"state"`
}

// PR is one row of prs: what the forge last said of a task's PR, kept for
// display. Decisions read the forge again.
type PR struct {
	Task, Number   int64
	HeadSHA, State string
	Checks         []Check
	Mergeable      string
	Review         string // "", "required", "approved" or "changes_requested"
	Observed       int64
}

// Turns counts a task's attempts and the tokens they used.
type Turns struct {
	Task   int64
	Count  int
	Tokens int64
}

// PutPR records what the forge said of a task's PR.
func (t *Tx) PutPR(p PR) error {
	_, err := t.tx.Exec(`INSERT OR REPLACE INTO prs(task, number, head_sha, state, checks, mergeable, review, observed)
		VALUES(?,?,?,?,?,?,?,?)`, p.Task, p.Number, p.HeadSHA, p.State, toJSON(p.Checks), p.Mergeable, p.Review, t.now)
	return err
}

const (
	prsQuery = `SELECT p.task, p.number, p.head_sha, p.state, p.checks, p.mergeable, p.review, p.observed
		FROM tasks t CROSS JOIN prs p ON p.task = t.id WHERE t.state NOT IN ('merged','closed') ORDER BY t.id LIMIT ?`
	turnsQuery = `SELECT t.id, COUNT(*), COALESCE(SUM(a.tokens_in + a.tokens_out), 0)
		FROM tasks t CROSS JOIN attempts a ON a.task = t.id WHERE t.state NOT IN ('merged','closed')
		GROUP BY t.id ORDER BY t.id LIMIT ?`
	chatQuery = `SELECT id, to_task, sender, kind, dedup, body, created FROM inbox
		WHERE to_task = ? AND kind <> 'digest' ORDER BY id DESC LIMIT ?`
	usageQuery = `SELECT minute, provider, SUM(tokens_in), SUM(tokens_out), SUM(cost) FROM usage
		WHERE minute >= ? GROUP BY minute, provider ORDER BY minute DESC LIMIT ?`
)

// display reads what only the TUI shows: the live tasks' PRs and turns, the
// orchestrator's conversation and each provider's recent usage.
func (snap *Snapshot) display(ctx context.Context, tx *sql.Tx) error {
	each := func(name string, scan func(*sql.Rows) error, args ...any) error {
		rows, err := tx.QueryContext(ctx, snapshotQueries[name], args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			if err := scan(rows); err != nil {
				return err
			}
		}
		return rows.Err()
	}
	orchestrator := int64(0)
	for _, t := range snap.Live {
		if t.Role == core.Orchestrator && orchestrator == 0 {
			orchestrator = t.ID
		}
	}
	var p PR
	var n Turns
	var m Message
	var u core.Usage
	var checks string
	for _, err := range []error{
		each("prs", func(r *sql.Rows) error {
			err := r.Scan(&p.Task, &p.Number, &p.HeadSHA, &p.State, &checks, &p.Mergeable, &p.Review, &p.Observed)
			p.Checks = nil
			_ = json.Unmarshal([]byte(checks), &p.Checks) // a cache: checks it cannot read are no checks
			snap.PRs = append(snap.PRs, p)
			return err
		}, MaxLive),
		each("turns", func(r *sql.Rows) error {
			err := r.Scan(&n.Task, &n.Count, &n.Tokens)
			snap.Turns = append(snap.Turns, n)
			return err
		}, MaxLive),
		each("chat", func(r *sql.Rows) error {
			err := r.Scan(&m.ID, &m.To, &m.Sender, &m.Kind, &m.Dedup, &m.Body, &m.Created)
			snap.Chat = append(snap.Chat, m)
			return err
		}, orchestrator, MaxChat),
		each("usage", func(r *sql.Rows) error {
			err := r.Scan(&u.Minute, &u.Provider, &u.In, &u.Out, &u.Cost)
			snap.Usage = append(snap.Usage, u)
			return err
		}, (snap.At-UsageSpan.Milliseconds())/60000, MaxUsage),
	} {
		if err != nil {
			return err
		}
	}
	return nil
}
