package views

import (
	"fmt"
	"strings"

	"github.com/brandonapol/saddle/internal/store"
	"github.com/brandonapol/saddle/internal/tui"
)

// phrases is every state and reason in plain words: the wording, the one
// for a narrow board when it differs (it has no column for the PR number),
// and the tone. # is the task's PR and %s what the reason names.
var phrases = map[string]struct {
	wide, short string
	tone        tui.Tone
}{
	"ready:slot":            {"waiting for a slot", "", tui.Dim},
	"ready:after":           {"after %s merges", "", tui.Dim},
	"ready:overlap":         {"touches overlap %s", "", tui.Dim},
	"ready:no_provider":     {"no provider has quota", "", tui.Dim},
	"ready:held":            {"held by you", "", tui.Dim},
	"ready:wake":            {"between turns", "", tui.Dim},
	"working:new":           {"first turn", "", tui.Working},
	"working:message":       {"reading a message", "", tui.Working},
	"working:unfinished":    {"its turn was cut short", "", tui.Working},
	"working:publishing":    {"publishing", "", tui.Working},
	"working:conflict":      {"fixing conflict on #", "fixing conflict #", tui.Working},
	"working:ci":            {"fixing red CI on #", "fixing red CI #", tui.Working},
	"working:check":         {"fixing the local check", "", tui.Working},
	"working:rules":         {"fixing a repo rule", "", tui.Working},
	"blocked:question":      {"▲ question for you", "", tui.Needs},
	"blocked:gave_up":       {"▲ gave up after %s fixes", "", tui.Needs},
	"blocked:turn_failed":   {"▲ turn failed", "", tui.Needs},
	"blocked:action_failed": {"▲ an action failed", "", tui.Needs},
	"pr_open:checks":        {"checks %s", "# checks %s", tui.PROpen},
	"pr_open:review":        {"▲ waiting on your review", "▲ # your review", tui.Needs},
	"pr_open:queue":         {"green, auto-merge requested", "# green, merging", tui.Merged},
	"pr_open:conflict":      {"conflict, fix needs a slot", "# conflict, needs slot", tui.Dim},
	"pr_open:ci":            {"red CI, fix needs a slot", "# red CI, needs slot", tui.Dim},
	"pr_open:held":          {"held by you", "", tui.Dim},
	"merged:":               {"merged", "", tui.Merged},
	"closed:killed":         {"killed", "", tui.Dim},
	"closed:no_change":      {"nothing needed changing", "", tui.Dim},
	"closed:pr_closed":      {"its PR was closed", "", tui.Dim},
}

// Phrase says in plain words why a task is where it is, from its state, its
// reason and what the forge last said of its PR, with the tone to draw it
// in. A phrase that starts with ▲ waits on the owner.
func Phrase(t store.Task, pr store.PR, short bool) (string, tui.Tone) {
	kind, arg, _ := strings.Cut(t.Reason, ":")
	p, ok := phrases[t.State+":"+kind]
	if !ok { // a reason newer than this table: its name, at least without underscores
		return strings.ReplaceAll(strings.TrimSuffix(t.State+", "+t.Reason, ", "), "_", " "), tui.Dim
	}
	text := p.wide
	if short && p.short != "" {
		text = p.short
	}
	switch _, _, running := checks(pr); {
	case kind == "gave_up":
		arg = fmt.Sprint(t.FixAttempts)
	case kind == "checks" && len(pr.Checks) == 0:
		arg = "running"
	case kind == "checks":
		arg = fmt.Sprintf("%d of %d", running, len(pr.Checks)) + word(!short, " running")
	}
	if t.PR == 0 {
		text = strings.NewReplacer(" on #", "", " #", "", "# ", "").Replace(text)
	}
	text = strings.Replace(text, "#", fmt.Sprintf("#%d", t.PR), 1)
	if strings.Contains(text, "%s") {
		text = fmt.Sprintf(text, arg)
	}
	return text, p.tone
}

// checks counts a PR's checks by state.
func checks(pr store.PR) (pass, fail, running int) {
	for _, c := range pr.Checks {
		switch c.State {
		case "pass":
			pass++
		case "fail":
			fail++
		default:
			running++
		}
	}
	return pass, fail, running
}

// age is a length of time in milliseconds as a row shows it: 12m.
func age(ms int64) string {
	s := max(ms, 0) / 1000
	for _, u := range []struct {
		n    int64
		unit string
	}{{86400, "d"}, {3600, "h"}, {60, "m"}} {
		if s >= u.n {
			return fmt.Sprint(s/u.n, u.unit)
		}
	}
	return fmt.Sprint(s, "s")
}

// agent names who works a task: claude·opus.
func agent(t store.Task) string { return strings.Trim(t.Provider+"·"+t.Model, "·") }

// word is w when the condition holds.
func word(when bool, w string) string {
	if when {
		return w
	}
	return ""
}
