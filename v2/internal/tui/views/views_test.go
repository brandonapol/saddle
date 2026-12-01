package views

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/brandonapol/saddle/v2/internal/core"
	"github.com/brandonapol/saddle/v2/internal/store"
	"github.com/brandonapol/saddle/v2/internal/tui"
)

var update = flag.Bool("update", false, "write the golden frames again")

// at is when the fixture's snapshot was read: 16:45 UTC.
var at = time.Date(2026, 11, 23, 16, 45, 0, 0, time.UTC).UnixMilli()

func ago(minutes int64) int64 { return at - minutes*60_000 }

// canvas is the snapshot the design canvas draws: the orchestrator, ten live
// tasks in four states, five merged and one closed today, and one merged
// yesterday that the board leaves out.
func canvas() store.Snapshot {
	task := func(id int64, title, state, reason string, mins int64, fill func(*store.Task)) store.Task {
		t := store.Task{ID: id, Title: title, State: state, Reason: reason, Since: ago(mins), Created: ago(mins + 60),
			Role: "worker", Ticket: fmt.Sprint(944 + id), Difficulty: "standard"}
		if fill != nil {
			fill(&t)
		}
		return t
	}
	by := func(provider, model string, pr int64) func(*store.Task) {
		return func(t *store.Task) { t.Provider, t.Model, t.PR = provider, model, pr }
	}
	check := func(states ...string) (out []store.Check) {
		for i, s := range states {
			out = append(out, store.Check{Name: []string{"lint", "test", "build", "race", "docs", "size"}[i], State: s})
		}
		return out
	}
	snap := store.Snapshot{At: at, Settings: map[string]store.Setting{}}
	snap.Live = []store.Task{
		task(1, "orchestrator", "ready", "wake", 2, func(t *store.Task) { t.Role, t.Provider, t.Model = core.Orchestrator, "claude", "sonnet" }),
		task(11, "scaffold the v2 module", "pr_open", "checks", 6, by("claude", "opus", 998)),
		task(12, "driver contract and fake driver", "pr_open", "queue", 1, by("claude", "opus", 999)),
		task(13, "forge: GitHub over gh", "pr_open", "review", 41, by("codex", "sol", 1001)),
		task(14, "store: schema and change feed", "working", "new", 12, func(t *store.Task) {
			t.Provider, t.Model, t.Branch, t.Touches = "claude", "opus", "saddle/t14-store", []string{"v2/internal/store/**"}
		}),
		task(15, "claude driver", "working", "ci", 3, func(t *store.Task) {
			t.Provider, t.Model, t.PR, t.FixAttempts = "codex", "sol", 1002, 1
			t.Why = "codex: first in the standard list with quota, 1 turn running"
			t.Branch, t.Touches = "saddle/t15-claude-driver", []string{"v2/internal/driver/claude/**"}
		}),
		task(16, "codex driver", "blocked", "question", 9, by("claude", "sonnet", 0)),
		task(17, "worktrees and branches", "working", "conflict", 1, by("grok", "", 1004)),
		task(18, "repo rules and PR validation", "ready", "after:t13", 41, func(t *store.Task) { t.Difficulty, t.After = "hard", []int64{13} }),
		task(19, "engine: observe, plan, apply", "ready", "overlap:t14", 12, func(t *store.Task) { t.Difficulty = "hard" }),
		task(20, "usage from the streams", "ready", "slot", 2, func(t *store.Task) { t.Difficulty = "mechanical" }),
	}
	for id := int64(2); id <= 6; id++ {
		snap.Ended = append(snap.Ended, task(id, fmt.Sprintf("merged work %d", id), "merged", "", 60*id, by("claude", "opus", 980+id)))
	}
	snap.Ended = append(snap.Ended, task(7, "an idea that was dropped", "closed", "killed", 200, nil),
		task(8, "merged yesterday", "merged", "", 60*30, nil))
	snap.PRs = []store.PR{
		{Task: 11, Number: 998, Checks: check("pass", "pass", "pending", "pending", "pending", "pending")},
		{Task: 12, Number: 999, Checks: check("pass", "pass", "pass")},
		{Task: 13, Number: 1001, Review: "required", Checks: check("pass", "pass", "pass")},
		{Task: 15, Number: 1002, Checks: check("fail", "pass", "pass")},
	}
	snap.Turns = []store.Turns{{Task: 14, Count: 1, Tokens: 48_200}, {Task: 15, Count: 3, Tokens: 212_000}}
	snap.Questions = []store.Question{{ID: 7, Task: 16, Asked: ago(9), Options: []string{"Yes, per-attempt CODEX_HOME", "No, pass it with -c flags only"},
		Body: "codex exec reads MCP servers only from its config file. To give each turn its own saddle MCP entry without touching your ~/.codex, I can point CODEX_HOME at a per-attempt directory that copies your auth. Is that acceptable?"}}
	for k, v := range map[string]string{"autopilot": "on", "automerge": "on", "infinite": "off", BaseChecks: "green",
		"engine.heartbeat": fmt.Sprintf(`{"at":%d}`, at-2000)} {
		snap.Settings[k] = store.Setting{Key: k, Value: v}
	}
	snap.Providers = []store.Provider{{Name: "claude", Available: true}, {Name: "codex", Available: true}, {Name: "grok", Available: true}}
	snap.Retries = []store.Retry{{Key: "push t17", Attempts: 2, NextAt: at + 40_000, LastError: "remote rejected, lease stale"}}
	snap.Usage = []core.Usage{{Minute: at/60_000 - 10, Provider: "claude", Cost: 6.2}, {Minute: at/60_000 - 20, Provider: "codex", Cost: 1.8},
		{Minute: at/60_000 - 5, Provider: "grok", Cost: 0.9}}
	snap.Chat = []store.Message{ // newest first
		{ID: 3, To: 1, Sender: "saddle", Created: ago(4), Body: "t15 #1002 red: lint. Sent back to t15, attempt 1 of 2"},
		{ID: 2, To: 1, Sender: "saddle", Created: ago(8), Body: "t12 published #999 · checks green · auto-merge requested"},
		{ID: 1, To: 1, Sender: "owner", Created: ago(30), Body: "Work through the v2 tickets in order. Keep four slots full."},
	}
	return snap
}

