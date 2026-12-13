package engine

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/brandonapol/saddle/internal/acp"
	"github.com/brandonapol/saddle/internal/config"
	"github.com/brandonapol/saddle/internal/core"
	"github.com/brandonapol/saddle/internal/driver"
	"github.com/brandonapol/saddle/internal/driver/fake"
	"github.com/brandonapol/saddle/internal/forge"
	forgefake "github.com/brandonapol/saddle/internal/forge/fake"
	"github.com/brandonapol/saddle/internal/git"
	"github.com/brandonapol/saddle/internal/mcp"
	"github.com/brandonapol/saddle/internal/store"
	"github.com/brandonapol/saddle/internal/turn"
)

var bg = context.Background()

// The test binary is also the saddle binary the engine runs: `turn` is the
// real wrapper on the fake driver, `engine` is the real engine and `mcp` the
// real MCP server, each as cmd/saddle runs it.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 {
		registerFake()
		switch os.Args[1] {
		case "turn":
			os.Exit(wrapper(os.Args[2:]))
		case "mcp":
			os.Exit(mcp.Main(bg, os.Getenv, "test", os.Stdin, os.Stdout, os.Stderr))
		case "acp":
			os.Exit(acp.Main(bg, os.Args[2:], os.Stdin, os.Stdout, os.Stderr))
		case "engine":
			os.Exit(detached(os.Args[2:]))
		}
	}
	dir, err := os.MkdirTemp("", "engine-test")
	if err != nil {
		panic(err)
	}
	bin := filepath.Join(dir, "saddle-fake")
	build := exec.Command("go", "build", "-o", bin, "github.com/brandonapol/saddle/internal/driver/fake/saddle-fake")
	if out, err := build.CombinedOutput(); err != nil {
		panic(fmt.Sprintf("build the fake CLI: %v\n%s", err, out))
	}
	// Wrappers inherit these: the fake CLI, and a git that reads no config
	// outside the test.
	for k, v := range map[string]string{
		fake.BinEnv: bin, "GIT_CONFIG_GLOBAL": os.DevNull, "GIT_CONFIG_SYSTEM": os.DevNull,
		"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.com",
		"GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@example.com",
	} {
		_ = os.Setenv(k, v)
	}
	registerFake()
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// registerFake gives the engine and its wrappers the fake driver; the real
// drivers register themselves, as in cmd/saddle.
func registerFake() {
	if d, ok := fake.FromEnv(os.Getenv); ok {
		driver.Register(d)
		if d.As = os.Getenv("ENGINE_TEST_SECOND"); d.As != "" { // a second provider, for the tests that route to two
			driver.Register(d)
		}
	}
}

// wrapper is `saddle turn`, as cmd/saddle has it, on the fake driver.
func wrapper(args []string) int {
	fs := flag.NewFlagSet("turn", flag.ContinueOnError)
	o := turn.Options{}
	o.Flags(fs)
	fs.StringVar(&o.StateDir, "state", "", "")
	logFD := fs.Int("log-fd", 0, "")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	attempt, _ := strconv.ParseInt(fs.Arg(0), 10, 64)
	syscall.CloseOnExec(*logFD)
	o.Log = os.NewFile(uintptr(*logFD), "attempt log")
	self, _ := os.Executable()
	o.MCP = []string{self, "mcp"}
	s, err := store.Open(o.StateDir)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer s.Close()
	ctx, cancel := signalContext()
	defer cancel()
	if err := turn.Run(ctx, s, attempt, o); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

// detached is `saddle engine --foreground`, as Ensure starts it.
func detached(args []string) int {
	fs := flag.NewFlagSet("engine", flag.ContinueOnError)
	o := Options{Build: os.Getenv("ENGINE_TEST_BUILD")}
	fs.Bool("foreground", false, "")
	fs.StringVar(&o.StateDir, "state", "", "")
	fs.DurationVar(&o.Wait, "wait", 0, "")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	o.Config, _ = config.Load(o.StateDir)
	s, err := store.Open(o.StateDir)
	if err != nil {
		return 1
	}
	defer s.Close()
	ctx, cancel := signalContext()
	defer cancel()
	if err := Run(ctx, s, o); err != nil {
		return 1
	}
	return 0
}

func signalContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(bg, syscall.SIGTERM, syscall.SIGINT)
}

