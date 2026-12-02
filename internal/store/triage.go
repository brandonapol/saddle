package store

import "context"

// schemaV8: triage (#992). Every call to Jev is a row, and a question
// holds what the call about it advised.
const schemaV8 = `
ALTER TABLE questions ADD COLUMN triage TEXT NOT NULL DEFAULT '';
CREATE TABLE triage_calls(
  id INTEGER PRIMARY KEY, at INTEGER NOT NULL, purpose TEXT NOT NULL, task INTEGER NOT NULL DEFAULT 0,
  verdict TEXT NOT NULL DEFAULT '', confidence REAL NOT NULL DEFAULT 0, route TEXT NOT NULL DEFAULT '',
  latency_ms INTEGER NOT NULL DEFAULT 0, error TEXT NOT NULL DEFAULT '', tokens_in INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX triage_calls_at ON triage_calls(at);
`

// TriageCall is one call to Jev and how it turned out. Error is "" when it
// answered; a call that failed has the default route.
type TriageCall struct {
	At, Task                       int64
	Purpose, Verdict, Route, Error string
	Confidence                     float64
	LatencyMS, TokensIn            int64
}

// Triaged records a call to Jev about a question, and what it advised on
// the question's row: Jev is not asked about that question again.
func (t *Tx) Triaged(question int64, c TriageCall) error {
	_, err := t.tx.Exec(`INSERT INTO triage_calls(at, purpose, task, verdict, confidence, route, latency_ms, error, tokens_in)
		VALUES(?,?,?,?,?,?,?,?,?)`, t.now, c.Purpose, c.Task, c.Verdict, c.Confidence, c.Route, c.LatencyMS, c.Error, c.TokensIn)
	if err == nil {
		_, err = t.tx.Exec("UPDATE questions SET triage = ? WHERE id = ?", c.Route, question)
	}
	return err
}

// TriageCalls reads the calls to Jev since a time, oldest first. Prune
// bounds how far back they go.
func (s *Store) TriageCalls(ctx context.Context, since int64) (out []TriageCall, _ error) {
	rows, err := s.r.QueryContext(ctx, `SELECT at, purpose, task, verdict, confidence, route, latency_ms, error, tokens_in
		FROM triage_calls WHERE at >= ? ORDER BY id`, since)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var c TriageCall
		if err := rows.Scan(&c.At, &c.Purpose, &c.Task, &c.Verdict, &c.Confidence, &c.Route, &c.LatencyMS, &c.Error, &c.TokensIn); err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, c)
	}
	return out, closeRows(rows)
}
