package cli

import (
	"context"
	"errors"
	"flag"
	"io"
	"os/signal"
	"syscall"

	"github.com/brandonapol/saddle/internal/acp"
)

// acp is `saddle acp`: the bridge a driver's turn runs when its CLI speaks
// the Agent Client Protocol (internal/acp). The prompt is stdin.
func init() {
	register(Command{Name: "acp", Args: "--cwd <dir> [--session <id>] [--model <id>] [--mode <id>] [--mcp <json>]... [--allow <rule>]... [--deny <rule>]... -- <agent> [args]",
		Help:    "run one turn of an agent CLI that speaks the Agent Client Protocol: the bridge a driver starts, with the prompt on stdin",
		Example: "saddle acp --cwd . --allow '*' -- agy acp < prompt.txt", Run: func(e *Env) error {
			o := acp.Options{}
			o.Flags(e.Flags)
			if err := e.Flags.Parse(e.args); errors.Is(err, flag.ErrHelp) { // not e.Parse: what follows -- is the agent's
				return err
			} else if err != nil {
				return usageError{err}
			}
			if o.Agent = e.Flags.Args(); len(o.Agent) == 0 || o.Cwd == "" {
				return e.usagef("acp takes --cwd and, after --, the agent's command")
			}
			prompt, err := io.ReadAll(e.Stdin)
			if err != nil {
				return err
			}
			o.Prompt = string(prompt)
			ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
			defer cancel()
			if acp.Run(ctx, o, e.Stdout, e.Stderr) != 0 {
				return errSaid // the stream says why
			}
			return nil
		}})
}
