package engine

import (
	"context"
	"errors"

	"github.com/brandonapol/saddle/v2/internal/core"
)

var errNoPublish = errors.New("publishing is not built yet (#972): the work is on the task's branch, in its worktree")

// publish is the Publish action: check, rebase, validate, push, open the PR.
// #972 builds it here. Until then it fails, so a finished task shows in
// status as a retry with this error instead of looking published.
func (e *Engine) publish(context.Context, core.Action) error { return errNoPublish }