// The logs, as the turn wrapper writes them.
var (
	orchestratorLog = []string{
		fmt.Sprintf(`{"ts":%d,"raw":"x","events":[{"kind":"text","text":"Started t14, t15 and t17. t19 waits because it touches the store package t14 is writing. t18 waits for the forge PR to merge."}]}`, ago(29)),
		fmt.Sprintf(`{"ts":%d,"raw":"x","events":[{"kind":"usage","in":10,"out":20}]}`, ago(29)),
		fmt.Sprintf(`{"ts":%d,"raw":"x","events":[{"kind":"text","text":"Two things need you. t16 asks whether the codex driver may write a per-attempt CODEX_HOME.\nAnd #1001 needs a review, since branch protection requires one."}]}`, ago(2)),
	}
	workerLog = []string{
		fmt.Sprintf(`{"ts":%d,"outcome":"ok","detail":"finish(done)"}`, ago(20)),
		fmt.Sprintf(`{"ts":%d,"start":{"pid":10,"cli":11,"sid":10,"argv":["codex","exec"]}}`, ago(3)),
		fmt.Sprintf(`{"ts":%d,"raw":"x","events":[{"kind":"session","session":"01J9f3"}]}`, ago(3)),
		fmt.Sprintf(`{"ts":%d,"raw":"x","events":[{"kind":"text","text":"The lint job flags parseResult. It was replaced by parseEnd in the last commit and I left the old function behind. Removing it."}]}`, ago(3)),
		fmt.Sprintf(`{"ts":%d,"raw":"x","events":[{"kind":"tool","tool":"read","text":"v2/internal/driver/claude/parse.go"},{"kind":"tool","tool":"edit","text":"v2/internal/driver/claude/parse.go  -14"}]}`, ago(2)),
		fmt.Sprintf(`{"ts":%d,"raw":"x","events":[{"kind":"tool","tool":"run","text":"make -C v2 check\nok 38s"}]}`, ago(2)),
		fmt.Sprintf(`{"ts":%d,"raw":"x","stderr":true}`, ago(2)),
		fmt.Sprintf(`{"ts":%d,"raw":"x","events":[{"kind":"text","text":"Lint passes locally. Finishing."}]}`, ago(1)),
		fmt.Sprintf(`{"ts":%d,"raw":"x","events":[{"kind":"tool","tool":"finish","text":"done · Remove the unused parser the lint job flagged"}]}`, ago(1)),
	}
)

func testConfig(th *tui.Theme) Config {
	quota := core.Quota{Budget: 10}
	return Config{Theme: th, Repo: "brandonapol/saddle", Base: "main", Slots: 4,
		Quotas: map[string]core.Quota{"claude": quota, "codex": quota, "grok": quota},
		Budget: "no new turn starts at 85% of any provider's quota period, or at 23:00"}
}

func key(s string) tea.KeyPressMsg {
	codes := map[string]rune{"down": tea.KeyDown, "up": tea.KeyUp, "tab": tea.KeyTab, "enter": tea.KeyEnter, "esc": tea.KeyEscape,
		"backspace": tea.KeyBackspace, "space": tea.KeySpace, "pgup": tea.KeyPgUp, "pgdown": tea.KeyPgDown, "end": tea.KeyEnd}
	if c, ok := codes[s]; ok {
		return tea.KeyPressMsg{Code: c}
	}
	if s == "ctrl+c" {
		return tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}
	}
	return tea.KeyPressMsg{Code: []rune(s)[0], Text: s}
}

