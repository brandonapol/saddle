// Package views is the TUI's screens, built from the v2 design canvas on
// the foundation in internal/tui: the board, a task's detail, what needs
// the owner, and the chat with the orchestrator, under one header, with a
// modes strip and a key line below. Screen is the one tui.Pane. Like every
// pane it draws from tui.State alone and returns its writes as Actions.
package views

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/brandonapol/saddle/v2/internal/core"
	"github.com/brandonapol/saddle/v2/internal/store"
	"github.com/brandonapol/saddle/v2/internal/tui"
	"github.com/brandonapol/saddle/v2/internal/tui/render"
)

// Wide is the width, in columns, from which two panes show side by side.
// Under it one shows at a time and the chat is a view of its own.
const Wide = 100

// Config is what the screens are told once, from config.toml.
type Config struct {
	Theme      *tui.Theme
	Repo, Base string                // shown in the header: the repo and its base branch
	Slots      int                   // [limits] workers
	Beat       time.Duration         // the longest the engine goes between heartbeats; 0 is 30s
	Quotas     map[string]core.Quota // each provider's quota period and budget
	Budget     string                // the budget in words, or ""
	Zone       *time.Location        // for "today"; nil is UTC
}

// The views, in the order of their keys. The chat is a view only when the
// terminal is narrow: when wide it is beside the board.
const (
	viewBoard = iota
	viewDetail
	viewNeeds
	viewChat
)

// The boxes a line of text is typed into.
const (
	boxNone = iota
	boxMessage
	boxAnswer
	boxChat
)

// modes are the modes by the key that turns each on and off.
var modes = map[string]string{"a": "autopilot", "i": "infinite", "g": "automerge", "p": "pause"}

// Screen draws the whole terminal.
type Screen struct {
	List render.List // the board's rows

	cfg       Config
	view, box int
	help      bool
	expanded  bool        // the merged and closed tasks are listed
	label     string      // what the box is for: "message t14"
	draft     string      // what is typed in it
	send      tui.Action  // what enter sends, with the draft as its Text
	confirm   *tui.Action // a kill that waits for y
	d         data
	chat      chat
	card      int       // the selected card of needs you
	cardAt    []int     // the card drawn on each row of needs you
	tabs      [4][2]int // where each tab is in the header: from, to
	split     int       // the width of the left pane, 0 when there is one
}

// New makes the screen.
func New(cfg Config) *Screen {
	if cfg.Theme == nil {
		cfg.Theme = tui.NewTheme(tui.Dark)
	}
	if cfg.Zone == nil {
		cfg.Zone = time.UTC
	}
	if cfg.Beat == 0 {
		cfg.Beat = 30 * time.Second
	}
	return &Screen{cfg: cfg}
}

// Title names the pane.
func (v *Screen) Title(*tui.State) string { return "saddle" }

func narrow(s *tui.State) bool { return s.Width > 0 && s.Width < Wide }

// Update takes the owner's keys and the mouse, and what the reader sends.
func (v *Screen) Update(s *tui.State, msg tea.Msg) (bool, []tui.Action) {
	switch msg := msg.(type) {
	case tui.LogMsg:
		v.chat.log(msg, v.d.orch.ID)
	case tea.KeyPressMsg:
		v.sync(s)
		return v.key(s, msg)
	case tea.MouseClickMsg:
		v.sync(s)
		v.click(s, msg.X, msg.Y)
	case tea.MouseWheelMsg:
		by := 1
		if msg.Button == tea.MouseWheelUp {
			by = -1
		}
		switch right := msg.X >= v.split; { // of the rule between two panes, or the one pane
		case v.view == viewDetail && right:
			s.Log.Scroll(-3 * by)
		case v.view == viewChat || (v.view == viewBoard && right && v.split > 0):
			v.chat.back -= 3 * by
		default:
			v.move(s, by)
		}
	}
	v.sync(s)
	return true, nil
}

