package turn

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/brandonapol/saddle/internal/core"
	"github.com/brandonapol/saddle/internal/driver"
	"github.com/brandonapol/saddle/internal/store"
	"golang.org/x/sys/unix"
)

// Clock is the time the wrapper waits on. Tests replace it.
type Clock interface {
	Now() time.Time
	After(time.Duration) <-chan time.Time
}

type realClock struct{}

func (realClock) Now() time.Time                         { return time.Now() }
func (realClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

// Options is what the wrapper is told. Only StateDir is required.
type Options struct {
	StateDir    string        // saddle's state directory: <repo>/.saddle
	IdleTimeout time.Duration // no output for this long ends the turn as timeout; 0 means 20m
	Grace       time.Duration // how long a CLI gets to exit once told to; 0 means 10s
	// MCP is the command of the MCP server the agent is given, without its
	// env: the wrapper adds SADDLE_ROLE, SADDLE_TASK and SADDLE_STATE. Empty
	// gives the agent none.
	MCP []string
	// Args, Allow and Deny go to the driver as they are: the engine decided
	// them, from the driver's Permit and [providers.<name>] args.
	Args, Allow, Deny []string
	// Attribution is the repo's rule, "none" or "allowed": a driver whose
	// CLI can drop its own attribution does so for "none".
	Attribution string
	// Env is added to the CLI's environment, KEY=VALUE, after the driver's.
	Env []string
	// Log is the attempt's log, already open and locked, as Spawn hands it
	// over. Nil makes Run open and lock it. Run closes it.
	Log   *os.File
	Clock Clock
}

// Flags are the flags of `saddle turn` that the engine sets, as Spawn's
// flags. The state directory is the command's own flag.
func (o *Options) Flags(fs *flag.FlagSet) {
	fs.DurationVar(&o.IdleTimeout, "idle", 0, "end the turn as timeout after this long with no output (default 20m)")
	fs.DurationVar(&o.Grace, "grace", 0, "how long the CLI gets to exit before it is killed (default 10s)")
	fs.StringVar(&o.Attribution, "attribution", "", "the repo's attribution rule, none or allowed (default none)")
	for name, list := range map[string]*[]string{"arg": &o.Args, "allow": &o.Allow, "deny": &o.Deny, "env": &o.Env} {
		fs.Func(name, "one "+name+" of the CLI's turn, as the engine decided it (repeatable)", func(v string) error {
			*list = append(*list, v)
			return nil
		})
	}
}

// Line is one line of an attempt's log. A line of the CLI's output has Raw
// and the stream events the driver read from it. The wrapper's own lines
// have Start (the first), Outcome (the last) or Note.
type Line struct {
	TS      int64          `json:"ts"` // Unix milliseconds
	Raw     string         `json:"raw,omitempty"`
	Stderr  bool           `json:"stderr,omitempty"` // Raw came from the CLI's stderr
	Events  []driver.Event `json:"events,omitempty"`
	Start   *Start         `json:"start,omitempty"`
	Outcome string         `json:"outcome,omitempty"`
	Detail  string         `json:"detail,omitempty"`
	Reset   int64          `json:"reset,omitempty"` // outcome quota: unix time the provider returns
	Note    string         `json:"note,omitempty"`  // something the wrapper could not record
}

// Start is the processes of a turn. The CLI leads its own process group,
// inside the wrapper's session.
type Start struct {
	PID  int      `json:"pid"` // the wrapper
	CLI  int      `json:"cli"` // the CLI, and its process group
	SID  int      `json:"sid"` // the session both are in
	Argv []string `json:"argv"`
}

type run struct {
	ctx  context.Context // never cancelled: an interrupted turn still records its outcome
	s    *store.Store
	o    Options
	att  store.Attempt
	task store.Task
	last atomic.Int64 // when the CLI last printed, Unix nanoseconds

	mu  sync.Mutex // one log line at a time
	log *os.File
}

// Run runs the turn of one attempt to its end: it starts the CLI the
// attempt's driver names, in the task's worktree, with the task's brief (on a
// first turn) and the messages delivered to the attempt as its prompt; logs
// and records its stream; and ends the attempt with its outcome, applying
// turn_ended to the task in the same transaction. Cancelling ctx interrupts
// the turn. A turn that could not start at all still ends, as a crash. The
// error is for what could not be recorded.
func Run(ctx context.Context, s *store.Store, attempt int64, o Options) error {
	if o.IdleTimeout <= 0 {
		o.IdleTimeout = 20 * time.Minute
	}
	if o.Grace <= 0 {
		o.Grace = 10 * time.Second
	}
	if o.Clock == nil {
		o.Clock = realClock{}
	}
	if o.Log != nil {
		defer o.Log.Close()
	}
	r := &run{ctx: context.WithoutCancel(ctx), s: s, o: o, log: o.Log}
	var msgs []store.Message
	err := s.Tx(r.ctx, func(x *store.Tx) (err error) {
		if r.att, err = x.Attempt(attempt); err != nil {
			return err
		}
		if r.task, err = x.Task(r.att.Task); err != nil {
			return err
		}
		msgs, err = x.Delivered(attempt)
		return err
	})
	if err != nil {
		return err
	}
	if r.att.Ended != 0 {
		return fmt.Errorf("attempt %d has already ended (%s)", attempt, r.att.Outcome)
	}
	if r.log == nil {
		if r.log, err = lockLog(LogPath(o.StateDir, r.task.ID, attempt)); err != nil {
			return err
		}
		defer r.log.Close()
	}
	out := r.play(ctx, msgs)
	if err := end(r.ctx, s, r.att, out); err != nil {
		return err
	}
	r.write(Line{Outcome: string(out.Kind), Detail: out.Detail, Reset: out.Reset})
	return nil
}

// end closes an attempt and tells its task, together and once.
func end(ctx context.Context, s *store.Store, att store.Attempt, out driver.Outcome) error {
	return s.Tx(ctx, func(x *store.Tx) error {
		if ok, err := x.EndAttempt(att.ID, string(out.Kind), out.Detail); err != nil || !ok {
			return err
		}
		if out.Kind == driver.Quota {
			p := store.Provider{Name: att.Provider, OutUntil: out.Reset * 1000, Detail: out.Detail}
			if out.Reset == 0 { // the CLI gave no reset time
				p.OutUntil = x.Now() + core.UnknownReset
			}
			if err := x.PutProvider(p); err != nil {
				return err
			}
		}
		_, _, err := x.Transition(att.Task, core.Event{Kind: core.TurnEnded, Arg: string(out.Kind)})
		return err
	})
}

func crash(format string, args ...any) driver.Outcome {
	return driver.Outcome{Kind: driver.Crash, Detail: fmt.Sprintf(format, args...)}
}

// prompt is what a turn is given: the brief when the task has no session
// yet, then an orchestrator's digest, then the messages delivered to the
// attempt, each with its sender.
func prompt(task store.Task, msgs []store.Message) string {
	var parts, rest []string
	if task.Session == "" && task.Prompt != "" {
		parts = append(parts, task.Prompt)
	}
	for _, m := range msgs {
		if m.Kind == core.DigestKind {
			parts = append(parts, m.Body)
		} else {
			rest = append(rest, "From "+m.Sender+":\n"+m.Body)
		}
	}
	parts = append(parts, rest...)
	return strings.Join(parts, "\n\n")
}

// command builds the turn and writes the files its driver asks for.
func (r *run) command(d driver.Driver, msgs []store.Message) (driver.Turn, driver.Cmd, error) {
	state, err := filepath.Abs(r.o.StateDir)
	if err != nil {
		return driver.Turn{}, driver.Cmd{}, err
	}
	t := driver.Turn{
		Prompt: prompt(r.task, msgs),
		Cwd:    r.task.Worktree,
		Dir:    Dir(state, r.task.ID, r.att.ID),
		Model:  r.att.Model,
		Args:   r.o.Args, Allow: r.o.Allow, Deny: r.o.Deny,
		Attribution: r.o.Attribution,
	}
	if t.Cwd == "" { // the orchestrator has no worktree: it runs in the repo
		t.Cwd = filepath.Dir(state)
	}
	if len(r.o.MCP) > 0 {
		t.MCP = driver.MCP{Command: r.o.MCP, Env: map[string]string{
			"SADDLE_ROLE": r.task.Role, "SADDLE_TASK": strconv.FormatInt(r.task.ID, 10), "SADDLE_STATE": state,
		}}
	}
	c := d.Start(t)
	if r.task.Session != "" {
		c = d.Resume(t, r.task.Session)
	}
	if len(c.Argv) == 0 {
		return t, c, fmt.Errorf("the %s driver gave no command", d.Name())
	}
	for _, f := range c.Files {
		if !filepath.IsLocal(f.Path) {
			return t, c, fmt.Errorf("the %s driver asked for a file outside the attempt's directory: %s", d.Name(), f.Path)
		}
		path := filepath.Join(t.Dir, f.Path)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return t, c, err
		}
		if err := os.WriteFile(path, f.Data, 0o600); err != nil {
			return t, c, err
		}
	}
	return t, c, os.MkdirAll(t.Dir, 0o700)
}

