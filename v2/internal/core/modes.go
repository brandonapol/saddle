package core

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The modes' actions (#976), and their settings. A budget is a setting: a
// row wins over config's [budget], and "off" is no budget. The last two
// are the settings the actions write.
const (
	DoAutopilot        Do = "autopilot"         // make tasks from approved tickets, and store the decision
	DoWakeOrchestrator Do = "wake_orchestrator" // infinite mode: ask the orchestrator to find and file more work

	BudgetUntil       = "budget.until" // a time, RFC 3339: no turn starts from then on
	BudgetTasks       = "budget.tasks" // a count: autopilot makes no task once it has made this many
	BudgetShare       = "budget.share" // 0 to 1: no turn starts on a provider past this share of its window ([budget] share)
	AutopilotDecision = "autopilot.decision"
	InfiniteWoke      = "infinite.woke" // "<when> <wakes in a row that filed nothing>"
)

// Budgets are the budget settings the mode tool takes a value for.
var Budgets = []string{BudgetUntil, BudgetTasks, BudgetShare}

// BudgetValue reads a budget setting: a time as Unix milliseconds, a count
// or a share. "off" and "" are 0, which is no budget.
func BudgetValue(name, value string) (v float64, err error) {
	if t, terr := time.Parse(time.RFC3339, value); value == "off" || value == "" {
		return 0, nil
	} else if name == BudgetUntil {
		v, err = float64(t.UnixMilli()), terr
	} else if v, err = strconv.ParseFloat(value, 64); err == nil && (v <= 0 || (name == BudgetTasks && v != float64(int(v))) || (name == BudgetShare && v > 1)) {
		err = strconv.ErrRange
	}
	if err != nil {
		err = fmt.Errorf("%s = %q: want off, or for %s a time such as 2027-01-01T18:00:00Z, for %s a count of tasks, for %s a share above 0 and up to 1",
			name, value, BudgetUntil, BudgetTasks, BudgetShare)
	}
	return v, err
}

// ReadyTicket is an approved ticket that may be made a task now.
type ReadyTicket struct {
	ID, Provider string   // the provider its body pins, if any
	Touches      []string // path globs
	After        []any    // the live tasks (t3) of the tickets it comes after, as the spawn tool takes them
}

// Modes is the mode settings and budgets, and what the engine counted for
// them. Nothing here latches: each is read again every tick. Times are Unix
// milliseconds, and a budget of 0 is none.
type Modes struct {
	Pause, Autopilot, Infinite bool
	Until                      int64    // budget: no turn starts from this time on
	Tasks, Made                int      // budget: autopilot stops at Tasks; Made is the tasks made from tickets since it was set, or autopilot turned on
	Share                      float64  // budget: the share of a provider's window
	Over                       []string // the providers past Share: the router sees them as out
	Decision                   string   // autopilot's last decision, as stored
	Ready                      []ReadyTicket
	Every, Woke, LastMade      int64 // [infinite] every; when the orchestrator was last woken, and a task last made from a ticket
	Fruitless                  int   // wakes in a row before the last that filed nothing
}

// Stopped is why no turn starts now, or "": pause, or the time budget.
func (m Modes) Stopped(now int64) string {
	if m.Pause {
		return "pause is on"
	} else if m.Until != 0 && now >= m.Until {
		return "budget.until has passed"
	}
	return ""
}

func (m Modes) spent() bool { return m.Tasks > 0 && m.Made >= m.Tasks }

// Budget is the budget that is reached now, or "": the key of its notice,
// which names it and its value, and what Notices has the owner told, once.
func (m Modes) Budget(now int64) (key, text string) {
	name := ""
	switch over := strings.Join(m.Over, ","); {
	case m.Until != 0 && now >= m.Until:
		key, name = fmt.Sprint("budget:until:", m.Until), BudgetUntil
		text = fmt.Sprintf("The budget's time, %s, has passed: no new turn starts and running turns finish.", time.UnixMilli(m.Until).UTC().Format(time.RFC3339))
	case m.Autopilot && m.spent():
		key, name = fmt.Sprint("budget:tasks:", m.Tasks), BudgetTasks
		text = fmt.Sprintf("Autopilot has made %d tasks since the budget was set or it was turned on, the budget: it makes no more.", m.Made)
	case over != "":
		key, name = fmt.Sprint("budget:share:", m.Share, ":", over), BudgetShare
		text = fmt.Sprintf("Past %.0f%% of its window's budget: %s. No new turn starts there until its window moves on.", m.Share*100, over)
	default:
		return "", ""
	}
	return key, text + fmt.Sprintf(" `saddle2 mode %s <more>` or `saddle2 mode %[1]s off` resumes: nothing else is needed.", name)
}