// show changes the view. When wide, the chat is the board's right half.
func (v *Screen) show(s *tui.State, view int) {
	v.box, v.draft = boxNone, ""
	if view == viewChat {
		v.box = boxChat
		if !narrow(s) {
			view = viewBoard
		}
	}
	if v.view = view; view == viewNeeds {
		v.move(s, 0)
	}
}

// move takes the selection to the next task row or card, or the one before.
// A card's task is the selected task, so the keys act on it.
func (v *Screen) move(s *tui.State, by int) {
	if v.view == viewNeeds {
		if v.card = max(0, min(v.card+by, len(v.d.cards)-1)); len(v.d.cards) > 0 {
			s.Select(v.d.cards[v.card].task)
		}
		return
	}
	for i := v.d.selected(s) + by; by != 0 && i >= 0 && i < len(v.d.rows); i += by {
		if v.d.rows[i].task >= 0 {
			s.Select(v.d.rows[i].task)
			return
		}
	}
}

func (v *Screen) click(s *tui.State, x, y int) {
	for view, at := range v.tabs {
		if y == 0 && x >= at[0] && x < at[1] {
			v.show(s, view)
		}
	}
	y -= 2 // the header and its rule
	switch i := v.List.Top() + y; {
	case y < 0:
	case v.help:
		v.help = false
	case v.view == viewChat || (v.view == viewBoard && v.split > 0 && x > v.split):
		v.show(s, viewChat)
	case v.view == viewNeeds:
		if y < len(v.cardAt) && v.cardAt[y] >= 0 {
			v.card = v.cardAt[y]
			v.move(s, 0)
		}
	case (x < v.split || v.view == viewBoard) && i < len(v.d.rows):
		if r := v.d.rows[i]; r.task >= 0 {
			s.Select(r.task)
		} else if r.task == headRow && r.group >= ended {
			v.expanded = !v.expanded
		}
	}
}

