package tui

import (
	"image/color"

	"charm.land/lipgloss/v2"
)

// Tone is what a piece of text is, which the theme turns into a colour.
type Tone int

// The tones. Each state also has a glyph and a word, so nothing depends on
// colour alone.
const (
	Text    Tone = iota // what is read
	Dim                 // labels, ages, hints
	Line                // rules and borders
	Working             // amber: a turn is running; also the keys
	PROpen              // blue: published
	Merged              // green: merged, passing, on
	Needs               // coral: it waits on the owner
	tones
)

// Palette is the colours of a theme, as hex.
type Palette struct{ Ground, Text, Dim, Line, Selection, Working, PROpen, Merged, Needs string }

// The palettes. Dark is the design canvas's.
var (
	Dark  = Palette{"#111417", "#d4d8de", "#8f98a3", "#2a3038", "#1f2630", "#e3b05a", "#79b8f5", "#86cf8f", "#f28b74"}
	Light = Palette{"#f7f5f0", "#23272e", "#667080", "#cfd4db", "#e3e8ee", "#8f5b00", "#1f6fbf", "#2c7a39", "#bf4128"}
)

// Theme is every colour the TUI draws with: swap the value to restyle it.
// It paints its own ground, so it reads the same on a dark terminal and a
// light one.
type Theme struct {
	Ground, Fore color.Color // nil leaves the terminal's own
	Empty        string      // one cell of the unused part of a usage bar
	styles       [tones][4]lipgloss.Style
}

// NewTheme makes a theme from a palette.
func NewTheme(p Palette) *Theme {
	t := &Theme{Ground: lipgloss.Color(p.Ground), Fore: lipgloss.Color(p.Text), Empty: "█"}
	for tone, hex := range []string{p.Text, p.Dim, p.Line, p.Working, p.PROpen, p.Merged, p.Needs} {
		st := lipgloss.NewStyle().Foreground(lipgloss.Color(hex))
		sel := st.Background(lipgloss.Color(p.Selection))
		t.styles[tone] = [4]lipgloss.Style{st, st.Bold(true), sel, sel.Bold(true)}
	}
	return t
}

// Plain is the theme with no colour at all, for NO_COLOR: the selection is
// reversed and what colour would stress is bold.
func Plain() *Theme {
	t := &Theme{Empty: "░"}
	st := lipgloss.NewStyle()
	for tone := range t.styles {
		t.styles[tone] = [4]lipgloss.Style{st, st.Bold(true), st.Reverse(true), st.Reverse(true).Bold(true)}
	}
	return t
}

// How changes the way a tone is painted.
type How int

// Bold is heavier; On is on the selection's ground.
const (
	Bold How = 1
	On   How = 2
)

// Paint colours s.
func (t *Theme) Paint(tone Tone, s string, how ...How) string {
	i := 0
	for _, h := range how {
		i |= int(h)
	}
	return t.styles[tone][i].Render(s)
}
