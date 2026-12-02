package soak

import (
	"context"
	"database/sql"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/brandonapol/saddle/v2/internal/driver"
	"github.com/brandonapol/saddle/v2/internal/driver/fake"
	"github.com/brandonapol/saddle/v2/internal/mcp"
	"github.com/brandonapol/saddle/v2/internal/store"
	"github.com/brandonapol/saddle/v2/internal/turn"
)

var bg = context.Background()

// saddle is the binary the engine runs for `turn`, and a turn for `mcp`.
var saddle string

// raceDetector is true in a test binary built with -race.
var raceDetector bool

// The test binary is also the saddle binary the engine runs: `turn` is the
// real wrapper and `mcp` the real MCP server, each on its world's clock.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "turn":
			os.Exit(wrapper(os.Args[2:]))
		case "mcp":
			os.Exit(mcpServer())
		}
	}
	dir, err := os.MkdirTemp("", "soak")
	if err != nil {
		panic(err)
	}
	bin := filepath.Join(dir, "saddle-fake")
	build := exec.Command("go", "build", "-o", bin, "github.com/brandonapol/saddle/v2/internal/driver/fake/saddle-fake")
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
	driver.Register(fake.Driver{Bin: bin}) // the engine asks it what a role may do
	if saddle, err = os.Executable(); err != nil {
		panic(err)
	}
	if raceDetector {
		// The engine, the store and the state machine are checked for races
		// in this process. The wrapper and the MCP server of every turn are
		// processes of their own, raced by their own packages' tests: here
		// they are this test binary built plain, which starts ten times faster.
		saddle = filepath.Join(dir, "soak.test")
		if out, err := exec.Command("go", "test", "-c", "-o", saddle, ".").CombinedOutput(); err != nil {
			panic(fmt.Sprintf("build the wrapper: %v\n%s", err, out))
		}
	}
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// A world is one directory: the origin, the checkout with its state
// directory, the clock and the scenario. Every process finds the last two
// from the state directory it was given.
func rootOf(stateDir string) string { return filepath.Dir(filepath.Dir(stateDir)) }

// fileClock is the world's clock as another process reads it: a file that
// holds the time in Unix milliseconds, which the harness replaces to move
// time on.
type fileClock string

func (c fileClock) Now() time.Time {
	data, _ := os.ReadFile(string(c))
	ms, _ := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
	return time.UnixMilli(ms)
}

func (c fileClock) After(d time.Duration) <-chan time.Time {
	ch, until := make(chan time.Time, 1), c.Now().Add(d)
	go func() {
		for ; c.Now().Before(until); time.Sleep(5 * time.Millisecond) {
		}
		ch <- c.Now()
	}()
	return ch
}

// wrapper is `saddle2 turn`, as cmd/saddle has it, on the fake driver
// playing the turn the scenario gives this attempt.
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
	clock := fileClock(filepath.Join(rootOf(o.StateDir), "clock"))
	o.Clock = clock
	s, err := store.Open(o.StateDir)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer s.Close()
	s.Now = clock.Now
	script, err := scriptFor(s, o.StateDir, attempt, clock.Now())
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	driver.Register(fake.Driver{Bin: os.Getenv(fake.BinEnv), Clock: string(clock), Script: script})
	ctx, cancel := signal.NotifyContext(bg, syscall.SIGTERM, syscall.SIGINT)
	defer cancel()
	if err := turn.Run(ctx, s, attempt, o); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

