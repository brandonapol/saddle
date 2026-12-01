package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/brandonapol/saddle/v2/internal/config"
	"github.com/brandonapol/saddle/v2/internal/engine"
	"github.com/brandonapol/saddle/v2/internal/forge"
	"github.com/brandonapol/saddle/v2/internal/git"
	"github.com/brandonapol/saddle/v2/internal/store"
)

// runEngine is `saddle2 engine`: it makes sure this repo's engine is
// running, detached. With --foreground it is the engine, and says what it
// does on stderr. It reads config.toml once, when it starts.
func runEngine(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("engine", flag.ContinueOnError)
	fs.SetOutput(stderr)
	state := fs.String("state", store.StateDir, "the state directory")
	foreground := fs.Bool("foreground", false, "run the engine here instead of starting it detached")
	wait := fs.Duration("wait", 0, "how long to wait for another engine to give up the lock")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 {
		fmt.Fprintln(stderr, "usage: saddle2 engine [--foreground] [-state dir] [-wait 30s]")
		return 2
	}
	dir, err := filepath.Abs(*state)
	if err != nil {
		fmt.Fprintln(stderr, "saddle2 engine:", err)
		return 1
	}
	s, err := store.Open(dir)
	if err != nil {
		fmt.Fprintln(stderr, "saddle2 engine:", err)
		return 1
	}
	defer s.Close()
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer cancel()
	if !*foreground {
		err = engine.Ensure(ctx, s, dir, buildID())
	} else if cfg, cerr := config.Load(dir); cerr != nil {
		err = cerr
	} else {
		repo := filepath.Dir(dir)
		o := engine.Options{StateDir: dir, Build: buildID(), Config: cfg, Wait: *wait, Log: stderr,
			Repo: git.Repo{Dir: repo, Base: cfg.Repo.Base, Worktrees: filepath.Join(dir, "worktrees"),
				Setup: cfg.Worktree.Setup, Include: cfg.Worktree.Include, Regenerate: cfg.Merge.Regenerate}}
		if cfg.Forge.CLI != "none" {
			o.Forge = forge.NewGitHub(repo, "saddle/", forge.ExecGH)
		}
		err = engine.Run(ctx, s, o)
	}
	if errors.Is(err, engine.ErrRunning) {
		fmt.Fprintln(stderr, "saddle2 engine: one is already running for this repo; `saddle2 down` stops it")
		return 1
	}
	if err != nil {
		fmt.Fprintln(stderr, "saddle2 engine:", err)
		return 1
	}
	return 0
}

// runDown is `saddle2 down`: it stops the engine, and with --turns the
// running turns too. The next command that needs the engine starts it again.
func runDown(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("down", flag.ContinueOnError)
	fs.SetOutput(stderr)
	state := fs.String("state", store.StateDir, "the state directory")
	turns := fs.Bool("turns", false, "also interrupt every running turn")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 {
		fmt.Fprintln(stderr, "usage: saddle2 down [--turns] [-state dir]")
		return 2
	}
	s, err := store.Open(*state)
	if err == nil {
		defer s.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		err = engine.Stop(ctx, s, *state, *turns)
	}
	if err != nil {
		fmt.Fprintln(stderr, "saddle2 down:", err)
		return 1
	}
	return 0
}
