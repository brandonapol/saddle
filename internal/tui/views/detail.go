package views

import (
	"fmt"
	"strings"

	"github.com/brandonapol/saddle/internal/core"
	"github.com/brandonapol/saddle/internal/tui"
	"github.com/brandonapol/saddle/internal/tui/render"
)

// detail is the selected task: its facts in a grid, then its log by turn,
// following the tail unless the owner scrolled back.
func (v *Screen) detail(s *tui.State, width, height int) []string {
	th := v.cfg.Theme
	t, ok := s.Task()
	if !ok {
		return []string{render.Fit(" no task is selected", width)}
	}
	pr := v.d.prs[t.ID]
	phrase, tone := Phrase(t, pr, false)
	out := []string{render.Fit(" "+th.Paint(tui.Text, t.Name()+" · "+t.Title, tui.Bold)+"  "+
		th.Paint(tone, strings.ToLower(groups[groupOf(t.State)].word)+": "+strings.TrimPrefix(phrase, "▲ ")), width)}

	if n := s.Snap.NoTurn(t); n != "" {
		out = append(out, render.Fit(" "+th.Paint(tui.Needs, n), width))
	}

	// The PR's checks, the failing ones first: ✕ lint … build ✓ test.
	var marks []string
	for _, k := range []struct {
		state, glyph string
		tone         tui.Tone
	}{{"fail", "✕", tui.Needs}, {"pending", "…", tui.Dim}, {"pass", "✓", tui.Merged}} {
		for _, c := range pr.Checks {
			if c.State == k.state {
				marks = append(marks, th.Paint(k.tone, k.glyph+" "+c.Name))
			}
		}
	}
	published := "not published yet"
	if t.PR != 0 {
		published = join(fmt.Sprintf("#%d", t.PR), strings.Join(marks, " "))
	}
	turn := v.d.turns[t.ID].Count
	facts := [][2]string{
		{"ticket", join(word(t.Ticket != "", "#"+t.Ticket), t.Difficulty)},
		{"agent", join(agent(t), word(turn > 0, fmt.Sprint("turn ", turn)), age(s.Now-t.Since))},
		{"PR", published},
		{"fixes", fmt.Sprintf("%d of %d", t.FixAttempts, core.DefaultFixCap)},
		{"branch", t.Branch},
		{"touches", strings.Join(t.Touches, " ")},
	}
	cols := min(1+width/76, 2) // two columns when there is room
	for i := 0; i < len(facts); i += cols {
		line := " "
		for _, f := range facts[i:min(i+cols, len(facts))] {
			line += th.Paint(tui.Dim, render.Fit(f[0], 9)) + render.Fit(f[1], (width-1)/cols-9)
		}
		out = append(out, render.Fit(line, width))
	}
	if t.Why != "" { // how its provider was chosen
		out = append(out, render.Fit(" "+th.Paint(tui.Dim, "routed   ")+t.Why, width))
	}
	for _, c := range v.d.cards {
		if c.kind == cardQuestion && c.q.Task == t.ID { // why it waits
			out = append(out, render.Fit(" "+th.Paint(tui.Dim, "asks     ")+th.Paint(tui.Needs, c.q.Body), width))
		}
	}
	out = append(out, th.Paint(tui.Line, strings.Repeat("─", width)))

	room := height - len(out) - 1
	log := []string{th.Paint(tui.Dim, render.Fit(" no log yet: this task has not had a turn", width))}
	if s.Log.Len() > 0 {
		log = strings.Split(s.Log.View(width, room, v.drawLog), "\n")
	}
	for range room - len(log) { // the log sits on the bottom edge
		out = append(out, strings.Repeat(" ", width))
	}
	foot := " following ▼"
	if !s.Log.Following() {
		foot = " scrolled back · " + tui.Lookup("G").Hint
	}
	return append(append(out, log...), th.Paint(tui.Dim, render.Fit(foot, width)))
}
