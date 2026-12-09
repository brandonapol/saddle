package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/brandonapol/saddle/internal/core"
)

// ErrNotFound is returned when a row asked for by id does not exist.
var ErrNotFound = errors.New("not found")

// Task is one row of tasks. State, Reason, FixAttempts, Held and PR are
// written only by Tx.Transition, with the output of core.Transition.
type Task struct {
	ID          int64
	Ticket      string
	Title       string
	Prompt      string
	Role        string
	State       string
	Reason      string
	Since       int64
	Provider    string
	Model       string
	Session     string
	Branch      string
	Worktree    string
	PR          int64
	Touches     []string
	After       []int64
	FixAttempts int
	Held        bool
	Created     int64
	Difficulty  string // hard, standard or mechanical, for routing; "" when nobody said
	Why         string // how core.Route chose Provider and Model; "" while they are the spawn's own
}

// Name is how a task is shown: t14.
func (t Task) Name() string { return fmt.Sprintf("t%d", t.ID) }

// Event is one row of the audit log. Nothing reads events to learn state.
type Event struct {
	ID   int64
	TS   int64
	Task int64
	Kind string
	Data string
}

// Attempt is saddle's record of one turn.
type Attempt struct {
	ID         int64
	Task       int64
	Provider   string
	Model      string
	Argv       []string
	ResumeArgv []string
	PID        int
	Started    int64
	Ended      int64
	Outcome    string
	Detail     string
	TokensIn   int64
	TokensOut  int64
	Cost       float64
}

// Message is one inbox row.
type Message struct {
	ID      int64
	To      int64
	Sender  string
	Kind    string
	Dedup   string // a second message to the same task with the same non-empty key is dropped
	Body    string
	Created int64
}

// Question is something an agent asked.
type Question struct {
	ID         int64
	Task       int64
	Body       string
	Options    []string
	Asked      int64
	Triage     string // what triage advised: "" until Jev was asked; a snapshot fills it
	Answered   bool
	Answer     string
	AnsweredBy string
}

// Setting is one key in settings.
type Setting struct {
	Key, Value string
	Updated    int64
	UpdatedBy  string
}

// Provider is one agent CLI's availability.
type Provider struct {
	Name      string
	Available bool
	OutUntil  int64
	Detail    string
}

// Retry is a failed action waiting to run again.
type Retry struct {
	Key        string
	InputsHash string
	Attempts   int
	NextAt     int64
	LastError  string
	Since      int64 // when the run of failures with these inputs began; 0 if a version before it wrote the row
}

type scanner interface{ Scan(...any) error }

func toJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil || string(b) == "null" {
		return "[]"
	}
	return string(b)
}

func fromJSON[T any](s string, what string) ([]T, error) {
	var out []T
	if s == "" {
		return nil, nil
	}
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		return nil, fmt.Errorf("%s holds %q, not a JSON array: %w", what, s, err)
	}
	return out, nil
}

const taskCols = `id, ticket, title, prompt, role, state, reason, since, provider, model,
  session, branch, worktree, pr, touches, after, fix_attempts, held, created, difficulty, why`

func scanTask(r scanner) (Task, error) {
	var t Task
	var touches, after string
	err := r.Scan(&t.ID, &t.Ticket, &t.Title, &t.Prompt, &t.Role, &t.State, &t.Reason, &t.Since,
		&t.Provider, &t.Model, &t.Session, &t.Branch, &t.Worktree, &t.PR, &touches, &after,
		&t.FixAttempts, &t.Held, &t.Created, &t.Difficulty, &t.Why)
	if err != nil {
		return t, err
	}
	if t.Touches, err = fromJSON[string](touches, "tasks.touches"); err != nil {
		return t, err
	}
	t.After, err = fromJSON[int64](after, "tasks.after")
	return t, err
}