// app is the real update loop over the real views, holding the canvas's
// snapshot and logs, with keys typed.
func app(t testing.TB, th *tui.Theme, width, height int, keys ...string) (*tui.Model, *Screen) {
	t.Helper()
	scr := New(testConfig(th))
	m := tui.New(tui.Config{Screen: scr, Theme: th})
	readable := Readable(time.UTC)
	lines := func(raw []string) (out []string) {
		for _, l := range raw {
			out = append(out, readable(l)...)
		}
		return out
	}
	m.Update(tea.WindowSizeMsg{Width: width, Height: height})
	m.Update(tui.NewSnapshotMsg(canvas()))
	m.Update(tui.LogMsg{Task: 1, Lines: lines(orchestratorLog)})
	for _, k := range keys {
		m.Update(key(k))
	}
	if sel, _ := m.S.Task(); sel.ID == 15 {
		m.Update(tui.LogMsg{Task: 15, Lines: lines(workerLog)})
	}
	return m, scr
}

var sizes = [][2]int{{80, 30}, {120, 36}, {200, 50}}

// frames are the golden frames: each view, with the keys that reach it.
var frames = []struct {
	name string
	keys []string
}{
	{"board", nil},
	{"board-expanded", []string{"space"}},
	{"detail", []string{"j", "2"}},
	{"needs", []string{"3", "1"}},
	{"chat", []string{"4", "y", "e", "s"}},
	{"help", []string{"?"}},
}

func TestGoldenFrames(t *testing.T) {
	for _, f := range frames {
		for _, size := range sizes {
			name := fmt.Sprintf("%s-%d.txt", f.name, size[0])
			t.Run(name, func(t *testing.T) {
				m, _ := app(t, tui.NewTheme(tui.Dark), size[0], size[1], f.keys...)
				styled := m.View().Content
				got := ansi.Strip(styled) + "\n"
				for i, line := range strings.Split(styled, "\n") {
					if w := ansi.StringWidth(line); w != size[0] {
						t.Errorf("line %d is %d cells wide; want %d: %q", i+1, w, size[0], ansi.Strip(line))
					}
				}
				if n := strings.Count(got, "\n"); n != size[1] {
					t.Errorf("the frame is %d lines; want %d", n, size[1])
				}
				path := filepath.Join("testdata", name)
				if *update {
					if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
						t.Fatal(err)
					}
				}
				want, err := os.ReadFile(path)
				if err != nil {
					t.Fatalf("%v (run go test ./internal/tui/views -update to write it)", err)
				}
				if got != string(want) {
					t.Errorf("the frame changed; if it should have, run go test ./internal/tui/views -update\n%s", got)
				}
			})
		}
	}
}

var sgr = regexp.MustCompile(`\x1b\[[0-9;:]*m`)

// TestNoColorFrames: with the plain theme a frame holds the same text as
// the coloured one, no colour at all, and a selection that still shows.
func TestNoColorFrames(t *testing.T) {
	for _, f := range frames {
		for _, size := range sizes {
			plain, _ := app(t, tui.Plain(), size[0], size[1], f.keys...)
			dark, _ := app(t, tui.NewTheme(tui.Dark), size[0], size[1], f.keys...)
			got := plain.View()
			if got.BackgroundColor != nil || got.ForegroundColor != nil {
				t.Fatal("the plain theme sets the terminal's colours")
			}
			for _, code := range sgr.FindAllString(got.Content, -1) {
				if code != "\x1b[m" && code != "\x1b[1m" && code != "\x1b[7m" && code != "\x1b[1;7m" {
					t.Fatalf("%s at %d: the plain theme drew %q; want only bold and reverse", f.name, size[0], code)
				}
			}
			if want := strings.ReplaceAll(ansi.Strip(dark.View().Content), "█", ""); strings.NewReplacer("█", "", "░", "").Replace(ansi.Strip(got.Content)) != want {
				t.Errorf("%s at %d: the plain frame's text differs from the coloured one's", f.name, size[0])
			}
			if f.name == "board" && !regexp.MustCompile(`\x1b\[(1;)?7m[^\n]*t14`).MatchString(got.Content) {
				t.Errorf("board at %d: the selected row is not reversed, so without colour nothing shows it", size[0])
			}
		}
	}
	dark, _ := app(t, tui.NewTheme(tui.Dark), 120, 36)
	if v := dark.View(); v.BackgroundColor == nil || !strings.Contains(v.Content, "\x1b[") {
		t.Error("the dark theme should paint its ground and colour its text")
	}
}