// Autopilot decides which ready tickets become tasks now, in order, and why
// the rest wait: a slot must be free (a ready or working worker has one) and its Touches overlap no live worker's.
func Autopilot(o Observation) (spawn []ReadyTicket, decision string) {
	m := o.Modes
	if stop := m.Stopped(o.Now); stop != "" {
		return nil, "stopped: " + stop
	} else if m.spent() {
		return nil, fmt.Sprintf("%d waiting: %s is reached, %d tasks made", len(m.Ready), BudgetTasks, m.Made)
	}
	free, left := o.Slots, m.Tasks-m.Made
	var active [][]string
	for _, t := range o.Tasks {
		if t.Role == Orchestrator || t.State == Blocked {
			continue
		}
		if active = append(active, t.Touches); t.State != PROpen {
			free--
		}
	}
	overlap, full := 0, 0
	for _, k := range m.Ready {
		switch {
		case slices.ContainsFunc(active, func(a []string) bool { return TouchesOverlap(k.Touches, a) }):
			overlap++
		case free <= 0 || (m.Tasks > 0 && left <= 0):
			full++
		default:
			spawn, active = append(spawn, k), append(active, k.Touches)
			free, left = free-1, left-1
		}
	}
	return spawn, fmt.Sprintf("%d ready, %d waiting on overlap, %d waiting for a slot", len(spawn), overlap, full)
}

// modes is the actions the modes call for. Infinite mode: when autopilot
// is on, no ticket is ready, no worker is ready or working and nothing is
// stopped, the orchestrator is woken, at most once per Every and half as
// often after each wake that filed nothing, down to once in 16 Every. A
// wake that is not due yet is returned with After in the future.
func modes(o Observation) (out []Action) {
	m := o.Modes
	spawn, decision := Autopilot(o)
	if m.Autopilot && (len(spawn) > 0 || decision != m.Decision) {
		out = append(out, Action{Do: DoAutopilot, Arg: fmt.Sprint(spawn, decision)})
	}
	var orchestrator int64
	idle := m.Autopilot && m.Infinite && len(m.Ready) == 0 && !m.spent() && m.Stopped(o.Now) == ""
	for _, t := range o.Tasks {
		if t.Role != Orchestrator {
			idle = idle && t.State != Ready && t.State != Working
		} else if t.State == Ready && !t.Held { // one in a turn is not woken
			orchestrator = t.ID
		}
	}
	if !idle || orchestrator == 0 {
		return out
	}
	wake, fruitless := Action{Do: DoWakeOrchestrator}, 0
	if m.Woke != 0 {
		wake.After = m.Woke + m.Every<<min(m.Fruitless, 4)
		if m.LastMade <= m.Woke {
			fruitless = m.Fruitless + 1
		}
	}
	wake.Arg = fmt.Sprint(orchestrator, m.Woke, fruitless)
	return append(out, wake)
}

// staleBudget reports whether the owner was told of a budget that is not
// the one reached now: its notice is forgotten, so the next time is told too.
func (o Observation) staleBudget() bool {
	now, _ := o.Modes.Budget(o.Now)
	return slices.ContainsFunc(slices.Collect(maps.Keys(o.Notified)), func(k string) bool { return strings.HasPrefix(k, "budget:") && k != now })
}

// FindWork is infinite mode's standing prompt to the orchestrator. With
// approve "owner" its tickets carry saddle:proposed, not the approving label.
func FindWork(label, approve string) string {
	file := "label each `" + label + "`: infinite mode being on is the owner's approval, and autopilot makes a task for each"
	if approve == "owner" {
		file = "label each `saddle:proposed`, never `" + label + "`: the owner approves a proposed ticket by adding `" + label + "` to it"
	}
	return "Infinite mode: autopilot has no approved ticket left and nothing is running. Find the next work in the tracker (open issues, the milestone, " +
		"what just merged), file it as tickets with Difficulty, Touches and After, and " + file + ". If nothing is worth doing, file nothing and end your turn."
}
