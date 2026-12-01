package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
)

// Attached is the marker `saddle attach` leaves on a task while a human has
// its session: the attaching process and when that process started. It is
// the settings row attached.t<id>, and it counts only while that very
// process lives, so a marker a dead attach left behind is ignored.
type Attached struct {
	PID     int    `json:"pid"`
	Started string `json:"started"` // ProcessStart(PID) when the marker was written
}

func attachedKey(task int64) string { return fmt.Sprintf("attached.t%d", task) }

// ProcessStart is when the process pid started, as ps prints it, or "" when
// there is no such process. A pid is reused; a pid and its start time are not.
func ProcessStart(pid int) string {
	out, _ := exec.Command("ps", "-o", "lstart=", "-p", strconv.Itoa(pid)).Output()
	return strings.TrimSpace(string(out))
}

func liveMarker(value string) (a Attached, ok bool) {
	return a, value != "" && json.Unmarshal([]byte(value), &a) == nil && a.Started != "" && ProcessStart(a.PID) == a.Started
}

// SetAttached writes a task's marker, or clears it when a is nil.
func (t *Tx) SetAttached(task int64, a *Attached) error {
	value := ""
	if a != nil {
		data, _ := json.Marshal(a)
		value = string(data)
	}
	return t.Set(attachedKey(task), value, "attach")
}

// Attached reads a task's marker; ok is false when nobody is attached.
func (t *Tx) Attached(task int64) (a Attached, ok bool, err error) {
	s, _, err := t.Setting(attachedKey(task))
	a, ok = liveMarker(s.Value)
	return a, ok && err == nil, err
}

// Attached reports whether someone is attached to a task.
func (s Snapshot) Attached(task int64) bool {
	_, ok := liveMarker(s.Settings[attachedKey(task)].Value)
	return ok
}

// LastAttempt is a task's newest attempt: the zero Attempt when it has none.
func (t *Tx) LastAttempt(task int64) (Attempt, error) {
	a, err := scanAttempt(t.tx.QueryRow("SELECT "+attemptCols+" FROM attempts WHERE task = ? ORDER BY id DESC LIMIT 1", task))
	if errors.Is(err, sql.ErrNoRows) {
		return Attempt{}, nil
	}
	return a, err
}
