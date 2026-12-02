// Package fake is a driver for tests. Its CLI is a real executable, built
// from saddle-fake below, that plays a scripted turn: it prints stream lines,
// calls the MCP server it was given, sleeps on a fake clock, exits with a
// code or hangs. Its stream is one JSON driver.Event per line.
package fake

import (
	"cmp"
	"context"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/brandonapol/saddle/v2/internal/driver"
)

// Step is one thing the fake CLI does. Exactly one field is set.
type Step struct {
	Emit  *driver.Event   `json:"emit,omitempty"`  // print it as a stream line
	Raw   string          `json:"raw,omitempty"`   // print this line as it is
	Run   string          `json:"run,omitempty"`   // run this shell command and print its output as text
	Call  string          `json:"call,omitempty"`  // call this tool on the MCP server, with Args
	Args  json.RawMessage `json:"args,omitempty"`  // the tool's arguments
	Sleep time.Duration   `json:"sleep,omitempty"` // wait this long on the clock
	Exit  *int            `json:"exit,omitempty"`  // exit with this code
	Hang  bool            `json:"hang,omitempty"`  // never exit
	// Background starts a child that outlives the CLI and holds its stdout,
	// as an agent's backgrounded command does, and prints a text event
	// "background <pid>" naming it.
	Background bool `json:"background,omitempty"`
}

// Script is a turn the fake CLI plays. One that runs out exits with 0.
type Script []Step

// Prompt is the script as a prompt: a turn whose prompt is a script plays it,
// so a test picks each task's turn through the task's own prompt.
func (s Script) Prompt() string {
	data, _ := json.Marshal(s)
	return string(data)
}

// Emit prints a stream event.
func Emit(e driver.Event) Step { return Step{Emit: &e} }

// Raw prints a line as it is: one the driver does not know, for example.
func Raw(line string) Step { return Step{Raw: line} }

// Run runs a shell command where the CLI runs, in its environment, as an
// agent's Bash tool does.
func Run(command string) Step { return Step{Run: command} }

// Call calls a tool on the MCP server the turn was given. args is JSON.
func Call(tool, args string) Step { return Step{Call: tool, Args: json.RawMessage(args)} }

// Sleep waits on the driver's clock.
func Sleep(d time.Duration) Step { return Step{Sleep: d} }

// Exit ends the process with a code.
func Exit(code int) Step { return Step{Exit: &code} }

// Hang never exits and prints nothing more.
func Hang() Step { return Step{Hang: true} }

// Background leaves a child process running after the CLI has gone.
func Background() Step { return Step{Background: true} }

func opening() Script {
	return Script{
		Emit(driver.Event{Kind: driver.Session, Session: "fake-session"}),
		Emit(driver.Event{Kind: driver.Text, Text: "working on it"}),
	}
}

func closing() Script {
	return Script{
		Emit(driver.Event{Kind: driver.Usage, In: 1200, Out: 300, Cost: 0.01}),
		Emit(driver.Event{Kind: driver.End}),
	}
}

// Finishes is a clean turn: the worker calls finish with status done.
func Finishes() Script {
	call := Call("finish", `{"status":"done","summary":"did it","pr_title":"A change","pr_body":"What changed."}`)
	return append(append(opening(), call), closing()...)
}

// Unfinished is a turn that ends cleanly without calling finish or ask.
func Unfinished() Script { return append(opening(), closing()...) }

// QuotaError is a turn the provider refused for quota. reset is the unix
// time it said it returns, or 0 if it didn't say.
func QuotaError(reset int64) Script {
	e := driver.Event{Kind: driver.Error, Err: driver.ErrQuota, Text: "usage limit reached", Reset: reset}
	return append(opening(), Emit(e), Exit(1))
}

// AuthError is a turn that could not start because the CLI is signed out.
func AuthError() Script {
	e := driver.Event{Kind: driver.Error, Err: driver.ErrAuth, Text: "not signed in"}
	return Script{Emit(e), Exit(1)}
}

// Hangs is a turn that starts and then goes silent for ever.
func Hangs() Script { return append(opening(), Hang()) }

// Crashes is a turn that dies mid-stream.
func Crashes() Script { return append(opening(), Raw(`{"kind":"text","text":"half a li`), Exit(2)) }

// cliPackage is the fake CLI's package.
const cliPackage = "github.com/brandonapol/saddle/v2/internal/driver/fake/saddle-fake"

// scriptFile is where the script is written, in the attempt's directory.
const scriptFile = "fake-script.json"

// clockEnv names the file that holds the fake time.
const clockEnv = "SADDLE_FAKE_CLOCK"

