package cli

import (
	"strings"

	"github.com/brandonapol/saddle/v2/internal/mcp"
)

// message and answer are the owner's side of the inbox (#970). Each is the
// orchestrator's tool of the same name, called as the owner, so it writes
// the same rows; the engine it makes sure of delivers them.
func init() {
	register(Command{Name: "message", Args: "[--interrupt] <task> <body...>",
		Help:    "send a task's agent a message: its next turn's prompt, or with --interrupt this turn is stopped for it",
		Example: "saddle2 message t14 use the v2 store, not the v1 one", Run: func(e *Env) error {
			interrupt := e.Flags.Bool("interrupt", false, "stop the running turn to deliver it now")
			args, err := e.Parse(2, -1)
			if err != nil {
				return err
			}
			return e.do("message", mcp.Args{"task": args[0], "body": strings.Join(args[1:], " "), "interrupt": *interrupt})
		}})
	register(Command{Name: "answer", Args: "<question> <answer...>",
		Help:    "answer an open question by its id, from status: the answer is a message to the task that asked",
		Example: "saddle2 answer 3 keep the old flag as an alias", Run: func(e *Env) error {
			args, err := e.Parse(2, -1)
			if err != nil {
				return err
			}
			return e.do("answer", mcp.Args{"question": args[0], "answer": strings.Join(args[1:], " ")})
		}})
}
