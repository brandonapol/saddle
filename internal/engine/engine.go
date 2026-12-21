package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/brandonapol/saddle/internal/config"
	"github.com/brandonapol/saddle/internal/core"
	"github.com/brandonapol/saddle/internal/forge"
	"github.com/brandonapol/saddle/internal/git"
	"github.com/brandonapol/saddle/internal/store"
	"github.com/brandonapol/saddle/internal/triage"
	"github.com/brandonapol/saddle/internal/turn"
)

// Options is what an engine is told.
type Options struct {
	StateDir string      // saddle's state directory: <repo>/.saddle. Required.
	Exe      string      // the saddle binary whose `turn` runs a turn; this one when empty
	Build    string      // this binary's build id
	Repo     git.Repo    // where worktrees are made
	Forge    forge.Forge // nil: there is no forge to observe, and nothing is published

	// Config is config.toml as it was when the engine started; the engine
	// reads the file again whenever its mtime changes. It reads [limits],
	// [forge] interval, [turn], [route], [providers], [repo] and [merge]
	// method and fix_attempts, and what Repo takes from it.
	Config config.Config
	// CheckSlots is the directory of the machine's check slots; "" is
	// saddle/checks under the user's state directory.
	CheckSlots string

	Wait  time.Duration // how long to wait for another engine to give up the lock
	Clock turn.Clock    // nil is the real clock
	Log   io.Writer     // what the engine did, one line each; nil is nowhere

	// Jev is asked who has to answer each worker's question (#992); nil is
	// no triage. Its key is read for each call, not kept.
	Jev triage.Jev

	// Preflight is doctor, run once in the background when the engine starts.
	Preflight func(context.Context)

	desktop func(ctx context.Context, text string) error // tests: in place of the desktop notification

	// Step and Tick are for tests and the soak. Step is called between the
	// steps of an action, and after each one. Tick is called at the end of
	// each tick with its time, the newest event it read, the actions it
	// launched and the actions that were in flight when it began: a tick
	// with neither, at a cursor, means nothing was left to do as of then.
	Step func(string)
	Tick func(now, cursor int64, launched, busy int)
}

// ErrRunning means another engine holds this repo's lock.
var ErrRunning = errors.New("an engine is already running for this repo")

// alivePoll is how often running turns are looked at when nothing else
// wakes the engine: a wrapper that was killed writes nothing.
const alivePoll = 5 * time.Second

type realClock struct{}

