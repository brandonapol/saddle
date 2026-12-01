// Package drivertest is the contract every driver passes: Run checks a
// driver's commands and its reading of recorded streams.
package drivertest

import (
	"bytes"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/brandonapol/saddle/v2/internal/driver"
)

// Fixture is one recorded turn and what the driver must make of it.
type Fixture struct {
	Name   string
	Stream []byte // the CLI's output, as recorded
	Exit   int    // its exit code
	// Want is the outcome. Kind and Reset are checked; Detail is not.
	Want    driver.Outcome
	Session string   // the session id the stream gives; "" if it gives none
	Tools   []string // the tools the stream shows, in order
}

// turn is the turn every driver builds its commands for.
var turn = driver.Turn{
	Prompt: "Fix the flaky test in the parser.",
	Cwd:    "/repo/worktrees/t7",
	Dir:    "/repo/state/attempts/42",
	Model:  "the-model",
	MCP: driver.MCP{
		Command: []string{"/usr/local/bin/saddle-under-test", "mcp"},
		Env:     map[string]string{"SADDLE_TASK_UNDER_TEST": "7"},
	},
	Allow: []string{"Edit"},
	Deny:  []string{"Bash(git push:*)"},
	Args:  []string{"--extra-from-config"},
}

const session = "session-under-test-123"

// Run checks d against the driver contract and against each fixture.
func Run(t *testing.T, d driver.Driver, fixtures []Fixture) {
	t.Run("commands", func(t *testing.T) {
		if d.Name() == "" || d.Name() != strings.ToLower(d.Name()) {
			t.Errorf("Name() = %q: want a lower-case provider name", d.Name())
		}
		start, resume := d.Start(turn), d.Resume(turn, session)
		checkCmd(t, "Start", start)
		checkCmd(t, "Resume", resume)
		if !reflect.DeepEqual(start, d.Start(turn)) || !reflect.DeepEqual(resume, d.Resume(turn, session)) {
			t.Error("Start and Resume must be pure: the same turn gave two different commands")
		}
		if !slices.Contains(resume.Argv, session) {
			t.Errorf("Resume: argv %q does not name the session", resume.Argv)
		}
		if strings.Contains(everything(start), session) {
			t.Error("Start: the command names a session it was not given")
		}
	})

	t.Run("unknown lines", func(t *testing.T) {
		for _, line := range []string{"", " ", "{", "}", "null", "[]", "42", `"end"`, "{}", `{"type":`,
			"\x00\xff\xfe", "Error: something went wrong", strings.Repeat("x", 1<<20)} {
			for _, e := range d.Parse([]byte(line)) {
				if e.Kind == driver.End || e.Kind == driver.Session {
					t.Errorf("Parse(%.20q) gave a %s event", line, e.Kind)
				}
			}
		}
	})

	for _, f := range fixtures {
		t.Run(f.Name, func(t *testing.T) { checkFixture(t, d, f) })
	}
}

// everything is all a command hands the CLI, to search.
func everything(c driver.Cmd) string {
	parts := append(slices.Clone(c.Argv), c.Env...)
	parts = append(parts, c.Stdin)
	for _, f := range c.Files {
		parts = append(parts, string(f.Data))
	}
	return strings.Join(parts, "\n")
}

func checkCmd(t *testing.T, name string, c driver.Cmd) {
	t.Helper()
	if len(c.Argv) == 0 || c.Argv[0] == "" {
		t.Fatalf("%s: no argv", name)
	}
	if !slices.Contains(c.Argv, turn.Args[0]) {
		t.Errorf("%s: argv %q lacks the extra arguments from config", name, c.Argv)
	}
	all := everything(c)
	for what, s := range map[string]string{
		"the prompt": turn.Prompt, "the model": turn.Model,
		"the MCP server's command": turn.MCP.Command[0], "the MCP server's env": "SADDLE_TASK_UNDER_TEST",
	} {
		if !strings.Contains(all, s) {
			t.Errorf("%s: %s (%q) is not in the argv, env, stdin or files", name, what, s)
		}
	}
	for _, e := range c.Env {
		if k, _, ok := strings.Cut(e, "="); !ok || k == "" {
			t.Errorf("%s: env entry %q is not KEY=VALUE", name, e)
		}
	}
	seen := map[string]bool{}
	for _, f := range c.Files {
		if !filepath.IsLocal(f.Path) || seen[f.Path] {
			t.Errorf("%s: file %q must be a path inside the attempt's directory, named once", name, f.Path)
		}
		seen[f.Path] = true
	}
}

func checkFixture(t *testing.T, d driver.Driver, f Fixture) {
	n := driver.NewNormaliser(d)
	var events []driver.Event
	err := n.Run(bytes.NewReader(f.Stream), func(raw []byte, got []driver.Event) {
		d.Parse(raw) // a panic the normaliser would swallow fails the test here
		events = append(events, got...)
	})
	if err != nil {
		t.Fatal(err)
	}
	got := d.Classify(f.Exit, n.Tail())
	if got.Kind != f.Want.Kind || got.Reset != f.Want.Reset {
		t.Errorf("Classify(%d) = %+v, want kind %q and reset %d", f.Exit, got, f.Want.Kind, f.Want.Reset)
	}
	var sess string
	var tools []string
	for _, e := range events {
		switch e.Kind {
		case driver.Session:
			sess = e.Session
		case driver.Tool:
			tools = append(tools, e.Tool)
		}
	}
	if sess != f.Session {
		t.Errorf("session = %q, want %q", sess, f.Session)
	}
	if !slices.Equal(tools, f.Tools) {
		t.Errorf("tools = %q, want %q", tools, f.Tools)
	}
	// A turn that went well said so: its stream has a terminal line. One
	// that was cut short must not look as if it had.
	if f.Want.Kind == driver.OK && !n.Ended() {
		t.Errorf("an ok turn's stream has no end event; events: %+v", events)
	}
}
