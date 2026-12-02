package store

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"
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
	// Workers, when set to a number above zero, is how many workers may be
	// working at once, in place of [limits] workers.
	Workers = "workers"
	// ProvidersOut is the first reset time, in Unix milliseconds, the engine
	// recorded when it last found every provider out.
	ProvidersOut = "providers_out"
	// ConfigError is why config.toml did not load when the engine last read
	// it, so the last good one is still in use; empty when it loaded.
	ConfigError = "config_error"
	// RulesCached is why the repo's rules in use are the cached ones: the
	// forge's error when the engine last asked it; empty when it answered.
	RulesCached = "rules_cached"
	// Connected is until when, in Unix milliseconds, the owner's own session counts as
	// active: each tool it calls moves it on, and no orchestrator turn starts before it.
	Connected = "connected"
)

// Heartbeat is the engine's last tick, for status and the TUI.
type Heartbeat struct {
	Build  string `json:"build"` // the engine's build id
	PID    int    `json:"pid"`
	At     int64  `json:"at"`      // when the tick began, Unix milliseconds
	TookMS int64  `json:"took_ms"` // how long it took
}

// CheckSlot takes one of the machine's n check slots, waiting until one is
// free or ctx ends, and returns how to give it back. A slot is a flock on a
// numbered file in dir, which every repo's engine on the machine shares: ""
// is saddle/checks under the user's state directory ($XDG_STATE_HOME, else
// ~/.local/state). The kernel frees the slot of an engine that died.
func CheckSlot(ctx context.Context, dir string, n int) (release func(), err error) {
	if state := os.Getenv("XDG_STATE_HOME"); dir == "" && state != "" {
		dir = filepath.Join(state, "saddle", "checks")
	} else if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		dir = filepath.Join(home, ".local", "state", "saddle", "checks")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	for {
		for i := range max(n, 1) {
			f, err := os.OpenFile(filepath.Join(dir, fmt.Sprintf("slot-%d.lock", i)), os.O_CREATE|os.O_RDWR, 0o600)
			if err != nil {
				return nil, err
			}
			if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil {
				return func() { _ = f.Close() }, nil
			}
			_ = f.Close()
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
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