func (v *Screen) key(s *tui.State, msg tea.KeyPressMsg) (bool, []tui.Action) {
	k := msg.String()
	if k == "ctrl+c" {
		return false, nil
	}
	s.Status = ""
	t, ok := s.Task()
	c := card{kind: -1}
	if v.view == viewNeeds && v.card < len(v.d.cards) {
		c = v.d.cards[v.card]
	}
	one := func(a tui.Action) (bool, []tui.Action) { // a write on the selected task
		if a.Task = t.ID; !ok {
			return true, nil
		}
		return true, []tui.Action{a}
	}
	open := func(box int, label, draft string, a tui.Action) {
		if a.Task = t.ID; ok {
			v.box, v.label, v.draft, v.send = box, label+" "+t.Name(), draft, a
		}
	}
	switch {
	case v.confirm != nil:
		a := *v.confirm
		if v.confirm = nil; k == "y" {
			return true, []tui.Action{a}
		}
		s.Status = "not killed"
		return true, nil
	case v.box != boxNone:
		return true, v.edit(s, msg)
	case v.help:
		v.help = false
		return true, nil
	case len(k) == 1 && k[0] >= '1' && int(k[0]-'0') <= len(c.q.Options): // on a question, a digit is an option
		open(boxAnswer, "answer", c.q.Options[k[0]-'1'], tui.Action{Do: tui.Answer, Question: c.q.ID})
		return true, nil
	}
	switch cmd := tui.Lookup(k).Keys[0]; cmd {
	case "j", "k":
		v.move(s, map[string]int{"j": 1, "k": -1}[cmd])
	case "1", "2", "3", "4":
		v.show(s, int(cmd[0]-'1'))
	case "esc":
		v.show(s, viewBoard)
	case "tab":
		v.show(s, map[bool]int{true: viewChat, false: (v.view + 1) % viewChat}[v.view == viewBoard])
	case "?":
		v.help = true
	case "space":
		v.expanded = !v.expanded
	case "enter":
		return one(tui.Action{Do: tui.Attach})
	case "m", "M":
		open(boxMessage, map[string]string{"m": "message", "M": "interrupt"}[cmd], "", tui.Action{Do: tui.Message, Interrupt: cmd == "M"})
	case "e":
		if c.kind == cardQuestion {
			open(boxAnswer, "answer", "", tui.Action{Do: tui.Answer, Question: c.q.ID})
		}
	case "r":
		return one(tui.Action{Do: tui.Command, Event: core.Retry})
	case "h":
		return one(tui.Action{Do: tui.Command, Event: map[bool]core.Kind{false: core.Hold, true: core.Release}[t.Held]})
	case "x":
		if ok {
			v.confirm = &tui.Action{Do: tui.Command, Task: t.ID, Event: core.Kill}
			s.Status = fmt.Sprintf("kill %s and close its PR? y kills it, any other key keeps it", t.Name())
		}
	case "o":
		if ok && t.PR == 0 {
			s.Status = t.Name() + " has no PR yet"
			break
		}
		return one(tui.Action{Do: tui.OpenPR, Question: t.PR})
	case "[", "]":
		turn := func(l string) bool { return strings.HasPrefix(l, "rule"+sep) && strings.Contains(l, turnStarted) }
		if dir := map[string]int{"[": 1, "]": -1}[cmd]; !s.Log.Seek(dir, max(s.Height-16, 0), turn) && dir < 0 {
			s.Log.Scroll(-render.LogCap)
		}
	case "G", "pgup", "pgdown":
		s.Log.Scroll(map[string]int{"G": -render.LogCap, "pgup": 10, "pgdown": -10}[cmd])
	case "a", "i", "g", "p":
		to := map[bool]string{false: "on", true: "off"}[s.Snap.Settings[modes[cmd]].Value == "on"]
		return true, []tui.Action{{Do: tui.Mode, Key: modes[cmd], Text: to}}
	case "-", "+":
		n := max(v.d.slots[1]+map[string]int{"-": -1, "+": 1}[cmd], 1)
		return true, []tui.Action{{Do: tui.Mode, Key: store.Workers, Text: strconv.Itoa(n)}}
	default:
		return false, nil
	}
	return true, nil
}

// edit is a key typed into the open box.
func (v *Screen) edit(s *tui.State, msg tea.KeyPressMsg) []tui.Action {
	switch k := msg.String(); k {
	case "esc", "tab":
		if v.box == boxChat {
			v.show(s, viewBoard)
		} else if k == "esc" {
			v.box, v.draft = boxNone, ""
		}
	case "enter":
		a, text := v.send, strings.TrimSpace(v.draft)
		if v.draft = ""; v.box == boxChat {
			a = tui.Action{Do: tui.Message, Task: v.d.orch.ID}
		} else {
			v.box = boxNone
		}
		if a.Task == 0 {
			s.Status = "there is no orchestrator task to talk to yet"
		} else if a.Text = text; text != "" {
			return []tui.Action{a}
		}
	case "backspace":
		if r := []rune(v.draft); len(r) > 0 {
			v.draft = string(r[:len(r)-1])
		}
	case "ctrl+u":
		v.draft = ""
	case "pgup", "pgdown":
		v.chat.back += map[string]int{"pgup": 5, "pgdown": -5}[k]
	default:
		v.draft += msg.Text
	}
	return nil
}

// typed is the open box's line: the draft's end, and a cursor.
func (v *Screen) typed(width int) string {
	r := []rune(v.draft)
	return v.cfg.Theme.Paint(tui.Working, "› ") + string(r[max(len(r)-max(width-4, 1), 0):]) + "█"
}

