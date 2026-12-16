package core

import (
	"fmt"
	"slices"
	"strings"
)

// Fix in place: a red or conflicting PR goes back to the task that owns it,
// on the same branch and the same PR. Nothing else is held for it.

// NeedsHuman is the label on the PR of a task that gave up. Taking it off
// sends the task back to work.
const NeedsHuman = "needs-human"

const (
	DoRetryFix Do = "retry_fix" // the label was taken off the PR of a task that gave up: back to work
	DoUnlabel  Do = "unlabel"   // take the label off the PR of a task that is no longer giving up
	// DoCleanUp finishes a task that ended: its running turn is stopped, and
	// for a closed one the worktree and local branch go, and a killed one's
	// PR is closed.
	DoCleanUp Do = "clean_up"
)

// FailedCheck is one red check as its task is told of it.
type FailedCheck struct {
	Name, URL string
	Log       string // the last lines of the failed job's log; "" when the forge has none
}

// Flaky reports whether every failed check is one that [ci] flaky names:
// such a failure is rerun once before it is the task's to fix.
func Flaky(failed, flaky []string) bool {
	return len(failed) > 0 && !slices.ContainsFunc(failed, func(name string) bool { return !slices.Contains(flaky, name) })
}

// CIMessage tells a worker that CI is red on its PR.
func CIMessage(pr int64, sha string, checks []FailedCheck) string {
	var b strings.Builder
	fmt.Fprintf(&b, "CI is red on your PR #%d, at %s. Fix what failed in your worktree, commit, and call finish again.\n", pr, sha)
	writeChecks(&b, checks)
	return b.String()
}

func writeChecks(b *strings.Builder, checks []FailedCheck) {
	for _, c := range checks {
		fmt.Fprintf(b, "\n- %s failed: %s\n", c.Name, c.URL)
		if c.Log != "" {
			fmt.Fprintf(b, "  Its log ended:\n%s\n", c.Log)
		}
	}
}

// QueueMessage tells a worker that the merge queue removed its PR: checks
// that may pass on its branch failed on base with the branch merged in.
// Only a push ends that, so a worker with nothing to fix must say so.
func QueueMessage(pr int64, base string, checks []FailedCheck) string {
	var b strings.Builder
	fmt.Fprintf(&b, "The merge queue removed your PR #%d: the checks below failed on origin/%s with your branch merged in, "+
		"whatever they say on the branch alone. In your worktree run `git fetch origin && git rebase origin/%s`, run what failed, "+
		"fix it, commit, and call finish again. The PR is queued again only after a push. If nothing is wrong with your branch, "+
		"ask instead of finishing unchanged.\n", pr, base, base)
	writeChecks(&b, checks)
	return b.String()
}

// ConflictMessage tells a worker that its PR conflicts with base.
func ConflictMessage(pr int64, base string, files []string) string {
	return fmt.Sprintf("Your PR #%d conflicts with origin/%s. In your worktree run `git fetch origin && git rebase origin/%s`, "+
		"resolve the conflicts, and call finish again. The files:\n%s", pr, base, base, strings.Join(files, "\n"))
}

// Killed is the one comment on the PR of a task that was killed.
func Killed(task string) string {
	return fmt.Sprintf("saddle closed this PR because its task %s was killed. `saddle retry %s` sends the task back to work and reopens it.", task, task)
}

// GaveUp is the one comment on the PR of a task that used up its fixes.
func GaveUp(task string, fixes int, what string) string {
	return fmt.Sprintf("saddle gave up on this PR after %d fixes by its task %s. What last failed: %s. "+
		"Remove the `%s` label, or run `saddle retry %s`, to send it back to work.", fixes, task, what, NeedsHuman, task)
}
