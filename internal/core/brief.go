package core

import _ "embed" // the brief is a text file

//go:embed brief.md
var briefText string

// Brief is what an orchestrator's session is told first: what saddle is, its
// tools, how to write a task, when to ask the owner. One text for every CLI.
func Brief() string { return briefText }

// WorkerTurns is what a worker is told about how its turn ends. Saddle runs
// each turn headless: nobody is there to wait for a command left running.
const WorkerTurns = "## How your turn ends\n\n" +
	"A turn ends when you stop talking, and nothing left running in the background survives it. No notification will arrive afterwards. " +
	"Run every command you need the result of in the foreground and wait for it, however long a hook or a test suite takes. " +
	"End a turn only with `finish` or `ask`.\n\n"
