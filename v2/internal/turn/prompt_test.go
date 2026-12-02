package turn

import (
	"testing"

	"github.com/brandonapol/saddle/v2/internal/core"
	"github.com/brandonapol/saddle/v2/internal/store"
)

// An orchestrator's turn starts with its digest, whatever order the rows
// are in: a message a cut-short turn left is older than the digest made for
// the turn that reads it again. A new session has the brief before it.
func TestAnOrchestratorsPromptIsTheBriefThenTheDigestThenItsMessages(t *testing.T) {
	msgs := []store.Message{
		{Sender: "owner", Body: "work on these two"},
		{Sender: "saddle", Kind: core.DigestKind, Body: "## Saddle digest\nNo live tasks."},
		{Sender: "t4", Kind: "question", Body: "Which API?"},
	}
	task := store.Task{Role: core.Orchestrator, Prompt: "THE BRIEF"}
	const rest = "## Saddle digest\nNo live tasks.\n\nFrom owner:\nwork on these two\n\nFrom t4:\nWhich API?"
	if got := prompt(task, msgs); got != "THE BRIEF\n\n"+rest {
		t.Errorf("a new session's prompt = %q", got)
	}
	task.Session = "s1"
	if got := prompt(task, msgs); got != rest {
		t.Errorf("a later turn's prompt = %q; want it to start with the digest", got)
	}
}
