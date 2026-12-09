package turn

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/brandonapol/saddle/internal/core"
	"github.com/brandonapol/saddle/internal/driver"
	"github.com/brandonapol/saddle/internal/driver/codex"
	"github.com/brandonapol/saddle/internal/driver/fake"
	"github.com/brandonapol/saddle/internal/store"
)

// Built once: the fake CLI, a saddle that knows the fake driver, and the
// file the fake CLI's clock reads in the tests that run the wrapper here.
var fakeBin, saddleBin, cliClock string

// named is the fake driver under another provider's name.
type named struct {
	fake.Driver
	name string
}

func (n named) Name() string { return n.name }

func TestMain(m *testing.M) {
	if args := os.Getenv("TURN_TEST_ENGINE"); args != "" {
		engine(strings.Split(args, "|"))
	}
	dir, err := os.MkdirTemp("", "turn-test")
	if err != nil {
		panic(err)
	}
	fakeBin, saddleBin, cliClock = filepath.Join(dir, "saddle-fake"), filepath.Join(dir, "saddle"), filepath.Join(dir, "clock")
	const module = "github.com/brandonapol/saddle/"
	for _, build := range [][]string{
		{"build", "-o", fakeBin, module + "internal/driver/fake/saddle-fake"},
		{"build", "-tags", "fake", "-o", saddleBin, module + "cmd/saddle"},
	} {
		if out, err := exec.Command("go", build...).CombinedOutput(); err != nil {
			panic(fmt.Sprintf("go %v: %v\n%s", build, err, out))
		}
	}
	driver.Register(fake.Driver{Bin: fakeBin, Clock: cliClock, Script: fake.Unfinished()})
	driver.Register(named{fake.Driver{Bin: filepath.Join(dir, "not-installed")}, "missing"})
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// engine is this test binary standing in for the engine: it starts one
// wrapper, says so, and waits to be killed.
func engine(args []string) {
	task, _ := strconv.ParseInt(args[2], 10, 64)
	attempt, _ := strconv.ParseInt(args[3], 10, 64)
	if _, err := Spawn(args[0], args[1], task, attempt); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println("spawned")
	time.Sleep(time.Hour)
	os.Exit(1)
}

// world is one task in working(new) with one attempt not yet run.
type world struct {
	t             *testing.T
	s             *store.Store
	state         string
	task, attempt int64
}

func newWorld(t *testing.T, provider string, script fake.Script) *world {
	t.Helper()
	root := t.TempDir()
	w := &world{t: t, state: filepath.Join(root, ".saddle")}
	worktree := filepath.Join(root, "worktree")
	if err := os.Mkdir(worktree, 0o700); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(w.state)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	w.s = s
	w.tx(func(x *store.Tx) error {
		task, err := x.CreateTask(store.Task{Title: "a task", Prompt: script.Prompt(), Provider: provider, Worktree: worktree})
		if err != nil {
			return err
		}
		if _, _, err := x.Transition(task.ID, core.Event{Kind: core.SlotGranted}); err != nil {
			return err
		}
		w.task = task.ID
		w.attempt, err = x.StartAttempt(store.Attempt{Task: task.ID, Provider: provider})
		return err
	})
	return w
}

func (w *world) tx(fn func(*store.Tx) error) {
	w.t.Helper()
	if err := w.s.Tx(context.Background(), fn); err != nil {
		w.t.Fatal(err)
	}
}

// read returns the attempt and its task as the database has them.
func (w *world) read() (att store.Attempt, task store.Task) {
	w.t.Helper()
	w.tx(func(x *store.Tx) (err error) {
		if att, err = x.Attempt(w.attempt); err != nil {
			return err
		}
		task, err = x.Task(w.task)
		return err
	})
	return att, task
}

// wantEnd checks how the attempt ended and where that left the task.
func (w *world) wantEnd(outcome driver.OutcomeKind, detail string, state core.State, reason string) store.Attempt {
	w.t.Helper()
	att, task := w.read()
	if att.Ended == 0 || att.Outcome != string(outcome) || !strings.Contains(att.Detail, detail) {
		w.t.Errorf("attempt ended=%d outcome=%q detail=%q; want it ended as %s with %q", att.Ended, att.Outcome, att.Detail, outcome, detail)
	}
	if task.State != string(state) || task.Reason != reason {
		w.t.Errorf("task is %s(%s), want %s(%s)", task.State, task.Reason, state, reason)
	}
	return att
}

// lines parses the attempt's log; text is the log as it is.
func (w *world) lines() (lines []Line, text string) {
	data, _ := os.ReadFile(LogPath(w.state, w.task, w.attempt))
	for _, raw := range bytes.Split(data, []byte("\n")) {
		var l Line
		if json.Unmarshal(raw, &l) == nil {
			lines = append(lines, l)
		}
	}
	return lines, string(data)
}

// logged waits for the log to hold s: the wrapper has read that far.
func (w *world) logged(s string) {
	w.t.Helper()
	eventually(w.t, "the log holds "+s, func() bool {
		_, text := w.lines()
		return strings.Contains(text, s)
	})
}

func (w *world) alive() bool {
	w.t.Helper()
	alive, err := Alive(context.Background(), w.s, w.state, w.attempt)
	if err != nil {
		w.t.Fatal(err)
	}
	return alive
}

func (w *world) run(ctx context.Context, c Clock) error {
	return Run(ctx, w.s, w.attempt, Options{StateDir: w.state, Clock: c})
}

// eventually waits for something another process does.
func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting until %s", what)
		}
	}
}

