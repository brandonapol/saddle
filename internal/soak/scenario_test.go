package soak

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"slices"
	"time"
)

// quotaReset is how long the fake provider is out after a quota turn.
const quotaReset = 90 * time.Second

// deck is every fault a ticket can be dealt, in the order they are dealt.
// Ticket i of seed s gets deck[(s*tickets+i) % len(deck)], so three
// consecutive seeds of ten tickets deal every fault, and any seed of a
// hundred deals each several times.
//
// A turn that goes wrong: crash (the CLI dies mid-stream), hang (silent
// until the idle timeout), quota, auth, unfinished (ends without finish),
// wrapkill (the wrapper is killed), twobad (two in a row), ask (a question
// the owner answers), nochange (finish no_change), dirty (finish with
// uncommitted work), norules (a PR body that breaks the repo's rules),
// breaks (a commit that fails [repo] check), background (leaves a process).
// CI: red (once), flaky (a flaky check fails once), redx3 (red past the fix
// cap). The PR, by hand: handmerge, handclose, handpush, handrewrite (someone amends the
// commit and force-pushes the branch). Scheduling:
// conflict (it and the next ticket write one file neither declares),
// overlap (the same Touches as the ticket before), after (After the ticket
// before), kill (the owner kills it while it works, and autopilot makes its
// ticket a new task), killpr (the owner kills it once its PR is open, then
// retries it: the PR is closed and opened again), storm (CI gives no
// verdict until more PRs are open than there are workers; then someone
// pushes to main a change to every file each open PR changed, and every
// open PR conflicts at once, #1055).
var deck = []string{"none", "crash", "red", "overlap", "hang", "handmerge", "none", "quota", "conflict",
	"unfinished", "flaky", "after", "auth", "handpush", "none", "wrapkill", "ask", "redx3", "dirty", "handclose",
	"norules", "twobad", "breaks", "nochange", "none", "background", "kill", "killpr", "handrewrite", "storm"}

// skipped are the faults left out of every run, each with the bug that
// keeps it out. An entry goes when its bug is fixed.
var skipped = map[string]string{}

// ticket is one approved ticket and what goes wrong on its way to main.
type ticket struct {
	N       int64    `json:"n"`     // its issue number
	Fault   string   `json:"fault"` // the deck entry it was dealt
	Touches []string `json:"touches"`
	After   []int64  `json:"after,omitempty"`  // issue numbers
	Shared  int64    `json:"shared,omitempty"` // it also writes shared/<n>.txt, which no ticket declares
	Turns   []string `json:"turns,omitempty"`  // its turns in order, over every task it has; past the end they are good
	CI      []string `json:"ci,omitempty"`     // the verdicts of its PR's CI runs in order; past the end they pass
	Hand    string   `json:"hand,omitempty"`   // what someone does to its PR the first time it is open: merge, close, push, rewrite
}

func (tk ticket) kind(turn int) string {
	if turn < len(tk.Turns) {
		return tk.Turns[turn]
	}
	return "ok"
}

// window is a run of rounds, [From, To), during which something is wrong
// with the world.
type window struct{ From, To int }

func (w window) open(round int) bool { return round >= w.From && round < w.To }

// scenario is everything a run does that the engine does not decide: the
// tickets, the repo's rules, and when the world misbehaves.
type scenario struct {
	Seed     int64    `json:"seed"`
	Mode     string   `json:"mode"`     // the repo's merge rules: required, serial, queue or direct
	Reviews  bool     `json:"reviews"`  // base requires an approving review, which arrives a round after the PR
	Workers  int      `json:"workers"`  // [limits] workers
	Patience int      `json:"patience"` // how often the owner retries a ticket's blocked task
	Tickets  []ticket `json:"tickets"`
	Kills    []int    `json:"kills"`    // the engine is killed at these steps, counted over the whole run
	Down     []window `json:"down"`     // the forge times out
	RateLow  []window `json:"rate_low"` // the forge's rate limit is nearly spent
	BaseRed  []window `json:"base_red"` // main's own checks are red
	Busy     []int    `json:"busy"`     // rounds that begin with the database held by another writer
	// Locks: the engine dies as if killed outright at these publishes,
	// counted over the run, once the branch is checked: the git it had
	// running leaves index.lock in the worktree. Each time the forge goes
	// down, too, the engine is restarted, so the new one starts without it.
	Locks []int `json:"locks"`
}

