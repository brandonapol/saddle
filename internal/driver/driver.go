package driver

import (
	"context"
	"fmt"
	"sort"
	"sync"
)

// Driver knows how to start, resume and read one agent CLI. It is data plus
// two functions: Start, Resume, Parse and Classify are pure, so they can be
// tested on recorded streams. Only Probe touches the machine. A driver
// installs no hooks and never writes a file itself: it lists them in Cmd.
type Driver interface {
	// Name is the provider's name: antigravity, claude, codex, grok.
	Name() string
	// Probe reports whether the CLI is installed and signed in, and its
	// version, without starting a model turn. A CLI that is missing is not an
	// error: Info says so.
	Probe(ctx context.Context) (Info, error)
	// Start is the command for the first turn of a session.
	Start(t Turn) Cmd
	// Resume is the command for a later turn of the session with this id.
	Resume(t Turn, session string) Cmd
	// Permit is how this CLI is told what a role may do, as the Allow, Deny
	// and Args of a turn. A worker may edit files and run commands inside its
	// worktree, and may not push or open or merge a PR. The orchestrator
	// (role "orchestrator") may read with git and gh, and may not edit.
	// gitDirs are the directories outside the task's worktree that its
	// commits are written to.
	Permit(role string, gitDirs []string) (allow, deny, args []string)
	// Attach is the command a human runs, in a terminal, to carry on the
	// session with this id in the CLI's own interface. It is pure too.
	Attach(session string) Cmd
	// Parse reads one line of the CLI's output. A line it does not know gives
	// no events. It never fails and never panics.
	Parse(line []byte) []Event
	// Classify says how a turn ended, from the process's exit code (128 plus
	// the signal number when a signal killed it) and the last events of its
	// stream. It never returns Timeout: only the turn wrapper knows that.
	Classify(exit int, tail []Event) Outcome
}

// Info is what Probe found.
type Info struct {
	Installed bool
	SignedIn  bool
	Version   string
	Detail    string // why not, for the owner
}

// Turn is one run of an agent CLI with one prompt.
type Turn struct {
	Prompt string
	Cwd    string // where the CLI runs: the task's worktree
	// Dir is the attempt's own directory, outside the worktree. Cmd.Files
	// are written there, so a driver builds paths for its argv from it.
	Dir   string
	Model string // empty leaves the CLI's default
	MCP   MCP
	Allow []string // tools the agent may use without asking
	Deny  []string // tools the agent may not use
	Args  []string // extra arguments from config, passed through as they are
	// Attribution is the repo's rule: "none" when the CLI's own footer and
	// trailers must go, "allowed" when they may stay. A driver whose CLI has
	// no such switch ignores it.
	Attribution string
}

// MCP is the stdio MCP server an agent is given. A zero MCP gives none.
type MCP struct {
	Command []string
	Env     map[string]string
}

// Cmd is how to run one turn. The process runs in Turn.Cwd.
type Cmd struct {
	Argv  []string
	Env   []string // KEY=VALUE, added to the wrapper's own environment
	Stdin string
	Files []File // written before the run
}

// File is a file a driver needs written before its command runs: an MCP
// config, for example. Path is relative to Turn.Dir and stays inside it, so
// nothing is written into the worktree.
type File struct {
	Path string
	Data []byte
}

// OutcomeKind is how a turn ended. The values are the arguments of
// core.TurnEnded.
type OutcomeKind string

// Every way a turn ends.
const (
	OK          OutcomeKind = "ok"          // the CLI ran its turn and exited
	Quota       OutcomeKind = "quota"       // the provider is out until Reset
	Auth        OutcomeKind = "auth"        // the CLI is not signed in
	Crash       OutcomeKind = "crash"       // anything else that is not ok
	Timeout     OutcomeKind = "timeout"     // no output for too long; set by the turn wrapper
	Interrupted OutcomeKind = "interrupted" // stopped on purpose, to deliver a message
)

// Outcome is how a turn ended.
type Outcome struct {
	Kind   OutcomeKind
	Reset  int64  // Quota: unix time the provider said it returns; 0 if it didn't say
	Detail string // for the owner
}

// Classify is what the drivers share: the last quota or auth error in tail
// decides, then the exit code. A driver's own Classify handles what its CLI
// does differently and leaves the rest to this.
func Classify(exit int, tail []Event) Outcome {
	detail := ""
	for i := len(tail) - 1; i >= 0; i-- {
		e := tail[i]
		if e.Kind != Error {
			continue
		}
		switch e.Err {
		case ErrQuota:
			return Outcome{Kind: Quota, Reset: e.Reset, Detail: e.Text}
		case ErrAuth:
			return Outcome{Kind: Auth, Detail: e.Text}
		}
		if detail == "" {
			detail = e.Text
		}
	}
	if exit == 0 {
		return Outcome{Kind: OK}
	}
	if detail == "" {
		detail = fmt.Sprintf("exit %d", exit)
	}
	return Outcome{Kind: Crash, Detail: detail}
}

var (
	mu      sync.RWMutex
	drivers = map[string]Driver{}
)

// Register makes d available to ByName, replacing a driver of the same name.
// The real drivers register themselves when their package is imported.
func Register(d Driver) {
	mu.Lock()
	defer mu.Unlock()
	drivers[d.Name()] = d
}

// ByName returns the registered driver for a provider.
func ByName(name string) (Driver, bool) {
	mu.RLock()
	defer mu.RUnlock()
	d, ok := drivers[name]
	return d, ok
}

// Names lists the registered drivers, sorted.
func Names() []string {
	mu.RLock()
	defer mu.RUnlock()
	names := make([]string, 0, len(drivers))
	for n := range drivers {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}
