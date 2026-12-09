package core

import "fmt"

// The inbox's actions (#970). Waking the orchestrator is not one of them: a
// row in its inbox is the wake, and DoStartTurn starts its turn.
const (
	DoDeliver     Do = "deliver"      // send a blocked or published task back to work on its undelivered messages
	DoInterrupt   Do = "interrupt"    // stop the running turn of a task that was sent an interrupt
	DoNotifyOwner Do = "notify_owner" // tell the owner, once, of each question that is theirs and each blocked task
	DoTriage      Do = "triage"       // ask Jev who has to answer a worker's question; Arg is the question's id
)

// Unfinished is the engine's message to an agent whose last turn ended
// without the tool call that ends its work.
const Unfinished = "Your last turn ended without a call to finish or ask, so saddle does not know where the work stands. " +
	"Carry on from where it stopped, then call finish (or ask, if you cannot go on). " +
	"If this turn ends the same way, the task is blocked until someone looks at it."

// ObservedQuestion is a question nobody has answered yet.
type ObservedQuestion struct {
	ID, Task int64
	Asked    int64
	Body     string
	Triage   string // what triage advised: "" until Jev was asked, then TriageOwner or anything else
}

// TriageOwner is the triage of a question Jev was sure only the owner can answer.
const TriageOwner = "owner"

// OwnersAt is when a question becomes the owner's to answer: at once when
// the orchestrator asked it (ask_owner) or triage advised the owner, and
// escalateAfter milliseconds after it was asked when a worker did, the
// orchestrator not having answered. It is a time on the question's row:
// nothing is set when it passes, and an answer at any time ends it.
func (q ObservedQuestion) OwnersAt(askerRole string, escalateAfter int64) int64 {
	if askerRole == Orchestrator || q.Triage == TriageOwner {
		return q.Asked
	}
	return q.Asked + escalateAfter
}

// Notice is one thing the owner is told once, at At or after.
type Notice struct {
	Key  string // names it in settings.notified
	Text string
	At   int64
}

// Notices is what the owner is to be told of, as stored state has it now:
// the open questions, each from when it is theirs, the tasks that are
// blocked on something other than a question, and each run of failures of
// an action that has lasted [limits] action_alert_after.
func Notices(o Observation) (out []Notice) {
	if o.Forge.BaseRed { // said once each time base goes red: the key goes when base is green
		out = append(out, Notice{Key: "base_red", Text: "Base's checks are red: saddle asks for no merge and no update until they are green."})
	}
	if key, text := o.Modes.Budget(o.Now); key != "" {
		out = append(out, Notice{Key: key, Text: text})
	}
	tasks := map[int64]ObservedTask{}
	for _, t := range o.Tasks {
		tasks[t.ID] = t
		if t.State == Blocked && t.Reason != "question" {
			out = append(out, Notice{Key: fmt.Sprintf("blocked:t%d:%d", t.ID, t.Since), At: t.Since,
				Text: fmt.Sprintf("t%d %q is blocked: %s", t.ID, t.Title, t.Reason)})
		}
	}
	for _, r := range o.Retries { // once per run of failures: a new run has a new Since
		if o.AlertAfter > 0 && r.Since > 0 {
			out = append(out, Notice{Key: fmt.Sprintf("failing:%s:%d", r.Key, r.Since), At: r.Since + o.AlertAfter,
				Text: "Failing action: " + r.Line(max(o.Now, r.Since+o.AlertAfter))})
		}
	}
	for _, q := range o.Questions {
		out = append(out, Notice{Key: fmt.Sprintf("question:%d", q.ID), At: q.OwnersAt(tasks[q.Task].Role, o.EscalateAfter),
			Text: fmt.Sprintf("Question %d from t%d: %s", q.ID, q.Task, q.Body)})
	}
	return out
}

// Unsent is the notices that are due and not in o.Notified, and when the
// next one that is not yet due will be: 0 if there is none.
func Unsent(o Observation) (due []Notice, next int64) {
	for _, n := range Notices(o) {
		switch {
		case o.Notified[n.Key]:
		case n.At <= o.Now:
			due = append(due, n)
		case next == 0 || n.At < next:
			next = n.At
		}
	}
	return due, next
}

// inbox is the action a task's undelivered messages call for, when its
// state calls for none: a blocked or published task goes back to work, and
// the orchestrator is woken.
func inbox(t ObservedTask) (Do, bool) {
	switch {
	case t.Pending == 0:
	case WaitsForFix(t.Task) && !t.Others: // saddle's own fix message waits for the fix's slot
	case t.State == Blocked || t.State == PROpen:
		return DoDeliver, true
	case t.State == Ready && t.Role == Orchestrator && !t.Held:
		return DoStartTurn, true
	}
	return "", false
}