// clock is the engine's time in a test. It moves only when the test says.
type clock struct {
	mu      sync.Mutex
	now     time.Time
	waiters map[chan time.Time]time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	ch := make(chan time.Time, 1)
	if d <= 0 {
		ch <- c.now
	} else {
		c.waiters[ch] = c.now.Add(d)
	}
	return ch
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	for ch, at := range c.waiters {
		if !at.After(c.now) {
			ch <- c.now
			delete(c.waiters, ch)
		}
	}
}

// world is a repo with an origin, a state directory and a fake clock.
type world struct {
	t     *testing.T
	s     *store.Store
	state string
	clock *clock
	o     Options

	mu    sync.Mutex
	ticks []tick
}

type tick struct {
	now     int64
	applied int
}

func sh(t *testing.T, dir, command string) string {
	t.Helper()
	cmd := exec.Command("sh", "-c", command)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v\n%s", command, err, out)
	}
	return strings.TrimSpace(string(out))
}

func newWorld(t *testing.T) *world {
	t.Helper()
	root := t.TempDir()
	sh(t, root, "git init -q --bare -b main origin.git && git clone -q origin.git main 2>/dev/null")
	repo := filepath.Join(root, "main")
	sh(t, repo, "git checkout -q -b main && echo one > a.txt && git add . && git commit -q -m first && git push -q origin main")
	w := &world{t: t, state: filepath.Join(repo, ".saddle"),
		clock: &clock{now: time.UnixMilli(1_700_000_000_000), waiters: map[chan time.Time]time.Time{}}}
	s, err := store.Open(w.state)
	if err != nil {
		t.Fatal(err)
	}
	s.Now = w.clock.Now
	w.s = s
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(w.state) // there is no config.toml: the defaults
	if err != nil {
		t.Fatal(err)
	}
	w.o = Options{StateDir: w.state, Exe: self, Build: "test", Clock: w.clock, Config: cfg,
		Repo: git.Repo{Dir: repo, Worktrees: filepath.Join(w.state, "worktrees")}}
	w.o.Tick = func(now, _ int64, applied, _ int) {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.ticks = append(w.ticks, tick{now, applied})
	}
	// Registered first, so it runs last: no turn outlives its test.
	t.Cleanup(func() {
		for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
			alive := 0
			for _, a := range w.snap().Running {
				if a.PID > 0 {
					_ = syscall.Kill(a.PID, syscall.SIGKILL)
				}
				// Once the wrapper is dead this ends the attempt and kills its CLI.
				if up, err := turn.Alive(bg, s, w.state, a.ID); up || err != nil {
					alive++
				}
			}
			if alive == 0 {
				break
			}
		}
		_ = s.Close()
	})
	return w
}

func (w *world) tx(fn func(*store.Tx) error) {
	w.t.Helper()
	if err := w.s.Tx(bg, fn); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) snap() store.Snapshot {
	w.t.Helper()
	snap, err := w.s.Snapshot(bg, 1)
	if err != nil {
		w.t.Fatal(err)
	}
	return snap
}

// spawn makes a worker task whose turns play script on the fake driver.
func (w *world) spawn(title string, script fake.Script) int64 {
	w.t.Helper()
	var id int64
	w.tx(func(x *store.Tx) error {
		task, err := x.CreateTask(store.Task{Title: title, Prompt: script.Prompt(), Provider: "fake"})
		id = task.ID
		return err
	})
	return id
}

// start runs an engine and returns how to stop it and wait for it.
func (w *world) start(o Options) (stop func() error) {
	ctx, cancel := context.WithCancel(bg)
	done := make(chan error, 1)
	go func() { done <- Run(ctx, w.s, o) }()
	var once sync.Once
	var err error
	stop = func() error {
		once.Do(func() {
			cancel()
			err = <-done
		})
		return err
	}
	w.t.Cleanup(func() { _ = stop() })
	return stop
}

// until waits for the database to say something. It is the only waiting the
// tests do: the engine's own time is the fake clock.
func (w *world) until(what string, cond func(store.Snapshot) bool) store.Snapshot {
	w.t.Helper()
	for deadline := time.Now().Add(60 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		snap := w.snap()
		if cond(snap) {
			return snap
		}
		if time.Now().After(deadline) {
			logs, _ := filepath.Glob(filepath.Join(w.state, "logs", "*", "*.jsonl"))
			for _, l := range logs {
				data, _ := os.ReadFile(l)
				w.t.Logf("%s:\n%s", l, data)
			}
			w.t.Fatalf("timed out waiting until %s\nlive: %+v\nrunning: %+v\nretries: %+v", what, snap.Live, snap.Running, snap.Retries)
		}
	}
}

