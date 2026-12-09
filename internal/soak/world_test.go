package soak

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/brandonapol/saddle/internal/config"
	"github.com/brandonapol/saddle/internal/core"
	"github.com/brandonapol/saddle/internal/engine"
	"github.com/brandonapol/saddle/internal/forge"
	forgefake "github.com/brandonapol/saddle/internal/forge/fake"
	"github.com/brandonapol/saddle/internal/git"
	"github.com/brandonapol/saddle/internal/mcp"
	"github.com/brandonapol/saddle/internal/store"
	"github.com/brandonapol/saddle/internal/turn"
)

const (
	label = "saddle:ready"
	// round is how far the clock moves when nothing is left to do at its
	// present time: one forge interval.
	round = 30 * time.Second
	// realLimit is the only real time in the harness: how long the engine and
	// the turns may take to come to rest at one instant of the fake clock
	// before the run is called hung.
	realLimit = 3 * time.Minute
	// wedged is how long a run may go on with no event before it is given up.
	wedged = 2 * time.Hour
	// hotLoop is how often one task's action may be applied with the clock
	// stopped. An action that is no task's gets four more per ticket.
	hotLoop = 60
)

// clock is the world's time. It moves only when the harness says, and the
// file beside it tells the other processes.
type clock struct {
	file    string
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

func (c *clock) advance(d time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	// Replaced, not rewritten: a reader never sees half a time.
	if err := os.WriteFile(c.file+".next", []byte(strconv.FormatInt(c.now.UnixMilli(), 10)), 0o600); err != nil {
		return err
	}
	if err := os.Rename(c.file+".next", c.file); err != nil {
		return err
	}
	for ch, at := range c.waiters {
		if !at.After(c.now) {
			ch <- c.now
			delete(c.waiters, ch)
		}
	}
	return nil
}

type tick struct {
	now, cursor    int64
	launched, busy int
}

// pull is a PR as the world knows it.
type pull struct {
	n        int64
	branch   string
	verdicts int    // CI verdicts given so far
	seen     int    // rounds it has been seen open
	logged   string // the head whose commits were last checked
	merge    string // "<base> <head>" as mergeability last saw them
}

// stats is what a run reports.
type stats struct {
	rounds, kills, locks, merges, turns int
	final                               map[string]int // "merged", "blocked: gave_up", ...
	events                              map[string]int // the audit log, counted by kind and argument
	calls                               map[string]int // the forge's methods, counted
	trails                              string         // the events of each ticket that did not merge
}

// harness is one world: a repo with an origin, a state directory, the fake
// forge, the fake clock and the real engine, driven round by round.
type harness struct {
	t      testing.TB
	sc     scenario
	root   string // holds origin.git, main (the checkout), hand, clock and scenario.json
	origin string
	hand   string // someone else's clone: pushes by hand, and the forge's own rebases
	state  string
	s      *store.Store
	other  *store.Store // another writer, to hold the database busy
	db     *sql.DB
	clock  *clock
	f      *forgefake.Forge
	o      engine.Options
	cfg    config.Config
	began  time.Time
	limit  time.Duration // of the fake clock

	handMu  sync.Mutex // one user of the hand clone at a time
	mergeMu sync.Mutex // one mergeability pass at a time

	mu      sync.Mutex // guards what the engine's goroutines write
	ticks   []tick
	steps   int
	checked int   // publishes that got as far as checking the branch
	locks   []int // the ones at which the engine dies and leaves index.lock
	kills   []int
	applied map[string]int // actions applied since the clock last moved
	cancel  context.CancelFunc
	done    chan error
	pulls   map[int64]*pull
	broken  []string // violations seen where no error can be returned
	log     bytes.Buffer

	round     int
	idle      int       // rounds in a row in which nothing happened
	quiet     time.Time // since when
	events    int64     // how many events there were a round ago
	acted     bool      // the world did something this round
	runningQ  *sql.Stmt
	kinds     map[int64]string // what each attempt's turn is scripted to do
	down      bool
	replay    map[int64]core.Task // each task's state as the audit log gives it
	cursor    int64               // the last event replayed
	retried   map[int64]int       // the owner's retries, by ticket
	killed    map[int64]bool      // the wrappers the harness killed, by attempt
	once      map[string]bool     // what happens once to a ticket and was done: "kill 7", "hand 7", "storm 7"
	unslotted map[int64]bool      // the working tasks whose turn a message or an answer started: they take no slot
	stats     stats
}

func sh(t testing.TB, dir, command string) string {
	t.Helper()
	out, err := run(dir, "sh", "-c", command)
	if err != nil {
		t.Fatalf("%s: %v\n%s", command, err, out)
	}
	return out
}

func run(dir, name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// settings are the repo's merge rules for a scenario's mode.
func settings(sc scenario) forge.Settings {
	set := forge.Settings{Base: "main", Methods: []forge.Method{forge.Squash, forge.MergeCommit}, AutoMerge: true}
	if sc.Mode != "direct" {
		set.RequiredChecks = []string{"ci", "e2e"}
	}
	set.UpToDate, set.MergeQueue = sc.Mode == "serial", sc.Mode == "queue"
	if sc.Reviews {
		set.Reviews = 1
	}
	return set
}

func newHarness(t testing.TB, sc scenario) *harness {
	t.Helper()
	root := t.TempDir()
	sh(t, root, "git init -q --bare -b main origin.git && git -C origin.git config gc.auto 0 && git clone -q origin.git main 2>/dev/null")
	repo := filepath.Join(root, "main")
	sh(t, repo, "git checkout -q -b main && echo one > a.txt && git add . && git commit -q -m first && git push -q origin main")
	sh(t, root, "git clone -q origin.git hand")
	h := &harness{t: t, sc: sc, root: root, origin: filepath.Join(root, "origin.git"), hand: filepath.Join(root, "hand"),
		state: filepath.Join(repo, ".saddle"), kills: slices.Clone(sc.Kills), locks: slices.Clone(sc.Locks), applied: map[string]int{}, pulls: map[int64]*pull{},
		replay: map[int64]core.Task{}, kinds: map[int64]string{}, retried: map[int64]int{}, killed: map[int64]bool{}, once: map[string]bool{}, unslotted: map[int64]bool{},
		limit: time.Duration(len(sc.Tickets)+10) * time.Hour,
		clock: &clock{file: filepath.Join(root, "clock"), now: time.UnixMilli(1_700_000_000_000), waiters: map[chan time.Time]time.Time{}}}
	h.began, h.quiet = h.clock.Now(), h.clock.Now()
	h.stats.final, h.stats.events = map[string]int{}, map[string]int{}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(h.clock.advance(0))
	must(sc.save(root))
	must(os.MkdirAll(h.state, 0o700))
	must(os.WriteFile(filepath.Join(h.state, "config.toml"), fmt.Appendf(nil, `[limits]
workers = %d
[repo]
check = "test ! -e soak-broken"
[turn]
idle_timeout = "2m"
[ci]
flaky = ["e2e"]
[providers.fake]
verified = true
`, sc.Workers), 0o600))
	var err error
	h.s, err = store.Open(h.state)
	must(err)
	h.s.Now = h.clock.Now
	h.other, err = store.Open(h.state)
	must(err)
	h.other.Now = h.clock.Now
	h.db, err = readDB(h.state)
	must(err)
	h.cfg, err = config.Load(h.state)
	must(err)
	h.f = forgefake.New(settings(sc))
	h.f.Heads, h.f.Lands = h.head, h.lands
	h.f.SetPermission("owner", forge.PermWrite)
	for _, tk := range sc.Tickets {
		body := fmt.Sprintf("A soak ticket.\n\nDifficulty: mechanical\nProvider: fake\nTouches: %s\n", strings.Join(tk.Touches, ", "))
		for _, n := range tk.After {
			body += fmt.Sprintf("After: #%d\n", n)
		}
		if n := h.f.AddIssue(forge.Issue{Title: fmt.Sprintf("Ticket %d", tk.N), Body: body, Author: "owner", Labels: []string{label}}); n != tk.N {
			t.Fatalf("ticket %d is issue #%d", tk.N, n)
		}
	}
	// Wait is what Ensure gives an engine it starts: a killed engine's lock can
	// outlive it by the moment a child it forked takes to exec.
	h.o = engine.Options{StateDir: h.state, Exe: saddle, Build: "soak", Wait: 5 * time.Second, Clock: h.clock, Config: h.cfg, Forge: hub{h.f, h},
		CheckSlots: t.TempDir(), Log: &locked{w: &h.log, mu: &h.mu}, Step: h.step, Tick: h.tick,
		Repo: git.Repo{Dir: repo, Base: h.cfg.Repo.Base, Worktrees: filepath.Join(h.state, "worktrees")}}
	// Registered first, so it runs last: nothing outlives the world.
	t.Cleanup(func() {
		h.stop()
		for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
			snap, err := h.s.Snapshot(bg, 0)
			if err != nil || len(snap.Running) == 0 {
				break
			}
			for _, a := range snap.Running {
				if a.PID > 0 {
					_ = syscall.Kill(a.PID, syscall.SIGKILL)
				}
				// Once the wrapper is dead this ends the attempt and kills its CLI.
				_, _ = turn.Alive(bg, h.s, h.state, a.ID)
			}
		}
		_, _, _ = h.db.Close(), h.other.Close(), h.s.Close()
	})
	return h
}

type locked struct {
	w  *bytes.Buffer
	mu *sync.Mutex
}

func (l *locked) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.w.Len() > 1<<20 { // the end of the log is what a failure needs
		l.w.Next(l.w.Len() - 1<<19)
	}
	return l.w.Write(p)
}