// play runs the CLI to its end and says how the turn ended.
func (r *run) play(ctx context.Context, msgs []store.Message) driver.Outcome {
	d, ok := driver.ByName(r.att.Provider)
	if !ok {
		return crash("no driver for provider %q", r.att.Provider)
	}
	t, c, err := r.command(d, msgs)
	if err != nil {
		return crash("%v", err)
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		return crash("%v", err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		return crash("%v", err)
	}
	cmd := exec.Command(c.Argv[0], c.Argv[1:]...)
	cmd.Dir, cmd.Env = t.Cwd, slices.Concat(os.Environ(), c.Env, r.o.Env)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader(c.Stdin), outW, errW
	// Its own process group, so the wrapper can kill everything the agent
	// started without killing itself.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = r.o.Grace // for a child that never reads its stdin
	err = cmd.Start()
	_, _ = outW.Close(), errW.Close()
	if err != nil {
		_, _ = outR.Close(), errR.Close()
		return crash("%v", err)
	}
	group := cmd.Process.Pid
	signal := func(sig syscall.Signal) { _ = syscall.Kill(-group, sig) }
	sid, _ := unix.Getsid(0)
	r.last.Store(r.o.Clock.Now().UnixNano())
	r.write(Line{Start: &Start{PID: os.Getpid(), CLI: group, SID: sid, Argv: c.Argv}})
	r.att.PID, r.att.Argv = os.Getpid(), c.Argv
	r.note(r.s.Tx(r.ctx, func(x *store.Tx) error { return x.PutAttempt(r.att) }))

	n := driver.NewNormaliser(d)
	var readers sync.WaitGroup
	for _, f := range []*os.File{outR, errR} {
		readers.Go(func() {
			_ = n.Run(f, func(raw []byte, events []driver.Event) {
				r.last.Store(r.o.Clock.Now().UnixNano())
				if len(raw) > 0 {
					r.write(Line{Raw: string(raw), Stderr: f == errR, Events: events})
				}
				for _, e := range events {
					r.record(d, t, e)
				}
			})
		})
	}
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()

	why := "" // why the wrapper stopped the CLI, if it did
	stop := func(reason string, sig syscall.Signal) {
		if why == "" {
			why = reason
		}
		signal(sig)
	}
	idle, interrupt := r.o.Clock.After(r.o.IdleTimeout), ctx.Done()
	var grace <-chan time.Time
	for running := true; running; {
		select {
		case <-exited:
			running = false
		case <-idle:
			quiet := r.o.Clock.Now().Sub(time.Unix(0, r.last.Load()))
			if quiet < r.o.IdleTimeout {
				idle = r.o.Clock.After(r.o.IdleTimeout - quiet)
				continue
			}
			idle = nil
			stop("timeout", syscall.SIGKILL)
		case <-interrupt:
			interrupt, grace = nil, r.o.Clock.After(r.o.Grace)
			stop("interrupted", syscall.SIGTERM)
		case <-grace:
			stop("interrupted", syscall.SIGKILL)
		}
	}
	// Nothing the agent left in the background outlives its turn. That also
	// closes the pipes; one held open by a process that left the group is
	// closed here after the grace period.
	signal(syscall.SIGKILL)
	read := make(chan struct{})
	go func() {
		readers.Wait()
		close(read)
	}()
	select {
	case <-read:
	case <-r.o.Clock.After(r.o.Grace):
	}
	_, _ = outR.Close(), errR.Close()
	<-read

	switch why {
	case "interrupted":
		return driver.Outcome{Kind: driver.Interrupted}
	case "timeout":
		if tail := n.Tail(); len(tail) > 0 && tail[len(tail)-1].Kind == driver.End {
			// It said its last turn was over and would not exit: counted as
			// ended, by what its last result says.
			return d.Classify(0, tail)
		}
		return driver.Outcome{Kind: driver.Timeout, Detail: fmt.Sprintf("no output for %s", r.o.IdleTimeout)}
	}
	exit := -1
	if ps := cmd.ProcessState; ps != nil {
		exit = ps.ExitCode()
		if ws, ok := ps.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			exit = 128 + int(ws.Signal())
		}
	}
	return d.Classify(exit, n.Tail())
}

