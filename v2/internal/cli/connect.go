package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/brandonapol/saddle/v2/internal/connect"
	"github.com/brandonapol/saddle/v2/internal/core"
	"github.com/brandonapol/saddle/v2/internal/store"
)

func init() {
	register(Command{Name: "connect", Args: "[--remove] claude|codex|grok",
		Help:    "make your own session of an agent CLI this repo's orchestrator: its MCP entry and the brief as a skill, in this repo only",
		Example: "saddle2 connect claude", Run: runConnect})
}

// runConnect is `saddle2 connect <cli>`: the files are internal/connect's.
// It makes the orchestrator's task, which the session's tools act as.
func runConnect(e *Env) error {
	remove := e.Flags.Bool("remove", false, "take out what connect wrote for this CLI")
	args, err := e.Parse(1, 1)
	if err != nil {
		return err
	}
	cli := args[0]
	if !slices.Contains(connect.CLIs(), cli) {
		return e.usagef("%q is not a CLI saddle connects: want one of %s", cli, strings.Join(connect.CLIs(), ", "))
	}
	s, dir, err := e.Open()
	if err != nil {
		return err
	}
	defer s.Close()
	repo := filepath.Dir(dir)
	said := fmt.Sprintf("%s is no longer connected: saddle's MCP entry and skill are out of %s", cli, repo)
	if *remove {
		err = connect.Remove(repo, cli)
	} else if exe, xerr := os.Executable(); xerr != nil {
		err = xerr
	} else {
		srv := connect.Server{Command: exe, Args: []string{"mcp"}, Env: map[string]string{"SADDLE_ROLE": core.Orchestrator, "SADDLE_STATE": dir}}
		if err = connect.Install(repo, cli, srv, connect.Skill(core.Brief())); err == nil {
			err = s.Tx(context.Background(), func(x *store.Tx) error { _, err := x.Orchestrator(); return err })
		}
		said = fmt.Sprintf("%s is connected in %s. Its files name this machine's paths: do not commit them.\n%s\n`saddle2 connect --remove %s` undoes it.",
			cli, repo, connect.Next(cli), cli)
	}
	if err == nil {
		fmt.Fprintln(e.Stdout, said)
	}
	return err
}