// hub is the fake forge with the things a real one does to the repo
// itself: it remembers the PRs it was asked for, it rebases a branch it is
// asked to update, and whenever it is read it has worked out whether each
// PR's branch still merges into base.
type hub struct {
	*forgefake.Forge
	h *harness
}

func (b hub) CreatePR(ctx context.Context, in forge.NewPR) (int64, error) {
	n, err := b.Forge.CreatePR(ctx, in)
	if err == nil {
		b.h.mu.Lock()
		b.h.pulls[n] = &pull{n: n, branch: in.Head}
		if in.Base != "main" {
			b.h.broken = append(b.h.broken, fmt.Sprintf("PR #%d of %s targets %s, not main", n, in.Head, in.Base))
		}
		b.h.mu.Unlock()
	}
	return n, err
}

func (b hub) OpenPRs(ctx context.Context) ([]forge.PR, error) {
	b.h.mergeability()
	return b.Forge.OpenPRs(ctx)
}

func (b hub) PR(ctx context.Context, n int64) (forge.PR, error) {
	b.h.mergeability()
	return b.Forge.PR(ctx, n)
}

// mergeability tells the fake which PRs conflict with base, from a merge
// in origin, again for each one whose head or whose base moved.
func (h *harness) mergeability() {
	h.mu.Lock()
	var pulls []*pull
	for _, p := range h.pulls {
		pulls = append(pulls, p)
	}
	h.mu.Unlock()
	h.mergeMu.Lock()
	defer h.mergeMu.Unlock()
	for _, p := range pulls {
		now := h.head("main") + " " + h.head(p.branch)
		if now == p.merge {
			continue
		}
		p.merge = now
		merges := forge.MergeClean
		if _, err := run(h.origin, "git", "merge-tree", "--write-tree", "--no-messages", "main", p.branch); err != nil {
			merges = forge.Conflicting
		}
		h.f.SetMergeable(p.n, merges)
	}
}

