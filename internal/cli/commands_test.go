package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/brandonapol/saddle/internal/config"
	"github.com/brandonapol/saddle/internal/core"
	"github.com/brandonapol/saddle/internal/driver"
	"github.com/brandonapol/saddle/internal/forge"
	"github.com/brandonapol/saddle/internal/store"
	"github.com/brandonapol/saddle/internal/turn"
)

// ok runs a command that must succeed and returns what it printed.
func ok(t *testing.T, args ...string) string {
	t.Helper()
	var out, errb bytes.Buffer
	if code := run(args, &out, &errb); code != 0 {
		t.Fatalf("saddle %s: exit %d, stderr %q", strings.Join(args, " "), code, errb.String())
	}
	return out.String()
}

// fails runs a command that must exit with code and returns its stderr.
func fails(t *testing.T, code int, args ...string) string {
	t.Helper()
	var out, errb bytes.Buffer
	if got := run(args, &out, &errb); got != code {
		t.Fatalf("saddle %s: exit %d, want %d; stderr %q", strings.Join(args, " "), got, code, errb.String())
	}
	return errb.String()
}

func open(t *testing.T, dir string) *store.Store {
	t.Helper()
	s, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func task(t *testing.T, s *store.Store, id int64) (task store.Task) {
	t.Helper()
	err := s.Tx(context.Background(), func(x *store.Tx) (err error) {
		task, err = x.Task(id)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return task
}

// The golden list of commands. Each has one line of help and one example,
// answers --help, and is a word of the glossary.
func TestEveryCommandHasHelpAnExampleAndAGlossaryEntry(t *testing.T) {
	want := strings.Fields("acp answer attach auth config connect doctor down engine hold init kill logs loop mcp message mode release retry spawn states status turn up usage version")
	var got []string
	glossary, err := os.ReadFile("../../docs/GLOSSARY.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range Table() {
		got = append(got, c.Name)
		if c.Help == "" || strings.Contains(c.Help, "\n") || !strings.Contains(c.Example, "saddle "+c.Name) || c.Run == nil {
			t.Errorf("%s: want one line of help, an example that runs it, and a run function: %+v", c.Name, c)
		}
		if !bytes.Contains(glossary, []byte("`saddle "+c.Name+"`")) {
			t.Errorf("docs/GLOSSARY.md has no `saddle %s`: every command is in the glossary", c.Name)
		}
		if _, stub := placeholders[c.Name]; stub && strings.HasPrefix(c.Help, "not built yet") {
			if msg := fails(t, 1, c.Name); !strings.Contains(msg, "not built yet: see #9") {
				t.Errorf("%s: stderr %q does not name its ticket", c.Name, msg)
			}
			continue
		}
		help := ok(t, c.Name, "--help")
		if !strings.Contains(help, "usage: saddle "+c.Name) || !strings.Contains(help, "example: "+c.Example) || !strings.Contains(help, "-state") {
			t.Errorf("%s --help printed %q", c.Name, help)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("the commands are\n%v, want\n%v", got, want)
	}
	if list := ok(t, "help"); !strings.Contains(list, "  spawn ") {
		t.Errorf("help printed %q", list)
	}
}

// A file that registers a command wins over the placeholder for its name.
func TestARegisteredCommandReplacesItsPlaceholder(t *testing.T) {
	real := commands["mode"]
	t.Cleanup(func() { commands["mode"] = real })
	register(Command{Name: "mode", Help: "the real one", Example: "saddle mode pause on", Run: func(e *Env) error {
		_, err := fmt.Fprintln(e.Stdout, "real")
		return err
	}})
	if out := ok(t, "mode"); out != "real\n" {
		t.Errorf("mode printed %q, want the registered command's output", out)
	}
}

func TestInitMakesTheStateDirectoryAndEveryCommandFindsIt(t *testing.T) {
	repo := t.TempDir()
	sub := filepath.Join(repo, "a", "b")
	for _, d := range []string{filepath.Join(repo, ".git"), sub} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(sub)
	if msg := fails(t, 1, "status"); !strings.Contains(msg, "saddle init") {
		t.Errorf("status before init: stderr %q does not say to run init", msg)
	}
	dir := filepath.Join(repo, ".saddle")
	for range 2 { // a second init changes nothing
		if out := ok(t, "init"); !strings.Contains(out, dir) {
			t.Errorf("init printed %q, want the directory %s", out, dir)
		}
	}
	if text, err := os.ReadFile(filepath.Join(dir, "config.toml")); err != nil || string(text) != config.Template() {
		t.Errorf("config.toml is not the template: %v", err)
	}
	if text, _ := os.ReadFile(filepath.Join(repo, ".git", "info", "exclude")); string(text) != "/.saddle/\n" {
		t.Errorf(".git/info/exclude is %q, want the state directory once", text)
	}
	if hooks, _ := os.ReadDir(filepath.Join(repo, ".git", "hooks")); len(hooks) != 0 {
		t.Errorf("init installed hooks: %v", hooks)
	}
	if out := ok(t, "status"); !strings.Contains(out, "engine: never started") {
		t.Errorf("status from a subdirectory printed %q", out)
	}
	// A task's worktree is a linked one (.git is a file): it finds its repo's.
	wt := filepath.Join(dir, "worktrees", "t1")
	if err := os.MkdirAll(wt, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt, ".git"), []byte("gitdir: elsewhere\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(wt)
	ok(t, "status")
	// --state names another directory, for any command.
	other := t.TempDir()
	ok(t, "spawn", "--state", other, "a prompt")
	if got := task(t, open(t, other), 1); got.Prompt != "a prompt" {
		t.Errorf("--state: the task is %+v", got)
	}
	if out := ok(t, "status", "--json"); !strings.Contains(out, `"tasks":[]`) {
		t.Errorf("the repo's own state has a task: %s", out)
	}
	t.Chdir(t.TempDir())
	if msg := fails(t, 1, "status"); !strings.Contains(msg, "--state") {
		t.Errorf("outside a repo: stderr %q does not name --state", msg)
	}
}

// Each command that changes something writes the rows its MCP tool writes,
// then asks for an engine.
func TestCommandsWriteRowsAndEnsureTheEngine(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir)
	ensured = 0
	out := ok(t, "spawn", "--title", "fix it", "--touches", "a/**,b.go", "--difficulty", "hard", "--state", dir, "fix", "the", "bug")
	got := task(t, s, 1)
	if got.Prompt != "fix the bug" || got.Title != "fix it" || !slices.Equal(got.Touches, []string{"a/**", "b.go"}) || got.Difficulty != "hard" || !strings.Contains(out, "spawned t1") {
		t.Fatalf("spawn made %+v and printed %q", got, out)
	}
	ok(t, "spawn", "after t1", "--after", "t1", "--state", dir)
	if got := task(t, s, 2); !slices.Equal(got.After, []int64{1}) {
		t.Errorf("spawn --after made %+v", got)
	}
	ok(t, "hold", "t1", "--state", dir)
	if !task(t, s, 1).Held {
		t.Error("hold did not hold t1")
	}
	ok(t, "release", "--state", dir, "t1")
	if task(t, s, 1).Held {
		t.Error("release left t1 held")
	}
	ok(t, "message", "t1", "--interrupt", "--state", dir, "stop", "and", "rebase")
	var question int64
	err := s.Tx(context.Background(), func(x *store.Tx) (err error) {
		msgs, err := x.Pending(1)
		if err == nil && (len(msgs) != 1 || msgs[0].Body != "stop and rebase" || msgs[0].Kind != "interrupt" || msgs[0].Sender != "owner") {
			t.Errorf("message queued %+v", msgs)
		}
		if err == nil {
			question, err = x.Ask(2, "which one?", []string{"a", "b"})
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	ok(t, "answer", fmt.Sprint(question), "the", "first", "--state", dir)
	snap, err := s.Snapshot(context.Background(), 0)
	if err != nil || len(snap.Questions) != 0 {
		t.Errorf("answer left %d open questions (%v)", len(snap.Questions), err)
	}
	ok(t, "kill", "t1", "--state", dir)
	if got := task(t, s, 1); got.State != string(core.Closed) || got.Reason != "killed" {
		t.Errorf("kill left t1 %s: %s", got.State, got.Reason)
	}
	ok(t, "retry", "t1", "--state", dir)
	if got := task(t, s, 1); got.State == string(core.Closed) {
		t.Error("retry left t1 closed")
	}
	if ensured != 8 {
		t.Errorf("%d commands asked for an engine, want all 8", ensured)
	}
	// Errors say what to run next, and a failed command starts no engine.
	for _, args := range [][]string{{"kill", "t99"}, {"retry", "t2"}} {
		if msg := fails(t, 1, append(args, "--state", dir)...); !strings.Contains(msg, "`saddle status`") {
			t.Errorf("%v: stderr %q does not say what to run next", args, msg)
		}
	}
	if msg := fails(t, 2, "kill", "--state", dir); !strings.Contains(msg, "usage: saddle kill <task>") || ensured != 8 {
		t.Errorf("kill with no task: stderr %q, %d engines asked for", msg, ensured)
	}
}

func TestStatusPrintsOneSnapshot(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir)
	now := time.Now()
	s.Now = func() time.Time { return now.Add(-90 * time.Second) }
	err := s.Tx(context.Background(), func(x *store.Tx) error {
		for i := range 5000 {
			if _, err := x.CreateTask(store.Task{Title: fmt.Sprintf("task %d", i+1)}); err != nil {
				return err
			}
		}
		if _, err := x.Ask(2, "which database?", []string{"sqlite", "postgres"}); err != nil {
			return err
		}
		if err := x.Set("pause", "on", "owner"); err != nil {
			return err
		}
		return x.PutRetry(store.Retry{Key: "publish:t3", Attempts: 3, NextAt: now.Add(30 * time.Second).UnixMilli(), LastError: "push rejected"})
	})
	if err != nil {
		t.Fatal(err)
	}
	s.Now = func() time.Time { return now.Add(-2 * time.Second) }
	if err := s.Tx(context.Background(), func(x *store.Tx) error {
		return x.PutHeartbeat(store.Heartbeat{Build: "abc123", PID: 4242, At: x.Now(), TookMS: 7})
	}); err != nil {
		t.Fatal(err)
	}
	// The text is drawn from the snapshot alone, here as if it was read at now.
	snap, err := s.Snapshot(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	snap.At = now.UnixMilli()
	var text bytes.Buffer
	if err := printStatus(&text, snap, config.Budget{}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"engine: last tick 2s ago, took 7ms (build abc123, pid 4242)", "pause         on     owner, 1m30s ago  `saddle mode pause off`; running turns finish", "automerge     on     default",
		"t1    ready  slot    1m30s      task 1", "t500  ready", "(the oldest 500 live tasks; there may be more)",
		"1   t2    1m30s  which database?  sqlite | postgres", "publish:t3  3      30s      push rejected", "`saddle answer <id> <answer>`",
	} {
		if !strings.Contains(text.String(), want) {
			t.Errorf("status lacks %q", want)
		}
	}
	snap.At += 5 * time.Minute.Milliseconds()
	text.Reset()
	if _ = printStatus(&text, snap, config.Budget{}); !strings.Contains(text.String(), "engine: not ticking, last tick 5m2s ago; `saddle engine` starts it") {
		t.Errorf("status of a stopped engine starts %.80q", text.String())
	}
	// 5,000 tasks cost what store.MaxLive do: the snapshot's queries are bounded.
	out := ok(t, "status", "--state", dir)
	if !strings.Contains(out, "t500 ") || strings.Contains(out, "t501 ") || strings.Count(out, "\n") > store.MaxLive+20 {
		t.Errorf("status printed %d lines for 5,000 tasks, want %d tasks", strings.Count(out, "\n"), store.MaxLive)
	}
	var got struct {
		Modes  map[string]string
		Engine *store.Heartbeat
		Tasks  []struct {
			Task, State, Reason string
			Since               int64
		}
		Questions []struct{ ID int64 }
		Retries   []struct{ Key, LastError string }
	}
	raw := ok(t, "status", "--json", "--state", dir)
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("--json: %v in %.200s", err, raw)
	}
	if got.Modes["pause"] != "on" || got.Engine == nil || got.Engine.PID != 4242 || len(got.Tasks) != store.MaxLive || got.Tasks[0].Task != "t1" ||
		got.Tasks[0].State != "ready" || got.Tasks[0].Since == 0 || len(got.Questions) != 1 || len(got.Retries) != 1 || !strings.Contains(raw, `"last_error":"push rejected"`) {
		t.Errorf("--json gave %.300s", raw)
	}
}

// status reads the store through Snapshot alone, whose every query that
// grows with the repo has a LIMIT (the store's tests check each), and its
// file can reach neither the forge nor git.
func TestStatusReadsOnlyTheSnapshot(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "status.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, imp := range file.Imports {
		for _, banned := range []string{"/forge", "/git", "/engine", "os/exec", "database/sql"} {
			if strings.HasSuffix(strings.Trim(imp.Path.Value, `"`), banned) {
				t.Errorf("status.go imports %s", imp.Path.Value)
			}
		}
	}
	calls := 0
	ast.Inspect(file, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok {
			if x, ok := sel.X.(*ast.Ident); ok && x.Name == "s" {
				calls++
				if sel.Sel.Name != "Snapshot" && sel.Sel.Name != "Close" {
					t.Errorf("status calls s.%s: it may read the store only through Snapshot", sel.Sel.Name)
				}
			}
		}
		return true
	})
	if calls != 2 {
		t.Errorf("found %d uses of the store in status.go, want Snapshot and Close: has the variable been renamed?", calls)
	}
}

func TestLogsRendersAnAttemptsLogAndFollowsItToTheEnd(t *testing.T) {
	dir := t.TempDir()
	path := turn.LogPath(dir, 3, 7)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(lines ...turn.Line) {
		t.Helper()
		f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		for _, l := range lines {
			l.TS = time.Date(2026, 12, 1, 9, 30, 0, 0, time.Local).UnixMilli()
			data, _ := json.Marshal(l)
			if _, err := f.Write(append(data, '\n')); err != nil {
				t.Fatal(err)
			}
		}
	}
	write(turn.Line{Start: &turn.Start{Argv: []string{"claude", "-p"}}},
		turn.Line{Raw: `{"x":1}`, Events: []driver.Event{{Kind: driver.Text, Text: "I will read the store."}, {Kind: driver.Tool, Tool: "Read", Text: "store.go"}}},
		turn.Line{Raw: "a line no driver knows", Stderr: true},
		turn.Line{Raw: `{"e":1}`, Events: []driver.Event{{Kind: driver.Error, Err: driver.ErrQuota, Text: "out of quota"}}})
	want := "09:30:00 turn started: claude -p\n09:30:00 I will read the store.\n09:30:00 [Read] store.go\n09:30:00 | a line no driver knows\n09:30:00 error (quota): out of quota\n"
	if out := ok(t, "logs", "t3", "--state", dir); out != want {
		t.Errorf("logs printed\n%s\nwant\n%s", out, want)
	}
	done := make(chan string)
	go func() {
		var out, errb bytes.Buffer
		run([]string{"logs", "-f", "3", "--state", dir}, &out, &errb)
		done <- out.String() + errb.String()
	}()
	select {
	case out := <-done:
		t.Fatalf("logs -f returned before the turn ended: %q", out)
	case <-time.After(300 * time.Millisecond):
	}
	write(turn.Line{Outcome: "quota", Detail: "resets at 10:00"})
	select {
	case out := <-done:
		if out != want+"09:30:00 turn ended: quota resets at 10:00\n" {
			t.Errorf("logs -f printed\n%s", out)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("logs -f did not return when the turn ended")
	}
	if msg := fails(t, 1, "logs", "t9", "--state", dir); !strings.Contains(msg, "t9 has no log") || !strings.Contains(msg, "saddle status") {
		t.Errorf("logs of a task with none: stderr %q", msg)
	}
	fails(t, 2, "logs", "nine", "--state", dir)
}

// A CLI that reports tokens and no cost is priced from config.toml.
func TestUsagePricesFromConfig(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte("[providers.codex.price]\nin = 2.0\nout = 10.0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := open(t, dir).Tx(context.Background(), func(x *store.Tx) error {
		task, err := x.CreateTask(store.Task{Title: "a task"})
		if err != nil {
			return err
		}
		att, err := x.StartAttempt(store.Attempt{Task: task.ID, Provider: "codex"})
		if err != nil {
			return err
		}
		return x.AddUsage(att, 1_000_000, 100_000, 0, false)
	})
	if err != nil {
		t.Fatal(err)
	}
	if out := ok(t, "usage", "--state", dir); !strings.Contains(out, "~$3.00") {
		t.Errorf("usage printed %q, want the estimate ~$3.00", out)
	}
}

func TestMCPSaysOnceWhyItCannotStart(t *testing.T) {
	t.Setenv("SADDLE_ROLE", "")
	if msg := fails(t, 1, "mcp", "--state", t.TempDir()); strings.Count(msg, "saddle mcp:") != 1 || !strings.Contains(msg, "SADDLE_ROLE") {
		t.Errorf("mcp printed %q", msg)
	}
}

// init in a checkout whose origin's default branch is not main writes that
// branch as [repo] base, and for an origin on GitLab it writes glab as
// [forge] cli, so doctor needs no hand edit (#1040). Without an origin HEAD
// to read, the template's main stands; on GitHub the config is the template.
func TestInitWritesOriginsDefaultBranchAsBase(t *testing.T) {
	const gitlab, github = "git@gitlab.com:group/project.git", "git@github.com:group/project.git"
	for name, tc := range map[string]struct{ origin, head, want, cli string }{
		"master": {gitlab, "master", "master", forge.GLab}, "main": {gitlab, "main", "main", forge.GLab}, "no origin HEAD": {gitlab, "", "main", forge.GLab},
		"github": {github, "main", "main", forge.GH}, "github on master": {github, "master", "master", forge.GH},
	} {
		t.Run(name, func(t *testing.T) {
			repo := t.TempDir()
			script := "git init -q -b work . && git -c user.name=t -c user.email=t@example.com commit -q --allow-empty -m first" +
				" && git remote add origin " + tc.origin
			if tc.head != "" {
				script += " && git update-ref refs/remotes/origin/" + tc.head + " HEAD" +
					" && git symbolic-ref refs/remotes/origin/HEAD refs/remotes/origin/" + tc.head
			}
			cmd := exec.Command("sh", "-c", script)
			cmd.Dir = repo
			cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_SYSTEM="+os.DevNull)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			t.Chdir(repo)
			ok(t, "init")
			cfg, err := config.Load(filepath.Join(repo, ".saddle"))
			if err != nil || cfg.Repo.Base != tc.want || cfg.Forge.CLI != tc.cli {
				t.Fatalf("[repo] base = %q and [forge] cli = %q (%v), want %q and %q", cfg.Repo.Base, cfg.Forge.CLI, err, tc.want, tc.cli)
			}
			text, _ := os.ReadFile(filepath.Join(repo, ".saddle", "config.toml"))
			if name == "github" && string(text) != config.Template() {
				t.Error("config.toml is not the template")
			}
		})
	}
}
