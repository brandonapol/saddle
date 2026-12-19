package configedit

import (
	"errors"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/brandonapol/saddle/internal/config"
	"github.com/brandonapol/saddle/internal/tui"
)

func press(m *Model, keys ...string) tea.Cmd {
	var cmd tea.Cmd
	for _, k := range keys {
		var msg tea.KeyPressMsg
		switch k {
		case "enter":
			msg = tea.KeyPressMsg{Code: tea.KeyEnter}
		case "esc":
			msg = tea.KeyPressMsg{Code: tea.KeyEscape}
		case "left":
			msg = tea.KeyPressMsg{Code: tea.KeyLeft}
		case "ctrl+u":
			msg = tea.KeyPressMsg{Code: 'u', Mod: tea.ModCtrl}
		default:
			msg = tea.KeyPressMsg{Code: []rune(k)[0], Text: k}
		}
		_, cmd = m.Update(msg)
	}
	return cmd
}

// to selects key, as j would.
func to(t *testing.T, m *Model, key string) {
	t.Helper()
	i := slices.IndexFunc(m.fields, func(f config.Field) bool { return f.Key == key })
	if i < 0 {
		t.Fatalf("no field %s", key)
	}
	m.move(i - m.sel)
}

func TestChooseTheOrchestratorsProvider(t *testing.T) {
	m := New(config.Template(), nil, tui.Plain())
	to(t, m, "orchestrator.provider")
	press(m, "enter")
	if !strings.Contains(m.Text, "\nprovider = \"antigravity\"") {
		t.Fatalf("enter did not choose the first provider:\n%s", m.Text)
	}
	press(m, "l", "l")
	if !strings.Contains(m.Text, "\nprovider = \"codex\"") {
		t.Errorf("→ twice did not reach codex")
	}
	press(m, "left")
	if !strings.Contains(m.Text, "\nprovider = \"claude\"") {
		t.Errorf("← did not go back to claude")
	}
	if v := ansi.Strip(m.View().Content); !strings.Contains(v, "unsaved") || !strings.Contains(v, "* orchestrator.provider") {
		t.Errorf("the view does not mark the edit:\n%s", v)
	}
	press(m, "u")
	if m.Text != config.Template() {
		t.Errorf("u did not put the example back")
	}
}

func TestTypeAValueAndARefusedOne(t *testing.T) {
	m := New(config.Template(), nil, tui.Plain())
	to(t, m, "limits.workers")
	press(m, "enter", "ctrl+u", "x", "enter")
	if !m.editing || m.err == "" || m.Text != m.Base {
		t.Fatalf("a bad value was taken: editing %v, err %q", m.editing, m.err)
	}
	press(m, "ctrl+u", "8", "enter")
	if m.editing || !strings.Contains(m.Text, "\nworkers = 8 ") {
		t.Fatalf("8 was not set: editing %v, err %q", m.editing, m.err)
	}
	to(t, m, "repo.check")
	press(m, "enter", "m", "a", "k", "e", "esc")
	if strings.Contains(m.Text, "\ncheck = ") {
		t.Errorf("esc kept the typed value")
	}
}

func TestSaveAndQuit(t *testing.T) {
	var saved []string
	fail := errors.New("disk full")
	save := func(old, text string) error {
		saved = append(saved, old, text)
		return fail
	}
	m := New(config.Template(), save, tui.Plain())
	if cmd := press(m, "s"); cmd != nil || m.note != "nothing to save" {
		t.Errorf("saved with no edits")
	}
	to(t, m, "forge.cli")
	press(m, "l")
	if cmd := press(m, "q"); cmd != nil || !m.leaving {
		t.Fatal("q with unsaved edits quit at once")
	}
	m.Update(press(m, "s")())
	if m.err != "disk full" || m.Base == m.Text {
		t.Errorf("a failed save: err %q", m.err)
	}
	fail = nil
	m.Update(press(m, "s")())
	if m.Base != m.Text || saved[len(saved)-2] != config.Template() || saved[len(saved)-1] != m.Text {
		t.Errorf("save wrote %q", saved)
	}
	if v := ansi.Strip(m.View().Content); strings.Contains(v, "* ") || !strings.Contains(v, "saved") {
		t.Errorf("after a save the view still marks edits:\n%s", v)
	}
	if cmd := press(m, "q"); cmd == nil {
		t.Error("q with nothing unsaved did not quit")
	}
}