func (b hub) UpdateBranch(ctx context.Context, n int64, rebase bool) error {
	b.h.mu.Lock()
	p := b.h.pulls[n]
	b.h.mu.Unlock()
	if p != nil && !b.h.inHand("git fetch -q origin && git checkout -q -B work origin/"+p.branch+
		" && { git rebase -q origin/main >/dev/null 2>&1 || { git rebase --abort; false; }; } && git push -q --force origin work:"+p.branch) {
		b.SetMergeable(n, forge.Conflicting)
	}
	return b.Forge.UpdateBranch(ctx, n, rebase)
}

// inHand runs a command in someone else's clone and says whether it worked.
func (h *harness) inHand(command string) bool {
	h.handMu.Lock()
	defer h.handMu.Unlock()
	_, err := run(h.hand, "sh", "-c", command)
	return err == nil
}

// head is a branch's head on origin, "" when origin has none.
func (h *harness) head(branch string) string {
	if data, err := os.ReadFile(filepath.Join(h.origin, "refs", "heads", branch)); err == nil {
		return strings.TrimSpace(string(data))
	}
	out, err := run(h.origin, "git", "rev-parse", "--verify", "--quiet", "refs/heads/"+branch)
	if err != nil {
		return ""
	}
	return out
}

// lands is the forge merging a PR: a squash of its branch onto main, in
// origin. A branch that conflicts does not land.
func (h *harness) lands(pr forge.PR) bool {
	tree, err := run(h.origin, "git", "merge-tree", "--write-tree", "--no-messages", "main", pr.Head)
	if err != nil {
		return false
	}
	commit, err := run(h.origin, "git", "commit-tree", tree, "-p", "main", "-m", fmt.Sprintf("%s (#%d)", pr.Title, pr.Number))
	if err == nil {
		_, err = run(h.origin, "git", "update-ref", "refs/heads/main", commit)
	}
	if err != nil {
		h.mu.Lock()
		h.broken = append(h.broken, fmt.Sprintf("the forge could not merge PR #%d: %v", pr.Number, err))
		h.mu.Unlock()
		return false
	}
	h.mu.Lock()
	h.stats.merges++
	h.mu.Unlock()
	return true
}

