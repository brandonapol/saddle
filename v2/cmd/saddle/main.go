// Command saddle2 is Saddle v2. It is named saddle2, and keeps its state in
// .saddle2/, until the cutover (#986), so v1 can build it.
package main

import (
	"os"
	"runtime/debug"

	"github.com/brandonapol/saddle/v2/internal/cli"
)

// version is set at build time with -ldflags "-X main.version=...". Without
// it the build id comes from the VCS stamp Go records.
var version = ""

// The commands are internal/cli's. A file the owner names (up --trace) is
// created here, because cli, like most of v2, writes no files.
func main() {
	os.Exit(cli.Main(os.Args[1:], cli.Env{Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr, Build: buildID(), Create: os.Create}))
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
