package core

import _ "embed" // the brief is a text file

//go:embed brief.md
var briefText string

// Brief is what an orchestrator's session is told first: what saddle is, its
// tools, how to write a task, when to ask the owner. One text for every CLI.
func Brief() string { return briefText }
