package core

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

// DoFireLoop puts the prompt of each loop that is due in its target's inbox, and ends each loop
// that is over (#977). It is one action for every loop, as DoNotifyOwner is for every notice.
const DoFireLoop Do = "fire_loop"

// Loop is one row of loops: a prompt put in an agent's inbox on a schedule.
type Loop struct {
	ID             int64
	Prompt, Target string // Target is "orchestrator" or a task's name
	Every          int64  // milliseconds from one run to the next
	Until          string // the condition that ends it; "" is none
	Max, Runs      int    // Max 0 is no cap
	NextAt         int64  // when its next run is due
	Ended          string // why it ended; "" while it is active
	Waiting        bool   // read with the row, not stored: its target has an undelivered message from it
	Subject        string // read with the row: the state of the task or ticket Until names; for idle, "open" while an open ticket has no live task
}

// Line is the loop in one line, for status.
func (l Loop) Line() string {
	return fmt.Sprintf("loop %d: every %s to %s, until %q, max %d, run %d times: %s", l.ID, time.Duration(l.Every)*time.Millisecond, l.Target, l.Until, l.Max, l.Runs, l.Prompt)
}

// CheckUntil says what is wrong with a loop's until: nil if nothing is.
func CheckUntil(until string) error {
	// A time without "time:" would pass here, but met never ends its loop.
	at, isTime := strings.CutPrefix(until, "time:")
	_, err := time.Parse(time.RFC3339, at)
	if ok, _ := regexp.MatchString(`^(|main-green|idle|merged:(t|#)[1-9]\d*|closed:#[1-9]\d*)$`, until); !ok && (!isTime || err != nil) {
		return fmt.Errorf("until is %q: want merged:<task|#issue>, closed:#issue, main-green, idle or time:<RFC 3339>", until)
	}
	return nil
}

// met reports whether the loop's until is true. A ticket is done when its
// task merged or its issue was closed, so merged:#n and closed:#n are true
// together, and never for an issue with no row in tickets. main-green waits
// for base's checks to be known. idle is no open ticket without a task and
// no worker ready or working.
func (l Loop) met(o Observation) bool {
	kind, arg, _ := strings.Cut(l.Until, ":")
	at, err := time.Parse(time.RFC3339, arg)
	busy := func(t ObservedTask) bool { return t.Role != Orchestrator && (t.State == Ready || t.State == Working) }
	return map[string]bool{
		"merged":     l.Subject == string(Merged) || l.Subject == "done",
		"closed":     l.Subject == "done",
		"main-green": o.BaseChecks == "green",
		"idle":       l.Subject == "" && !slices.ContainsFunc(o.Tasks, busy),
		"time":       err == nil && o.Now >= at.UnixMilli(),
	}[kind]
}

// LoopStep is what DoFireLoop does to the loop that has run Runs times: it
// ends it, when End says why, else puts its prompt in the inbox of task To.
type LoopStep struct {
	ID, To int64
	Runs   int
	End    string
}

// Loops is what is to be done to the loops now, and the next time, of a run
// or of an until, that a loop waits for: 0 if there is none. A loop whose
// target has an undelivered message from it does not run, so its messages
// never stack up; nor does any while pause or the budget has stopped turns, or one for an
// orchestrator that is not there. Each of those ends with a write, which wakes the engine.
func Loops(o Observation) (steps []LoopStep, next int64) {
	for _, l := range o.Loops {
		i := slices.IndexFunc(o.Tasks, func(t ObservedTask) bool {
			return l.Target == fmt.Sprintf("t%d", t.ID) || (l.Target == Orchestrator && t.Role == Orchestrator)
		})
		end := func(why string) { steps = append(steps, LoopStep{ID: l.ID, Runs: l.Runs, End: why}) }
		if at, err := time.Parse(time.RFC3339, strings.TrimPrefix(l.Until, "time:")); err == nil && at.UnixMilli() > o.Now {
			next = min(cmp.Or(next, at.UnixMilli()), at.UnixMilli())
		}
		switch {
		case l.met(o):
			end("its until, " + l.Until + ", is true")
		case l.Max > 0 && l.Runs >= l.Max:
			end(fmt.Sprintf("it ran %d times, its max", l.Runs))
		case i < 0 && l.Target != Orchestrator:
			end(l.Target + " ended")
		case i < 0 || l.Waiting || o.Modes.Stopped(o.Now) != "":
		case l.NextAt <= o.Now:
			steps = append(steps, LoopStep{ID: l.ID, Runs: l.Runs, To: o.Tasks[i].ID})
		default:
			next = min(cmp.Or(next, l.NextAt), l.NextAt)
		}
	}
	return steps, next
}
