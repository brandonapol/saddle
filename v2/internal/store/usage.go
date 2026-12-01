package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/brandonapol/saddle/v2/internal/core"
)

// AddUsage records tokens and cost a turn reported: on its attempt's totals
// and in the usage table, in the minute of this transaction for the
// attempt's task, provider and model. total says in and out are the running
// total of the task's session, as codex reports them, not what is new: what
// the session's attempts already hold is taken off first. Those always add
// up to the last total reported, so a turn that died before reporting is
// counted by the next one.
func (t *Tx) AddUsage(attempt, in, out int64, cost float64, total bool) error {
	var task int64
	var provider, model, session string
	err := t.tx.QueryRow(`SELECT a.task, a.provider, a.model, k.session FROM attempts a JOIN tasks k ON k.id = a.task
		WHERE a.id = ?`, attempt).Scan(&task, &provider, &model, &session)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("attempt %d: %w", attempt, ErrNotFound)
	} else if err != nil {
		return err
	}
	if total {
		var hadIn, hadOut int64
		if err := t.tx.QueryRow(`SELECT COALESCE(SUM(tokens_in), 0), COALESCE(SUM(tokens_out), 0) FROM attempts
			WHERE id = ?1 OR (task = ?2 AND session = ?3 AND ?3 <> '')`, attempt, task, session).Scan(&hadIn, &hadOut); err != nil {
			return err
		}
		in, out = max(in-hadIn, 0), max(out-hadOut, 0)
	}
	if _, err := t.tx.Exec("UPDATE attempts SET tokens_in=tokens_in+?, tokens_out=tokens_out+?, cost=cost+?, session=? WHERE id=?",
		in, out, cost, session, attempt); err != nil {
		return err
	}
	if in == 0 && out == 0 && cost == 0 {
		return nil
	}
	_, err = t.tx.Exec(`INSERT INTO usage(minute, task, provider, model, tokens_in, tokens_out, cost) VALUES(?,?,?,?,?,?,?)
		ON CONFLICT(minute, task, provider, model) DO UPDATE SET tokens_in = tokens_in + excluded.tokens_in,
		tokens_out = tokens_out + excluded.tokens_out, cost = cost + excluded.cost`,
		t.now/60000, task, provider, model, in, out, cost)
	return err
}

// Usage reads the usage rows from the minute of since (Unix milliseconds)
// on, oldest first. Prune bounds how far back they go.
func (s *Store) Usage(ctx context.Context, since int64) ([]core.Usage, error) {
	rows, err := s.r.QueryContext(ctx, `SELECT minute, task, provider, model, tokens_in, tokens_out, cost FROM usage
		WHERE minute >= ? ORDER BY minute, task, provider, model`, since/60000)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []core.Usage
	for rows.Next() {
		var u core.Usage
		if err := rows.Scan(&u.Minute, &u.Task, &u.Provider, &u.Model, &u.In, &u.Out, &u.Cost); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}
