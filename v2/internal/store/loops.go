package store

import (
	"database/sql"

	"github.com/brandonapol/saddle/v2/internal/core"
)

// loopsQuery reads the active loops, each with what core.Loop says is read
// with the row. They are few: one row per `loop add`.
const loopsQuery = `SELECT id, prompt, target, every_ms, until, max_runs, runs, next_at, ended,
	EXISTS(SELECT 1 FROM inbox WHERE delivered_attempt IS NULL AND sender = 'loop ' || loops.id),
	COALESCE((SELECT state FROM tasks WHERE instr(until, ':t') > 0 AND id = CAST(substr(until, instr(until, ':t') + 2) AS INTEGER)),
		(SELECT state FROM tickets WHERE forge_id = substr(until, instr(until, '#') + 1)),
		(SELECT state FROM tickets WHERE until = 'idle' AND state = 'open' AND NOT EXISTS (SELECT 1 FROM tasks WHERE ticket = forge_id AND state NOT IN ('merged','closed')) LIMIT 1), '')
	FROM loops WHERE ended = '' ORDER BY id LIMIT ?`

func scanLoops(rows *sql.Rows, err error) (out []core.Loop, _ error) {
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var l core.Loop
		if err := rows.Scan(&l.ID, &l.Prompt, &l.Target, &l.Every, &l.Until, &l.Max, &l.Runs, &l.NextAt, &l.Ended, &l.Waiting, &l.Subject); err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, l)
	}
	return out, closeRows(rows)
}

// Loops lists the active loops, oldest first.
func (t *Tx) Loops() ([]core.Loop, error) { return scanLoops(t.tx.Query(loopsQuery, MaxOpen)) }

// PutLoop adds a loop, when it has no ID, and returns its id; else it stores
// the loop's runs, when its next is due and why it ended.
func (t *Tx) PutLoop(l core.Loop) (id int64, err error) {
	err = t.tx.QueryRow(`INSERT INTO loops(id, prompt, target, every_ms, until, max_runs, runs, next_at, ended) VALUES(NULLIF(?,0),?,?,?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET runs = excluded.runs, next_at = excluded.next_at, ended = excluded.ended RETURNING id`,
		l.ID, l.Prompt, l.Target, l.Every, l.Until, l.Max, l.Runs, l.NextAt, l.Ended).Scan(&id)
	return id, err
}