// step is the engine's step hook: it counts what was applied, and kills the
// engine at the steps the scenario names.
func (h *harness) step(name string) {
	h.mu.Lock()
	h.steps++
	if key, ok := strings.CutPrefix(name, "applied "); ok {
		h.applied[key]++
	}
	hit, cancel := len(h.kills) > 0 && h.steps >= h.kills[0], h.cancel
	if hit {
		h.kills = h.kills[1:]
		h.stats.kills++
	}
	lock := false
	if name == "checked" {
		h.checked++
		if lock = len(h.locks) > 0 && h.checked >= h.locks[0]; lock {
			h.locks, hit = h.locks[1:], true
			h.stats.locks++
		}
	}
	h.mu.Unlock()
	if lock {
		h.plantLocks()
	}
	if hit {
		cancel()         // the loop stops,
		runtime.Goexit() // and this action goes no further
	}
}

// plantLocks leaves what a git killed outright leaves: an index.lock, two
// minutes old, in the worktree of each task that is being published.
func (h *harness) plantLocks() {
	dirs, err := query(h.db, "SELECT worktree FROM tasks WHERE state = 'working' AND reason = 'publishing' AND worktree <> ''", 1)
	for _, l := range dirs {
		lock := filepath.Join(filepath.Dir(h.state), ".git", "worktrees", filepath.Base(l[0]), "index.lock")
		if err = os.WriteFile(lock, nil, 0o600); err == nil {
			err = os.Chtimes(lock, time.Now().Add(-2*time.Minute), time.Now().Add(-2*time.Minute))
		}
	}
	if err != nil {
		h.mu.Lock()
		h.broken = append(h.broken, fmt.Sprintf("planting index.lock: %v", err))
		h.mu.Unlock()
	}
}

func (h *harness) tick(now, cursor int64, launched, busy int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.ticks = append(h.ticks[max(0, len(h.ticks)-63):], tick{now, cursor, launched, busy})
}

func (h *harness) start() {
	ctx, cancel := context.WithCancel(bg)
	done := make(chan error, 1)
	h.mu.Lock()
	h.cancel, h.done, h.ticks = cancel, done, nil
	h.mu.Unlock()
	go func() { done <- engine.Run(ctx, h.s, h.o) }()
}

func (h *harness) stop() {
	h.mu.Lock()
	cancel, done := h.cancel, h.done
	h.cancel, h.done = nil, nil
	h.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
}

// running is an attempt with no outcome, and what its turn is scripted to do.
type running struct {
	id, task int64
	pid      int
	resumes  bool // the wrapper recorded how to resume it: its CLI started and spoke
	kind     string
}

func (h *harness) running() (out []running, err error) {
	if h.runningQ == nil { // prepared: it is asked every few milliseconds while turns run
		if h.runningQ, err = h.db.Prepare("SELECT id, task, pid, resume_argv <> '[]' FROM attempts WHERE ended = 0 ORDER BY id"); err != nil {
			return nil, err
		}
	}
	rows, err := h.runningQ.Query()
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var r running
		if err := rows.Scan(&r.id, &r.task, &r.pid, &r.resumes); err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, r)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	for i, r := range out {
		if _, known := h.kinds[r.id]; !known {
			n, turn, err := turnOf(h.db, r.id)
			if err != nil {
				return nil, err
			}
			tk, _ := h.sc.ticket(n)
			h.kinds[r.id] = tk.kind(turn)
		}
		out[i].kind = h.kinds[r.id]
	}
	return out, nil
}

