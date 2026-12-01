package core

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Provider is one provider as the router sees it: its [providers.<name>]
// config, its row in the providers table and the turns running on it.
type Provider struct {
	Name         string
	Capabilities []string // what a ticket's Needs is matched against
	Verified     bool     // false: routed to only when a task names it
	Out          bool     // a turn's outcome marked it out
	OutUntil     int64    // when it returns, Unix milliseconds; 0 with Out: when doctor passes
	Turns        int      // turns running on it now
}

// UnknownReset is how long a provider is out, in milliseconds, after a
// quota outcome that gave no reset time.
const UnknownReset = int64(time.Hour / time.Millisecond)

// IsOut reports whether p is out at now. A reset time that has passed makes
// it available again with no write.
func (p Provider) IsOut(now int64) bool { return p.Out && (p.OutUntil == 0 || p.OutUntil > now) }

// Routes is [route]: each difficulty's "provider:model" entries, in order.
type Routes map[string][]string

// RouteTask is what the router reads of a task.
type RouteTask struct {
	Difficulty string   // hard, standard or mechanical; "" is standard
	Needs      []string // its ticket's Needs
	// Provider and Model are the ones named on the spawn while Why is
	// empty, and after that the ones its last turn was routed to.
	Provider, Model, Why string
}

func namedWhy(provider string) string { return provider + ": named on the spawn" }

// Route is the only place a provider is chosen: it gives the provider and
// model of a task's next turn and why, in a phrase status and the TUI show.
// An empty provider means none can take the turn now. A provider named on
// the spawn wins, verified or not: while it is out the task waits. A task
// routed before stays where its session is while that provider has quota.
// Otherwise it is the first entry of the difficulty's list whose provider
// is verified, has quota and has every capability in Needs; with no such
// list the standard one, and with none at all every provider, the one with
// the fewest running turns first.
func Route(t RouteTask, providers []Provider, routes Routes, now int64) (provider, model, why string) {
	by := map[string]Provider{}
	for _, p := range providers {
		by[p.Name] = p
	}
	if t.Provider != "" && (t.Why == "" || t.Why == namedWhy(t.Provider)) {
		if by[t.Provider].IsOut(now) {
			return "", "", t.Provider + ", named on the spawn, is out"
		}
		return t.Provider, t.Model, namedWhy(t.Provider)
	}
	can := func(name string) bool {
		p, ok := by[name]
		return ok && p.Verified && !p.IsOut(now) && !slices.ContainsFunc(t.Needs, func(n string) bool {
			return !slices.Contains(p.Capabilities, n)
		})
	}
	if can(t.Provider) {
		return t.Provider, t.Model, t.Why
	}
	difficulty := cmp.Or(t.Difficulty, "standard")
	list, how := routes[difficulty], "first in the "+difficulty+" list with quota"
	if len(list) == 0 {
		list, how = routes["standard"], "no "+difficulty+" list, first in the standard list with quota"
	}
	if len(list) == 0 {
		sorted := slices.Clone(providers)
		slices.SortStableFunc(sorted, func(a, b Provider) int { return cmp.Or(a.Turns-b.Turns, strings.Compare(a.Name, b.Name)) })
		for _, p := range sorted {
			list = append(list, p.Name)
		}
		how = "no list in [route], fewest turns running of those with quota"
	}
	if len(t.Needs) > 0 {
		how += " and " + strings.Join(t.Needs, ", ")
	}
	for _, entry := range list {
		name, m, _ := strings.Cut(entry, ":")
		if !can(name) {
			continue
		}
		why = strings.Replace(fmt.Sprintf("%s: %s, %d turns running", name, how, by[name].Turns), " 1 turns", " 1 turn", 1)
		if t.Provider != "" {
			why += "; taking over from " + t.Provider
		}
		return name, m, why
	}
	return "", "", "no provider: none is " + how
}

// AllOut reports whether every verified provider is out at now, and when
// the first of them returns (0 when none gave a reset time).
func AllOut(providers []Provider, now int64) (all bool, reset int64) {
	for _, p := range providers {
		if !p.Verified {
			continue
		}
		if !p.IsOut(now) {
			return false, 0
		}
		if all = true; p.OutUntil != 0 && (reset == 0 || p.OutUntil < reset) {
			reset = p.OutUntil
		}
	}
	return all, reset
}
