package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"syscall"

	"github.com/brandonapol/saddle/v2/internal/store"
	"github.com/brandonapol/saddle/v2/internal/turn"
)

// runTurn is `saddle2 turn <attempt>`: the wrapper the engine starts, with
// turn.Spawn, for each turn. SIGTERM interrupts the turn.
func runTurn(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("turn", flag.ContinueOnError)
	fs.SetOutput(stderr)
	o := turn.Options{}
	fs.StringVar(&o.StateDir, "state", store.StateDir, "the state directory")
	fs.DurationVar(&o.IdleTimeout, "idle", 0, "end the turn as timeout after this long with no output (default 20m)")
	fs.DurationVar(&o.Grace, "grace", 0, "how long the CLI gets to exit before it is killed (default 10s)")
	logFD := fs.Int("log-fd", 0, "the attempt's log, open and locked, as turn.Spawn passes it")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	attempt, err := strconv.ParseInt(fs.Arg(0), 10, 64)
	if err != nil || fs.NArg() != 1 {
		fmt.Fprintln(stderr, "usage: saddle2 turn [-state dir] [-idle 20m] [-grace 10s] <attempt>")
		return 2
	}
	if *logFD > 2 {
		syscall.CloseOnExec(*logFD) // the lock is the wrapper's, not the agent's
		o.Log = os.NewFile(uintptr(*logFD), "attempt log")
	}
	if self, err := os.Executable(); err == nil {
		o.MCP = []string{self, "mcp"}
	}
	s, err := store.Open(o.StateDir)
	if err != nil {
		fmt.Fprintln(stderr, "saddle2 turn:", err)
		return 1
	}
	defer s.Close()
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer cancel()
	if err := turn.Run(ctx, s, attempt, o); err != nil {
		fmt.Fprintln(stderr, "saddle2 turn:", err)
		return 1
	}
	return 0
}
