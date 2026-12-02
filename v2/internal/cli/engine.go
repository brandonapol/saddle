package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/brandonapol/saddle/v2/internal/config"
	"github.com/brandonapol/saddle/v2/internal/core"
	"github.com/brandonapol/saddle/v2/internal/engine"
	"github.com/brandonapol/saddle/v2/internal/forge"
	"github.com/brandonapol/saddle/v2/internal/git"
	"github.com/brandonapol/saddle/v2/internal/mcp"
	"github.com/brandonapol/saddle/v2/internal/store"
	"github.com/brandonapol/saddle/v2/internal/triage"
	"github.com/brandonapol/saddle/v2/internal/tui"
	"github.com/brandonapol/saddle/v2/internal/turn"
)

func init() {
	register(Command{Name: "engine", Args: "[--foreground] [--wait 30s]", Help: "make sure this repo's engine is running", Example: "saddle2 engine", Run: runEngine})
	register(Command{Name: "down", Args: "[--turns]", Help: "stop the engine; the next command that changes something starts it again", Example: "saddle2 down --turns", Run: runDown})
	register(Command{Name: "turn", Args: "[--idle 20m] [--grace 10s] <attempt>", Help: "run one turn: the wrapper the engine starts", Example: "saddle2 turn 12", Run: runTurn})
	register(Command{Name: "up", Args: "[--trace file]", Help: "show the TUI", Example: "saddle2 up", Run: up})
	register(Command{Name: "mcp", Help: "serve the MCP tools to the agent SADDLE_ROLE and SADDLE_TASK name", Example: "SADDLE_ROLE=orchestrator saddle2 mcp", Run: runMCP})
	register(Command{Name: "states", Help: "print the task states and the transition table", Example: "saddle2 states", Run: prints(func(*Env) string { return core.Markdown() })})
	register(Command{Name: "version", Help: "print this binary's build id", Example: "saddle2 version", Run: prints(func(e *Env) string { return "saddle2 " + e.Build + "\n" })})
}

func prints(text func(*Env) string) func(*Env) error {
	return func(e *Env) error {
		_, err := e.Parse(0, 0)
		if err == nil {
			_, err = fmt.Fprint(e.Stdout, text(e))
		}
		return err
	}
}

// runEngine is `saddle2 engine`: it makes sure this repo's engine is
// running, detached. With --foreground it is the engine, and says what it
// does on stderr. It reads config.toml when it starts and whenever it changes.
func runEngine(e *Env) error {
	foreground := e.Flags.Bool("foreground", false, "run the engine here instead of starting it detached")
	wait := e.Flags.Duration("wait", 0, "how long to wait for another engine to give up the lock")
	if _, err := e.Parse(0, 0); err != nil {
		return err
	}
	s, dir, err := e.Open()
	if err != nil {
		return err
	}
	defer s.Close()
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer cancel()
	if !*foreground {
		err = ensure(ctx, s, dir, e.Build)
	} else if cfg, cerr := config.Load(dir); cerr != nil {
		err = cerr
	} else {
		repo := filepath.Dir(dir)
		o := engine.Options{StateDir: dir, Build: e.Build, Config: cfg, Wait: *wait, Log: e.Stderr,
			Repo: git.Repo{Dir: repo, Base: cfg.Repo.Base, Worktrees: filepath.Join(dir, "worktrees"),
				Setup: cfg.Worktree.Setup, Include: cfg.Worktree.Include, Regenerate: cfg.Merge.Regenerate}}
		if cfg.Forge.CLI != "none" {
			o.Forge = forge.NewGitHub(repo, "saddle/", forge.ExecGH)
		}
		o.Jev = triage.HTTP{}
		o.Preflight = func(ctx context.Context) { _, _ = preflight(ctx, s, dir, cfg) }
		err = engine.Run(ctx, s, o)
	}
	if errors.Is(err, engine.ErrRunning) {
		return errors.New("one is already running for this repo; `saddle2 down` stops it")
	}
	return err
}

// runDown is `saddle2 down`: it stops the engine, and with --turns the
// running turns too. The next command that needs the engine starts it again.
func runDown(e *Env) error {
	turns := e.Flags.Bool("turns", false, "also interrupt every running turn")
	if _, err := e.Parse(0, 0); err != nil {
		return err
	}
	s, dir, err := e.Open()
	if err != nil {
		return err
	}
	defer s.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return engine.Stop(ctx, s, dir, *turns)
}

// runTurn is `saddle2 turn <attempt>`: the wrapper the engine starts, with
// turn.Spawn, for each turn. SIGTERM interrupts the turn.
func runTurn(e *Env) error {
	o := turn.Options{}
	o.Flags(e.Flags)
	logFD := e.Flags.Int("log-fd", 0, "the attempt's log, open and locked, as turn.Spawn passes it")
	args, err := e.Parse(1, 1)
	if err != nil {
		return err
	}
	attempt, err := strconv.ParseInt(args[0], 10, 64)
	if err != nil {
		return e.usagef("%q is not an attempt's id", args[0])
	}
	if *logFD > 2 {
		syscall.CloseOnExec(*logFD) // the lock is the wrapper's, not the agent's
		o.Log = os.NewFile(uintptr(*logFD), "attempt log")
	}
	if self, err := os.Executable(); err == nil {
		o.MCP = []string{self, "mcp"}
	}
	s, dir, err := e.Open()
	if err != nil {
		return err
	}
	defer s.Close()
	o.StateDir = dir
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer cancel()
	return turn.Run(ctx, s, attempt, o)
}

// up shows the TUI. --trace writes one line of timings per frame to a file.
func up(e *Env) error {
	trace := e.Flags.String("trace", "", "write per-frame timings to this `file`")
	if _, err := e.Parse(0, 0); err != nil {
		return err
	}
	s, dir, err := e.Open()
	if err != nil {
		return err
	}
	defer s.Close()
	cfg, err := screen(s, dir, e.Build)
	if err == nil { // the chat is the orchestrator's inbox: its task is made on first use
		err = s.Tx(context.Background(), func(x *store.Tx) error { _, err := x.Orchestrator(); return err })
	}
	if err != nil {
		return err
	}
	if *trace != "" {
		f, err := e.Create(*trace)
		if err != nil {
			return err
		}
		defer f.Close()
		cfg.Trace = f
	}
	return tui.Run(context.Background(), cfg)
}

// runMCP is `saddle2 mcp`. The state directory is SADDLE_STATE, as the turn
// wrapper sets it, unless --state names another.
func runMCP(e *Env) error {
	if _, err := e.Parse(0, 0); err != nil {
		return err
	}
	env := map[string]string{"SADDLE_STATE": os.Getenv("SADDLE_STATE")}
	if dir, err := e.State(); env["SADDLE_STATE"] == "" || *e.state != "" {
		if env["SADDLE_STATE"] = dir; err != nil {
			return err // a session outside a saddle repo (the plugin's): no state directory is made for it
		}
	}
	getenv := func(key string) string { return cmp.Or(env[key], os.Getenv(key)) }
	if mcp.Main(context.Background(), getenv, e.Build, e.Stdin, e.Stdout, e.Stderr) != 0 {
		return errSaid
	}
	return nil
}
