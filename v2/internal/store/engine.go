package store

import (
	"encoding/json"
	"os"
	"path/filepath"
)

// EngineLock is the one lock file, inside the state directory. The engine
// holds a flock on it for as long as it runs.
const EngineLock = "engine.lock"

// The settings the engine owns.
const (
	// EngineStop asks the engine to exit between ticks. Its value is a build
	// id (every engine but that build stops) or "down" (every engine stops).
	// An engine clears it when it starts.
	EngineStop      = "engine_stop"
	EngineHeartbeat = "engine.heartbeat"
)

// Heartbeat is the engine's last tick, for status and the TUI.
type Heartbeat struct {
	Build  string `json:"build"` // the engine's build id
	PID    int    `json:"pid"`
	At     int64  `json:"at"`      // when the tick began, Unix milliseconds
	TookMS int64  `json:"took_ms"` // how long it took
}

// OpenLock opens the engine's lock file in the state directory dir, making
// both if needed. Taking the lock is the caller's business.
func OpenLock(dir string) (*os.File, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return os.OpenFile(filepath.Join(dir, EngineLock), os.O_CREATE|os.O_RDWR, 0o600)
}

// PutHeartbeat records the engine's last tick. It writes no event: a
// heartbeat is not something that happened to the repo.
func (t *Tx) PutHeartbeat(h Heartbeat) error {
	value, err := json.Marshal(h)
	if err != nil {
		return err
	}
	_, err = t.tx.Exec(`INSERT INTO settings(key, value, updated, updated_by) VALUES(?,?,?,'engine')
		ON CONFLICT(key) DO UPDATE SET value=excluded.value, updated=excluded.updated`,
		EngineHeartbeat, string(value), t.now)
	return err
}

// Heartbeat reads a snapshot's heartbeat; ok is false when no engine has
// ever run.
func (s Snapshot) Heartbeat() (h Heartbeat, ok bool) {
	v, ok := s.Settings[EngineHeartbeat]
	return h, ok && json.Unmarshal([]byte(v.Value), &h) == nil
}
