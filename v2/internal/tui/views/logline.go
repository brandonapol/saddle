package views

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/brandonapol/saddle/v2/internal/tui"
	"github.com/brandonapol/saddle/v2/internal/tui/render"
)

// sep joins the parts of a readable log line: its kind, its time in Unix
// milliseconds and up to two texts. The kinds are text (a line the agent
// said), tool (its name, then its summary), rule (a turn started or ended),
// err and note.
const (
	sep         = "\x1f"
	turnStarted = "turn started"
)

// Readable returns a tui.Config.Readable that shows times in zone. The
// reader goroutine calls it on each line of an attempt's JSONL, so the
// update loop parses no JSON and a line with nothing to show never reaches
// it.
func Readable(zone *time.Location) func(raw string) []string {
	return func(raw string) (out []string) {
		// The part of turn.Line that is shown. It is declared again here
		// because the TUI may not import the drivers.
		var l struct {
			TS                    int64
			Events                []struct{ Kind, Text, Tool string }
			Start                 *struct{}
			Outcome, Detail, Note string
		}
		if json.Unmarshal([]byte(raw), &l) != nil {
			return []string{"note" + sep + "0" + sep + raw}
		}
		add := func(kind string, texts ...string) {
			out = append(out, kind+sep+strconv.FormatInt(l.TS, 10)+sep+strings.Join(texts, sep))
		}
		if l.Start != nil {
			add("rule", turnStarted+" · "+time.UnixMilli(l.TS).In(zone).Format("15:04"))
		}
		for _, e := range l.Events {
			switch first, _, _ := strings.Cut(strings.TrimSpace(e.Text), "\n"); e.Kind {
			case "text":
				for _, line := range strings.Split(strings.TrimSpace(e.Text), "\n") {
					add("text", line)
				}
			case "tool":
				add("tool", e.Tool, first)
			case "error":
				add("err", first)
			}
		}
		if l.Outcome != "" {
			add("rule", strings.TrimSuffix("turn ended · "+l.Outcome+" · "+l.Detail, " · "))
		}
		if l.Note != "" {
			add("note", l.Note)
		}
		return out
	}
}

// fields splits a readable line. A line that is not one is a note.
func fields(line string) (kind string, ts int64, a, b string) {
	f := strings.SplitN(line, sep, 4)
	if len(f) < 3 {
		return "note", 0, line, ""
	}
	ts, _ = strconv.ParseInt(f[1], 10, 64)
	return f[0], ts, f[2], strings.Join(f[3:], "")
}

// wrap breaks text into rows of exactly width cells, each after an indent.
func wrap(text string, width int, indent string) []string {
	rows := strings.Split(ansi.Wrap(text, max(width-len(indent), 1), ""), "\n")
	for i, r := range rows {
		rows[i] = render.Fit(indent+r, width)
	}
	return rows
}

// drawLog draws one readable line of a task's log: what the agent said,
// wrapped, and each tool call on one row.
func (v *Screen) drawLog(line string, width int) string {
	th := v.cfg.Theme
	kind, _, a, b := fields(line)
	switch kind {
	case "text":
		return strings.Join(wrap(a, width, " "), "\n")
	case "tool":
		return render.Fit(" "+th.Paint(tui.Working, "▸ "+a)+" "+th.Paint(tui.Dim, b), width)
	case "rule":
		a = " ── " + a + " "
		return th.Paint(tui.Dim, render.Fit(a+strings.Repeat("─", max(width-ansi.StringWidth(a)-1, 0)), width))
	case "err":
		return th.Paint(tui.Needs, render.Fit(" ✕ "+a, width))
	}
	return th.Paint(tui.Dim, render.Fit(" "+a, width))
}
