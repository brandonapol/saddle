// Package engine is the one process per repo that observes the database, the
// forge and running turns, asks core.Plan what to do, and applies each action
// idempotently. Nothing talks to it; it reads the database.
//
// Run is the loop. One tick reads a snapshot, probes each running turn's
// lock, adds the last forge read and the time, and hands that observation to
// core.Plan. Each action Plan returns is applied on its own goroutine, one
// at a time per task, under a deadline. A failed action is a row in retries
// and is applied again after a backoff; nothing is given up on. The engine
// keeps nothing it cannot lose: kill it between any two steps and the next
// one plans what is left from the database.
//
// It wakes when the database changes (store.Watch), which is also how it
// learns that a turn ended; when one of its own actions finishes; and on a
// timer, for the forge interval, the next retry and a wrapper that died
// without a word.
//
// Ensure starts the engine detached and Stop asks it to exit. One engine
// runs per repo: it holds a flock on engine.lock in the state directory,
// which the kernel drops when it dies.
package engine
