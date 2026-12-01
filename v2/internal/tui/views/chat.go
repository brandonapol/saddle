package views

import (
	"cmp"
	"slices"
	"strings"

	"github.com/brandonapol/saddle/v2/internal/store"
	"github.com/brandonapol/saddle/v2/internal/tui"
	"github.com/brandonapol/saddle/v2/internal/tui/render"
)

// Who said an entry of the chat. An event is a tool the orchestrator
// called, or a message to it from saddle or a task.
const (
	byOwner = iota
	byOrchestrator
	byEvent
)

type entry struct {
	id, ts int64
	who    int
	text   string
	log    bool // from the orchestrator's log, not its inbox
}

// chat is the orchestrator's conversation: what was sent to it, which is
// its inbox in the snapshot, and what it said and did, which is its log.
// The two are merged by time.
type chat struct {
	entries []entry
	seen    int64 // the newest inbox row taken
	ids     int64
	back    int // rows scrolled back from the newest
	memo    render.Memo
}

func (c *chat) add(who int, ts int64, text string, log bool) {
	c.ids++
	c.entries = append(c.entries, entry{c.ids, ts, who, text, log})
	if n := len(c.entries); n > 1 && c.entries[n-2].ts > ts {
		slices.SortStableFunc(c.entries, func(a, b entry) int { return cmp.Compare(a.ts, b.ts) })
	}
	if len(c.entries) > 400 {
		c.entries = slices.Delete(c.entries, 0, 100)
	}
}

// log takes lines of the orchestrator's log.
func (c *chat) log(msg tui.LogMsg, orchestrator int64) {
	if orchestrator == 0 || msg.Task != orchestrator {
		return
	}
	if msg.Reset {
		c.entries = slices.DeleteFunc(c.entries, func(e entry) bool { return e.log })
	}
	for _, line := range msg.Lines {
		switch kind, ts, a, b := fields(line); kind {
		case "text":
			// Lines of one thing said are one entry, drawn again as it grows.
			if n := len(c.entries); n > 0 && c.entries[n-1].who == byOrchestrator && c.entries[n-1].ts == ts {
				a = c.entries[n-1].text + "\n" + a
				c.entries = c.entries[:n-1]
			}
			c.add(byOrchestrator, ts, a, true)
		case "tool", "err":
			c.add(byEvent, ts, strings.TrimSpace(word(kind == "err", "✕ ")+a+" "+b), true)
		}
	}
}

// said takes the orchestrator's inbox, newest first, as a snapshot has it.
func (c *chat) said(inbox []store.Message) {
	for _, m := range slices.Backward(inbox) {
		if m.ID <= c.seen {
			continue
		}
		first, _, _ := strings.Cut(m.Body, "\n")
		switch c.seen = m.ID; m.Sender {
		case "owner":
			c.add(byOwner, m.Created, m.Body, false)
		case "saddle", "engine":
			c.add(byEvent, m.Created, first, false)
		default:
			c.add(byEvent, m.Created, m.Sender+": "+first, false)
		}
	}
}

// last is the last line the orchestrator said, for under a narrow board.
func (c *chat) last() string {
	for _, e := range slices.Backward(c.entries) {
		if e.who == byOrchestrator {
			return e.text[strings.LastIndexByte(e.text, '\n')+1:]
		}
	}
	return ""
}

// lines draws the conversation above its input box. Each entry is wrapped
// once per width and kept.
func (c *chat) lines(v *Screen, width, height int) []string {
	th, room := v.cfg.Theme, height-4
	var blocks [][]string
	for i, n := len(c.entries)-1, 0; i >= 0 && n < room+c.back; i-- {
		e := c.entries[i]
		block := strings.Split(c.memo.Get(e.id, width, func() string {
			if e.who == byEvent {
				return th.Paint(tui.Dim, render.Fit(" ── "+e.text, width))
			}
			name, tone := " you", tui.PROpen
			if e.who == byOrchestrator {
				name, tone = " orchestrator", tui.Working
			}
			return th.Paint(tone, render.Fit(name, width), tui.Bold) + "\n" + strings.Join(wrap(e.text, width, " "), "\n")
		}), "\n")
		if e.who != byEvent || i == len(c.entries)-1 || c.entries[i+1].who != byEvent {
			block = append(block, strings.Repeat(" ", width)) // a gap, but not between events
		}
		blocks, n = append(blocks, block), n+len(block)
	}
	var rows []string
	for _, b := range slices.Backward(blocks) {
		rows = append(rows, b...)
	}
	c.back = max(0, min(c.back, len(rows)-room))
	rows = rows[max(len(rows)-c.back-room, 0):max(len(rows)-c.back, 0)]
	if len(c.entries) == 0 {
		rows = []string{th.Paint(tui.Dim, render.Fit(map[bool]string{true: " There is no orchestrator task yet.",
			false: " Nothing said yet. Tell the orchestrator what you want done."}[v.d.orch.ID == 0], width))}
	}
	out := []string{th.Paint(tui.Dim, render.Fit(" "+join("ORCHESTRATOR", agent(v.d.orch)), width))}
	for range room - len(rows) {
		out = append(out, strings.Repeat(" ", width))
	}
	tone, typed := tui.Line, th.Paint(tui.Dim, "› tab to talk to the orchestrator")
	if v.box == boxChat {
		tone, typed = tui.Working, v.typed(width-6)
	}
	return append(append(out, rows...), box(th, []string{typed}, width, tone, false)...)
}
