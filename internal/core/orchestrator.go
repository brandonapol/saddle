package core

import (
	"fmt"
	"slices"
	"strings"
)

// DigestKind is the kind of the inbox row that holds a turn's digest.
const DigestKind = "digest"

// DigestLines is more lines than a digest has, whatever the database holds: each list is cut to its count here.
const DigestLines, digestTasks, digestQuestions, digestChanges, digestRetries = 60, 30, 8, 10, 8

// ago is how long before now then was, in the largest unit that fits.
func ago(now, then int64) string {
	m := max(now-then, 0) / 60000
	if m < 120 {
		return fmt.Sprintf("%dm", m)
	} else if m < 48*60 {
		return fmt.Sprintf("%dh", m/60)
	}
	return fmt.Sprintf("%dd", m/(24*60))
}

// short is s on one line, cut to n characters.
func short(s string, n int) string {
	r := []rune(strings.Join(strings.Fields(s), " "))
	if len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return string(r)
}

// errorHead is the first lines of an error, on one line and cut to n characters.
func errorHead(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return short(strings.Join(lines[:min(len(lines), 3)], " / "), n)
}

// Line is a failing action for a digest or a status: its key, how many
// times it failed in a row, for how long, and the head of its last error.
func (r ObservedRetry) Line(now int64) string {
	l := fmt.Sprintf("%s, %d tries", r.Key, r.Attempts)
	if r.Since > 0 {
		l += ", failing for " + ago(now, r.Since)
	}
	return l + ": " + errorHead(r.LastError, 200)
}

// NoTurn says when a task whose state calls for a turn has none, and what
// is failing for it if an action is: "no turn: start_turn failing 36 times".
// It is "" for a task that has a turn or none is wanted.
func NoTurn(id int64, state State, reason string, hasTurn bool, retries []ObservedRetry) string {
	if hasTurn || !wantsTurn(ObservedTask{Task: Task{State: state, Reason: reason}}) {
		return ""
	}
	var worst ObservedRetry
	for _, r := range retries {
		if strings.HasSuffix(r.Key, fmt.Sprintf(":t%d", id)) && r.Attempts > worst.Attempts {
			worst = r
		}
	}
	if worst.Attempts == 0 {
		return "no turn"
	}
	return fmt.Sprintf("no turn: %s failing %d times", strings.Split(worst.Key, ":")[0], worst.Attempts)
}

func (t ObservedTask) line() string {
	return fmt.Sprintf("t%d %s", t.ID, strings.TrimSuffix(string(t.State)+": "+t.Reason, ": "))
}

// list is a heading and at most most of lines.
func list(head string, lines []string, most int) string {
	if len(lines) > most {
		lines = append(slices.Clone(lines[:most]), fmt.Sprintf("and %d more: status lists them all", len(lines)-most))
	}
	return head + "\n- " + strings.Join(lines, "\n- ") + "\n"
}

// Digest is what starts every orchestrator turn: where things stand now, from
// the database alone, so that a new session on any CLI can carry on with
// nothing else. ended is the tasks that merged or closed most recently, and
// last is when its last turn started (0 for its first).
func Digest(o Observation, ended []ObservedTask, last int64) string {
	var tasks, questions, changes, failing []string
	onOff := map[bool]string{true: "on", false: "off"}
	modes := fmt.Sprintf("automerge %s, autopilot %s, infinite %s, pause %s", onOff[o.Automerge], onOff[o.Modes.Autopilot], onOff[o.Modes.Infinite], onOff[o.Modes.Pause])
	if _, reached := o.Modes.Budget(o.Now); reached != "" {
		modes += ".\nBudget: " + strings.TrimSuffix(reached, ".")
	}
	out := ""
	for _, p := range o.Providers {
		if p.IsOut(o.Now) && p.OutUntil > 0 {
			out += fmt.Sprintf(", %s (back in %s)", p.Name, ago(p.OutUntil, o.Now))
		} else if p.IsOut(o.Now) {
			out += ", " + p.Name
		}
	}
	working, role, moved := 0, map[int64]string{}, slices.Clone(ended)
	for _, t := range o.Tasks {
		if role[t.ID] = t.Role; t.Role == Orchestrator {
			continue
		}
		if moved = append(moved, t); t.State == Working {
			working++
		}
		l := fmt.Sprintf("%s for %s", t.line(), ago(o.Now, t.Since))
		if t.Route.Provider != "" {
			l += " on " + t.Route.Provider
		}
		if t.PR != 0 {
			l += fmt.Sprintf(", PR #%d", t.PR)
		}
		if t.Held && t.Reason != "held" {
			l += ", held"
		}
		alive := t.Attached
		for _, a := range o.Attempts {
			alive = alive || (a.Task == t.ID && a.Alive)
		}
		if n := NoTurn(t.ID, t.State, t.Reason, alive, o.Retries); n != "" {
			l += ", " + n
		}
		tasks = append(tasks, l+": "+short(t.Title, 60))
	}
	for _, q := range o.Questions {
		whose := "yours to answer or to pass on with ask_owner"
		if role[q.Task] == Orchestrator {
			whose = "you asked the owner"
		} else if q.OwnersAt(role[q.Task], o.EscalateAfter) <= o.Now {
			whose = "the owner's now, and still yours to answer"
		}
		questions = append(questions, fmt.Sprintf("question %d from t%d, %s ago, %s: %s", q.ID, q.Task, ago(o.Now, q.Asked), whose, short(q.Body, 120)))
	}
	for _, r := range o.Retries {
		failing = append(failing, r.Line(o.Now))
	}
	slices.SortStableFunc(moved, func(a, b ObservedTask) int { return int(a.Since - b.Since) })
	for _, t := range moved {
		if last > 0 && t.Since > last && t.Role != Orchestrator {
			changes = append(changes, fmt.Sprintf("%s, %s ago: %s", t.line(), ago(o.Now, t.Since), short(t.Title, 60)))
		}
	}
	b := "## Saddle digest\nThis is saddle's state now, read from its database. Trust it over what you remember: you may be a new session taking over, and a message below may be one an earlier turn was cut short on, so check here before you act on it twice.\n"
	b += fmt.Sprintf("Modes: %s.\nSlots: %d of %d working.", modes, working, o.Slots)
	if working > o.Slots { // every turn the scheduler starts takes a slot (#1055): these are the ones it does not start
		b += " Over the limit: a turn for a message or an answer takes no slot, and a lowered limit stops no turn."
	}
	if out != "" {
		b += " Providers out: " + out[2:] + "."
	}
	if b += "\n"; len(tasks) == 0 {
		b += "No live tasks.\n"
	} else {
		b += list(fmt.Sprintf("Live tasks, %d:", len(tasks)), tasks, digestTasks)
	}
	if len(questions) > 0 {
		b += list(fmt.Sprintf("Open questions, %d:", len(questions)), questions, digestQuestions)
	}
	if len(failing) > 0 {
		b += list(fmt.Sprintf("Failing actions, %d (saddle retries them with backoff; quote the error to the owner, do not guess):", len(failing)), failing, digestRetries)
	}
	switch {
	case last == 0:
		return b + "This is your first turn here.\n"
	case len(changes) == 0:
		return b + fmt.Sprintf("No task changed state since your last turn started, %s ago.\n", ago(o.Now, last))
	}
	return b + list(fmt.Sprintf("Changed since your last turn started, %s ago:", ago(o.Now, last)), changes, digestChanges)
}