func (realClock) Now() time.Time                         { return time.Now() }
func (realClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

// Engine is one running engine. Everything it knows between ticks that is
// not in the database is here, and all of it can be lost: the in-flight set,
// the last forge read and when the heartbeat was last written.
type Engine struct {
	s      *store.Store
	o      Options
	config string        // Observation.Config
	wake   chan struct{} // an action finished
	wg     sync.WaitGroup
	beatAt int64     // when the heartbeat was last written; only the loop touches it
	cfgAt  time.Time // config.toml's mtime when it was last read; only the loop touches it

	logMu   sync.Mutex     // held to probe, start or close a turn: each takes the attempt log's lock
	spawned map[int64]bool // attempts this engine has started a wrapper for

	mu        sync.Mutex      // also guards o.Config and o.Repo, which reload replaces
	busy      map[string]bool // lanes with an action in flight: one per task
	read      core.ForgeRead  // the last read of the forge; At is 0 when it must be read again
	changes   int             // how many times saddle changed what the forge would say
	rulesRead bool            // this engine has read the repo's rules from the forge
	ticketsAt int64           // when the tickets were last synced, Unix milliseconds
	over      []string        // the providers past the share budget, as the last tick found them
}

// Run is the engine: it takes the repo's lock, then observes, plans and
// applies until ctx ends or engine_stop asks it to go. It returns ErrRunning
// when another engine keeps the lock for longer than o.Wait. Running turns
// are not its children and carry on after it returns.
func Run(ctx context.Context, s *store.Store, o Options) error {
	if o.Config.Limits.Workers <= 0 || o.Config.Forge.Interval <= 0 {
		return errors.New("engine.Options.Config is not a loaded config: use config.Load")
	}
	if o.Clock == nil {
		o.Clock = realClock{}
	}
	if o.desktop == nil {
		o.desktop = desktop
	}
	if o.Exe == "" {
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		o.Exe = exe
	}
	lock, err := acquire(ctx, o.StateDir, o.Wait)
	if err != nil {
		return err
	}
	defer lock.Close() // after every action has returned
	e := &Engine{s: s, o: o, wake: make(chan struct{}, 1), busy: map[string]bool{}, spawned: map[int64]bool{},
		config: fmt.Sprint(o.Build, o.Config, o.Repo)}
	ctx, cancel := context.WithCancel(ctx)
	defer e.wg.Wait()
	defer cancel() // actions are idempotent: one cut short here is planned again
	err = s.Tx(ctx, func(x *store.Tx) error {
		if v, _, err := x.Setting(store.EngineStop); err != nil {
			return err
		} else if v.Value != "" {
			if err := x.Set(store.EngineStop, "", "engine"); err != nil {
				return err
			}
		}
		return x.PutHeartbeat(store.Heartbeat{Build: o.Build, PID: os.Getpid(), At: x.Now()})
	})
	var watch <-chan struct{}
	if err == nil {
		watch, err = s.Watch(ctx, 50*time.Millisecond)
	}
	if err != nil {
		if ctx.Err() != nil {
			return nil // told to go before it began
		}
		return err
	}
	e.logf("engine %s started", o.Build)
	if o.Preflight != nil {
		e.wg.Go(func() { o.Preflight(ctx) })
	}
	for ctx.Err() == nil {
		next, stop, err := e.tick(ctx)
		if stop {
			e.logf("engine %s stopping: %s is set", o.Build, store.EngineStop)
			return nil
		}
		if err != nil && ctx.Err() == nil {
			e.logf("tick: %v", err)
		}
		select {
		case <-ctx.Done():
		case <-watch:
		case <-e.wake:
		case <-o.Clock.After(next.Sub(o.Clock.Now())):
		}
	}
	return nil
}

// acquire takes the engine's lock, waiting up to wait for a holder to go.
func acquire(ctx context.Context, stateDir string, wait time.Duration) (*os.File, error) {
	f, err := store.OpenLock(stateDir)
	if err != nil {
		return nil, err
	}
	for deadline := time.Now().Add(wait); ; time.Sleep(20 * time.Millisecond) {
		if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil {
			return f, nil
		}
		if ctx.Err() != nil || !time.Now().Before(deadline) {
			_ = f.Close()
			return nil, ErrRunning
		}
	}
}

func (e *Engine) cfg() config.Config {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.o.Config
}

func (e *Engine) repo() git.Repo {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.o.Repo
}

// reload reads config.toml again when its mtime is not the one last seen.
// A file that does not load keeps the last good config, and why is the
// config_error setting, which status shows. An engine that was started
// with no file keeps the config it was given until there is one.
func (e *Engine) reload(ctx context.Context) error {
	var at time.Time
	if info, err := os.Stat(filepath.Join(e.o.StateDir, "config.toml")); err == nil {
		at = info.ModTime()
	}
	if at.Equal(e.cfgAt) {
		return nil
	}
	cfg, err := config.Load(e.o.StateDir)
	problem := ""
	if err != nil {
		problem = err.Error()
	} else {
		e.mu.Lock()
		e.o.Config = cfg
		e.o.Repo.Base, e.o.Repo.Setup, e.o.Repo.Include, e.o.Repo.Regenerate = cfg.Repo.Base, cfg.Worktree.Setup, cfg.Worktree.Include, cfg.Merge.Regenerate
		e.config = fmt.Sprint(e.o.Build, cfg, e.o.Repo)
		e.mu.Unlock()
	}
	e.logf("config.toml read again: %s", cmp.Or(problem, "loaded"))
	if err := e.s.Tx(ctx, func(x *store.Tx) error { return x.Set(store.ConfigError, problem, "engine") }); err != nil {
		return err // cfgAt is as it was: the next tick reads the file again
	}
	e.cfgAt = at
	return nil
}

func (e *Engine) logf(format string, args ...any) {
	if e.o.Log != nil {
		fmt.Fprintf(e.o.Log, format+"\n", args...)
	}
}

// tick is one observe, plan, apply. It returns when the next is due if
// nothing wakes the engine sooner, and whether it was asked to stop.
func (e *Engine) tick(ctx context.Context) (next time.Time, stop bool, err error) {
	began := e.o.Clock.Now()
	if err := e.reload(ctx); err != nil {
		return began.Add(alivePoll), false, err
	}
	cfg := e.cfg()
	// The tasks with an action in flight before the world is read. They get
	// no action this tick, even if theirs has finished by the time the plan
	// is made: what was observed of them may be from before its last write.
	e.mu.Lock()
	busy := maps.Clone(e.busy)
	e.mu.Unlock()
	snap, err := e.s.Snapshot(ctx, 0)
	if err != nil {
		return began.Add(alivePoll), false, err
	}
	if v := snap.Settings[store.EngineStop].Value; v != "" && v != e.o.Build {
		return began, true, nil
	}
	obs, err := e.observed(ctx, snap, began)
	if err != nil {
		return began.Add(alivePoll), false, err
	}
	plan := core.Plan(obs)
	if e.o.Forge != nil {
		plan = append(plan, e.forgeRead(obs), e.ticketSync(obs))
	}
	// The retries nothing plans any more are cleared below. Without a current
	// read of the forge nothing about PRs is planned at all, so that is no
	// sign a PR's action is done with: its retry, and its backoff, stay
	// until a read says (#1083).
	failed := map[string]bool{}
	for _, r := range snap.Retries {
		if obs.Forge.At != 0 || !core.IsPRAction(r.Key) {
			failed[r.Key] = true
		}
	}
	wait := cfg.Forge.Interval
	if len(obs.Attempts) > 0 {
		wait = min(wait, alivePoll)
	}
	launched := 0
	for _, a := range plan {
		if delete(failed, a.Key()); a.After > obs.Now {
			wait = min(wait, time.Duration(a.After-obs.Now)*time.Millisecond)
		} else if !busy[lane(a)] {
			e.launch(ctx, a)
			launched++
		}
	}
	if e.o.Tick != nil {
		e.o.Tick(obs.Now, snap.Cursor, launched, len(busy))
	}
	// What the tick itself writes: retries nothing plans any more go, and
	// the heartbeat is written when the tick did something or it is old.
	beat := launched > 0 || obs.Now-e.beatAt >= cfg.Forge.Interval.Milliseconds()
	next = began.Add(wait)
	if len(failed) == 0 && !beat {
		return next, false, nil
	}
	return next, false, e.s.Tx(ctx, func(x *store.Tx) error {
		for key := range failed {
			if err := x.ClearRetry(key); err != nil {
				return err
			}
		}
		if !beat {
			return nil
		}
		e.beatAt = obs.Now
		took := e.o.Clock.Now().Sub(began).Milliseconds()
		return x.PutHeartbeat(store.Heartbeat{Build: e.o.Build, PID: os.Getpid(), At: obs.Now, TookMS: took})
	})
}

// slots is how many workers may be working at once: the workers setting,
// whose stored value is given, else [limits] workers.
func (e *Engine) slots(setting string) int {
	if n, err := strconv.Atoi(setting); err == nil && n > 0 {
		return n
	}
	return e.cfg().Limits.Workers
}

// observe turns one snapshot, the wrappers' locks and the last forge read
// into what Plan decides from.
func (e *Engine) observe(snap store.Snapshot, now int64) core.Observation {
	o := core.Observation{Now: now, Slots: e.slots(snap.Settings[store.Workers].Value), Config: e.config, Routes: e.routes(),
		Providers: e.providers(snap), OutTold: snap.Settings[store.ProvidersOut].Value}
	for _, t := range snap.Live {
		o.Tasks = append(o.Tasks, e.observedTask(snap, t))
		o.Tasks[len(o.Tasks)-1].PRClosed = prClosed(snap, t.ID)
	}
	for _, t := range snap.Closed {
		o.Closed = append(o.Closed, e.observedTask(snap, t))
	}
	e.logMu.Lock()
	for _, a := range snap.Running {
		alive, started := probe(turn.LogPath(e.o.StateDir, a.Task, a.ID))
		o.Attempts = append(o.Attempts, core.ObservedAttempt{ID: a.ID, Task: a.Task, Alive: alive, Started: started})
	}
	e.logMu.Unlock()
	for _, r := range snap.Retries {
		o.Retries = append(o.Retries, core.ObservedRetry{Key: r.Key, Hash: r.InputsHash, NextAt: r.NextAt,
			Attempts: r.Attempts, Since: r.Since, LastError: r.LastError})
	}
	o.AlertAfter = e.cfg().Limits.ActionAlertAfter.Milliseconds()
	o.Automerge = snap.Settings["automerge"].Value != "off"
	e.mu.Lock()
	o.Forge = e.read
	e.mu.Unlock()
	e.observeInbox(&o, snap)
	o.Loops, o.BaseChecks = snap.Loops, snap.Settings[baseChecks].Value
	return o
}

// probe reads an attempt's state from its log without changing anything: a
// wrapper holds the log's lock for as long as it lives, and a log with
// anything in it means a wrapper ran.
func probe(log string) (alive, started bool) {
	f, err := os.Open(log)
	if err != nil {
		return false, false
	}
	defer f.Close()
	if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return true, true
	}
	info, err := f.Stat()
	return false, err == nil && info.Size() > 0
}

