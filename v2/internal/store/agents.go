package store

import (
	"database/sql"
	"errors"
)

// Finish is what a worker said when it last called finish. Publishing opens
// the PR with PRTitle and PRBody.
type Finish struct {
	Task                             int64
	Status, Summary, PRTitle, PRBody string
}

// PutFinish records a task's finish, replacing an earlier one.
func (t *Tx) PutFinish(f Finish) error {
	_, err := t.tx.Exec("INSERT OR REPLACE INTO finishes(task, status, summary, pr_title, pr_body, at) VALUES(?,?,?,?,?,?)",
		f.Task, f.Status, f.Summary, f.PRTitle, f.PRBody, t.now)
	return err
}

// Finish reads a task's last finish; ok is false when it never called it.
func (t *Tx) Finish(task int64) (f Finish, ok bool, err error) {
	err = t.tx.QueryRow("SELECT task, status, summary, pr_title, pr_body FROM finishes WHERE task=?", task).
		Scan(&f.Task, &f.Status, &f.Summary, &f.PRTitle, &f.PRBody)
	if errors.Is(err, sql.ErrNoRows) {
		return f, false, nil
	}
	return f, err == nil, err
}
