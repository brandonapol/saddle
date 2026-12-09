package views

import (
	"cmp"
	"fmt"
	"hash/fnv"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/brandonapol/saddle/internal/core"
	"github.com/brandonapol/saddle/internal/store"
	"github.com/brandonapol/saddle/internal/tui"
	"github.com/brandonapol/saddle/internal/tui/render"
)

// BaseChecks is the setting that caches the state of base's CI for the
// header: "green", "red" or "pending". Unset shows none.
const BaseChecks = "base.checks"

// groups are the states as the board heads them, in its order: a glyph, a
// word and a tone each. From ended on they start collapsed.
var groups = []struct {
	state       core.State
	glyph, word string
	tone        tui.Tone
}{
	{core.Working, "◐", "WORKING", tui.Working}, {core.PROpen, "◆", "PR OPEN", tui.PROpen},
	{core.Blocked, "▲", "BLOCKED", tui.Needs}, {core.Ready, "○", "READY", tui.Dim},
	{core.Merged, "✓", "MERGED", tui.Merged}, {core.Closed, "✕", "CLOSED", tui.Dim},
}

const ended = 4

func groupOf(state string) int {
	for i, g := range groups {
		if string(g.state) == state {
			return i
		}
	}
	return 0
}

// A board row is a task (its index in State.Tasks), a group's header or
// the gap above one. The first header of the ended groups carries the hint.
const (
	headRow = -1
	gapRow  = -2
)

type row struct {
	group, task, n int
	first          bool
}

// A card of needs you is a question, a PR to review, or a task that gave up.
const (
	cardQuestion = iota
	cardReview
	cardGaveUp
)

type card struct {
	kind, task int // the task's index in State.Tasks
	q          store.Question
}

// data is what the views work out from a snapshot, once per snapshot and
// clock tick rather than once per frame.
type data struct {
	seq      int
	now      int64
	expanded bool

	rows  []row
	keys  []render.Row
	cards []card
	prs   map[int64]store.PR
	turns map[int64]store.Turns
	orch  store.Task // the orchestrator's task; ID 0 when there is none
	slots [2]int     // workers with a turn, and how many there may be
	usage []used
	tick  int64 // the engine's last heartbeat
}

// used is a provider's usage in its quota period: the share of its budget
// when it has one, its cost when not.
type used struct {
	name        string
	share, cost float64
	budget      bool
}

// selected is the board row of the selected task, or 0.
func (d *data) selected(s *tui.State) int {
	return max(slices.IndexFunc(d.rows, func(r row) bool { return r.task == s.Selected }), 0)
}

// sync works the data out again when the snapshot or the clock moved.
func (v *Screen) sync(s *tui.State) {
	d, snap := &v.d, &s.Snap
	if d.seq == s.Seq && d.now == s.Now && d.expanded == v.expanded && d.rows != nil {
		return
	}
	*d = data{seq: s.Seq, now: s.Now, expanded: v.expanded, rows: []row{}, prs: map[int64]store.PR{}, turns: map[int64]store.Turns{}}
	for _, p := range snap.PRs {
		d.prs[p.Task] = p
	}
	for _, n := range snap.Turns {
		d.turns[n.Task] = n
	}
	// The slots are the setting the scheduler reads, or config's when it
	// is unset or zero.
	if n, _ := strconv.Atoi(snap.Settings[store.Workers].Value); n > 0 {
		d.slots[1] = n
	} else {
		d.slots[1] = v.cfg.Slots
	}
	if beat, ok := snap.Heartbeat(); ok {
		d.tick = beat.At
	}
	// The board: each group's tasks under its header. The orchestrator is
	// not a row, and a task that ended before today is not listed.
	y, m, day := time.UnixMilli(s.Now).In(v.cfg.Zone).Date()
	today := time.Date(y, m, day, 0, 0, 0, 0, v.cfg.Zone).UnixMilli()
	byGroup := make([][]int, len(groups))
	for i, t := range s.Tasks {
		g := groupOf(t.State)
		switch {
		case t.Role == core.Orchestrator:
			if d.orch.ID == 0 {
				d.orch = t
			}
			continue
		case g >= ended && t.Since < today:
			continue
		case g == 0:
			d.slots[0]++
		case t.State == "pr_open" && t.Reason == "review":
			d.cards = append(d.cards, card{kind: cardReview, task: i})
		case t.State == "blocked" && t.Reason != "question":
			d.cards = append(d.cards, card{kind: cardGaveUp, task: i})
		}
		byGroup[g] = append(byGroup[g], i)
		for _, q := range snap.Questions {
			if q.Task == t.ID && g < ended {
				d.cards = append(d.cards, card{cardQuestion, i, q})
			}
		}
	}
	slices.SortStableFunc(d.cards, func(a, b card) int { return cmp.Compare(a.kind, b.kind) })
	for g, tasks := range byGroup {
		if len(tasks) == 0 {
			continue
		}
		first := g >= ended && (len(d.rows) == 0 || d.rows[len(d.rows)-1].group < ended)
		if len(d.rows) > 0 && (g < ended || first) {
			d.rows = append(d.rows, row{group: g, task: gapRow})
		}
		d.rows = append(d.rows, row{g, headRow, len(tasks), first})
		for _, i := range tasks {
			if g < ended || v.expanded {
				d.rows = append(d.rows, row{group: g, task: i})
			}
		}
	}
	// A row is drawn again when its task, its age or its PR's checks changed.
	d.keys = make([]render.Row, len(d.rows))
	for i, r := range d.rows {
		h := fnv.New64a()
		if d.keys[i].Key = int64(r.task*10 - r.group); r.task >= 0 {
			t := s.Tasks[r.task]
			d.keys[i].Key = t.ID
			fmt.Fprint(h, s.Rows[r.task].Version, age(s.Now-t.Since), d.prs[t.ID])
		}
		fmt.Fprint(h, r.n, v.expanded)
		d.keys[i].Version = h.Sum64()
	}
	if !slices.ContainsFunc(d.rows, func(r row) bool { return r.task == s.Selected }) {
		for _, r := range d.rows { // the selection is always a task on the board
			if r.task >= 0 {
				s.Select(r.task)
				break
			}
		}
	}
	for name, q := range v.cfg.Quotas {
		sum, share := core.Window(snap.Usage, name, q, time.UnixMilli(s.Now))
		d.usage = append(d.usage, used{name, share, sum.Cost, q.Budget > 0})
	}
	slices.SortFunc(d.usage, func(a, b used) int { return cmp.Or(cmp.Compare(b.share, a.share), cmp.Compare(a.name, b.name)) })
	v.chat.said(snap.Chat)
	s.Also(d.orch.ID)
	v.card = max(0, min(v.card, len(d.cards)-1))
}

