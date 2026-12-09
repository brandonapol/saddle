package views

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/x/ansi"

	"github.com/brandonapol/saddle/internal/tui"
	"github.com/brandonapol/saddle/internal/tui/render"
)

// box draws lines inside a border. A heavy border is the selected one, so
// the selection shows without colour.
func box(th *tui.Theme, lines []string, width int, tone tui.Tone, heavy bool) []string {
	c := []rune("┌─┐│└┘")
	if heavy {
		c = []rune("┏━┓┃┗┛")
	}
	edge := func(l, r rune) string {
		return " " + th.Paint(tone, string(l)+strings.Repeat(string(c[1]), width-4)+string(r)) + " "
	}
	out, bar := []string{edge(c[0], c[2])}, th.Paint(tone, string(c[3]))
	for _, l := range lines {
		out = append(out, " "+bar+" "+render.Fit(l, width-6)+" "+bar+" ")
	}
	return append(out, edge(c[4], c[5]))
}

// needs is what waits on the owner: a card per open question, per PR that
// waits for a review and per task that gave up or failed, then what saddle
// is doing about the rest.
func (v *Screen) needs(s *tui.State, width, height int) []string {
	th, inner := v.cfg.Theme, width-6
	key := func(k, what string) string { return th.Paint(tui.Working, k, tui.Bold) + " " + what + "   " }
	dim := func(format string, args ...any) []string {
		rows := wrap(fmt.Sprintf(format, args...), inner, "")
		for i := range rows {
			rows[i] = th.Paint(tui.Dim, rows[i])
		}
		return rows
	}
	var all []string
	var at []int
	from, to := 0, 0 // the selected card's rows
	for i, c := range v.d.cards {
		t := s.Tasks[c.task]
		head, right := "▲ GAVE UP", "blocked "+age(s.Now-t.Since)
		body := dim("Its PR was sent back %d times and is still not green.", t.FixAttempts)
		keys := []string{key("r", "retry now") + key("m", "message") + key("enter", "attach to "+t.Name())}
		switch {
		case c.kind == cardQuestion:
			head, right, body, keys = "▲ QUESTION", "asked "+age(s.Now-c.q.Asked)+" ago", wrap(c.q.Body, inner, ""), nil
			for n, o := range c.q.Options {
				keys = append(keys, key(fmt.Sprint(n+1), o))
			}
			keys = append(keys, key("e", "type an answer"))
			if one := strings.Join(keys, ""); ansi.StringWidth(one) <= inner {
				keys = []string{one} // on one row when they fit
			}
			if i == v.card && v.box == boxAnswer {
				keys = append(keys, box(th, []string{v.typed(inner - 6)}, inner, tui.Line, false)...)
			}
		case c.kind == cardReview:
			head, right = "▲ REVIEW", fmt.Sprintf("#%d · waiting %s", t.PR, age(s.Now-t.Since))
			state := "Its checks are green."
			if _, fail, running := checks(v.d.prs[t.ID]); fail > 0 {
				state = fmt.Sprintf("%d of its checks are failing.", fail)
			} else if running > 0 {
				state = fmt.Sprintf("%d of its checks are still running.", running)
			}
			body = dim("The repo's rules ask for an approving review before this merges. %s", state)
			for _, o := range s.Snap.Live {
				for _, id := range o.After {
					if id == t.ID {
						body = append(body, dim("Holding up: %s %s (after %s).", o.Name(), o.Title, t.Name())...)
					}
				}
			}
			keys = []string{key("o", "open the PR in the browser") + key("enter", "attach to "+t.Name())}
		case t.Reason == "action_failed":
			head, body = "▲ ACTION FAILED", dim("An action for this task failed again and again: its events say which and why. Retry it once that is fixed.")
		case t.Reason == "turn_failed":
			head, body = "▲ TURN FAILED", dim("Its turn failed and saddle could not go on by itself: its log says why.")
		}
		top := spread(th.Paint(tui.Needs, head, tui.Bold)+"  "+th.Paint(tui.Text, t.Name()+" · "+t.Title, tui.Bold), th.Paint(tui.Dim, right), inner)
		tone := tui.Line
		if i == v.card {
			tone, from = tui.Needs, len(all)
		}
		for _, l := range box(th, append(append([]string{top}, append(body, "")...), keys...), width, tone, i == v.card) {
			all, at = append(all, l), append(at, i)
		}
		if i == v.card {
			to = len(all)
		}
	}
	rest := []string{"", th.Paint(tui.Dim, "NOTHING"+word(len(all) > 0, " ELSE")+" IS WAITING ON YOU", tui.Bold)}
	fact := func(label, value string) { rest = append(rest, th.Paint(tui.Dim, render.Fit(label, 12)+value)) }
	for _, r := range s.Snap.Retries {
		fact("retrying", fmt.Sprintf("%s: %s · attempt %d, next in %s", r.Key, r.LastError, r.Attempts, age(r.NextAt-s.Now)))
	}
	var up, out []string
	for _, p := range s.Snap.Providers {
		if p.OutUntil > s.Now || !p.Available {
			out = append(out, strings.TrimSuffix(fmt.Sprintf("%s out for %s: %s", p.Name, age(p.OutUntil-s.Now), p.Detail), ": "))
		} else {
			up = append(up, p.Name)
		}
	}
	fact("providers", join(append([]string{word(len(up) > 0, strings.Join(up, ", ")+" available")}, out...)...))
	if v.cfg.Budget != "" {
		fact("budget", v.cfg.Budget)
	}
	rest = append(rest, "", th.Paint(tui.Dim, "A question the orchestrator cannot answer comes here. Nothing here stops other tasks."))
	for _, l := range rest {
		all, at = append(all, render.Fit("  "+l, width)), append(at, -1)
	}
	top := 0 // scrolled so that the selected card is whole on screen
	if to > height {
		top = min(from, to-height)
	}
	v.cardAt = at[top:min(top+height, len(at))]
	return all[top:min(top+height, len(all))]
}
