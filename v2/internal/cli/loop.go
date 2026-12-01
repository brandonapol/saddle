package cli

import (
	"strings"

	"github.com/brandonapol/saddle/v2/internal/mcp"
)

// loop is the loop tool called as the owner (#977): the engine does the rest.
func init() {
	register(Command{Name: "loop", Args: `add "<prompt>" --every 30m [--to orchestrator|<task>] [--until <condition>] [--max N] | list | stop <id>`,
		Help:    "put a prompt in an agent's inbox on a schedule, until a condition; list the active loops; stop one",
		Example: `saddle2 loop add "look at the open PRs and fix what is red" --every 30m --until merged:#12 --max 20`, Run: func(e *Env) error {
			every := e.Flags.Duration("every", 0, "how long from one run to the next, a minute or more; the first is at once")
			to := e.Flags.String("to", "orchestrator", "whose inbox: orchestrator, or a `task`")
			until := e.Flags.String("until", "", "the `condition` that ends it: merged:<task|#issue>, closed:#issue, main-green, idle (no ready tickets and nothing running) or time:<RFC 3339>")
			runs := e.Flags.Int("max", 0, "end it after `N` runs")
			args, err := e.Parse(1, -1)
			switch {
			case err != nil:
				return err
			case args[0] == "add" && len(args) > 1:
				return e.do("loop", mcp.Args{"prompt": strings.Join(args[1:], " "), "every": every.String(), "to": *to, "until": *until, "max": *runs})
			case args[0] == "stop" && len(args) == 2:
				return e.do("loop", mcp.Args{"stop": args[1]})
			case args[0] == "list" && len(args) == 1:
				return e.do("loop", mcp.Args{})
			}
			return e.usagef("loop takes add with a prompt, list, or stop with a loop's id")
		}})
}