func (sc scenario) ticket(n int64) (ticket, bool) {
	i := slices.IndexFunc(sc.Tickets, func(tk ticket) bool { return tk.N == n })
	if i < 0 {
		return ticket{}, false
	}
	return sc.Tickets[i], true
}

// generate is the scenario of a seed: the same seed and size always give
// the same one.
func generate(seed int64, tickets int) scenario {
	r := rand.New(rand.NewSource(seed))
	sc := scenario{Seed: seed, Mode: []string{"required", "serial", "queue", "direct"}[r.Intn(4)], Reviews: r.Intn(4) == 0,
		Workers: 2 + r.Intn(4), Patience: r.Intn(3)}
	for i := range tickets {
		tk := ticket{N: int64(i + 1), Fault: deck[(int(seed)*tickets+i)%len(deck)]}
		tk.Touches = []string{fmt.Sprintf("soak/t%d/**", tk.N)}
		if skipped[tk.Fault] != "" {
			tk.Fault = "none"
		}
		switch tk.Fault {
		case "crash", "hang", "quota", "auth", "unfinished", "wrapkill", "ask", "nochange", "dirty", "norules", "breaks", "background", "kill":
			tk.Turns = []string{tk.Fault}
		case "twobad":
			tk.Turns = []string{"crash", "unfinished"}
		case "red":
			tk.CI = []string{"fail"}
		case "flaky":
			tk.CI = []string{"flaky"}
		case "redx3":
			tk.CI = []string{"fail", "fail", "fail"}
		case "handmerge", "handclose", "handpush", "handrewrite":
			tk.Hand = tk.Fault[len("hand"):]
		case "conflict":
			tk.Shared = tk.N
		case "overlap":
			if i > 0 {
				tk.Touches = sc.Tickets[i-1].Touches
			}
		case "after":
			if i > 0 {
				tk.After = []int64{sc.Tickets[i-1].N}
			}
		}
		if i > 0 && sc.Tickets[i-1].Fault == "conflict" {
			tk.Shared = sc.Tickets[i-1].N
		}
		sc.Tickets = append(sc.Tickets, tk)
	}
	for at := 0; len(sc.Kills) < max(tickets/3, 1); {
		at += 10 + r.Intn(50)
		sc.Kills = append(sc.Kills, at)
	}
	rounds := 3 * tickets // most of a run's rounds fall before this
	windows := func(n, length int) (out []window) {
		for range n {
			from := 2 + r.Intn(rounds)
			out = append(out, window{from, from + 1 + r.Intn(length)})
		}
		return out
	}
	n := max(tickets/10, 1)
	sc.Down, sc.RateLow, sc.BaseRed = windows(n, 3), windows(n, 8), windows(n, 4)
	for range n {
		sc.Busy = append(sc.Busy, 1+r.Intn(rounds))
	}
	for at := 0; len(sc.Locks) < n; {
		at += 2 + r.Intn(max(tickets/2, 2))
		sc.Locks = append(sc.Locks, at)
	}
	return sc
}

func (sc scenario) save(root string) error {
	data, err := json.MarshalIndent(sc, "", " ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(root, "scenario.json"), data, 0o600)
}

func loadScenario(root string) (sc scenario, err error) {
	data, err := os.ReadFile(filepath.Join(root, "scenario.json"))
	if err != nil {
		return sc, err
	}
	return sc, json.Unmarshal(data, &sc)
}