// Render draws a frame: the header, the view, the modes strip and the keys.
// From Wide columns the board has the chat or the detail beside it.
func (v *Screen) Render(s *tui.State, width, height int) string {
	v.sync(s)
	th, h := v.cfg.Theme, max(height-5, 1)
	rule := th.Paint(tui.Line, strings.Repeat("─", width))
	var body, right []string
	switch v.split = 0; {
	case v.help:
		help := tui.Help()
		half := (len(help) + 1) / 2
		body = []string{th.Paint(tui.Dim, render.Fit(" KEYS", width), tui.Bold)}
		for i, l := range help[:half] { // in two columns
			if i+half < len(help) {
				l = render.Fit(l, width/2-1) + help[i+half]
			}
			body = append(body, render.Fit(" "+l, width))
		}
	case v.view == viewNeeds:
		body = v.needs(s, width, h)
	case v.view == viewChat:
		body = v.chat.lines(v, width, h)
	case width < Wide && v.view == viewBoard:
		body = v.board(s, width, h)
	case width < Wide:
		body = v.detail(s, width, h)
	case v.view == viewBoard:
		v.split = width * 57 / 100
		body, right = v.board(s, v.split, h), v.chat.lines(v, width-v.split-1, h)
	default:
		v.split = 38
		body, right = v.board(s, v.split, h), v.detail(s, width-v.split-1, h)
	}
	lines := append(make([]string, 0, height), v.header(s, width), rule)
	left := width
	if v.split > 0 {
		left = v.split
	}
	for i := range h { // a short pane is filled out with blanks
		if i >= len(body) {
			body = append(body, strings.Repeat(" ", left))
		}
		if i >= len(right) {
			right = append(right, strings.Repeat(" ", width-v.split-1))
		}
		if v.split > 0 {
			body[i] += th.Paint(tui.Line, "│") + right[i]
		}
		lines = append(lines, body[i])
	}
	return strings.Join(append(lines, rule, v.modes(s, width), v.keys(s, width)), "\n")
}

// spread puts left at the left edge and right at the right one.
func spread(left, right string, width int) string {
	gap := width - ansi.StringWidth(left) - ansi.StringWidth(right)
	if gap < 1 {
		return render.Fit(left+" "+right, width)
	}
	return left + strings.Repeat(" ", gap) + right
}

// header is the repo, base's CI, the numbered views with the needs-you
// count, and the engine's heartbeat.
func (v *Screen) header(s *tui.State, width int) string {
	th, wide, n := v.cfg.Theme, width >= Wide, len(v.d.cards)
	left, main := " "+th.Paint(tui.Working, "saddle", tui.Bold)+"  ", th.Paint(tui.Dim, v.cfg.Base)
	if ci, ok := map[string]struct {
		mark, word string
		tone       tui.Tone
	}{"green": {" ✓", " green", tui.Merged}, "red": {" ✕", " red", tui.Needs}, "pending": {" …", " running", tui.PROpen}}[s.Snap.Settings[BaseChecks].Value]; ok {
		main += th.Paint(ci.tone, ci.mark+word(wide, ci.word))
	}
	if wide {
		left += th.Paint(tui.Dim, v.cfg.Repo+word(v.cfg.Repo != "", " · ")) + main + "  "
	}
	labels := []string{"1 board", "2 detail", "3 needs you", "4 chat"}
	if n > 0 {
		labels[2] = fmt.Sprintf("3 %s▲ %d", word(wide, "needs you "), n)
	}
	if v.tabs = [4][2]int{}; wide {
		labels = labels[:3]
	}
	for i, label := range labels {
		tone, how := tui.Dim, tui.How(0)
		if i == viewNeeds && n > 0 {
			tone, how = tui.Needs, tui.Bold
		}
		if i == v.view && !v.help {
			how = tui.Bold | tui.On
			if tone == tui.Dim {
				tone = tui.Text
			}
		}
		from := ansi.StringWidth(left)
		left += th.Paint(tone, " "+label+" ", how)
		v.tabs[i] = [2]int{from, ansi.StringWidth(left)}
	}
	beat, mark, tone := " not running", "○", tui.Needs
	if since := s.Now - v.d.tick; v.d.tick > 0 && since < 2*v.cfg.Beat.Milliseconds()+10_000 {
		beat, mark, tone = " tick "+age(since)+" ago", "●", tui.Merged
	} else if v.d.tick > 0 {
		beat = " stopped " + age(since) + " ago"
	}
	right := th.Paint(tui.Dim, "engine ") + th.Paint(tone, mark) + th.Paint(tui.Dim, word(wide, beat)) + " "
	if !wide {
		right = main + th.Paint(tui.Dim, " · ") + right
	}
	return spread(left, right, width)
}