// BinEnv names the fake CLI for a saddle2 built with the fake tag.
const BinEnv = "SADDLE_FAKE_BIN"

// FromEnv is the driver a separately built saddle2 registers: the CLI that
// BinEnv names, on the clock file SADDLE_FAKE_CLOCK names, playing each
// task's prompt. It reports false when BinEnv is unset.
func FromEnv(getenv func(string) string) (Driver, bool) {
	bin := getenv(BinEnv)
	return Driver{Bin: bin, Clock: getenv(clockEnv), Script: Unfinished()}, bin != ""
}

// Build compiles the fake CLI into the test's temp directory and returns
// its path.
func Build(t testing.TB) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "saddle-fake")
	if out, err := exec.Command("go", "build", "-o", bin, cliPackage).CombinedOutput(); err != nil {
		t.Fatalf("build the fake CLI: %v\n%s", err, out)
	}
	return bin
}

// Driver is the fake driver.
type Driver struct {
	Bin string // the fake CLI, from Build
	As  string // the provider it is registered as; "" is "fake"
	// Script is the turn to play when neither the prompt nor its last line is a script.
	Script Script
	// Clock is a file holding the fake time in milliseconds, which a test
	// writes to move time on. Empty makes Sleep wait for real.
	Clock string
}

// plan is the script file: everything the fake CLI needs for one turn.
type plan struct {
	Steps Script     `json:"steps"`
	MCP   driver.MCP `json:"mcp"`
}

// Name is "fake", unless As names a second provider for a test of two.
func (d Driver) Name() string { return cmp.Or(d.As, "fake") }

// Probe reports the fake CLI as installed when Bin can be run.
func (d Driver) Probe(context.Context) (driver.Info, error) {
	if _, err := exec.LookPath(d.Bin); err != nil {
		return driver.Info{Detail: err.Error()}, nil
	}
	return driver.Info{Installed: true, SignedIn: true, Version: "fake"}, nil
}

// Permit denies a worker "push" and allows the orchestrator "read".
func (Driver) Permit(role string, _ []string) (allow, deny, args []string) {
	if role == "orchestrator" {
		return []string{"read"}, []string{"edit"}, nil
	}
	return []string{"edit", "run"}, []string{"push"}, nil
}

// Start plays the script from the start.
func (d Driver) Start(t driver.Turn) driver.Cmd { return d.cmd(t, "") }

// Resume plays the script with its session events carrying session.
func (d Driver) Resume(t driver.Turn, session string) driver.Cmd { return d.cmd(t, session) }

// Attach is the fake CLI in interactive mode: it reads what is typed until
// its input ends.
func (d Driver) Attach(session string) driver.Cmd {
	return driver.Cmd{Argv: []string{d.Bin, "--attach", session}}
}

func (d Driver) cmd(t driver.Turn, session string) driver.Cmd {
	steps := d.Script
	var fromPrompt Script
	last := t.Prompt[strings.LastIndexByte(t.Prompt, '\n')+1:] // a message that is a script, after a brief and a digest
	if strings.HasPrefix(t.Prompt, "[") && json.Unmarshal([]byte(t.Prompt), &fromPrompt) == nil {
		steps = fromPrompt
	} else if strings.HasPrefix(last, "[") && json.Unmarshal([]byte(last), &fromPrompt) == nil {
		steps = fromPrompt
	}
	data, _ := json.Marshal(plan{Steps: steps, MCP: t.MCP})
	argv := []string{d.Bin, filepath.Join(t.Dir, scriptFile)}
	if t.Model != "" {
		argv = append(argv, "--model", t.Model)
	}
	if session != "" {
		argv = append(argv, "--resume", session)
	}
	for _, rule := range t.Allow {
		argv = append(argv, "--allow", rule)
	}
	for _, rule := range t.Deny {
		argv = append(argv, "--deny", rule)
	}
	c := driver.Cmd{
		Argv:  append(argv, t.Args...),
		Stdin: t.Prompt,
		Files: []driver.File{{Path: scriptFile, Data: data}},
	}
	if d.Clock != "" {
		c.Env = []string{clockEnv + "=" + d.Clock}
	}
	return c
}

// Parse reads one line of the fake CLI's stream: a JSON driver.Event.
func (Driver) Parse(line []byte) []driver.Event {
	var e driver.Event
	if json.Unmarshal(line, &e) != nil || e.Kind == "" {
		return nil
	}
	return []driver.Event{e}
}

// Classify is the shared rule, with nothing of the fake's own.
func (Driver) Classify(exit int, tail []driver.Event) driver.Outcome {
	return driver.Classify(exit, tail)
}
