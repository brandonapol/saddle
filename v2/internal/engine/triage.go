package engine

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/brandonapol/saddle/v2/internal/core"
	"github.com/brandonapol/saddle/v2/internal/store"
	"github.com/brandonapol/saddle/v2/internal/triage"
)

// hasKey reports whether Jev can be asked now. The key is looked up each
// time, so one stored while the engine runs is found by the next tick.
func (e *Engine) hasKey() bool {
	key, _ := triage.Key()
	return e.o.Jev != nil && key != ""
}

// triage asks Jev who has to answer the open question a.Arg names, and
// records the call, with what it advised on the question's row: that is
// what stops it being planned again. A call that failed is recorded the
// same way, as the default, so Jev is asked once for each question and a
// failure costs the question nothing, even when the deadline is what ended
// the call. The key goes to Jev and nowhere else.
func (e *Engine) triage(ctx context.Context, a core.Action) error {
	snap, err := e.s.Snapshot(ctx, 0)
	i := slices.IndexFunc(snap.Questions, func(q store.Question) bool { return fmt.Sprint(q.ID) == a.Arg && q.Triage == "" })
	key, _ := triage.Key()
	if err != nil || i < 0 || !e.hasKey() { // answered, triaged or the key went: no longer planned
		return err
	}
	q, title := snap.Questions[i], ""
	if j := slices.IndexFunc(snap.Live, func(t store.Task) bool { return t.ID == q.Task }); j >= 0 {
		title = snap.Live[j].Title
	}
	if len(q.Options) > 0 {
		q.Body += "\nOptions: " + strings.Join(q.Options, " | ")
	}
	began := e.o.Clock.Now()
	d := triage.Decide(ctx, e.o.Jev, key, title, q.Body)
	call := store.TriageCall{Purpose: triage.Purpose, Task: q.Task, Verdict: d.Verdict, Confidence: d.Confidence, Route: d.Route,
		LatencyMS: e.o.Clock.Now().Sub(began).Milliseconds(), TokensIn: d.Tokens}
	if d.Err != nil {
		call.Error = d.Err.Error()
	}
	return e.s.Tx(context.WithoutCancel(ctx), func(x *store.Tx) error { return x.Triaged(q.ID, call) })
}