// modes is the modes strip: each mode with its key, the slots, and what
// each provider has used of its quota period.
func (v *Screen) modes(s *tui.State, width int) string {
	th, wide, left := v.cfg.Theme, width >= Wide, ""
	for _, key := range []string{"a", "i", "g", "p"} {
		on := s.Snap.Settings[modes[key]].Value == "on"
		if !wide && key == "p" && !on {
			continue // a narrow strip names pause only when it is on
		}
		left += " " + th.Paint(tui.Dim, word(wide, key+" ")) + modes[key] + " "
		if on {
			left += th.Paint(tui.Merged, "on", tui.Bold) + " "
		} else {
			left += th.Paint(tui.Dim, "off") + " "
		}
	}
	left += fmt.Sprintf(" %sslots %d/%d", th.Paint(tui.Dim, word(wide, "- + ")), v.d.slots[0], v.d.slots[1])
	// The bars go first when the strip is too narrow for them, and under
	// Wide only the provider that has used the most is named.
	right, shown := "", v.d.usage
	if !wide && len(shown) > 1 {
		shown = shown[:1]
	}
	for _, bars := range []bool{true, false} {
		right = ""
		for _, u := range shown {
			right += "  " + u.name + " "
			if n := min(int(u.share*10+0.5), 10); bars && u.budget {
				right += th.Paint(tui.Working, strings.Repeat("█", n)) + th.Paint(tui.Line, strings.Repeat(th.Empty, 10-n)) + " "
			}
			right += map[bool]string{true: fmt.Sprintf("%d%%", int(u.share*100+0.5)), false: fmt.Sprintf("$%.2f", u.cost)}[u.budget]
		}
		if wide && ansi.StringWidth(left)+ansi.StringWidth(right) < width {
			break
		}
	}
	return spread(left, right+" ", width)
}

// keys is the last line: the open box, the last write's result, or the
// keys that do something in this view, as many as fit.
func (v *Screen) keys(s *tui.State, width int) string {
	th := v.cfg.Theme
	hints := func(keys ...string) string {
		var parts []string
		for _, k := range keys {
			parts = append(parts, tui.Lookup(k).Hint)
		}
		for len(parts) > 2 && ansi.StringWidth(strings.Join(parts, " · ")) > width-2 {
			parts = slices.Delete(parts, len(parts)-2, len(parts)-1) // the last always shows
		}
		return strings.Join(parts, " · ")
	}
	var line string
	switch {
	case v.box == boxMessage || (v.box == boxAnswer && v.view != viewNeeds):
		return render.Fit(" "+v.label+" "+v.typed(width-len(v.label)-30)+th.Paint(tui.Dim, "  enter send · esc cancel"), width)
	case s.Status != "":
		return render.Fit(" "+s.Status, width)
	case v.box != boxNone:
		line = "enter send · " + hints("esc", "ctrl+c")
	case v.help:
		line = "any key closes the help"
	case v.view == viewNeeds:
		line = hints("j", "1-9", "e", "o", "r", "esc", "?")
	case v.view == viewDetail:
		line = hints("j", "enter", "m", "M", "o", "[", "G", "?")
	case width < Wide:
		line = hints("j", "enter", "m", "4", "?")
	default:
		line = hints("j", "enter", "m", "r", "h", "x", "tab", "?", "ctrl+c")
	}
	return th.Paint(tui.Dim, render.Fit(" "+line, width))
}