func TestEveryKeyIsInTheHelpOverlayAndDoesSomething(t *testing.T) {
	m, _ := app(t, tui.Plain(), 120, 50, "?")
	help := ansi.Strip(m.View().Content)
	if len(tui.Keys) < 25 {
		t.Fatalf("the key map holds %d bindings", len(tui.Keys))
	}
	for _, b := range tui.Keys {
		if !strings.Contains(help, fmt.Sprintf(" %-10s %s", strings.Join(b.Keys, "  "), b.Help)) {
			t.Errorf("the help overlay lacks the line for %q: %s", b.Keys, b.Help)
		}
		if b.Hint != "" && !strings.HasPrefix(b.Hint, strings.TrimSuffix(b.Keys[0], "-9")+" ") {
			t.Errorf("the hint %q does not start with its key %q", b.Hint, b.Keys[0])
		}
		for _, k := range b.Keys {
			if got := tui.Lookup(k).Keys; got[0] != b.Keys[0] {
				t.Errorf("key %q is bound twice: Lookup gives %q, not %q", k, got, b.Keys)
			}
			if k == "1-9" {
				continue // any digit, on a question: TestKeysAskForTheRightWrites
			}
			_, scr := app(t, tui.Plain(), 120, 50, "3")
			used, _ := scr.Update(&tui.State{Log: m.S.Log, Width: 120, Height: 50}, key(k))
			if used == (b.Keys[0] == "ctrl+c") {
				t.Errorf("key %q: used is %t; every key but quit is the screen's", k, used)
			}
		}
	}
}

func TestPhraseCoversEveryReason(t *testing.T) {
	for _, info := range core.States {
		for _, reason := range info.Reasons {
			if strings.HasSuffix(reason, ":") {
				reason += "t3"
			}
			task := store.Task{State: string(info.State), Reason: reason, PR: 7, FixAttempts: 2}
			for _, short := range []bool{false, true} {
				got, _ := Phrase(task, store.PR{}, short)
				raw := strings.ReplaceAll(strings.TrimSuffix(task.State+", "+task.Reason, ", "), "_", " ")
				limit := 29 // the phrase column, less its gap
				if short {
					limit = 24
				}
				if got == "" || (got == raw && reason != "") || strings.Contains(got, "_") || len([]rune(got)) > limit {
					t.Errorf("%s: %s (short %t) reads %q; want a plain phrase that fits its column", info.State, reason, short, got)
				}
			}
		}
	}
	checks := store.PR{Checks: []store.Check{{Name: "a", State: "pass"}, {Name: "b", State: "pending"}, {Name: "c", State: "pending"}}}
	for _, c := range []struct {
		state, reason string
		pr            store.PR
		short         bool
		want          string
		tone          tui.Tone
	}{
		{"working", "new", store.PR{}, false, "first turn", tui.Working},
		{"working", "ci", store.PR{}, false, "fixing red CI on #7", tui.Working},
		{"working", "ci", store.PR{}, true, "fixing red CI #7", tui.Working},
		{"working", "conflict", store.PR{}, false, "fixing conflict on #7", tui.Working},
		{"ready", "after:t13", store.PR{}, false, "after t13 merges", tui.Dim},
		{"ready", "overlap:t14", store.PR{}, false, "touches overlap t14", tui.Dim},
		{"ready", "slot", store.PR{}, false, "waiting for a slot", tui.Dim},
		{"blocked", "question", store.PR{}, false, "▲ question for you", tui.Needs},
		{"blocked", "gave_up", store.PR{}, false, "▲ gave up after 2 fixes", tui.Needs},
		{"pr_open", "checks", checks, false, "checks 2 of 3 running", tui.PROpen},
		{"pr_open", "checks", checks, true, "#7 checks 2 of 3", tui.PROpen},
		{"pr_open", "checks", store.PR{}, false, "checks running", tui.PROpen},
		{"pr_open", "review", store.PR{}, false, "▲ waiting on your review", tui.Needs},
		{"pr_open", "review", store.PR{}, true, "▲ #7 your review", tui.Needs},
		{"pr_open", "queue", store.PR{}, false, "green, auto-merge requested", tui.Merged},
		{"pr_open", "queue", store.PR{}, true, "#7 green, merging", tui.Merged},
		{"merged", "", store.PR{}, false, "merged", tui.Merged},
		{"closed", "killed", store.PR{}, false, "killed", tui.Dim},
		{"ready", "a_new_reason", store.PR{}, false, "ready, a new reason", tui.Dim},
	} {
		got, tone := Phrase(store.Task{State: c.state, Reason: c.reason, PR: 7, FixAttempts: 2}, c.pr, c.short)
		if got != c.want || tone != c.tone {
			t.Errorf("%s: %s (short %t) reads %q in tone %d; want %q in tone %d", c.state, c.reason, c.short, got, tone, c.want, c.tone)
		}
	}
}