// record keeps what the stream says in the database as it arrives: usage on
// the attempt, and the session on the task with the argv that resumes it.
func (r *run) record(d driver.Driver, t driver.Turn, e driver.Event) {
	switch {
	case e.Kind == driver.Usage:
		r.note(r.s.Tx(r.ctx, func(x *store.Tx) error { return x.AddUsage(r.att.ID, e.In, e.Out, e.Cost, e.Total) }))
	case e.Kind == driver.Session && e.Session != "":
		r.note(r.s.Tx(r.ctx, func(x *store.Tx) error {
			task, err := x.Task(r.att.Task)
			if err != nil {
				return err
			}
			if task.Session != e.Session {
				task.Session = e.Session
				if err := x.PutTask(task, "session", e.Session); err != nil {
					return err
				}
			}
			att, err := x.Attempt(r.att.ID)
			if err != nil {
				return err
			}
			t.Prompt = "" // the argv resumes the session; it does not replay this turn
			att.ResumeArgv = d.Resume(t, e.Session).Argv
			return x.PutAttempt(att)
		}))
	}
}

func (r *run) write(l Line) {
	l.TS = r.o.Clock.Now().UnixMilli()
	data, err := json.Marshal(l)
	if err != nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	_, _ = r.log.Write(append(data, '\n'))
}

func (r *run) note(err error) {
	if err != nil {
		r.write(Line{Note: err.Error()})
	}
}
