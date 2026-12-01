package cli

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/brandonapol/saddle/v2/internal/config"
	"github.com/brandonapol/saddle/v2/internal/core"
	"github.com/brandonapol/saddle/v2/internal/mcp"
	"github.com/brandonapol/saddle/v2/internal/store"
)

func init() {
	help := "set automerge, autopilot, infinite or pause on or off, or a budget (budget.until, budget.tasks, budget.share) to a value or off"
	register(Command{Name: "mode", Args: "<name> on|off|<value>", Help: help, Example: "saddle2 mode budget.until 2027-01-01T18:00:00Z", Run: func(e *Env) error {
		args, err := e.Parse(2, 2)
		if err != nil {
			return err
		}
		return e.do("mode", mcp.Args{"name": args[0], "value": args[1]})
	}})
}

// modeRows is what status says of each mode and budget: its name, its
// value ([budget]'s for a budget with no setting), who set it and how long
// ago, and what it is waiting for, as the engine stored it in the snapshot.
func modeRows(snap store.Snapshot, b config.Budget) (rows [][4]string) {
	set := snap.Settings
	row := func(name, unset, waits string) {
		value, by := unset, "default" // for a budget, [budget]
		if s, ok := set[name]; ok {
			value, by = s.Value, fmt.Sprintf("%s, %s ago", s.UpdatedBy, span(snap.At-s.Updated))
		}
		if value == "off" || value == "" || value == "0" {
			value, waits = "off", ""
		}
		rows = append(rows, [4]string{name, value, by, waits})
	}
	var woke, fruitless int64
	_, _ = fmt.Sscan(set[core.InfiniteWoke].Value, &woke, &fruitless)
	infinite := "autopilot to run dry"
	switch {
	case set["autopilot"].Value != "on":
		infinite = "autopilot, which is off"
	case !slices.ContainsFunc(snap.Live, func(t store.Task) bool { return t.Role == core.Orchestrator }):
		infinite = "an orchestrator task: there is none to wake, so it does nothing (`saddle2 connect` makes one)"
	case woke != 0:
		infinite += fmt.Sprintf("; it last woke the orchestrator %s ago, after %d wakes that filed nothing", span(snap.At-woke), fruitless)
	}
	row("automerge", "on", "")
	row("autopilot", "off", set[core.AutopilotDecision].Value)
	row("infinite", "off", infinite)
	row("pause", "off", "`saddle2 mode pause off`; running turns finish")
	until := ""
	if !b.Until.IsZero() {
		until = b.Until.UTC().Format(time.RFC3339)
	}
	// What says a budget is reached: the time itself, autopilot's decision, and for the share the notice the owner was sent.
	const resume = ": raise it or set it off to resume"
	at, _ := core.BudgetValue(core.BudgetUntil, cmp.Or(set[core.BudgetUntil].Value, until))
	_, share, _ := strings.Cut(set["notified"].Value, "budget:share:")
	share, _, _ = strings.Cut(share, " ")
	_, share, _ = strings.Cut(share, ":") // the providers past it
	unset := []string{until, fmt.Sprint(b.Tasks), fmt.Sprint(b.Share)}
	waits := []string{"reached" + resume, "reached (tasks made since it was set, or autopilot turned on)" + resume, "reached on " + share + resume}
	for i, reached := range []bool{at != 0 && float64(snap.At) >= at, strings.Contains(set[core.AutopilotDecision].Value, core.BudgetTasks+" is reached"), share != ""} {
		if !reached {
			waits[i] = ""
		}
		row(core.Budgets[i], unset[i], waits[i])
	}
	return rows
}
