package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/brandonapol/saddle/internal/core"
	"github.com/brandonapol/saddle/internal/driver"
	"github.com/brandonapol/saddle/internal/mcp"
	"github.com/brandonapol/saddle/internal/store"
	"github.com/brandonapol/saddle/internal/tickets"
)

// doSyncTickets is the engine's own read of the tracker into the tickets
// table: like doObserveForge, Plan never returns it.
const doSyncTickets core.Do = "sync_tickets"

// syncTickets is tickets.Sync, outside any transaction of the engine's.
func (e *Engine) syncTickets(ctx context.Context, _ core.Action) error {
	if err := tickets.Sync(ctx, e.o.Forge, e.s, e.cfg().Tickets.Label); err != nil {
		return err
	}
	e.mu.Lock()
	e.ticketsAt = e.o.Clock.Now().UnixMilli()
	e.mu.Unlock()
	return nil
}

// ticketSync is the action that reads the tracker, due every fourth forge
// interval: the PRs are read four times as often as the tickets.
func (e *Engine) ticketSync(o core.Observation) core.Action {
	a, every := core.Action{Do: doSyncTickets, Inputs: e.config}, 4*e.cfg().Forge.Interval.Milliseconds()
	e.mu.Lock()
	defer e.mu.Unlock()
	a.After = max(e.ticketsAt+every, o.NotBefore(a))
	return a
}

// observed is observe with the modes: the settings, the budgets (a setting, else [budget]) and what
// they are compared with. It notes the providers past the share budget, which providers gives as out.
func (e *Engine) observed(ctx context.Context, snap store.Snapshot, now time.Time) (core.Observation, error) {
	cfg, set := e.cfg(), func(key string) string { return snap.Settings[key].Value }
	budget := func(key string, config float64) float64 {
		if _, ok := snap.Settings[key]; ok {
			config, _ = core.BudgetValue(key, set(key)) // the mode tool wrote it: it parses
		}
		return config
	}
	m := core.Modes{Pause: set("pause") == "on", Autopilot: set("autopilot") == "on", Infinite: set("infinite") == "on",
		Until: int64(budget(core.BudgetUntil, float64(max(cfg.Budget.Until.UnixMilli(), 0)))), Tasks: int(budget(core.BudgetTasks, float64(cfg.Budget.Tasks))),
		Share: budget(core.BudgetShare, cfg.Budget.Share), Decision: set(core.AutopilotDecision), Every: cfg.Infinite.Every.Milliseconds()}
	_, _ = fmt.Sscan(set(core.InfiniteWoke), &m.Woke, &m.Fruitless)
	rows, err := []core.Usage(nil), error(nil)
	if m.Share > 0 { // every window is inside the last week
		rows, err = e.s.Usage(ctx, now.Add(-7*24*time.Hour).UnixMilli())
	}
	for _, name := range slices.Sorted(maps.Keys(cfg.Providers)) {
		p := cfg.Providers[name]
		if _, share := core.Window(rows, name, core.Quota{Period: p.Window, Budget: p.Budget, Price: core.Price(p.Price)}, now); m.Share > 0 && share >= m.Share {
			m.Over = append(m.Over, name)
		}
	}
	e.mu.Lock()
	e.over = m.Over
	e.mu.Unlock()
	if m.Autopilot && err == nil {
		err = e.s.Tx(ctx, func(x *store.Tx) error {
			all, err := x.Tickets()
			made, err2 := x.TicketTasks()
			live := map[int64][]any{} // an issue's number to its live tasks
			// The tasks budget counts from when its setting was written, and [budget] tasks from when autopilot was turned on.
			since := cmp.Or(snap.Settings[core.BudgetTasks].Updated, snap.Settings["autopilot"].Updated)
			for _, t := range made {
				if m.LastMade = max(m.LastMade, t.Created); t.Created >= since {
					m.Made++
				}
				if n, _ := strconv.ParseInt(t.Ticket, 10, 64); t.State != string(core.Merged) && t.State != string(core.Closed) {
					live[n] = append(live[n], t.Name())
				}
			}
			for _, bug := range []bool{true, false} { // bugs first, then the oldest
				// A ticket whose task ended closed waits ten minutes for another: there is no config key yet.
				for _, k := range tickets.Ready(all, made, now, 10*time.Minute) {
					r := core.ReadyTicket{ID: k.ForgeID, Touches: k.Touches, Provider: tickets.Parse(k.Body).Provider, After: []any{}}
					for _, n := range k.After {
						r.After = append(r.After, live[n]...)
					}
					if k.Bug == bug {
						m.Ready = append(m.Ready, r)
					}
				}
			}
			return errors.Join(err, err2)
		})
	}
	o := e.observe(snap, now.UnixMilli())
	o.Modes = m
	return o, err
}

// autopilot makes a task for each ticket core.Autopilot chooses, with the
// spawn tool, or stores the decision. A ticket with a task is not ready: none is made twice.
func (e *Engine) autopilot(ctx context.Context, _ core.Action) error {
	snap, err := e.s.Snapshot(ctx, 0)
	if err != nil {
		return err
	}
	obs, err := e.observed(ctx, snap, e.o.Clock.Now())
	if err != nil {
		return err
	}
	spawn, decision := core.Autopilot(obs)
	if len(spawn) == 0 { // the plan after the tasks are made stores what the rest wait for
		return e.s.Tx(ctx, func(x *store.Tx) error { return x.Set(core.AutopilotDecision, decision, "autopilot") })
	}
	for _, k := range spawn {
		args := mcp.Args{"ticket": k.ID, "provider": k.Provider, "after": k.After}
		if _, ok := driver.ByName(k.Provider); !ok {
			delete(args, "provider") // a ticket that pins a provider saddle does not have is routed like any other
		}
		if _, err := mcp.Do(ctx, e.s, mcp.Caller{Role: "autopilot"}, "spawn", args); err != nil {
			return err
		}
		e.step("task made")
	}
	return nil
}

// wakeOrchestrator puts infinite mode's standing prompt in the orchestrator's
// inbox, which is the wake, and records when: once per wake planned from.
func (e *Engine) wakeOrchestrator(ctx context.Context, a core.Action) error {
	var orchestrator, woke, fruitless int64
	if _, err := fmt.Sscan(a.Arg, &orchestrator, &woke, &fruitless); err != nil {
		return err
	}
	return e.s.Tx(ctx, func(x *store.Tx) error {
		body := core.FindWork(e.cfg().Tickets.Label, e.cfg().Infinite.Approve)
		fresh, err := x.Send(store.Message{To: orchestrator, Sender: "saddle", Dedup: fmt.Sprint("infinite:", woke), Body: body})
		if err != nil || !fresh {
			return err
		}
		return x.Set(core.InfiniteWoke, fmt.Sprint(x.Now(), fruitless), "engine")
	})
}