// board draws the rows on screen, each only when it changed, and under them
// a line about the selected task: its ticket, Touches, branch and turns.
func (v *Screen) board(s *tui.State, width, height int) []string {
	th := v.cfg.Theme
	if s.Seq == 0 || len(v.d.rows) == 0 {
		return []string{render.Fit(map[bool]string{true: " reading the database…", false: " no tasks yet"}[s.Seq == 0], width)}
	}
	foot := 0
	if width >= 50 && height > 8 {
		foot = 2
	}
	out := strings.Split(v.List.View(v.d.keys, v.d.selected(s), width, height-foot, func(i, w int, sel bool) string {
		return v.boardRow(s, v.d.rows[i], w, sel)
	}), "\n")
	if foot == 0 {
		return out
	}
	for len(out) < height-foot {
		out = append(out, strings.Repeat(" ", width))
	}
	t, _ := s.Task()
	parts := []string{t.Name(), word(t.Ticket != "", "ticket #"+t.Ticket), word(len(t.Touches) > 0, "touches "+strings.Join(t.Touches, " ")),
		word(t.Branch != "", "branch "+t.Branch)}
	if n := v.d.turns[t.ID]; n.Count > 0 {
		parts = append(parts, fmt.Sprintf("turn %d, %dk tokens", n.Count, n.Tokens/1000))
	}
	line := join(parts...)
	if last := v.chat.last(); narrow(s) && last != "" { // a narrow board keeps the orchestrator's last line in sight
		line = th.Paint(tui.Working, "orchestrator") + " " + last
	}
	return append(out, th.Paint(tui.Line, strings.Repeat("─", width)), th.Paint(tui.Dim, render.Fit(" "+line, width)))
}

// join is the parts that are not empty, with dots between.
func join(parts ...string) string {
	return strings.Join(slices.DeleteFunc(parts, func(p string) bool { return p == "" }), " · ")
}

// boardRow draws one row at the layout its width allows: with a column for
// who works it from 84 columns, without one under that, and under 50 (the
// board beside a task's detail) the name and the title alone.
func (v *Screen) boardRow(s *tui.State, r row, width int, sel bool) string {
	th, g := v.cfg.Theme, groups[r.group]
	pad := word(width >= 84, " ")
	switch {
	case r.task == gapRow:
		return strings.Repeat(" ", width)
	case r.task == headRow && r.group < ended:
		return th.Paint(g.tone, render.Fit(fmt.Sprintf(" %s%s %s %d", pad, g.glyph, g.word, r.n), width), tui.Bold)
	case r.task == headRow:
		text := fmt.Sprintf(" %s%s %s today %d ", pad, g.glyph, g.word, r.n) + map[bool]string{false: "▸", true: "▾"}[v.expanded]
		hint := word(width >= 50 && r.first, map[bool]string{false: " space to expand", true: " space to hide"}[v.expanded])
		return th.Paint(g.tone, text) + th.Paint(tui.Dim, render.Fit(hint, width-ansi.StringWidth(text)))
	}
	t := s.Tasks[r.task]
	on, name := tui.How(0), tui.Dim
	if sel {
		on, name = tui.On, g.tone
	}
	phrase, tone := Phrase(t, v.d.prs[t.ID], width < 84)
	if n := s.Snap.NoTurn(t); n != "" {
		phrase, tone = strings.TrimPrefix(n, "no turn: "), tui.Needs
		if n == "no turn" {
			phrase, tone = n, tui.Dim
		}
	}
	id, since := th.Paint(name, render.Fit(" "+pad+t.Name(), 6+len(pad)), on), age(s.Now-t.Since)
	switch {
	case width < 50:
		return id + th.Paint(tui.Text, render.Fit(t.Title, width-9), on) + th.Paint(tui.Needs, render.Fit(word(strings.HasPrefix(phrase, "▲"), " ▲"), 3), on)
	case width < 84:
		return id + th.Paint(tui.Text, render.Fit(t.Title, width-37), on) +
			th.Paint(tone, render.Fit(" "+phrase, 25), on) + th.Paint(tui.Dim, fmt.Sprintf("%5s ", since), on)
	}
	who := agent(t) // or its PR once published, or its difficulty while it waits
	if t.PR != 0 && t.State != "working" && t.State != "blocked" {
		who = fmt.Sprintf("#%d", t.PR)
	} else if t.State == "ready" {
		who = t.Difficulty
	}
	return id + th.Paint(tui.Text, render.Fit(t.Title, width-60), on) + th.Paint(tui.Dim, render.Fit(" "+who, 16), on) +
		th.Paint(tone, render.Fit(" "+phrase, 30), on) + th.Paint(tui.Dim, fmt.Sprintf("%6s ", since), on)
}
