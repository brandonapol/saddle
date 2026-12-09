package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/brandonapol/saddle/internal/core"
)

// Pending is a live task's undelivered messages, as the engine plans from them.
type Pending struct {
	Task      int64
	Last      int64 // the id of the newest one
	Interrupt bool  // one of them asks for the running turn to be stopped
	Others    bool  // one of them is from someone other than saddle
}

const undeliveredQuery = `SELECT to_task, MAX(id), MAX(kind = 'interrupt'), MAX(COALESCE(sender, '') NOT IN ('saddle', '')) FROM inbox
	WHERE delivered_attempt IS NULL AND to_task IN (SELECT id FROM tasks WHERE state NOT IN ('merged','closed'))
	GROUP BY to_task LIMIT ?`

func scanPending(rows *sql.Rows, err error) (out []Pending, _ error) {
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var p Pending
		if err := rows.Scan(&p.Task, &p.Last, &p.Interrupt, &p.Others); err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, p)
	}
	return out, closeRows(rows)
}

// Interrupted records that the turn a task's interrupt messages asked to
// stop was told to: they are ordinary undelivered messages from then on.
func (t *Tx) Interrupted(task int64) error {
	_, err := t.tx.Exec("UPDATE inbox SET kind = 'message' WHERE to_task = ? AND delivered_attempt IS NULL AND kind = 'interrupt'", task)
	return err
}

// Requeue makes undelivered again the messages of a task's attempts that
// crashed before their CLI started: nothing read them.
func (t *Tx) Requeue(task int64) error {
	_, err := t.tx.Exec(`UPDATE inbox SET delivered_attempt = NULL WHERE to_task = ?1 AND delivered_attempt IN
		(SELECT id FROM attempts WHERE task = ?1 AND outcome = 'crash' AND pid = 0)`, task)
	return err
}

const orchestratorQuery = "SELECT id FROM tasks WHERE role = 'orchestrator' AND state NOT IN ('merged','closed') ORDER BY id LIMIT 1"

// Orchestrator is the orchestrator's task. It is made on first use: the
// owner's first message to it, or the first tool their own session calls.
func (t *Tx) Orchestrator() (Task, error) {
	var id int64
	if err := t.tx.QueryRow(orchestratorQuery).Scan(&id); errors.Is(err, sql.ErrNoRows) {
		return t.CreateTask(Task{Role: core.Orchestrator, Title: "orchestrator"})
	} else if err != nil {
		return Task{}, err
	}
	return t.Task(id)
}

// Reread readies an orchestrator's inbox for its next turn and reports when
// its last one started (0 if none did). Old digests go, and the messages of a
// turn that was cut short are undelivered again: its session may be gone.
func (t *Tx) Reread(task int64) (last int64, err error) {
	if _, err = t.tx.Exec("DELETE FROM inbox WHERE to_task = ? AND kind = ?", task, core.DigestKind); err != nil {
		return 0, err
	}
	if _, err = t.tx.Exec(`UPDATE inbox SET delivered_attempt = NULL WHERE to_task = ?1 AND delivered_attempt IN
		(SELECT id FROM attempts WHERE task = ?1 AND outcome NOT IN ('ok','interrupted'))`, task); err != nil {
		return 0, err
	}
	err = t.tx.QueryRow("SELECT COALESCE(MAX(started), 0) FROM attempts WHERE task = ?", task).Scan(&last)
	return last, err
}

// tell puts a message from a task in the orchestrator's inbox, once per
// key. There is nobody to tell when the task is the orchestrator, or there
// is none.
func (t *Tx) tell(from Task, kind, key, body string) error {
	var orchestrator int64
	err := t.tx.QueryRow(orchestratorQuery).Scan(&orchestrator)
	if errors.Is(err, sql.ErrNoRows) || from.Role == "orchestrator" {
		return nil
	} else if err != nil {
		return err
	}
	_, err = t.Send(Message{To: orchestrator, Sender: from.Name(), Kind: kind, Dedup: key, Body: body})
	return err
}

// WakeOrchestrator puts a message from saddle in the orchestrator's inbox,
// once per key: the row is what wakes it. It reports false when there is no
// orchestrator or the key was already used.
func (t *Tx) WakeOrchestrator(kind, key, body string) (bool, error) {
	var orchestrator int64
	if err := t.tx.QueryRow(orchestratorQuery).Scan(&orchestrator); errors.Is(err, sql.ErrNoRows) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	return t.Send(Message{To: orchestrator, Sender: "saddle", Kind: kind, Dedup: key, Body: body})
}

// route puts a worker's question in the orchestrator's inbox: it goes there
// first, and is the owner's only after [questions] escalate_after.
func (t *Tx) route(task, question int64, body string, options []string) error {
	from, err := t.Task(task)
	if err != nil {
		return err
	}
	if len(options) > 0 {
		body += "\nOptions: " + strings.Join(options, " | ")
	}
	return t.tell(from, "question", fmt.Sprintf("question:%d", question), fmt.Sprintf(
		"Question %d: %s\nAnswer it with answer, or pass it to the owner with ask_owner.", question, body))
}
