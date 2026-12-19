// Package configedit is `saddle config`: a screen that lists every key of
// config.toml with its value and help, and edits the text through
// config.Set, so the file keeps its comments and never holds a value that
// does not load. It reads and writes nothing itself: the command hands it
// the text and a Save that writes through store.
package configedit

import (
	"fmt"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/brandonapol/saddle/internal/config"
	"github.com/brandonapol/saddle/internal/tui"
)

// Save writes text over the file that held old. A Cmd calls it, off the
// update loop.
type Save func(old, text string) error

// Model is the editor. Text is the file as edited; Base what the file
// holds.
type Model struct {
	Text, Base string
	save       Save
	theme      *tui.Theme
	fields     []config.Field
	was        map[string]string // each key's value in Base
	sel, top   int
	w, h       int
	editing    bool
	input      []rune
	err, note  string
	leaving    bool // q was pressed with unsaved edits
}

type savedMsg struct {
	text string
	err  error
}

// New makes the editor over text, the file's contents.
func New(text string, save Save, theme *tui.Theme) *Model {
	m := &Model{Text: text, Base: text, save: save, theme: theme, w: 80, h: 24}
	m.load()
	m.was = m.values()
	return m
}

func (m *Model) load() { m.fields = config.Fields(m.Text) }

func (m *Model) values() map[string]string {
	out := map[string]string{}
	for _, f := range m.fields {
		out[f.Key] = f.Value
	}
	return out
}

// Init starts nothing.
func (m *Model) Init() tea.Cmd { return nil }

// Update handles one message.
func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = msg.Width, msg.Height
	case savedMsg:
		if m.err = ""; msg.err != nil {
			m.err = msg.err.Error()
		} else {
			m.Base, m.was, m.note = msg.text, m.values(), "saved: the engine reads it at its next tick"
		}
	case tea.KeyPressMsg:
		if m.editing {
			return m, m.typed(msg)
		}
		return m, m.key(msg.String())
	}
	return m, nil
}

func (m *Model) key(k string) tea.Cmd {
	f := m.fields[m.sel]
	leaving := m.leaving
	m.leaving, m.err, m.note = false, "", ""
	switch k {
	case "q", "ctrl+c", "esc":
		if m.Text == m.Base || leaving {
			return tea.Quit
		}
		m.leaving, m.note = true, "unsaved edits: q again to quit without them, s to save"
	case "j", "down":
		m.move(1)
	case "k", "up":
		m.move(-1)
	case "pgdown", "ctrl+d":
		m.move(m.rows())
	case "pgup", "ctrl+u":
		m.move(-m.rows())
	case "g", "home":
		m.move(-len(m.fields))
	case "G", "end":
		m.move(len(m.fields))
	case "enter", "right", "l", "left", "h", "space":
		if len(f.Choices) == 0 {
			if k == "enter" {
				m.editing, m.input = true, []rune(f.Input())
			}
			return nil
		}
		step := 1
		if k == "left" || k == "h" {
			step = len(f.Choices) - 1
		}
		i := (slices.Index(f.Choices, f.Input()) + step) % len(f.Choices)
		m.apply(config.Set(m.Text, f.Key, f.Choices[max(i, 0)]))
	case "u", "delete":
		m.apply(config.Unset(m.Text, f.Key))
	case "s", "ctrl+s":
		if m.Text == m.Base {
			m.note = "nothing to save"
			return nil
		}
		text, base, save := m.Text, m.Base, m.save
		return func() tea.Msg { return savedMsg{text, save(base, text)} }
	}
	return nil
}

// typed handles a key while a value is being typed.
func (m *Model) typed(msg tea.KeyPressMsg) tea.Cmd {
	switch k := msg.String(); k {
	case "esc", "ctrl+c":
		m.editing, m.err = false, ""
	case "enter":
		if m.apply(config.Set(m.Text, m.fields[m.sel].Key, string(m.input))) {
			m.editing = false
		}
	case "backspace":
		if len(m.input) > 0 {
			m.input = m.input[:len(m.input)-1]
		}
	case "ctrl+u":
		m.input = nil
	default:
		m.input = append(m.input, []rune(msg.Text)...)
	}
	return nil
}

// apply takes the text of an edit, or says why there is none.
func (m *Model) apply(text string, err error) bool {
	if err != nil {
		m.err = err.Error()
		return false
	}
	m.Text, m.err = text, ""
	key := m.fields[m.sel].Key
	m.load()
	if i := slices.IndexFunc(m.fields, func(f config.Field) bool { return f.Key == key }); i >= 0 {
		m.sel = i
	}
	return true
}

func (m *Model) rows() int { return max(m.h-5, 1) }

func (m *Model) move(by int) {
	m.sel = min(max(m.sel+by, 0), len(m.fields)-1)
	m.top = min(max(m.top, m.sel-m.rows()+1), m.sel)
}

// View draws the screen: a title, the keys, the selected key's help, and
// the line of keys to press.
func (m *Model) View() tea.View {
	t := m.theme
	width := 0
	for _, f := range m.fields {
		width = max(width, len(f.Key))
	}
	lines := []string{t.Paint(tui.Text, "saddle config", tui.Bold) + t.Paint(tui.Dim, "  config.toml; edits keep its comments")}
	if m.Text != m.Base {
		lines[0] += t.Paint(tui.Working, "  unsaved")
	}
	for i := m.top; i < len(m.fields) && i < m.top+m.rows(); i++ {
		f := m.fields[i]
		mark, tone, value := "  ", tui.Text, f.Value
		switch {
		case m.editing && i == m.sel:
			value = string(m.input) + "▏"
		case value == "" && f.Default != "":
			value, tone = "default "+f.Default, tui.Dim
		case value == "":
			value, tone = "unset", tui.Dim
		}
		if f.Value != m.was[f.Key] {
			mark = t.Paint(tui.Working, "* ")
		}
		row := fmt.Sprintf("%-*s  ", width, f.Key)
		if i == m.sel {
			lines = append(lines, mark+t.Paint(tui.Working, row, tui.On, tui.Bold)+t.Paint(tone, value, tui.On))
		} else {
			lines = append(lines, mark+t.Paint(tui.Text, row)+t.Paint(tone, value))
		}
	}
	for len(lines) < m.rows()+1 {
		lines = append(lines, "")
	}
	f := m.fields[m.sel]
	help := f.Help
	if len(f.Choices) > 0 {
		help += "  [" + strings.Join(f.Choices, " | ") + "]"
	}
	lines = append(lines, t.Paint(tui.Dim, help))
	switch {
	case m.err != "":
		lines = append(lines, t.Paint(tui.Needs, m.err))
	case m.note != "":
		lines = append(lines, t.Paint(tui.Merged, m.note))
	default:
		lines = append(lines, "")
	}
	keys := "j k move  enter edit  ← → choose  u unset  s save  q quit"
	if m.editing {
		keys = "type the value  enter set  esc cancel  ctrl+u clear"
	}
	lines = append(lines, t.Paint(tui.Working, keys))
	for i, l := range lines {
		lines[i] = ansi.Truncate(l, m.w, "…")
	}
	v := tea.NewView(strings.Join(lines, "\n"))
	v.AltScreen = true
	v.BackgroundColor, v.ForegroundColor = t.Ground, t.Fore
	return v
}
