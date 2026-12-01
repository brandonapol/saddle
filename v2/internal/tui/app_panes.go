package tui

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/brandonapol/saddle/v2/internal/tui/render"
)

// The two panes below are enough to prove the structure. The real screens
// are other Panes (#984).

var selected = lipgloss.NewStyle().Reverse(true)

// TaskPane lists every task, live ones first. m opens an input box that
// sends the selected task a message.
type TaskPane struct {
	List   render.List
	typing bool
	draft  string
}

// Title names the pane.
func (p *TaskPane) Title(*State) string { return "tasks" }

// Update moves the selection, or edits the input box while it is open.
func (p *TaskPane) Update(s *State, msg tea.Msg) (bool, []Action) {
	switch msg := msg.(type) {
	case tea.MouseClickMsg:
		s.Select(p.List.Top() + msg.Y)
	case tea.MouseWheelMsg:
		if msg.Button == tea.MouseWheelUp {
			s.Select(s.Selected - 1)
		} else {
			s.Select(s.Selected + 1)
		}
	case tea.KeyPressMsg:
		if p.typing {
			return true, p.edit(s, msg)
		}
		switch msg.String() {
		case "up", "k":
			s.Select(s.Selected - 1)
		case "down", "j":
			s.Select(s.Selected + 1)
		case "m":
			_, p.typing = s.Task()
		default:
			return false, nil
		}
	default:
		return false, nil
	}
	return true, nil
}

func (p *TaskPane) edit(s *State, key tea.KeyPressMsg) []Action {
	switch key.String() {
	case "esc":
		p.typing, p.draft = false, ""
	case "enter":
		t, ok := s.Task()
		text := strings.TrimSpace(p.draft)
		p.typing, p.draft = false, ""
		if ok && text != "" {
			return []Action{{Do: Message, Task: t.ID, Text: text}}
		}
	case "backspace":
		if r := []rune(p.draft); len(r) > 0 {
			p.draft = string(r[:len(r)-1])
		}
	default:
		p.draft += key.Text
	}
	return nil
}

// Render draws the rows on screen, and the input box when it is open.
func (p *TaskPane) Render(s *State, width, height int) string {
	if s.Seq == 0 {
		return render.Fit("reading the database…", width)
	}
	if len(s.Tasks) == 0 {
		return render.Fit("no tasks yet", width)
	}
	if p.typing {
		height--
	}
	out := p.List.View(s.Rows, s.Selected, width, height, func(i, width int, sel bool) string {
		t := s.Tasks[i]
		line := render.Fit(fmt.Sprintf("%-5s %-8s %-12s %s", t.Name(), t.State, t.Reason, t.Title), width)
		if sel {
			line = selected.Render(line)
		}
		return line
	})
	if t, ok := s.Task(); ok && p.typing {
		out += "\n" + render.Fit(fmt.Sprintf("message %s> %s█", t.Name(), p.draft), width)
	}
	return out
}

// LogPane shows the tail of the selected task's log.
type LogPane struct{}

// Title names the pane and the task whose log it shows.
func (LogPane) Title(s *State) string {
	if t, ok := s.Task(); ok {
		return "log " + t.Name()
	}
	return "log"
}

// Update scrolls.
func (LogPane) Update(s *State, msg tea.Msg) (bool, []Action) {
	by := 0
	switch msg := msg.(type) {
	case tea.MouseWheelMsg:
		if by = -3; msg.Button == tea.MouseWheelUp {
			by = 3
		}
	case tea.KeyPressMsg:
		switch msg.String() {
		case "up", "k":
			by = 1
		case "down", "j":
			by = -1
		case "pgup":
			by = 20
		case "pgdown":
			by = -20
		case "end", "G":
			by = -render.LogCap
		}
	}
	s.Log.Scroll(by)
	return by != 0, nil
}

// Render draws the lines on screen, each cut to the pane's width.
func (LogPane) Render(s *State, width, height int) string {
	return s.Log.View(width, height, render.Fit)
}