// gone reports whether a process has exited (a zombie has).
func gone(pid int) bool {
	if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
		return true
	}
	stat, _ := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	return bytes.Contains(stat, []byte(") Z "))
}

// clock is a fake Clock: time moves only when a test advances it, and armed
// tells the test that the wrapper is now waiting on a timer.
type clock struct {
	mu     sync.Mutex
	now    time.Time
	timers map[chan time.Time]time.Time
	armed  chan time.Duration
}

func newClock() *clock {
	return &clock{now: time.Unix(1_800_000_000, 0), timers: map[chan time.Time]time.Time{}, armed: make(chan time.Duration, 64)}
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	ch := make(chan time.Time, 1)
	c.timers[ch] = c.now.Add(d)
	c.mu.Unlock()
	c.armed <- d
	return ch
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	for ch, at := range c.timers {
		if !at.After(c.now) {
			ch <- c.now
			delete(c.timers, ch)
		}
	}
}

// waitArmed returns once the wrapper has started a timer of d.
func (c *clock) waitArmed(t *testing.T, d time.Duration) {
	t.Helper()
	for {
		select {
		case got := <-c.armed:
			if got == d {
				return
			}
		case <-time.After(20 * time.Second):
			t.Fatalf("the wrapper never waited %s", d)
		}
	}
}

func says(s string) fake.Step { return fake.Emit(driver.Event{Kind: driver.Text, Text: s}) }

