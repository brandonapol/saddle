// Command saddle2 is Saddle v2. It is named saddle2, and keeps its state in
// .saddle2/, until the cutover (#986), so v1 can build it.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime/debug"

	"github.com/brandonapol/saddle/v2/internal/core"
	"github.com/brandonapol/saddle/v2/internal/mcp"
	"github.com/brandonapol/saddle/v2/internal/store"
	"github.com/brandonapol/saddle/v2/internal/tui"
)

// version is set at build time with -ldflags "-X main.version=...". Without
// it the build id comes from the VCS stamp Go records.
var version = ""

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 1 && (args[0] == "version" || args[0] == "--version") {
		fmt.Fprintln(stdout, "saddle2", buildID())
		return 0
	}
	if len(args) == 1 && args[0] == "states" {
		fmt.Fprint(stdout, core.Markdown())
		return 0
	}
	if len(args) > 0 && args[0] == "up" {
		return up(args[1:], stderr)
	}
	if len(args) > 0 && args[0] == "turn" {
		return runTurn(args[1:], stderr)
	}
	if len(args) > 0 && args[0] == "usage" {
		return usage(args[1:], stdout, stderr)
	}
	if len(args) == 1 && args[0] == "mcp" {
		return mcp.Main(context.Background(), os.Getenv, buildID(), os.Stdin, stdout, stderr)
	}
	if len(args) > 0 && args[0] == "engine" {
		return runEngine(args[1:], stderr)
	}
	if len(args) > 0 && args[0] == "down" {
		return runDown(args[1:], stderr)
	}
	fmt.Fprintln(stderr, "usage: saddle2 version | states | up [--trace file] | engine [--foreground] | down [--turns] | turn <attempt> | usage [--since 24h] [--json] | mcp")
	fmt.Fprintln(stderr, "Saddle v2 is under construction: see docs/v2/ARCHITECTURE.md.")
	return 2
}

// up shows the TUI on the state directory under the current directory.
// --trace writes one line of timings per frame to a file. The file is opened
// here because the tui package writes no files.
func up(args []string, stderr io.Writer) int {
	flags := flag.NewFlagSet("up", flag.ContinueOnError)
	flags.SetOutput(stderr)
	trace := flags.String("trace", "", "write per-frame timings to this `file`")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	s, err := store.Open(store.StateDir)
	if err != nil {
		fmt.Fprintln(stderr, "saddle2 up:", err)
		return 1
	}
	defer s.Close()
	cfg := tui.Config{Source: s, LogPath: tui.NewestLog(filepath.Join(store.StateDir, "logs"))}
	if *trace != "" {
		f, err := os.Create(*trace)
		if err != nil {
			fmt.Fprintln(stderr, "saddle2 up:", err)
			return 1
		}
		defer f.Close()
		cfg.Trace = f
	}
	if err := tui.Run(context.Background(), cfg); err != nil {
		fmt.Fprintln(stderr, "saddle2 up:", err)
		return 1
	}
	return 0
}

// buildID identifies this binary. The engine stores it so that a newer
// binary can ask an older engine to hand over.
func buildID() string {
	if version != "" {
		return version
	}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "unknown"
	}
	rev, dirty := "", ""
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			if s.Value == "true" {
				dirty = "-dirty"
			}
		}
	}
	if rev == "" {
		return "dev"
	}
	if len(rev) > 12 {
		rev = rev[:12]
	}
	return rev + dirty
}
