package tui

import (
	"fmt"
	"slices"
	"strings"
)

// Binding is one line of the key map: the keys that ask for one thing (as
// tea.KeyPressMsg.String gives them; the first names the command), how the
// key line puts it, and what the help overlay says of it.
type Binding struct {
	Keys       []string
	Hint, Help string
}

// Keys is the key map. The views look every key up here and the help
// overlay is drawn from it, so the two cannot drift.
var Keys = []Binding{
	{[]string{"j", "down"}, "j k select", "next task or card"},
	{[]string{"k", "up"}, "", "the one before"},
	{[]string{"1"}, "1 board", "the board"},
	{[]string{"2"}, "2 detail", "the selected task's detail"},
	{[]string{"3"}, "3 needs you", "what needs you"},
	{[]string{"4"}, "4 chat", "chat with the orchestrator"},
	{[]string{"tab"}, "tab chat", "to the chat, or next view"},
	{[]string{"enter"}, "enter attach", "attach to the task's agent"},
	{[]string{"m"}, "m message", "message the task"},
	{[]string{"M"}, "M interrupt and message", "interrupt it and message"},
	{[]string{"r"}, "r retry", "retry a blocked task"},
	{[]string{"h"}, "h hold", "hold the task, or release"},
	{[]string{"x"}, "x kill", "kill the task, after y"},
	{[]string{"o"}, "o open PR", "open its PR in the browser"},
	{[]string{"space"}, "space expand", "show or hide ended tasks"},
	{[]string{"1-9"}, "1 2 pick an option", "pick an option to answer"},
	{[]string{"e"}, "e type an answer", "type an answer"},
	{[]string{"["}, "[ ] previous / next turn", "log: the turn before"},
	{[]string{"]"}, "", "log: the turn after"},
	{[]string{"G", "end"}, "G follow", "log: follow the tail"},
	{[]string{"pgup"}, "", "scroll back"},
	{[]string{"pgdown"}, "", "scroll on"},
	{[]string{"a"}, "a autopilot", "autopilot on or off"},
	{[]string{"i"}, "i infinite", "infinite on or off"},
	{[]string{"g"}, "g automerge", "automerge on or off"},
	{[]string{"p"}, "p pause", "pause on or off"},
	{[]string{"-"}, "- + slots", "one slot fewer"},
	{[]string{"+", "="}, "", "one slot more"},
	{[]string{"?"}, "? help", "this help"},
	{[]string{"esc"}, "esc back", "close, or back to the board"},
	{[]string{"ctrl+c", "q"}, "ctrl+c quit, work continues", "quit; work continues"},
}

// Lookup is the binding a key belongs to. Its first key names the command:
// Lookup("down").Keys[0] is "j". A key that is not bound names "".
func Lookup(key string) Binding {
	i := slices.IndexFunc(Keys, func(b Binding) bool { return slices.Contains(b.Keys, key) })
	if i < 0 {
		return Binding{Keys: []string{""}}
	}
	return Keys[i]
}

// Help is the help overlay: one line per binding.
func Help() []string {
	lines := make([]string, len(Keys))
	for i, b := range Keys {
		lines[i] = fmt.Sprintf("%-10s %s", strings.Join(b.Keys, "  "), b.Help)
	}
	return lines
}