// settled waits for a tick that began at the clock's present time and
// reports how many actions it applied. The write is what wakes the engine.
func (w *world) settled() int {
	w.t.Helper()
	now := w.clock.Now().UnixMilli()
	w.mu.Lock()
	from := len(w.ticks)
	w.mu.Unlock()
	w.tx(func(x *store.Tx) error { return x.AddEvent(0, "test", "wake") })
	for deadline := time.Now().Add(60 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		w.mu.Lock()
		for _, tk := range w.ticks[from:] {
			if tk.now == now {
				w.mu.Unlock()
				return tk.applied
			}
		}
		w.mu.Unlock()
		if time.Now().After(deadline) {
			w.t.Fatal("timed out waiting for a tick")
		}
	}
}

// attempt reads an attempt; the zero Attempt if there is none.
func (w *world) attempt(id int64) (a store.Attempt) {
	w.t.Helper()
	w.tx(func(x *store.Tx) (err error) {
		if a, err = x.Attempt(id); errors.Is(err, store.ErrNotFound) {
			return nil
		}
		return err
	})
	return a
}

func task(snap store.Snapshot, id int64) store.Task {
	for _, t := range append(snap.Live, snap.Ended...) {
		if t.ID == id {
			return t
		}
	}
	return store.Task{}
}

func retry(snap store.Snapshot, key string) (store.Retry, bool) {
	for _, r := range snap.Retries {
		if r.Key == key {
			return r, true
		}
	}
	return store.Retry{}, false
}

// finished: the worker called finish, its turn is over, and the engine has
// tried to publish. Nothing is left for these tests' engine to do.
func finished(id int64) func(store.Snapshot) bool {
	return func(snap store.Snapshot) bool {
		t := task(snap, id)
		_, tried := retry(snap, fmt.Sprintf("publish:t%d", id))
		return t.State == "working" && t.Reason == "publishing" && len(snap.Running) == 0 && tried
	}
}

// wantOnce checks that the task was done exactly once: one slot, one
// worktree, one attempt that ran to its end, one finish.
func (w *world) wantOnce(id int64) {
	w.t.Helper()
	snap := w.snap()
	t := task(snap, id)
	if t.Worktree == "" || t.Branch == "" {
		w.t.Fatalf("task has no worktree stored: %+v", t)
	}
	if _, err := os.Stat(filepath.Join(t.Worktree, "a.txt")); err != nil {
		w.t.Errorf("the worktree is not a checkout of base: %v", err)
	}
	if list := sh(w.t, w.o.Repo.Dir, "git worktree list --porcelain | grep -c '^worktree '"); list != "2" {
		w.t.Errorf("%s worktrees; want the main checkout and one", list)
	}
	if entries, _ := os.ReadDir(w.o.Repo.Worktrees); len(entries) != 1 {
		w.t.Errorf("%d directories under worktrees; want 1", len(entries))
	}
	w.tx(func(x *store.Tx) error {
		a, err := x.Attempt(1)
		if err != nil || a.Task != id || a.Outcome != "ok" {
			w.t.Errorf("attempt 1 = %+v, %v; want it ended ok for t%d", a, err, id)
		}
		if _, err := x.Attempt(2); !errors.Is(err, store.ErrNotFound) {
			w.t.Errorf("a second attempt exists (%v): a turn was duplicated", err)
		}
		return nil
	})
	count := map[string]int{}
	for _, e := range snap.Events {
		if e.Task == id {
			count[e.Kind]++
		}
	}
	for _, kind := range []string{"slot_granted", "worktree", "finished", "turn_ended"} {
		if count[kind] != 1 {
			w.t.Errorf("%d %s events; want exactly 1 (all: %v)", count[kind], kind, count)
		}
	}
}