// parked reports whether no turn will do anything more until the clock
// moves: none is running, or each one running is scripted to hang and has
// begun to, or had its wrapper killed, which only the engine's timer finds,
// or was recorded by an engine that died and cannot be started yet.
func (h *harness) parked() (bool, error) {
	turns, err := h.running()
	if err != nil {
		return false, err
	}
	for _, r := range turns {
		started := r.pid > 0 && r.resumes
		switch {
		case r.pid == 0 && h.backsOff(fmt.Sprintf("start_turn:t%d", r.task)): // its wrapper is not started until a retry is due
		case (r.kind == "hang" || r.kind == "kill") && started:
		case r.kind == "wrapkill" && started && !h.killed[r.id]:
			h.killed[r.id] = true
			_ = syscall.Kill(r.pid, syscall.SIGKILL)
			return false, nil
		case r.kind == "wrapkill" && h.killed[r.id] && syscall.Kill(r.pid, 0) != nil:
		default:
			return false, nil
		}
	}
	return true, nil
}

// backsOff reports whether an action failed and waits for the clock.
func (h *harness) backsOff(key string) bool {
	var n int
	err := h.db.QueryRow("SELECT COUNT(*) FROM retries WHERE key = ? AND next_at > ?", key, h.clock.Now().UnixMilli()).Scan(&n)
	return err == nil && n > 0
}

// settle waits until nothing is left to do at the clock's present time: no
// turn is running that will end by itself, and the engine has made a tick,
// from a read of the database later than the harness's last write, that had
// no action in flight and launched none. An engine the scenario killed is
// started again here.
func (h *harness) settle() error {
	deadline := time.Now().Add(realLimit)
	for ; ; time.Sleep(2 * time.Millisecond) {
		if time.Now().After(deadline) {
			h.mu.Lock()
			ticks := fmt.Sprint(h.ticks[max(0, len(h.ticks)-5):])
			h.mu.Unlock()
			stacks := make([]byte, 1<<20)
			stacks = stacks[:runtime.Stack(stacks, true)]
			return fmt.Errorf("the engine and its turns did not come to rest at %s within %s of real time\nits last ticks (time, cursor, launched, in flight): %s\n%s",
				h.at(), realLimit, ticks, stacks)
		}
		h.mu.Lock()
		done, broken := h.done, slices.Clone(h.broken)
		for key, n := range h.applied {
			most := hotLoop
			if !strings.Contains(key, ":t") { // the forge is read again after each thing saddle does to a PR, and tasks are made as slots free
				most += 4 * len(h.sc.Tickets)
			}
			if n > most {
				broken = append(broken, fmt.Sprintf("hot loop: %s was applied %d times with the clock stopped at %s", key, n, h.at()))
			}
		}
		h.mu.Unlock()
		if len(broken) > 0 {
			return errors.New(strings.Join(broken, "\n"))
		}
		if done == nil { // the harness stopped it
			h.start()
			continue
		}
		select {
		case err := <-done:
			if err != nil {
				return fmt.Errorf("the engine returned %w", err)
			}
			h.start()
			continue
		default:
		}
		if ok, err := h.parked(); err != nil || !ok {
			if err != nil {
				return err
			}
			continue
		}
		// The mark is an event: a tick whose cursor has reached it read the
		// database after it was written, and so after everything before it.
		var mark int64
		if err := h.s.Tx(bg, func(x *store.Tx) error { return x.AddEvent(0, "soak", fmt.Sprint("round ", h.round)) }); err != nil {
			return err
		}
		if err := h.db.QueryRow("SELECT MAX(id) FROM events").Scan(&mark); err != nil {
			return err
		}
		var read *tick
		for ; read == nil && len(done) == 0 && time.Now().Before(deadline); time.Sleep(time.Millisecond) {
			h.mu.Lock()
			if i := slices.IndexFunc(h.ticks, func(tk tick) bool { return tk.cursor >= mark }); i >= 0 {
				read = &tick{}
				*read = h.ticks[i]
			}
			h.mu.Unlock()
		}
		if read == nil || read.launched > 0 || read.busy > 0 {
			continue
		}
		if ok, err := h.parked(); ok || err != nil {
			return err
		}
	}
}

func (h *harness) at() string {
	return fmt.Sprintf("round %d (+%s)", h.round, h.clock.Now().Sub(h.began))
}

// methods are the forge's methods, as forgefake.Fail names them.
var methods = []string{"OpenPRs", "PR", "CreatePR", "EditPR", "EnableAutoMerge", "DisableAutoMerge", "Merge", "UpdateBranch",
	"AddLabel", "RemoveLabel", "Comment", "FailedCheckLog", "RerunCheck", "Issues", "Issue", "CloseIssue", "IssueTimeline",
	"Permission", "RepoSettings", "BaseChecks"}