// mcpServer is `saddle2 mcp`, as mcp.Main runs it, on the world's clock.
func mcpServer() int {
	state := os.Getenv("SADDLE_STATE")
	c := mcp.Caller{Role: os.Getenv("SADDLE_ROLE")}
	c.Task, _ = strconv.ParseInt(os.Getenv("SADDLE_TASK"), 10, 64)
	s, err := store.Open(state)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer s.Close()
	s.Now = fileClock(filepath.Join(rootOf(state), "clock")).Now
	if err := mcp.Serve(bg, s, c, "soak", os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

// readDB opens the world's database for reading with SQL of the test's own:
// the invariants are checked against the rows, not through the code they
// check.
func readDB(stateDir string) (*sql.DB, error) {
	return sql.Open("sqlite", "file:"+filepath.Join(stateDir, store.DBFile)+"?mode=ro&_pragma=busy_timeout(10000)")
}

// turnOf is which turn of its ticket an attempt is, counted over every task
// the ticket has had: the scenario scripts a ticket's turns in that order.
func turnOf(db *sql.DB, attempt int64) (ticket int64, turn int, err error) {
	var name string
	err = db.QueryRow(`SELECT t.ticket, (SELECT COUNT(*) FROM attempts b JOIN tasks u ON u.id = b.task
		WHERE u.ticket = t.ticket AND b.id < a.id) FROM attempts a JOIN tasks t ON t.id = a.task WHERE a.id = ?`, attempt).Scan(&name, &turn)
	ticket, _ = strconv.ParseInt(name, 10, 64)
	return ticket, turn, err
}

// scriptFor is the turn the scenario gives an attempt.
func scriptFor(s *store.Store, stateDir string, attempt int64, now time.Time) (fake.Script, error) {
	sc, err := loadScenario(rootOf(stateDir))
	if err != nil {
		return nil, err
	}
	db, err := readDB(stateDir)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	n, turn, err := turnOf(db, attempt)
	if err != nil {
		return nil, err
	}
	tk, ok := sc.ticket(n)
	if !ok {
		return fake.Unfinished(), nil
	}
	var msgs []store.Message
	if err := s.Tx(bg, func(x *store.Tx) (err error) { msgs, err = x.Delivered(attempt); return err }); err != nil {
		return nil, err
	}
	conflict := false
	for _, m := range msgs {
		conflict = conflict || m.Kind == "conflict"
	}
	return tk.script(tk.kind(turn), attempt, conflict, now), nil
}

func step(e driver.Event) fake.Step { return fake.Emit(e) }

// script is one turn of a ticket's worker. The good turn does what a real
// worker is told to: it commits a change of its own under soak/t<n>/, takes
// base's side of nothing (a conflict it was told of is rebased with its own
// work kept), and calls finish with a PR that closes its ticket.
func (tk ticket) script(kind string, attempt int64, conflict bool, now time.Time) fake.Script {
	switch kind {
	case "crash":
		return fake.Crashes()
	case "hang", "wrapkill", "kill":
		return fake.Hangs()
	case "unfinished":
		return fake.Unfinished()
	case "quota":
		return fake.QuotaError(now.Add(quotaReset).Unix())
	case "auth":
		return fake.AuthError()
	}
	out := fake.Script{
		step(driver.Event{Kind: driver.Session, Session: fmt.Sprintf("soak-%d", tk.N)}),
		step(driver.Event{Kind: driver.Text, Text: "working on it"}),
	}
	body := fmt.Sprintf(`What changed.\n\nCloses #%d`, tk.N)
	if kind == "norules" {
		body = "What changed."
	}
	finish := fake.Call("finish", fmt.Sprintf(`{"status":"done","summary":"did it","pr_title":"Ticket %d","pr_body":"%s"}`, tk.N, body))
	switch kind {
	case "ask":
		out = append(out, fake.Call("ask", `{"question":"Which way?","options":["a","b"]}`))
	case "nochange":
		out = append(out, fake.Call("finish", `{"status":"no_change","summary":"nothing needed changing"}`))
	case "background":
		out = append(out, fake.Background(), fake.Run(tk.work(attempt, conflict, kind)), finish)
	default:
		out = append(out, fake.Run(tk.work(attempt, conflict, kind)), finish)
	}
	return append(out, step(driver.Event{Kind: driver.Usage, In: 1200, Out: 300, Cost: 0.01}), step(driver.Event{Kind: driver.End}))
}

// work is the shell of a good turn, and of the turns that break one rule.
func (tk ticket) work(attempt int64, conflict bool, kind string) string {
	var b strings.Builder
	// A lock a dead git left is in the worker's way too; it does what git's own message says.
	b.WriteString("set -e\nrm -f \"$(git rev-parse --absolute-git-dir)/index.lock\"\n")
	if conflict {
		// Rebase as the message says, keeping this task's side of each conflict.
		b.WriteString(`git fetch -q origin
git rebase origin/main >/dev/null 2>&1 || {
  n=0
  until GIT_EDITOR=true git rebase --continue >/dev/null 2>&1; do
    n=$((n+1)); [ $n -lt 20 ] || { git rebase --abort; exit 1; }
    git checkout --theirs -- . 2>/dev/null || true
    git add -A
  done
}
`)
	}
	fmt.Fprintf(&b, "git rm -qf --ignore-unmatch soak-broken\nmkdir -p soak/t%d\necho 'attempt %d' >> soak/t%d/work.txt\n", tk.N, attempt, tk.N)
	if tk.Shared != 0 {
		fmt.Fprintf(&b, "mkdir -p shared\necho 'ticket %d' > shared/%d.txt\n", tk.N, tk.Shared)
	}
	if kind == "breaks" {
		b.WriteString("echo broken > soak-broken\n")
	}
	fmt.Fprintf(&b, "git add -A\ngit commit -qm 'ticket %d: attempt %d'\n", tk.N, attempt)
	if kind == "dirty" {
		fmt.Fprintf(&b, "echo left > soak/t%d/uncommitted.txt\n", tk.N)
	}
	return b.String()
}
