package engine

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"github.com/brandonapol/saddle/v2/internal/core"
	"github.com/brandonapol/saddle/v2/internal/store"
)

// fireLoop applies what core.Loops says of the loops as they are now: a due
// loop's prompt goes in its target's inbox, which wakes an orchestrator, and
// a loop that is over ends with an event that says why. The steps are one
// transaction, and each is taken only while its loop is active and has run
// as often as when it was decided: applied again it changes nothing, and cut
// short it is done whole or not at all. The owner is then told of each loop
// that ended (a crash just before that leaves the event alone to say it).
func (e *Engine) fireLoop(ctx context.Context, _ core.Action) error {
	snap, err := e.s.Snapshot(ctx, 0)
	if err != nil {
		return err
	}
	steps, _ := core.Loops(e.observe(snap, e.o.Clock.Now().UnixMilli()))
	var ended []string
	err = e.s.Tx(ctx, func(x *store.Tx) error {
		loops, err := x.Loops()
		for _, l := range loops {
			i := slices.IndexFunc(steps, func(s core.LoopStep) bool { return s.ID == l.ID && s.Runs == l.Runs })
			if err != nil || i < 0 {
				continue
			}
			if l.Ended = steps[i].End; l.Ended != "" {
				ended = append(ended, fmt.Sprintf("Loop %d ended: %s", l.ID, l.Ended))
				err = x.AddEvent(0, "loop_ended", ended[len(ended)-1])
			} else {
				l.Runs, l.NextAt = l.Runs+1, x.Now()+l.Every
				_, err = x.Send(store.Message{To: steps[i].To, Sender: fmt.Sprintf("loop %d", l.ID), Dedup: fmt.Sprintf("loop %d run %d", l.ID, l.Runs), Body: l.Prompt})
			}
			if err == nil {
				_, err = x.PutLoop(l)
			}
		}
		return err
	})
	e.step("loops fired")
	for i := 0; err == nil && i < len(ended); i++ {
		e.logf("%s; telling the owner: %v", ended[i], cmp.Or[any](e.send(ctx, ended[i]), "done"))
	}
	return err
}