// faults opens and closes the scenario's windows for this round.
func (h *harness) faults() {
	in := func(ws []window) bool { return slices.ContainsFunc(ws, func(w window) bool { return w.open(h.round) }) }
	if down := in(h.sc.Down); down != h.down {
		if h.down = down; down { // and the engine is restarted into the outage
			h.stop()
			h.stats.kills++
		}
		for _, m := range methods {
			if h.f.Fail(m, nil); down {
				h.f.Fail(m, errors.New("gh: request timed out"))
			}
		}
	}
	rate := forge.Rate{Limit: 5000, Remaining: 5000}
	if in(h.sc.RateLow) {
		rate.Remaining = 10
	}
	h.f.SetRate(rate)
	base := forge.Passed
	if in(h.sc.BaseRed) {
		base = forge.Failed
	}
	h.f.SetBaseChecks(forge.Check{Name: "ci", State: base, Required: true}, forge.Check{Name: "e2e", State: forge.Passed, Required: true})
}

// owner is the person: they answer every question, retry a ticket's blocked
// task as often as the scenario gives them patience, and kill the task of a
// ticket dealt "kill" once its turn hangs.
func (h *harness) owner() error {
	do := func(tool string, args mcp.Args) error {
		_, err := mcp.Do(bg, h.s, mcp.Caller{Role: "owner"}, tool, args)
		return err
	}
	var questions []int64
	rows, err := h.db.Query("SELECT id FROM questions WHERE answer IS NULL ORDER BY id")
	if err != nil {
		return err
	}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		questions = append(questions, id)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, id := range questions {
		if err := do("answer", mcp.Args{"question": fmt.Sprint(id), "answer": "a"}); err != nil {
			return err
		}
	}
	tasks, err := h.tasks(h.db)
	if err != nil {
		return err
	}
	for _, t := range tasks {
		tk, _ := h.sc.ticket(t.ticket)
		switch {
		case t.state == "blocked" && t.reason != "question" && h.retried[t.ticket] < h.sc.Patience:
			h.retried[t.ticket]++
			if err := do("retry", mcp.Args{"task": t.name()}); err != nil {
				return err
			}
		case (tk.Fault == "kill" && t.state == "working" || tk.Fault == "killpr" && t.state == "pr_open") && !h.once[fmt.Sprint("kill ", t.ticket)]:
			h.once[fmt.Sprint("kill ", t.ticket)] = true
			if err := do("kill", mcp.Args{"task": t.name()}); err != nil {
				return err
			}
		case tk.Fault == "killpr" && t.state == "closed" && !h.once[fmt.Sprint("retry ", t.ticket)]:
			h.once[fmt.Sprint("retry ", t.ticket)] = true
			if err := do("retry", mcp.Args{"task": t.name()}); err != nil {
				return err
			}
		}
	}
	return nil
}

// world is everything outside saddle acting on the open PRs for one round:
// someone merges, closes or pushes to one by hand, the forge works out
// whether each still merges, a reviewer approves, and CI reports.
func (h *harness) world() error {
	if h.down {
		return nil
	}
	h.mu.Lock()
	var pulls []*pull
	for _, p := range h.pulls {
		pulls = append(pulls, p)
	}
	h.mu.Unlock()
	sort.Slice(pulls, func(i, j int) bool { return pulls[i].n < pulls[j].n })
	tasks, err := h.tasks(h.db)
	if err != nil {
		return err
	}
	brewing, err := h.brewing(pulls, tasks)
	if err != nil {
		return err
	}
	for _, p := range pulls {
		pr, err := hub{h.f, h}.PR(bg, p.n)
		if err != nil {
			return err
		}
		if pr.State != forge.Open {
			continue
		}
		p.seen++
		var tk ticket
		for _, t := range tasks {
			if t.branch == p.branch {
				tk, _ = h.sc.ticket(t.ticket)
			}
		}
		if key := fmt.Sprint("hand ", tk.N); tk.Hand != "" && !h.once[key] {
			h.once[key], h.acted = true, true
			switch tk.Hand {
			case "merge":
				h.f.MergeByHand(p.n)
			case "close":
				h.f.Close(p.n)
			case "rewrite": // a teammate amends the commit and force-pushes it
				if !h.inHand(fmt.Sprintf("git fetch -q origin && git checkout -q -B work origin/%s && git commit -q --amend -m 'ticket %d: amended' && git push -q --force origin work:%s", p.branch, tk.N, p.branch)) {
					return fmt.Errorf("the force-push by hand to %s failed", p.branch)
				}
			case "push":
				if !h.inHand(fmt.Sprintf("git fetch -q origin && git checkout -q -B work origin/%s && mkdir -p soak/t%d && echo hand >> soak/t%d/hand.txt && "+
					"git add -A && git commit -qm 'ticket %d: by hand' && git push -q origin work:%s", p.branch, tk.N, tk.N, tk.N, p.branch)) {
					return fmt.Errorf("the push by hand to %s failed", p.branch)
				}
			}
			continue
		}
		if pr.Review == forge.ReviewRequired && p.seen > 1 {
			h.f.SetReview(p.n, forge.Approved)
			h.acted = true
		}
		waits := false
		for _, name := range []string{"ci", "e2e"} {
			i := slices.IndexFunc(pr.Checks, func(c forge.Check) bool { return c.Name == name })
			waits = waits || i < 0 || pr.Checks[i].State == forge.Pending
		}
		if !waits || brewing {
			continue
		}
		verdict := "pass"
		if p.verdicts < len(tk.CI) {
			verdict = tk.CI[p.verdicts]
		}
		p.verdicts++
		h.acted = true
		ci, e2e := forge.Passed, forge.Passed
		switch verdict {
		case "fail":
			ci = forge.Failed
			h.f.SetLog(p.n, "ci", "--- FAIL: TestSoak (0.01s)\nFAIL")
		case "flaky":
			e2e = forge.Failed
		}
		h.f.SetCheck(p.n, "ci", ci)
		h.f.SetCheck(p.n, "e2e", e2e)
	}
	return nil
}

