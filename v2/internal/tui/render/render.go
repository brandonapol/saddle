// Package render holds the TUI's drawing primitives: a list that draws only
// the rows on screen, a log that draws only the lines on screen, and a memo
// for text that is costly to draw. Each draws a thing once and keeps the
// result until what it shows, or the width, changes. Each counts what it
// draws, so tests can hold the TUI to its render budgets by counting, not
// timing. Nothing here reads a file, the database or the clock.
package render

import (
	"strings"

	"github.com/charmbracelet/x/ansi"
)

// Fit clips one line to width cells and pads it with spaces to exactly
// that width. It leaves colour codes whole.
func Fit(s string, width int) string {
	if width <= 0 {
		return ""
	}
	s = strings.ReplaceAll(s, "\t", "    ")
	n, plain := len(s), true // plain ASCII is one cell a byte: nothing to measure
	for i := 0; i < len(s) && plain; i++ {
		plain = s[i] >= ' ' && s[i] <= '~'
	}
	if plain && n > width {
		return s[:width-1] + "…"
	}
	if !plain {
		s = ansi.Truncate(s, width, "…")
		n = ansi.StringWidth(s)
	}
	return s + strings.Repeat(" ", max(width-n, 0))
}

// Memo keeps text that is costly to draw, such as a chat message's
// Markdown: once per id per width. A new width forgets the old one's text.
type Memo struct {
	Renders int // how many times draw ran
	width   int
	text    map[int64]string
}

// Get returns the text for id at width, calling draw only the first time.
func (m *Memo) Get(id int64, width int, draw func() string) string {
	if m.text == nil || width != m.width {
		m.text, m.width = map[int64]string{}, width
	}
	s, ok := m.text[id]
	if !ok {
		s = draw()
		m.text[id] = s
		m.Renders++
	}
	return s
}