func TestEngineTakesATaskFromReadyToFinish(t *testing.T) {
	w := newWorld(t)
	id := w.spawn("Add a thing", fake.Finishes())
	w.start(w.o)
	w.until("the task has finished", finished(id))
	w.wantOnce(id)
	w.tx(func(x *store.Tx) error {
		f, ok, err := x.Finish(id)
		if !ok || f.Status != "done" || f.PRTitle == "" {
			t.Errorf("finish = %+v, %v; want the worker's done, with its PR title, stored by the MCP server", f, ok)
		}
		return err
	})
	snap := w.snap()
	if r, _ := retry(snap, "publish:t1"); !strings.Contains(r.LastError, "publishing needs a forge") || r.NextAt != w.clock.Now().UnixMilli()+1000 {
		t.Errorf("publish retry = %+v; want the error of an engine with no forge, due in a second", r)
	}
	if hb, ok := snap.Heartbeat(); !ok || hb.Build != "test" || hb.PID != os.Getpid() || hb.At != w.clock.Now().UnixMilli() {
		t.Errorf("heartbeat = %+v, %v; want this engine's, at the clock's time", hb, ok)
	}
}

// Doctor runs once when the engine starts, in the background: a preflight
// that never returns holds up neither the first tick nor a task, and it is
// told to stop when the engine is.
func TestThePreflightRunsOnceAndBlocksNothing(t *testing.T) {
	w := newWorld(t)
	id := w.spawn("Add a thing", fake.Finishes())
	started, stopped := make(chan struct{}, 2), make(chan struct{})
	w.o.Preflight = func(ctx context.Context) {
		started <- struct{}{}
		<-ctx.Done()
		close(stopped)
	}
	stop := w.start(w.o)
	w.until("the task has finished while the preflight is still running", finished(id))
	select {
	case <-started:
	case <-time.After(30 * time.Second):
		t.Fatal("the engine never ran the preflight")
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-stopped:
	default:
		t.Error("the engine returned before its preflight had")
	}
	if len(started) != 0 {
		t.Error("the preflight ran more than once")
	}
}

// A turn's prompt is the task's undelivered messages: they are marked as
// delivered by the attempt in the transaction that records it.
func TestATurnIsStartedWithTheTasksPendingMessages(t *testing.T) {
	w := newWorld(t)
	id := w.spawn("Add a thing", fake.Hangs())
	w.tx(func(x *store.Tx) error {
		_, err := x.Send(store.Message{To: id, Sender: "owner", Body: "and mind the tests"})
		return err
	})
	w.start(w.o)
	// With a message after it the prompt is no script, so the fake CLI plays
	// its default turn, which ends without finishing, twice.
	w.until("both turns ended", func(snap store.Snapshot) bool { return task(snap, id).State == "blocked" })
	w.tx(func(x *store.Tx) error {
		first, err := x.Delivered(1)
		if len(first) != 1 || first[0].Body != "and mind the tests" {
			t.Errorf("attempt 1 was started to deliver %+v; want the owner's message", first)
		}
		if second, _ := x.Delivered(2); len(second) != 1 || second[0].Body != core.Unfinished {
			t.Errorf("attempt 2 was given %+v; want only the engine's note that the turn ended without finish", second)
		}
		return err
	})
}

// The test the ticket turns on: kill the engine after the n-th step, for
// every n, and a new engine finishes the task having repeated nothing.
func TestCrashAtEveryStepRepeatsNothing(t *testing.T) {
	var seen []string
	for n := 1; ; n++ {
		w := newWorld(t)
		id := w.spawn("Add a thing", fake.Finishes())
		ctx, cancel := context.WithCancel(bg)
		killed := make(chan string, 1)
		var mu sync.Mutex
		steps := 0
		o := w.o
		o.Step = func(name string) {
			if strings.Contains(name, "close") {
				return // a turn that ends as it is observed is closed, or not: not a step of this sequence
			}
			mu.Lock()
			steps++
			hit := steps == n
			mu.Unlock()
			if hit {
				killed <- name
				cancel()         // the loop stops,
				runtime.Goexit() // and this action goes no further
			}
		}
		done := make(chan error, 1)
		go func() { done <- Run(ctx, w.s, o) }()
		var at string
		for at == "" {
			select {
			case at = <-killed:
			case <-time.After(5 * time.Millisecond):
				if finished(id)(w.snap()) {
					at = "never"
				}
			}
		}
		cancel()
		if err := <-done; err != nil {
			t.Fatalf("kill %d (%s): the engine returned %v", n, at, err)
		}
		if at == "never" {
			w.wantOnce(id)
			break
		}
		seen = append(seen, at)
		w.start(w.o)
		w.until(fmt.Sprintf("the task has finished after a kill at step %d (%s)", n, at), finished(id))
		w.wantOnce(id)
		if t.Failed() {
			t.Fatalf("after a kill at step %d (%s)", n, at)
		}
	}
	want := []string{"applied start_turn:t1", "worktree made", "worktree stored", "applied create_worktree:t1",
		"attempt recorded", "turn started", "applied start_turn:t1", "applied publish:t1"}
	if fmt.Sprint(seen) != fmt.Sprint(want) {
		t.Errorf("killed at\n %q\nwant every step:\n %q", seen, want)
	}
}