// lane is what an action must have to itself while it is applied: its task,
// or for an action on no task, its kind.
func lane(a core.Action) string {
	if a.Task != 0 {
		return fmt.Sprintf("t%d", a.Task)
	}
	return a.Key()
}

// launch applies an action on its own goroutine. A failure, a panic
// included, becomes the action's retries row; a success clears it.
func (e *Engine) launch(ctx context.Context, a core.Action) {
	lane := lane(a)
	e.mu.Lock()
	e.busy[lane] = true
	e.mu.Unlock()
	e.wg.Go(func() {
		defer func() {
			e.mu.Lock()
			delete(e.busy, lane)
			e.mu.Unlock()
			select {
			case e.wake <- struct{}{}:
			default:
			}
		}()
		err := e.guarded(ctx, a)
		e.step("applied " + a.Key())
		if ctx.Err() != nil {
			return // the engine is going: the action was cut short, it did not fail
		}
		e.logf("%s: %v", a.Key(), cmp.Or[any](err, "done"))
		if serr := e.settle(ctx, a, err); serr != nil {
			e.logf("%s: recording the result: %v", a.Key(), serr)
		}
	})
}

// guarded applies an action under its deadline and turns a panic into an
// error and an event.
func (e *Engine) guarded(ctx context.Context, a core.Action) (err error) {
	ap, ok := appliers[a.Do]
	if !ok {
		return fmt.Errorf("no apply function for the action %q", a.Do)
	}
	ctx, cancel := context.WithTimeout(ctx, ap.deadline)
	defer cancel()
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v", r)
			_ = e.s.Tx(context.WithoutCancel(ctx), func(x *store.Tx) error {
				return x.AddEvent(a.Task, "engine_panic", a.Key()+": "+fmt.Sprint(r))
			})
		}
	}()
	return ap.fn(e, ctx, a)
}

