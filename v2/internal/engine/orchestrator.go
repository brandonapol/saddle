package engine

import (
	"github.com/brandonapol/saddle/v2/internal/core"
	"github.com/brandonapol/saddle/v2/internal/rules"
	"github.com/brandonapol/saddle/v2/internal/store"
)

func (e *Engine) observedTask(snap store.Snapshot, t store.Task) core.ObservedTask {
	return core.ObservedTask{ID: t.ID, Title: t.Title, Since: t.Since, Worktree: t.Worktree,
		Touches: t.Touches, After: t.After, Route: e.routeTask(snap, t), Attached: snap.Attached(t.ID),
		Task: core.Task{Role: t.Role, State: core.State(t.State), Reason: t.Reason, FixAttempts: t.FixAttempts, Held: t.Held, PR: t.PR}}
}

// orchestratorBrief is the prompt of an orchestrator's new session: the
// brief, and the repo's rules as each worker is told them.
func (e *Engine) orchestratorBrief(rs rules.Rules) string {
	if e.o.Forge == nil { // without a forge there is no PR to have rules
		return core.Brief()
	}
	return core.Brief() + "\nWhat follows is what saddle tells every worker about this repo's PRs. Write tasks that fit it.\n\n" + rules.Brief(rs)
}

// sendDigest puts an orchestrator turn's digest in its inbox, in the
// transaction that records the attempt: each turn has one, of the state it
// starts in, and with it the messages a turn that was cut short left.
func (e *Engine) sendDigest(x *store.Tx, task int64, o core.Observation, snap store.Snapshot) error {
	last, err := x.Reread(task)
	if err != nil {
		return err
	}
	var ended []core.ObservedTask
	for _, t := range snap.Ended {
		ended = append(ended, e.observedTask(snap, t))
	}
	_, err = x.Send(store.Message{To: task, Sender: "saddle", Kind: core.DigestKind, Body: core.Digest(o, ended, last)})
	return err
}