func TestOfTwoEnginesStartedAtOnceOneRuns(t *testing.T) {
	w := newWorld(t)
	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	results := make(chan error, 2)
	for range 2 {
		go func() { results <- Run(ctx, w.s, w.o) }()
	}
	if err := <-results; !errors.Is(err, ErrRunning) {
		t.Fatalf("the first engine to return gave %v; want ErrRunning", err)
	}
	if !Running(w.state) {
		t.Error("Running is false while an engine holds the lock")
	}
	select {
	case err := <-results:
		t.Fatalf("the second engine returned too (%v): none is running", err)
	default:
	}
	cancel()
	if err := <-results; err != nil {
		t.Fatalf("the engine that ran returned %v", err)
	}
	// The lock went with it: the next engine starts.
	stop := w.start(w.o)
	w.until("the next engine beats", func(store.Snapshot) bool { return Running(w.state) })
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if Running(w.state) {
		t.Error("Running is true with no engine")
	}
}

func TestAFailedActionBacksOffAndStartsAgainWhenItsInputsChange(t *testing.T) {
	w := newWorld(t)
	origin := filepath.Join(filepath.Dir(w.o.Repo.Dir), "origin.git")
	if err := os.Rename(origin, origin+".away"); err != nil { // the fetch fails
		t.Fatal(err)
	}
	id := w.spawn("Add a thing", fake.Finishes())
	w.start(w.o)
	const key = "create_worktree:t1"
	attempts := func(n int) func(store.Snapshot) bool {
		return func(snap store.Snapshot) bool {
			r, ok := retry(snap, key)
			return ok && r.Attempts == n && r.NextAt > w.clock.Now().UnixMilli()
		}
	}
	due := func(snap store.Snapshot) int64 {
		r, _ := retry(snap, key)
		return r.NextAt - w.clock.Now().UnixMilli()
	}
	snap := w.until("the first failure is recorded", attempts(1))
	if r, _ := retry(snap, key); due(snap) != 1000 || !strings.Contains(r.LastError, "fetch") {
		t.Fatalf("retry = %+v; want it due in 1s with git's error", r)
	}
	w.clock.advance(999 * time.Millisecond)
	if n := w.settled(); n != 0 {
		t.Fatalf("a tick 1ms before the retry was due applied %d actions", n)
	}
	w.clock.advance(time.Millisecond)
	if snap = w.until("the second failure is recorded", attempts(2)); due(snap) != 2000 {
		t.Fatalf("second retry due in %dms; want 2000", due(snap))
	}
	w.clock.advance(2 * time.Second)
	if snap = w.until("the third failure is recorded", attempts(3)); due(snap) != 4000 {
		t.Fatalf("third retry due in %dms; want 4000", due(snap))
	}
	// An input changes: the action is applied at once and counts from one.
	w.tx(func(x *store.Tx) error {
		task, err := x.Task(id)
		if err != nil {
			return err
		}
		task.Title = "Add another thing"
		return x.PutTask(task, "retitled", task.Title)
	})
	if snap = w.until("the retry starts again", attempts(1)); due(snap) != 1000 {
		t.Fatalf("after its inputs changed the retry is due in %dms; want 1000", due(snap))
	}
	// The cause goes away: the next retry succeeds and its row goes.
	if err := os.Rename(origin+".away", origin); err != nil {
		t.Fatal(err)
	}
	w.clock.advance(time.Second)
	snap = w.until("the task has finished", finished(id))
	if _, ok := retry(snap, key); ok {
		t.Error("the retry row outlived the action's success")
	}
	w.wantOnce(id)
}

