// Package cli holds the saddle commands. Each writes rows and exits. A
// command that changes something calls the function its MCP tool calls, then
// makes sure an engine is running to act on the rows.
package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/brandonapol/saddle/v2/internal/core"
	"github.com/brandonapol/saddle/v2/internal/engine"
	"github.com/brandonapol/saddle/v2/internal/mcp"
	"github.com/brandonapol/saddle/v2/internal/store"
)

// Command is one row of the command table.
type Command struct {
	Name    string
	Args    string // what follows the name in its usage line
	Help    string // one line
	Example string // one way to run it
	Run     func(*Env) error
}

var commands, placeholders = map[string]Command{}, map[string]Command{}

// register adds a command to the table. A command's own file calls it from
// its init, so adding a command changes no other file.
func register(c Command) { commands[c.Name] = c }

// placeholder adds a command that stands in until the file of the ticket
// that owns the name registers the real one, which wins.
func placeholder(c Command) { placeholders[c.Name] = c }

func init() {
	for name, ticket := range map[string]int{"mode": 976, "loop": 977, "connect": 978, "attach": 981, "doctor": 982} {
		msg := fmt.Sprintf("not built yet: see #%d", ticket)
		placeholder(Command{Name: name, Help: msg, Example: "saddle2 " + name, Run: func(*Env) error { return errors.New(msg) }})
	}
}

// Table is every command, by name.
func Table() []Command {
	all := maps.Clone(placeholders)
	maps.Copy(all, commands)
	return slices.SortedFunc(maps.Values(all), func(a, b Command) int { return strings.Compare(a.Name, b.Name) })
}

// Env is what a command runs with. Main's caller fills the exported fields
// above Flags.
type Env struct {
	Stdin          io.Reader
	Stdout, Stderr io.Writer
	Build          string                         // this binary's build id
	Create         func(string) (*os.File, error) // makes a file the owner named: cli itself writes none
	Flags          *flag.FlagSet                  // the command's flags, to add to before Parse; --state is there

	cmd   Command
	args  []string
	state *string
}

type usageError struct{ error }

func (e *Env) usagef(format string, a ...any) error { return usageError{fmt.Errorf(format, a...)} }

// ensure starts the engine if none is running. Tests replace it.
var ensure = engine.Ensure

// Main runs the command args names and returns the exit code: 2 when the
// command line was wrong, 1 when the command failed.
func Main(args []string, e Env) int {
	name := ""
	if len(args) > 0 {
		name, e.args = strings.TrimLeft(args[0], "-"), args[1:]
	}
	i := slices.IndexFunc(Table(), func(c Command) bool { return c.Name == name })
	if i < 0 {
		w, code := e.Stderr, 2
		if name == "help" || name == "h" {
			w, code = e.Stdout, 0
		} else if name != "" {
			fmt.Fprintf(w, "saddle2: there is no command %q\n", name)
		}
		fmt.Fprintln(w, "usage: saddle2 <command> [flags] [arguments]")
		for _, c := range Table() {
			fmt.Fprintf(w, "  %-8s %s\n", c.Name, c.Help)
		}
		fmt.Fprintln(w, "`saddle2 <command> --help` shows its flags and an example. Every command takes --state <dir>.")
		return code
	}
	e.cmd = Table()[i]
	e.Flags = flag.NewFlagSet(name, flag.ContinueOnError)
	e.Flags.SetOutput(io.Discard)
	e.state = e.Flags.String("state", "", "the state `dir`ectory (default: "+store.StateDir+" at the top of this repo)")
	err := e.cmd.Run(&e)
	var wrong usageError
	switch {
	case err == nil:
		return 0
	case errors.Is(err, flag.ErrHelp):
		e.usage(e.Stdout)
		return 0
	case !errors.Is(err, errSaid):
		fmt.Fprintf(e.Stderr, "saddle2 %s: %v\n", name, err)
	}
	if errors.As(err, &wrong) {
		e.usage(e.Stderr)
		return 2
	}
	return 1
}

// errSaid is a failure the command has already printed.
var errSaid = errors.New("failed")

func (e *Env) usage(w io.Writer) {
	fmt.Fprintf(w, "usage: saddle2 %s\n%s\nexample: %s\n", strings.TrimSpace(e.cmd.Name+" "+e.cmd.Args), e.cmd.Help, e.cmd.Example)
	e.Flags.SetOutput(w)
	e.Flags.PrintDefaults()
}

// Parse reads the command's flags, which may come before or after its
// arguments, and returns the arguments: at least least, and at most most
// unless most is negative.
func (e *Env) Parse(least, most int) ([]string, error) {
	var args []string
	for rest := e.args; ; rest = e.Flags.Args()[1:] {
		if err := e.Flags.Parse(rest); errors.Is(err, flag.ErrHelp) {
			return nil, err
		} else if err != nil {
			return nil, usageError{err}
		}
		if e.Flags.NArg() == 0 {
			break
		}
		args = append(args, e.Flags.Arg(0))
	}
	if len(args) < least || (most >= 0 && len(args) > most) {
		return nil, e.usagef("got %d arguments", len(args))
	}
	return args, nil
}

// State decides where the state directory is, for every command: --state if
// given, else .saddle2 in the nearest directory at or above the current one
// that has it, up to the top of this git checkout. A linked worktree is not
// the top: a task's worktree finds its repo's. Only init names a directory
// that is not there yet.
func (e *Env) State() (string, error) {
	if *e.state != "" {
		return filepath.Abs(*e.state)
	}
	isDir := func(path string) bool {
		fi, err := os.Stat(path)
		return err == nil && fi.IsDir()
	}
	cwd, err := os.Getwd()
	for d := cwd; err == nil; d = filepath.Dir(d) {
		dir := filepath.Join(d, store.StateDir)
		switch {
		case isDir(dir), isDir(filepath.Join(d, ".git")) && e.cmd.Name == "init":
			return dir, nil
		case isDir(filepath.Join(d, ".git")):
			return "", fmt.Errorf("%s has no %s: run `saddle2 init` there first", d, store.StateDir)
		case d == filepath.Dir(d):
			err = fmt.Errorf("%s is not inside a git checkout: cd into the repo, or pass --state <dir>", cwd)
		}
	}
	return "", err
}

// Open opens the store in the state directory, and says where that is.
func (e *Env) Open() (*store.Store, string, error) {
	dir, err := e.State()
	if err != nil {
		return nil, "", err
	}
	s, err := store.Open(dir)
	return s, dir, err
}

// do runs one of the MCP server's tools as the owner, prints what it says,
// and makes sure an engine is running to act on the rows it wrote.
func (e *Env) do(tool string, a mcp.Args) error {
	s, dir, err := e.Open()
	if err != nil {
		return err
	}
	defer s.Close()
	r, err := mcp.Do(context.Background(), s, mcp.Caller{Role: "owner"}, tool, a)
	if _, illegal := errors.AsType[*core.IllegalError](err); illegal || errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("%w: `saddle2 status` shows every task and its state", err)
	} else if err != nil {
		return err
	}
	fmt.Fprintln(e.Stdout, strings.Join(append([]string{r.Summary}, r.Rows...), "\n"))
	return ensure(context.Background(), s, dir, e.Build)
}