// brewing is whether a storm is still to come. A scenario dealt "storm"
// gives no CI verdict until more PRs are open than there are workers, or
// nothing else will open one; then someone pushes to main a change to every
// file each open PR changed, and every open PR conflicts at once (#1055).
func (h *harness) brewing(pulls []*pull, tasks []row) (bool, error) {
	if !slices.ContainsFunc(h.sc.Tickets, func(tk ticket) bool { return tk.Fault == "storm" }) || h.once["storm"] {
		return false, nil
	}
	var open []*pull
	for _, p := range pulls {
		if pr, err := h.f.PR(bg, p.n); err == nil && pr.State == forge.Open {
			open = append(open, p)
		}
	}
	busy := slices.ContainsFunc(tasks, func(t row) bool { return t.state == "ready" || t.state == "working" })
	if len(open) <= h.sc.Workers && (busy || len(open) == 0) && h.round < 3*len(h.sc.Tickets) {
		return true, nil
	}
	h.once["storm"], h.acted = true, true
	return false, h.storm(open)
}

// storm is someone pushing to main a change to every file that each of
// these PRs changed.
func (h *harness) storm(pulls []*pull) error {
	var files []string
	for _, p := range pulls {
		changed, err := run(h.origin, "git", "diff", "--name-only", "main..."+p.branch)
		if err != nil {
			return fmt.Errorf("the files PR #%d changed: %s: %w", p.n, changed, err)
		}
		files = append(files, strings.Fields(changed)...)
	}
	if len(files) == 0 {
		return nil
	}
	var b strings.Builder
	b.WriteString("git fetch -q origin && git checkout -q -B work origin/main")
	for _, f := range files {
		fmt.Fprintf(&b, " && mkdir -p %q && echo storm > %q", filepath.Dir(f), f)
	}
	b.WriteString(" && git add -A && git commit -qm 'storm: every open PR conflicts' && git push -q origin work:main")
	if !h.inHand(b.String()) {
		return errors.New("the storm's push to main failed")
	}
	return nil
}

// advance moves the clock one round on, and further while nothing happens:
// twice as far after each round in which no event was written and the
// world did nothing, up to eight rounds, so that a long wait costs few. A
// busy round begins with another writer holding the database, so that
// whatever the engine and the turns write first waits for it.
func (h *harness) advance() error {
	h.mu.Lock()
	clear(h.applied)
	h.mu.Unlock()
	var events int64
	if err := h.db.QueryRow("SELECT COUNT(*) FROM events WHERE kind <> 'soak'").Scan(&events); err != nil {
		return err
	}
	if h.idle++; events != h.events || h.acted {
		h.idle, h.quiet = 0, h.clock.Now()
	}
	h.events, h.acted = events, false
	step := round << min(h.idle, 3)
	if !slices.Contains(h.sc.Busy, h.round) {
		return h.clock.advance(step)
	}
	return h.other.Tx(bg, func(*store.Tx) error {
		if err := h.clock.advance(step); err != nil {
			return err
		}
		time.Sleep(200 * time.Millisecond) // how long the database is busy: nothing is waited for
		return nil
	})
}