// settle records how an action went: nothing is given up on, a failure only
// waits longer each time while its inputs stay the same.
func (e *Engine) settle(ctx context.Context, a core.Action, failure error) error {
	return e.s.Tx(ctx, func(x *store.Tx) error {
		r, ok, err := x.Retry(a.Key())
		if err != nil || (failure == nil && !ok) {
			return err
		}
		if failure == nil {
			return x.ClearRetry(a.Key())
		}
		n, since := 1, x.Now()
		if ok && r.InputsHash == a.Hash() {
			n = r.Attempts + 1
			if r.Since > 0 {
				since = r.Since
			}
		}
		if err := x.PutRetry(store.Retry{Key: a.Key(), InputsHash: a.Hash(), Attempts: n, Since: since,
			NextAt: x.Now() + core.Backoff(n), LastError: failure.Error()}); err != nil {
			return err
		}
		// A run of failures is on record from its first: success deletes the
		// retry, and without this its error would be lost (#1052).
		if n == 1 {
			if err := x.AddEvent(a.Task, "action_failed", fmt.Sprintf("%s failed: %s", a.Key(), failure)); err != nil {
				return err
			}
		}
		// Once it has lasted long enough the orchestrator is told, once per
		// run; the owner is told by notifyOwner, from the same retry row.
		if after := e.cfg().Limits.ActionAlertAfter.Milliseconds(); after > 0 && x.Now()-since >= after {
			line := core.ObservedRetry{Key: a.Key(), Attempts: n, Since: since, LastError: failure.Error()}.Line(x.Now())
			if _, err := x.WakeOrchestrator("failing", fmt.Sprintf("failing:%s:%d", a.Key(), since), "A failing action: "+line+
				"\nQuote its error to the owner; do not guess, and do not kill the task to free its slot unless the owner says so."); err != nil {
				return err
			}
		}
		// An action that cannot succeed gives the task's slot back: the task
		// is blocked, and retry sends it to work again.
		if limit := e.cfg().Limits.ActionFailures; limit > 0 && n >= limit && a.Task != 0 && core.GivesUp(a.Do) {
			_, _, err := x.Transition(a.Task, core.Event{Kind: core.ActionFailed})
			var illegal *core.IllegalError
			if errors.As(err, &illegal) { // it moved on: nothing to give up
				return nil
			}
			if err != nil {
				return err
			}
			return x.AddEvent(a.Task, "action_failed", fmt.Sprintf("%s failed %d times in a row: %s", a.Key(), n, failure))
		}
		return nil
	})
}