func TestCleanEnd(t *testing.T) {
	w := newWorld(t, "fake", fake.Unfinished())
	if err := w.run(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	att := w.wantEnd(driver.OK, "", core.Working, "unfinished")
	if att.PID != os.Getpid() || len(att.Argv) == 0 || att.Argv[0] != fakeBin {
		t.Errorf("attempt pid %d argv %q; want the wrapper's pid and the CLI's command", att.PID, att.Argv)
	}
	if !slices.Contains(att.ResumeArgv, "--resume") || !slices.Contains(att.ResumeArgv, "fake-session") {
		t.Errorf("resume argv = %q, want one that resumes fake-session", att.ResumeArgv)
	}
	if att.TokensIn != 1200 || att.TokensOut != 300 || att.Cost != 0.01 {
		t.Errorf("usage = %d in, %d out, $%v; want 1200, 300, 0.01", att.TokensIn, att.TokensOut, att.Cost)
	}
	_, task := w.read()
	if task.Session != "fake-session" {
		t.Errorf("task session = %q, want fake-session", task.Session)
	}

	lines, text := w.lines()
	if len(lines) != 6 || lines[0].Start == nil || lines[0].Start.CLI == 0 || lines[5].Outcome != "ok" {
		t.Fatalf("the log should be a start line, four stream lines and the outcome:\n%s", text)
	}
	if l := lines[2]; l.TS == 0 || !strings.Contains(l.Raw, "working on it") || len(l.Events) != 1 || l.Events[0].Kind != driver.Text {
		t.Errorf("a stream line = %+v, want the raw line, its time and its text event", l)
	}
	if _, err := os.Stat(filepath.Join(Dir(w.state, w.task, w.attempt), "fake-script.json")); err != nil {
		t.Errorf("the driver's file is not in the attempt's directory: %v", err)
	}
	if left, _ := os.ReadDir(task.Worktree); len(left) != 0 {
		t.Errorf("the turn left %d files in the worktree", len(left))
	}

	// The wrapper has let go of the lock, and an ended attempt stays ended:
	// a second turn_ended would have blocked the task.
	if w.alive() {
		t.Error("Alive after the turn ended")
	}
	if err := w.run(context.Background(), nil); err == nil {
		t.Error("an ended attempt ran again")
	}
	w.wantEnd(driver.OK, "", core.Working, "unfinished")
}

func TestHangTimesOutAfterIdleTimeoutWithNoOutput(t *testing.T) {
	t.Cleanup(func() { _ = os.Remove(cliClock) })
	w := newWorld(t, "fake", fake.Script{says("first words"), fake.Sleep(time.Hour), says("second words"), fake.Hang()})
	c, done := newClock(), make(chan error, 1)
	go func() { done <- w.run(context.Background(), c) }()
	const idle = 20 * time.Minute
	c.waitArmed(t, idle)
	w.logged("first words")

	// Output 15 minutes in: at 20 minutes the turn has been quiet for 5.
	c.advance(15 * time.Minute)
	if err := os.WriteFile(cliClock, []byte("3600000"), 0o600); err != nil {
		t.Fatal(err)
	}
	w.logged("second words")
	c.advance(5 * time.Minute)
	c.waitArmed(t, 15*time.Minute)
	if att, _ := w.read(); att.Ended != 0 {
		t.Fatalf("the turn ended as %s 5 minutes after its last output", att.Outcome)
	}

	c.advance(15 * time.Minute)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	w.wantEnd(driver.Timeout, "no output for 20m", core.Working, "unfinished")
	if lines, _ := w.lines(); !gone(lines[0].Start.CLI) {
		t.Error("the hung CLI is still running")
	}
}

func TestCrash(t *testing.T) {
	w := newWorld(t, "fake", fake.Crashes())
	if err := w.run(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	w.wantEnd(driver.Crash, "exit 2", core.Working, "unfinished")
	if _, text := w.lines(); !strings.Contains(text, "half a li") {
		t.Errorf("the log lost the line the CLI died in:\n%s", text)
	}
}

func TestACLIThatEndedButWillNotExitIsKilledByTheIdleTimeoutAndCountedAsEnded(t *testing.T) {
	w := newWorld(t, "fake", fake.Script{says("done"), fake.Emit(driver.Event{Kind: driver.End}), fake.Hang()})
	c, done := newClock(), make(chan error, 1)
	go func() { done <- w.run(context.Background(), c) }()
	c.waitArmed(t, 20*time.Minute)
	w.logged(`"kind":"end"`)
	c.advance(20 * time.Minute)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	w.wantEnd(driver.OK, "", core.Working, "unfinished")
	if lines, _ := w.lines(); !gone(lines[0].Start.CLI) {
		t.Error("the CLI that would not exit is still running")
	}
}

// A resumed claude session prints an empty result before the real turn, so a
// result is not the end of the CLI: it is left to exit, and the turn is what
// its last result says.
func TestACLIThatSaysResultAndKeepsWorkingPastTheGraceIsNotKilled(t *testing.T) {
	w := newWorld(t, "fake", fake.Script{says("first"), fake.Emit(driver.Event{Kind: driver.End}), fake.Sleep(time.Hour),
		says("the real turn"), fake.Emit(driver.Event{Kind: driver.End})})
	c, done := newClock(), make(chan error, 1)
	go func() { done <- w.run(context.Background(), c) }()
	c.waitArmed(t, 20*time.Minute)
	w.logged("first")
	c.advance(30 * time.Second) // three grace periods
	if att, _ := w.read(); att.Ended != 0 {
		t.Fatalf("the turn ended as %s (%s) 30s after the first result", att.Outcome, att.Detail)
	}
	if err := os.WriteFile(cliClock, []byte("3600000"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	w.logged("the real turn")
	w.wantEnd(driver.OK, "", core.Working, "unfinished")
}

// background is the pid the fake CLI's Background step printed.
func (w *world) background() int {
	w.t.Helper()
	lines, text := w.lines()
	for _, l := range lines {
		for _, e := range l.Events {
			if pid, err := strconv.Atoi(strings.TrimPrefix(e.Text, "background ")); err == nil {
				return pid
			}
		}
	}
	w.t.Fatalf("the fake CLI started no background process:\n%s", text)
	return 0
}

func TestNothingTheAgentBackgroundedOutlivesItsTurn(t *testing.T) {
	w := newWorld(t, "fake", append(fake.Script{fake.Background()}, fake.Unfinished()...))
	if err := w.run(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	w.wantEnd(driver.OK, "", core.Working, "unfinished")
	pid := w.background()
	eventually(t, "the orphaned grandchild is gone", func() bool { return gone(pid) })
}

func TestQuotaPutsTheProviderOutUntilItsReset(t *testing.T) {
	const reset = 1_900_000_000
	w := newWorld(t, "fake", fake.QuotaError(reset))
	if err := w.run(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	w.wantEnd(driver.Quota, "usage limit reached", core.Ready, "no_provider")
	snap, err := w.s.Snapshot(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if p := snap.Providers; len(p) != 1 || p[0].Name != "fake" || p[0].Available || p[0].OutUntil != reset*1000 {
		t.Errorf("providers = %+v, want fake out until the reset", p)
	}
	if lines, _ := w.lines(); lines[len(lines)-1].Reset != reset {
		t.Errorf("the log's outcome line = %+v, want the reset time", lines[len(lines)-1])
	}
}

// A quota outcome with no reset time puts the provider out for an hour.
func TestQuotaWithNoResetPutsTheProviderOutForAnHour(t *testing.T) {
	w := newWorld(t, "fake", fake.QuotaError(0))
	before := time.Now().UnixMilli()
	if err := w.run(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	w.wantEnd(driver.Quota, "usage limit reached", core.Ready, "no_provider")
	snap, err := w.s.Snapshot(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	p := snap.Providers
	if len(p) != 1 || p[0].Available || p[0].OutUntil < before+core.UnknownReset || p[0].OutUntil > time.Now().UnixMilli()+core.UnknownReset {
		t.Errorf("providers = %+v, want fake out until an hour after the turn ended", p)
	}
}

func TestATurnThatCannotStartStillEnds(t *testing.T) {
	for provider, detail := range map[string]string{"nope": "no driver", "missing": "not-installed"} {
		w := newWorld(t, provider, fake.Unfinished())
		if err := w.run(context.Background(), nil); err != nil {
			t.Fatal(err)
		}
		w.wantEnd(driver.Crash, detail, core.Working, "unfinished")
	}
}

func TestPromptIsTheBriefThenTheMessagesDeliveredToTheAttempt(t *testing.T) {
	w := newWorld(t, "fake", fake.Unfinished())
	var msgs []store.Message
	w.tx(func(x *store.Tx) (err error) {
		for _, m := range []store.Message{{Sender: "owner", Body: "use the new API"}, {Sender: "engine", Body: "CI is red"}} {
			m.To = w.task
			if _, err := x.Send(m); err != nil {
				return err
			}
		}
		if err := x.Deliver(w.task, 1, w.attempt); err != nil {
			return err
		}
		msgs, err = x.Delivered(w.attempt)
		return err
	})
	task := store.Task{Prompt: "Fix the flaky test."}
	if got, want := prompt(task, msgs), "Fix the flaky test.\n\nFrom owner:\nuse the new API"; got != want {
		t.Errorf("a first turn's prompt = %q, want %q", got, want)
	}
	task.Session = "s1"
	if got, want := prompt(task, msgs), "From owner:\nuse the new API"; got != want {
		t.Errorf("a later turn's prompt = %q, want %q", got, want)
	}

	// A task with a session is resumed on it.
	w.tx(func(x *store.Tx) error {
		task, err := x.Task(w.task)
		if err != nil {
			return err
		}
		task.Session = "earlier-session"
		return x.PutTask(task, "session", task.Session)
	})
	if err := w.run(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if att, task := w.read(); !slices.Contains(att.Argv, "earlier-session") || task.Session != "earlier-session" {
		t.Errorf("argv = %q and session = %q, want the turn resumed on earlier-session", att.Argv, task.Session)
	}
}

func TestAliveEndsAnAttemptWhoseWrapperNeverStarted(t *testing.T) {
	w := newWorld(t, "fake", fake.Unfinished())
	if w.alive() {
		t.Fatal("Alive with no wrapper")
	}
	w.wantEnd(driver.Crash, "wrapper died", core.Working, "unfinished")
}

// spawn starts the built saddle on the world's attempt, as the engine will.
func (w *world) spawn(flags ...string) int {
	w.t.Helper()
	w.t.Setenv(fake.BinEnv, fakeBin)
	pid, err := Spawn(saddleBin, w.state, w.task, w.attempt, flags...)
	if err != nil {
		w.t.Fatal(err)
	}
	return pid
}

// What the engine decided for a turn reaches the CLI: the wrapper's -arg,
// -allow and -deny flags become the driver's Args, Allow and Deny, and the
// fake CLI's recorded argv carries a worker's deny list.
func TestTheWrappersFlagsReachTheCLI(t *testing.T) {
	w := newWorld(t, "fake", fake.Unfinished())
	d, _ := driver.ByName("fake")
	allow, deny, _ := d.Permit("worker", nil)
	flags := []string{"-arg=--strict", "-arg=--add-dir", "-arg=/repo/.git", "-idle=30m"}
	for _, rule := range allow {
		flags = append(flags, "-allow="+rule)
	}
	for _, rule := range deny {
		flags = append(flags, "-deny="+rule)
	}
	w.spawn(flags...)
	eventually(t, "the attempt has ended", func() bool { att, _ := w.read(); return att.Ended != 0 })
	att := w.wantEnd(driver.OK, "", core.Working, "unfinished")
	want := []string{"--allow", "edit", "--allow", "run", "--deny", "push", "--strict", "--add-dir", "/repo/.git"}
	if len(att.Argv) < len(want) || !slices.Equal(att.Argv[len(att.Argv)-len(want):], want) {
		t.Errorf("the CLI's argv = %q, want it to end with %q", att.Argv, want)
	}
	if !slices.Contains(att.ResumeArgv, "push") {
		t.Errorf("the argv that resumes the session lost the deny list: %q", att.ResumeArgv)
	}

	// The same through Run's options, with no binary between.
	w = newWorld(t, "fake", fake.Unfinished())
	if err := Run(context.Background(), w.s, w.attempt, Options{StateDir: w.state, Deny: []string{"push"}}); err != nil {
		t.Fatal(err)
	}
	if att, _ := w.read(); !slices.Equal(att.Argv[len(att.Argv)-2:], []string{"--deny", "push"}) {
		t.Errorf("Options.Deny did not reach the CLI: %q", att.Argv)
	}
}

func TestSIGTERMInterruptsTheTurn(t *testing.T) {
	w := newWorld(t, "fake", fake.Hangs())
	pid := w.spawn()
	w.logged("working on it")
	if !w.alive() {
		t.Fatal("Alive is false while the wrapper runs")
	}
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the attempt has ended", func() bool { att, _ := w.read(); return att.Ended != 0 })
	att := w.wantEnd(driver.Interrupted, "", core.Working, "message")
	if att.PID != pid {
		t.Errorf("attempt pid = %d, want the wrapper's, %d", att.PID, pid)
	}
	lines, _ := w.lines()
	eventually(t, "the CLI is gone", func() bool { return gone(lines[0].Start.CLI) })
	eventually(t, "the wrapper has let go of the log", func() bool { return !w.alive() })
	w.wantEnd(driver.Interrupted, "", core.Working, "message")
}

func TestSIGKILLOfTheWrapperIsNoticedByAlive(t *testing.T) {
	w := newWorld(t, "fake", fake.Script{says("working on it"), fake.Background(), fake.Hang()})
	pid := w.spawn()
	w.logged("background ")
	if !w.alive() {
		t.Fatal("Alive is false while the wrapper runs")
	}
	if att, _ := w.read(); att.Ended != 0 {
		t.Fatalf("Alive ended a running attempt as %s", att.Outcome)
	}
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	eventually(t, "Alive sees the wrapper is dead", func() bool { return !w.alive() })
	w.wantEnd(driver.Crash, "wrapper died", core.Working, "unfinished")
	lines, _ := w.lines()
	cli, child := lines[0].Start.CLI, w.background()
	eventually(t, "the dead wrapper's CLI and what it started are gone", func() bool { return gone(cli) && gone(child) })

	// Noticed once: a second turn_ended would have blocked the task.
	if w.alive() {
		t.Error("Alive after the attempt was ended")
	}
	w.wantEnd(driver.Crash, "wrapper died", core.Working, "unfinished")
}

func TestTheWrapperOutlivesTheEngineThatStartedIt(t *testing.T) {
	w := newWorld(t, "fake", append(fake.Script{says("started"), fake.Sleep(time.Hour)}, fake.Unfinished()...))
	clockFile := filepath.Join(t.TempDir(), "clock")
	t.Setenv(fake.BinEnv, fakeBin)
	t.Setenv("SADDLE_FAKE_CLOCK", clockFile)

	eng := exec.Command(os.Args[0])
	eng.Env = append(os.Environ(), fmt.Sprintf("TURN_TEST_ENGINE=%s|%s|%d|%d", saddleBin, w.state, w.task, w.attempt))
	eng.Stderr = os.Stderr
	eng.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	out, err := eng.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(); err != nil {
		t.Fatal(err)
	}
	if line, _ := bufio.NewReader(out).ReadString('\n'); line != "spawned\n" {
		t.Fatalf("the engine said %q, want spawned", line)
	}
	w.logged("started")

	// Kill the engine and everything in its process group, mid-turn.
	if err := syscall.Kill(-eng.Process.Pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	_ = eng.Wait()
	if !w.alive() {
		t.Fatal("the wrapper died with its engine")
	}
	if err := os.WriteFile(clockFile, []byte("3600000"), 0o600); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the attempt has ended", func() bool { att, _ := w.read(); return att.Ended != 0 })
	if att := w.wantEnd(driver.OK, "", core.Working, "unfinished"); att.TokensIn != 1200 {
		t.Errorf("tokens in = %d, want the 1200 reported after the engine died", att.TokensIn)
	}
}

// replay is the codex driver reading a recorded stream instead of the CLI.
type replay struct{ codex.Driver }

func (replay) Name() string { return "codex-replay" }

func (replay) Start(driver.Turn) driver.Cmd {
	return driver.Cmd{Argv: []string{"cat", "../driver/codex/testdata/mcp.jsonl"}}
}

func (replay) Resume(driver.Turn, string) driver.Cmd {
	return driver.Cmd{Argv: []string{"cat", "../driver/codex/testdata/resume.jsonl"}}
}

// Codex reports a session's running total on every turn (#979): the resume
// fixture is the second turn of the mcp fixture's session, 69,525 input
// tokens after the first and 122,683 after the second.
func TestAResumedCodexTurnCountsOnlyItsOwnTokens(t *testing.T) {
	driver.Register(replay{})
	w := newWorld(t, "codex-replay", fake.Unfinished())
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	w.tx(func(x *store.Tx) error { // the fixtures' paths are relative to this package
		task, err := x.Task(w.task)
		if err != nil {
			return err
		}
		task.Worktree = wd
		return x.PutTask(task, "worktree", wd)
	})
	if err := w.run(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if att, _ := w.read(); att.Outcome != "ok" || att.TokensIn != 69525 || att.TokensOut != 249 {
		t.Fatalf("first turn = %s, %d in, %d out; want ok, 69525 and 249", att.Outcome, att.TokensIn, att.TokensOut)
	}
	w.tx(func(x *store.Tx) (err error) {
		w.attempt, err = x.StartAttempt(store.Attempt{Task: w.task, Provider: "codex-replay"})
		return err
	})
	if err := w.run(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	att, _ := w.read()
	if !slices.Contains(att.Argv, "../driver/codex/testdata/resume.jsonl") || att.Outcome != "ok" {
		t.Fatalf("second turn: argv %q, outcome %s; want the session resumed and ok", att.Argv, att.Outcome)
	}
	if att.TokensIn != 122683-69525 || att.TokensOut != 388-249 {
		t.Errorf("resumed turn = %d in, %d out; want what it added, %d and %d", att.TokensIn, att.TokensOut, 122683-69525, 388-249)
	}
	rows, err := w.s.Usage(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	var sum core.Usage
	for _, r := range rows {
		sum.In, sum.Out, sum.Cost = sum.In+r.In, sum.Out+r.Out, sum.Cost+r.Cost
	}
	if sum.In != 122683 || sum.Out != 388 || sum.Cost != 0 {
		t.Errorf("the task's usage = %+v, want the session's total, 122683 in and 388 out, and no cost", sum)
	}
}
