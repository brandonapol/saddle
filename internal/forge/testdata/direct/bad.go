// Package direct is what the forge's guard test must catch: gh run from
// outside the forge.
package direct

import "os/exec"

func merge() error { return exec.Command("gh", "pr", "merge", "1").Run() }

func rebase() error { return exec.Command("glab", "api", "x").Run() }
