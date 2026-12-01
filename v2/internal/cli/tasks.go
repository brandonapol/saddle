package cli

import (
	"cmp"
	"strings"

	"github.com/brandonapol/saddle/v2/internal/mcp"
)

func init() {
	register(Command{Name: "spawn", Args: "[--ticket id | prompt...] [--title t] [--touches globs] [--after tasks]", Help: "create a task from an approved ticket or a prompt", Example: `saddle2 spawn --title "fix the flaky test" --touches "internal/store/**" fix TestSnapshot, which fails one run in ten`, Run: spawn})
	for name, help := range map[string]string{
		"kill":    "stop a task for good: its turn stops, its worktree goes and its PR is closed",
		"retry":   "send a blocked or closed task back to work",
		"hold":    "keep a task from starting, or its PR from merging, until release",
		"release": "undo hold on a task",
	} {
		register(Command{Name: name, Args: "<task>", Help: help, Example: "saddle2 " + name + " t14", Run: func(e *Env) error {
			args, err := e.Parse(1, 1)
			if err != nil {
				return err
			}
			return e.do(name, mcp.Args{"task": args[0]})
		}})
	}
	// #970 owns message and answer: its message*.go registers over these.
	placeholder(Command{Name: "message", Args: "[--interrupt] <task> <body...>", Help: "send a task's worker a message, delivered when its turn ends", Example: "saddle2 message t14 use the v2 store, not the v1 one", Run: func(e *Env) error {
		interrupt := e.Flags.Bool("interrupt", false, "stop the running turn to deliver it now")
		args, err := e.Parse(2, -1)
		if err != nil {
			return err
		}
		return e.do("message", mcp.Args{"task": args[0], "body": strings.Join(args[1:], " "), "interrupt": *interrupt})
	}})
	placeholder(Command{Name: "answer", Args: "<question> <answer...>", Help: "answer an open question by its id, from status", Example: "saddle2 answer 3 keep the old flag as an alias", Run: func(e *Env) error {
		args, err := e.Parse(2, -1)
		if err != nil {
			return err
		}
		return e.do("answer", mcp.Args{"question": args[0], "answer": strings.Join(args[1:], " ")})
	}})
}

// spawn's flags are the spawn tool's arguments; the lists are comma-separated.
func spawn(e *Env) error {
	a, flags := mcp.Args{}, map[string]*string{}
	for name, help := range map[string]string{
		"ticket": "an approved ticket's `id`, instead of a prompt", "title": "the task's title",
		"difficulty": "hard, standard or mechanical", "provider": "the provider to run it on", "model": "the model to run it on",
		"touches": "the path `globs` it will change, comma-separated", "after": "the `tasks` that must merge first, comma-separated",
	} {
		flags[name] = e.Flags.String(name, "", help)
	}
	args, err := e.Parse(0, -1)
	if err != nil {
		return err
	}
	prompt := strings.Join(args, " ")
	for name, v := range flags {
		a[name] = *v
		if name == "touches" || name == "after" {
			items := []any{}
			for _, item := range strings.FieldsFunc(*v, func(r rune) bool { return r == ',' || r == ' ' }) {
				items = append(items, item)
			}
			a[name] = items
		}
	}
	// A prompt's task is titled by how the prompt starts, unless --title says.
	a["prompt"], a["title"] = prompt, cmp.Or(*flags["title"], strings.ToValidUTF8(prompt[:min(len(prompt), 60)], ""))
	return e.do("spawn", a)
}