func TestAPanicInAnActionIsAnEventAndARetry(t *testing.T) {
	w := newWorld(t)
	id := w.spawn("Add a thing", fake.Finishes())
	var once sync.Once
	o := w.o
	o.Step = func(name string) {
		if name == "worktree made" {
			once.Do(func() { panic("boom") })
		}
	}
	w.start(o)
	snap := w.until("the panic is a retry", func(snap store.Snapshot) bool {
		_, ok := retry(snap, "create_worktree:t1")
		return ok
	})
	if r, _ := retry(snap, "create_worktree:t1"); r.LastError != "panic: boom" || r.Attempts != 1 {
		t.Errorf("retry = %+v; want the panic, once", r)
	}
	found := false
	for _, e := range snap.Events {
		found = found || (e.Kind == "engine_panic" && e.Task == id && strings.Contains(e.Data, "boom"))
	}
	if !found {
		t.Errorf("no engine_panic event for the task in %+v", snap.Events)
	}
	w.clock.advance(time.Second)
	w.until("the task has finished", finished(id))
	w.wantOnce(id)
}

func TestATurnWhoseWrapperWasKilledIsClosedAndTheTaskCarriesOn(t *testing.T) {
	w := newWorld(t)
	id := w.spawn("Hang", fake.Hangs())
	w.start(w.o)
	// The wrapper is killed only once it has stored the session. Killed
	// between reading the session from the stream and storing it, it leaves
	// a task with no session, whose next turn is a first turn: it gets the
	// brief again, which here is the script that hangs.
	snap := w.until("the turn's CLI is running and its session is stored", func(snap store.Snapshot) bool {
		return len(snap.Running) == 1 && snap.Running[0].PID > 0 && task(snap, id).Session != ""
	})
	if err := syscall.Kill(snap.Running[0].PID, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	for !func() bool { alive, _ := probe(turn.LogPath(w.state, id, 1)); return !alive }() {
		time.Sleep(time.Millisecond) // until the kernel has dropped the dead wrapper's lock
	}
	w.clock.advance(alivePoll) // nothing was written: only the timer finds it
	// The crash is the task's one unfinished turn. Its follow-up turn has no
	// script for a prompt, so the fake CLI's default turn ends it unfinished too.
	w.until("the dead attempt is closed and the follow-up turn has run", func(snap store.Snapshot) bool {
		return task(snap, id).State == "blocked" && task(snap, id).Reason == "turn_failed"
	})
	if a, b := w.attempt(1), w.attempt(2); a.Outcome != "crash" || b.Outcome != "ok" {
		t.Errorf("attempts ended %q then %q; want crash, then ok", a.Outcome, b.Outcome)
	}
}

// A wrapper that exits before it writes a line leaves its attempt looking
// never started, so it is started again: with a backoff, not in a loop.
func TestAWrapperThatExitsWithoutAWordIsStartedAgainWithABackoff(t *testing.T) {
	w := newWorld(t)
	w.spawn("Add a thing", fake.Finishes())
	o := w.o
	var err error
	if o.Exe, err = exec.LookPath("true"); err != nil {
		t.Skip(err)
	}
	w.start(o)
	snap := w.until("the second start is a retry", func(snap store.Snapshot) bool {
		_, ok := retry(snap, "start_turn:t1")
		return ok
	})
	if r, _ := retry(snap, "start_turn:t1"); !strings.Contains(r.LastError, "without a word") || r.Attempts != 1 {
		t.Errorf("retry = %+v; want one failure that says the wrapper exited without a word", r)
	}
	if n := w.settled(); n != 0 {
		t.Errorf("a tick before the retry was due applied %d actions", n)
	}
	if a := w.attempt(2); a.ID != 0 {
		t.Errorf("a second attempt was made: %+v", a)
	}
}

func TestStopEndsTheEngineAndTheNextOneClearsTheRequest(t *testing.T) {
	w := newWorld(t)
	id := w.spawn("Hang", fake.Hangs())
	stop := w.start(w.o)
	w.until("the turn's CLI is running", func(snap store.Snapshot) bool {
		return len(snap.Running) == 1 && snap.Running[0].PID > 0
	})
	if err := Stop(bg, w.s, w.state, true); err != nil {
		t.Fatal(err)
	}
	if err := stop(); err != nil || Running(w.state) {
		t.Fatalf("after Stop the engine returned %v, running %v", err, Running(w.state))
	}
	snap := w.until("down --turns interrupted the turn", func(snap store.Snapshot) bool { return len(snap.Running) == 0 })
	if got := task(snap, id); got.State != "working" || got.Reason != "message" {
		t.Errorf("task is %s: %s; want working: message, an interrupted turn", got.State, got.Reason)
	}
	// The request is not a latch: the next engine clears it and carries on.
	w.start(w.o)
	snap = w.until("the next engine starts the turn again", func(store.Snapshot) bool { return w.attempt(2).ID == 2 })
	if v := snap.Settings[store.EngineStop].Value; v != "" {
		t.Errorf("%s is still %q", store.EngineStop, v)
	}
}

func TestEnsureStartsADetachedEngineAndANewerBuildTakesOver(t *testing.T) {
	w := newWorld(t)
	beats := func(build string, notPID int) func(store.Snapshot) bool {
		return func(snap store.Snapshot) bool {
			hb, ok := snap.Heartbeat()
			return ok && hb.Build == build && hb.PID != notPID && Running(w.state)
		}
	}
	t.Cleanup(func() { _ = Stop(bg, w.s, w.state, false) })
	t.Setenv("ENGINE_TEST_BUILD", "v1")
	if err := Ensure(bg, w.s, w.state, "v1"); err != nil {
		t.Fatal(err)
	}
	snap := w.until("a detached v1 engine runs", beats("v1", os.Getpid()))
	first, _ := snap.Heartbeat()
	// The same build again starts nothing.
	if err := Ensure(bg, w.s, w.state, "v1"); err != nil {
		t.Fatal(err)
	}
	if v := w.snap().Settings[store.EngineStop].Value; v != "" {
		t.Fatalf("Ensure of the running build set %s to %q", store.EngineStop, v)
	}
	// Another build asks the first to stop and takes the lock after it.
	t.Setenv("ENGINE_TEST_BUILD", "v2")
	if err := Ensure(bg, w.s, w.state, "v2"); err != nil {
		t.Fatal(err)
	}
	w.until("the v2 engine has taken over", beats("v2", first.PID))
}

func TestTheForgeIsReadOncePerIntervalAndAFailedReadBacksOff(t *testing.T) {
	w := newWorld(t)
	f := forgefake.New(forge.Settings{Base: "main"})
	o := w.o
	o.Forge = f
	reads := func() (n int) {
		for _, c := range f.Calls() {
			if strings.HasPrefix(c, "OpenPRs") {
				n++
			}
		}
		return n
	}
	w.start(o)
	w.until("the forge is read", func(store.Snapshot) bool { return reads() == 1 })
	w.settled()
	if n := w.settled(); n != 0 || reads() != 1 {
		t.Fatalf("after the first ticks: %d reads, %d applied by the last; want 1 read and a quiet tick", reads(), n)
	}
	// Nothing is live, so the forge is read every four intervals.
	w.clock.advance(119 * time.Second)
	if n := w.settled(); n != 0 || reads() != 1 {
		t.Fatalf("before the idle interval passed: %d reads; want 1", reads())
	}
	f.Fail("OpenPRs", errors.New("gh: rate limited"))
	w.clock.advance(time.Second)
	snap := w.until("the failed read is a retry", func(snap store.Snapshot) bool {
		_, ok := retry(snap, "observe_forge")
		return ok
	})
	if r, _ := retry(snap, "observe_forge"); r.LastError != "gh: rate limited" || reads() != 2 {
		t.Errorf("retry = %+v after %d reads; want the forge's error after 2", r, reads())
	}
	f.Fail("OpenPRs", nil)
	w.clock.advance(time.Second)
	w.until("the read succeeded and its retry is gone", func(snap store.Snapshot) bool {
		_, ok := retry(snap, "observe_forge")
		return !ok && reads() == 3
	})
}

func TestEveryActionHasAnApplyFunction(t *testing.T) {
	for _, d := range core.Dos {
		if a, ok := appliers[d]; !ok || a.fn == nil || a.deadline <= 0 {
			t.Errorf("the action %q has no apply function with a deadline", d)
		}
	}
}