// run takes the scenario to its end, checking every invariant each time the
// world has come to rest.
func (h *harness) run() error {
	// Autopilot turns the approved tickets into tasks; no model plans anything.
	if _, err := mcp.Do(bg, h.s, mcp.Caller{Role: "owner"}, "mode", mcp.Args{"name": "autopilot", "value": "on"}); err != nil {
		return err
	}
	h.start()
	for h.round = 0; ; h.round++ {
		if err := h.settle(); err != nil {
			return h.failure(err)
		}
		if err := h.check(); err != nil {
			return h.failure(err)
		}
		done, err := h.finished()
		if err != nil || done {
			if err == nil {
				err = h.end()
			}
			if err != nil {
				return h.failure(err)
			}
			h.stats.rounds = h.round
			return nil
		}
		// The longest wait saddle has is a ticket's ten minutes before it is
		// offered again: hours of nothing is a run that will not end.
		if now := h.clock.Now(); now.Sub(h.began) > h.limit || now.Sub(h.quiet) > wedged {
			return h.failure(fmt.Errorf("not finished: %s of the fake clock have passed, the last %s with no event and nothing done to any PR",
				now.Sub(h.began), now.Sub(h.quiet)))
		}
		h.faults()
		for _, act := range []func() error{h.owner, h.world, h.advance} {
			if err := act(); err != nil {
				return h.failure(err)
			}
		}
	}
}

// failure is an error with everything needed to look into it, and the seed
// that replays it.
func (h *harness) failure(err error) error {
	var b strings.Builder
	fmt.Fprintf(&b, "soak seed %d, %d tickets, at %s: %v\n", h.sc.Seed, len(h.sc.Tickets), h.at(), err)
	fmt.Fprintf(&b, "replay it with: SOAK_SEED=%d SOAK_TICKETS=%d go test ./internal/soak -run TestSoak\n", h.sc.Seed, len(h.sc.Tickets))
	fmt.Fprintf(&b, "scenario: mode %s, reviews %t, workers %d, patience %d, kills %v, down %v, base red %v, busy %v\n",
		h.sc.Mode, h.sc.Reviews, h.sc.Workers, h.sc.Patience, h.sc.Kills, h.sc.Down, h.sc.BaseRed, h.sc.Busy)
	if tasks, terr := h.tasks(h.db); terr == nil {
		for _, t := range tasks {
			tk, _ := h.sc.ticket(t.ticket)
			fmt.Fprintf(&b, "  %s ticket %d (%s) %s pr=%d fixes=%d since +%s", t.name(), t.ticket, tk.Fault, t.at(), t.pr, t.fix,
				time.UnixMilli(t.since).Sub(h.began))
			if pr, err := h.f.PR(bg, t.pr); err == nil && t.live() {
				fmt.Fprintf(&b, "; the forge: %s %s behind=%t automerge=%t queued=%t review=%q labels=%v checks=%v", pr.State, pr.Mergeable, pr.Behind,
					pr.AutoMerge, pr.InQueue, pr.Review, pr.Labels, pr.Checks)
			}
			b.WriteString("\n")
		}
	}
	if snap, serr := h.s.Snapshot(bg, 0); serr == nil {
		for _, r := range snap.Retries {
			fmt.Fprintf(&b, "  retry %s x%d: %s\n", r.Key, r.Attempts, r.LastError)
		}
		for _, a := range snap.Running {
			log, _ := os.ReadFile(turn.LogPath(h.state, a.Task, a.ID))
			lines := strings.Split(strings.TrimSpace(string(log)), "\n")
			fmt.Fprintf(&b, "  running attempt %d of t%d pid %d (%s, resume %v); its log ends:\n    %s\n", a.ID, a.Task, a.PID, h.kinds[a.ID], a.ResumeArgv,
				strings.Join(lines[max(0, len(lines)-4):], "\n    "))
		}
	}
	h.mu.Lock()
	lines := strings.Split(strings.TrimSpace(h.log.String()), "\n")
	h.mu.Unlock()
	fmt.Fprintf(&b, "the engine's last lines:\n  %s", strings.Join(lines[max(0, len(lines)-40):], "\n  "))
	return errors.New(b.String())
}