func scanTasks(rows *sql.Rows) ([]Task, error) {
	defer rows.Close()
	var out []Task
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// AddEvent appends to the audit log.
func (t *Tx) AddEvent(task int64, kind, data string) error {
	_, err := t.tx.Exec("INSERT INTO events(ts, task, kind, data) VALUES(?,?,?,?)", t.now, task, kind, data)
	return err
}

// CreateTask inserts a task and its created event, and returns it with its
// id, Since and Created set.
func (t *Tx) CreateTask(task Task) (Task, error) {
	if task.Title == "" {
		return task, errors.New("a task needs a title")
	}
	first := core.New(task.Role)
	task.Role, task.State, task.Reason = first.Role, string(first.State), first.Reason
	task.FixAttempts, task.Held, task.PR = 0, false, 0
	task.Since, task.Created = t.now, t.now
	res, err := t.tx.Exec(`INSERT INTO tasks(ticket, title, prompt, role, state, reason, since, provider, model,
		session, branch, worktree, pr, touches, after, fix_attempts, held, created, difficulty)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		task.Ticket, task.Title, task.Prompt, task.Role, task.State, task.Reason, task.Since, task.Provider,
		task.Model, task.Session, task.Branch, task.Worktree, task.PR, toJSON(task.Touches), toJSON(task.After),
		task.FixAttempts, task.Held, task.Created, task.Difficulty)
	if err != nil {
		return task, err
	}
	if task.ID, err = res.LastInsertId(); err != nil {
		return task, err
	}
	return task, t.AddEvent(task.ID, "created", task.State)
}

// Task reads one task.
func (t *Tx) Task(id int64) (Task, error) {
	task, err := scanTask(t.tx.QueryRow("SELECT "+taskCols+" FROM tasks WHERE id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return task, fmt.Errorf("task t%d: %w", id, ErrNotFound)
	}
	return task, err
}

// PutTask writes the fields of a task that aren't the state machine's, and
// appends the event that explains the change. To change State, Reason,
// FixAttempts, Held or PR use Transition: PutTask ignores them.
func (t *Tx) PutTask(task Task, kind, data string) error {
	res, err := t.tx.Exec(`UPDATE tasks SET title=?, prompt=?, provider=?, model=?, session=?, branch=?,
		worktree=?, touches=?, after=?, why=? WHERE id=?`,
		task.Title, task.Prompt, task.Provider, task.Model, task.Session, task.Branch, task.Worktree,
		toJSON(task.Touches), toJSON(task.After), task.Why, task.ID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("task t%d: %w", task.ID, ErrNotFound)
	}
	return t.AddEvent(task.ID, kind, data)
}

// Transition applies an event to a task through core.Transition and writes
// the result with the event, together. It is the only writer of a task's
// state. An event that isn't legal changes nothing and returns core's error.
// Since moves only when the state or the reason changes.
func (t *Tx) Transition(id int64, e core.Event) (Task, []core.Effect, error) {
	task, err := t.Task(id)
	if err != nil {
		return task, nil, err
	}
	out, effects, err := core.Transition(core.Task{Role: task.Role, State: core.State(task.State), Reason: task.Reason,
		FixAttempts: task.FixAttempts, Held: task.Held, PR: task.PR}, e)
	if err != nil {
		return task, nil, fmt.Errorf("task t%d: %w", id, err)
	}
	if string(out.State) != task.State || out.Reason != task.Reason {
		task.Since = t.now
	}
	task.State, task.Reason, task.FixAttempts, task.Held, task.PR = string(out.State), out.Reason, out.FixAttempts, out.Held, out.PR
	if _, err := t.tx.Exec("UPDATE tasks SET state=?, reason=?, since=?, fix_attempts=?, held=?, pr=? WHERE id=?",
		task.State, task.Reason, task.Since, task.FixAttempts, task.Held, task.PR, id); err != nil {
		return task, nil, err
	}
	if slices.Contains(effects, core.WakeOrchestrator) { // the row is what wakes it
		at := strings.TrimSuffix(task.State+": "+task.Reason, ": ")
		if err := t.tell(task, "task", "", fmt.Sprintf("%s %q is now %s.", task.Name(), task.Title, at)); err != nil {
			return task, nil, err
		}
	}
	return task, effects, t.AddEvent(id, string(e.Kind), e.Arg)
}

// StartAttempt records a turn about to run and returns its id.
func (t *Tx) StartAttempt(a Attempt) (int64, error) {
	res, err := t.tx.Exec(`INSERT INTO attempts(task, provider, model, argv, resume_argv, pid, started)
		VALUES(?,?,?,?,?,?,?)`, a.Task, a.Provider, a.Model, toJSON(a.Argv), toJSON(a.ResumeArgv), a.PID, t.now)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// EndAttempt records how a turn ended. An attempt ends once: a second call
// changes nothing and reports false.
func (t *Tx) EndAttempt(id int64, outcome, detail string) (bool, error) {
	res, err := t.tx.Exec("UPDATE attempts SET ended=?, outcome=?, detail=? WHERE id=? AND ended=0",
		t.now, outcome, detail, id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

const attemptCols = `id, task, provider, model, argv, resume_argv, pid, started, ended, outcome, detail,
	tokens_in, tokens_out, cost`

// runningQuery lists the attempts with no outcome yet, oldest first.
const runningQuery = "SELECT " + attemptCols + " FROM attempts WHERE ended = 0 ORDER BY id"

func scanAttempt(r scanner) (Attempt, error) {
	var a Attempt
	var argv, resume string
	err := r.Scan(&a.ID, &a.Task, &a.Provider, &a.Model, &argv, &resume, &a.PID, &a.Started, &a.Ended,
		&a.Outcome, &a.Detail, &a.TokensIn, &a.TokensOut, &a.Cost)
	if err != nil {
		return a, err
	}
	if a.Argv, err = fromJSON[string](argv, "attempts.argv"); err != nil {
		return a, err
	}
	a.ResumeArgv, err = fromJSON[string](resume, "attempts.resume_argv")
	return a, err
}

func scanAttempts(rows *sql.Rows, err error) ([]Attempt, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Attempt
	for rows.Next() {
		a, err := scanAttempt(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// Attempt reads one attempt.
func (t *Tx) Attempt(id int64) (Attempt, error) {
	a, err := scanAttempt(t.tx.QueryRow("SELECT "+attemptCols+" FROM attempts WHERE id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return a, fmt.Errorf("attempt %d: %w", id, ErrNotFound)
	}
	return a, err
}

// Running lists the attempts with no outcome yet, oldest first.
func (t *Tx) Running() ([]Attempt, error) { return scanAttempts(t.tx.Query(runningQuery)) }

// PutAttempt writes what the turn wrapper learns once its CLI runs: PID, Argv
// and ResumeArgv. It ignores the rest: EndAttempt and AddUsage write those.
func (t *Tx) PutAttempt(a Attempt) error {
	_, err := t.tx.Exec("UPDATE attempts SET pid=?, argv=?, resume_argv=? WHERE id=?",
		a.PID, toJSON(a.Argv), toJSON(a.ResumeArgv), a.ID)
	return err
}

// Send puts a message in a task's inbox. It reports false when a message
// with the same Dedup key was already sent to that task.
func (t *Tx) Send(m Message) (bool, error) {
	if m.Kind == "" {
		m.Kind = "message"
	}
	res, err := t.tx.Exec(`INSERT INTO inbox(to_task, sender, kind, dedup, body, created) VALUES(?,?,?,?,?,?)
		ON CONFLICT DO NOTHING`, m.To, m.Sender, m.Kind, m.Dedup, m.Body, t.now)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

const pendingQuery = `SELECT id, to_task, sender, kind, dedup, body, created FROM inbox
	WHERE to_task = ? AND delivered_attempt IS NULL ORDER BY id`

// Working is how many workers are working: the slots taken, as the
// scheduler counts them, read in the transaction that gives one (#1055).
func (t *Tx) Working() (n int, err error) {
	err = t.tx.QueryRow("SELECT COUNT(*) FROM tasks WHERE state = 'working' AND role <> 'orchestrator'").Scan(&n)
	return n, err
}

// Pending lists a task's undelivered messages, oldest first.
func (t *Tx) Pending(task int64) ([]Message, error) { return t.messages(pendingQuery, task) }

// Delivered lists the messages an attempt was started to deliver, oldest
// first: they are its turn's prompt.
func (t *Tx) Delivered(attempt int64) ([]Message, error) {
	return t.messages(`SELECT id, to_task, sender, kind, dedup, body, created FROM inbox
		WHERE delivered_attempt = ? ORDER BY id`, attempt)
}

func (t *Tx) messages(query string, arg int64) ([]Message, error) {
	rows, err := t.tx.Query(query, arg)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Message
	for rows.Next() {
		var m Message
		if err := rows.Scan(&m.ID, &m.To, &m.Sender, &m.Kind, &m.Dedup, &m.Body, &m.Created); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// Deliver marks a task's undelivered messages, up to and including id
// through, as delivered by attempt.
func (t *Tx) Deliver(task, through, attempt int64) error {
	_, err := t.tx.Exec(`UPDATE inbox SET delivered_attempt = ?
		WHERE to_task = ? AND delivered_attempt IS NULL AND id <= ?`, attempt, task, through)
	return err
}

// Ask records a question and returns its id. A worker's question is also
// put in the orchestrator's inbox.
func (t *Tx) Ask(task int64, body string, options []string) (int64, error) {
	res, err := t.tx.Exec("INSERT INTO questions(task, body, options, asked) VALUES(?,?,?,?)",
		task, body, toJSON(options), t.now)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	return id, t.route(task, id, body, options)
}

// Answer answers an open question. It reports false when the question was
// already answered, and ErrNotFound when it doesn't exist.
func (t *Tx) Answer(id int64, answer, by string) (bool, error) {
	res, err := t.tx.Exec("UPDATE questions SET answer=?, answered_by=?, answered=? WHERE id=? AND answer IS NULL",
		answer, by, t.now, id)
	if err != nil {
		return false, err
	}
	if n, _ := res.RowsAffected(); n == 1 {
		return true, nil
	}
	var one int
	if err := t.tx.QueryRow("SELECT 1 FROM questions WHERE id=?", id).Scan(&one); errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("question %d: %w", id, ErrNotFound)
	} else if err != nil {
		return false, err
	}
	return false, nil
}

// Setting reads one setting; ok is false when it is unset.
func (t *Tx) Setting(key string) (s Setting, ok bool, err error) {
	err = t.tx.QueryRow("SELECT key, value, updated, updated_by FROM settings WHERE key=?", key).
		Scan(&s.Key, &s.Value, &s.Updated, &s.UpdatedBy)
	if errors.Is(err, sql.ErrNoRows) {
		return s, false, nil
	}
	return s, err == nil, err
}

// Set writes a setting and an event saying who changed it.
func (t *Tx) Set(key, value, by string) error {
	_, err := t.tx.Exec(`INSERT INTO settings(key, value, updated, updated_by) VALUES(?,?,?,?)
		ON CONFLICT(key) DO UPDATE SET value=excluded.value, updated=excluded.updated, updated_by=excluded.updated_by`,
		key, value, t.now, by)
	if err != nil {
		return err
	}
	return t.AddEvent(0, "setting", key+"="+value+" by "+by)
}

// PutProvider records a provider's availability.
func (t *Tx) PutProvider(p Provider) error {
	_, err := t.tx.Exec(`INSERT INTO providers(name, available, out_until, detail) VALUES(?,?,?,?)
		ON CONFLICT(name) DO UPDATE SET available=excluded.available, out_until=excluded.out_until, detail=excluded.detail`,
		p.Name, p.Available, p.OutUntil, p.Detail)
	return err
}

// PutRetry records a failed action. A row whose inputs changed starts again
// from attempt 1.
func (t *Tx) PutRetry(r Retry) error {
	_, err := t.tx.Exec(`INSERT INTO retries(key, inputs_hash, attempts, next_at, last_error, since) VALUES(?,?,?,?,?,?)
		ON CONFLICT(key) DO UPDATE SET inputs_hash=excluded.inputs_hash, attempts=excluded.attempts,
		next_at=excluded.next_at, last_error=excluded.last_error, since=excluded.since`,
		r.Key, r.InputsHash, r.Attempts, r.NextAt, r.LastError, r.Since)
	return err
}

// Retry reads one retry row; ok is false when the action has none.
func (t *Tx) Retry(key string) (r Retry, ok bool, err error) {
	err = t.tx.QueryRow("SELECT key, inputs_hash, attempts, next_at, last_error, since FROM retries WHERE key=?", key).
		Scan(&r.Key, &r.InputsHash, &r.Attempts, &r.NextAt, &r.LastError, &r.Since)
	if errors.Is(err, sql.ErrNoRows) {
		return r, false, nil
	}
	return r, err == nil, err
}

// ClearRetry forgets a retry once its action succeeded.
func (t *Tx) ClearRetry(key string) error {
	_, err := t.tx.Exec("DELETE FROM retries WHERE key=?", key)
	return err
}
