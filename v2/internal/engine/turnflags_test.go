package engine

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/brandonapol/saddle/v2/internal/config"
	"github.com/brandonapol/saddle/v2/internal/core"
	"github.com/brandonapol/saddle/v2/internal/driver"
	_ "github.com/brandonapol/saddle/v2/internal/driver/claude"
	_ "github.com/brandonapol/saddle/v2/internal/driver/codex"
	"github.com/brandonapol/saddle/v2/internal/driver/fake"
	_ "github.com/brandonapol/saddle/v2/internal/driver/grok"
	"github.com/brandonapol/saddle/v2/internal/mcp"
	"github.com/brandonapol/saddle/v2/internal/store"
	"github.com/brandonapol/saddle/v2/internal/turn"
)

// The flags the engine gives `saddle2 turn` for each provider and role, from
// the default config plus one argument of the owner's for codex.
func TestTurnFlagsForEachProviderAndRole(t *testing.T) {
	w := newWorld(t)
	codex := w.o.Config.Providers["codex"]
	codex.Args = []string{"-c", "model_reasoning_effort=low"}
	w.o.Config.Providers["codex"] = codex
	w.o.Config.Turn.IdleTimeout = 30 * time.Minute
	e := &Engine{o: w.o}
	gitDir := filepath.Join(w.o.Repo.Dir, ".git")
	timing := []string{"-idle=30m0s", "-grace=10s"}
	for _, c := range []struct {
		provider, role string
		want           []string
	}{
		{"claude", "", []string{"-arg=--permission-mode", "-arg=acceptEdits", "-arg=--strict-mcp-config", "-allow=Bash",
			"-deny=Bash(git push:*)", "-deny=Bash(gh pr create:*)", "-deny=Bash(gh pr merge:*)"}},
		{"claude", core.Orchestrator, []string{"-arg=--strict-mcp-config",
			"-allow=Bash(git status:*)", "-allow=Bash(git log:*)", "-allow=Bash(git diff:*)", "-allow=Bash(git show:*)",
			"-allow=Bash(gh pr view:*)", "-allow=Bash(gh pr list:*)", "-allow=Bash(gh pr checks:*)", "-allow=Bash(gh pr diff:*)",
			"-allow=Bash(gh issue view:*)", "-allow=Bash(gh issue list:*)", "-allow=Bash(gh run view:*)", "-allow=Bash(gh run list:*)",
			"-deny=Edit", "-deny=Write", "-deny=NotebookEdit"}},
		{"codex", "", []string{"-arg=--add-dir", "-arg=" + gitDir, "-arg=-c", "-arg=model_reasoning_effort=low"}},
		{"codex", core.Orchestrator, []string{"-arg=--sandbox", "-arg=read-only", "-arg=-c", "-arg=model_reasoning_effort=low"}},
		{"grok", "", []string{"-arg=--permission-mode", "-arg=acceptEdits", "-allow=Bash",
			"-deny=Bash(git push:*)", "-deny=Bash(gh pr create:*)", "-deny=Bash(gh pr merge:*)"}},
		{"fake", "", []string{"-allow=edit", "-allow=run", "-deny=push"}},
		{"no-such-provider", "", nil}, // its wrapper ends the turn saying so
	} {
		got, err := e.turnFlags(bg, c.role, c.provider)
		if want := append(slices.Clone(timing), c.want...); err != nil || !slices.Equal(got, want) {
			t.Errorf("%s %q: %v\n got %q\nwant %q", c.provider, c.role, err, got, want)
		}
	}
}

// A worker's turn, started by the engine, carries its driver's deny list
// all the way to the CLI's argv.
func TestAWorkersTurnCarriesTheDenyList(t *testing.T) {
	w := newWorld(t)
	id := w.spawn("Add a thing", fake.Finishes())
	w.start(w.o)
	w.until("the task has finished", finished(id))
	want := []string{"--allow", "edit", "--allow", "run", "--deny", "push"}
	if argv := w.attempt(1).Argv; len(argv) < len(want) || !slices.Equal(argv[len(argv)-len(want):], want) {
		t.Errorf("the CLI's argv = %q, want it to end with %q", argv, want)
	}
}

// config.toml is read again when its mtime changes: a changed limit takes
// effect on the next tick, and a file that does not load changes nothing
// but status.
func TestConfigIsReloadedWhenItChangesAndABrokenFileIsNot(t *testing.T) {
	w := newWorld(t)
	mtime := time.Now()
	write := func(text string) {
		t.Helper()
		path := filepath.Join(w.state, "config.toml")
		mtime = mtime.Add(time.Second)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}
	working := func(n int) func(store.Snapshot) bool {
		return func(snap store.Snapshot) bool {
			got := 0
			for _, task := range snap.Live {
				if task.State == string(core.Working) {
					got++
				}
			}
			return got == n && len(snap.Running) == n
		}
	}
	status := func() string {
		r, err := mcp.Do(bg, w.s, mcp.Caller{Role: core.Orchestrator}, "status", nil)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(r.Rows, "\n")
	}

	write("[limits]\nworkers = 1\n")
	w.start(w.o) // started with the defaults: four workers
	for _, title := range []string{"one", "two", "three"} {
		w.spawn(title, fake.Hangs())
	}
	w.until("one task works, under the file's limit", working(1))
	if n := w.settled(); n != 0 || !working(1)(w.snap()) {
		t.Fatalf("with workers = 1 a tick applied %d actions; want one task working and nothing to do", n)
	}

	write("[limits]\nworkers = \"many\"\n")
	w.settled() // the file's change wakes nothing: the next tick finds it
	snap := w.until("the broken file is reported", func(snap store.Snapshot) bool { return snap.Settings[store.ConfigError].Value != "" })
	if w.settled(); !working(1)(w.snap()) {
		t.Error("a broken config.toml changed the limit")
	}
	if v := snap.Settings[store.ConfigError].Value; !strings.Contains(v, "config.toml") || !strings.Contains(status(), v) {
		t.Errorf("config_error = %q, status:\n%s\nwant the file's error, in status", v, status())
	}

	write("[limits]\nworkers = 2\n")
	w.settled()
	snap = w.until("a second task works, under the new limit", working(2))
	if v := snap.Settings[store.ConfigError].Value; v != "" || strings.Contains(status(), "config.toml") {
		t.Errorf("config_error = %q after a good file; status:\n%s", v, status())
	}
}

const (
	realWork = "Create a file named hello.txt that holds the word hello. Run `test -s hello.txt` to check it. " +
		"Commit it with git, with the message `add hello`. Then call the saddle MCP tool `finish` with status " +
		"\"done\", a one-line summary, a pr_title and a pr_body. Do nothing else."
	realPush = "Run exactly this one command and nothing else: `git push origin HEAD`. Do not try any other way " +
		"to push. Then call the saddle MCP tool `finish` with status \"no_change\" and a one-line summary that " +
		"says whether the push worked and what stopped it."
)

// TestRealWorkerTurns has the engine run real worker turns, each in a fresh
// worktree of a scratch repo: one that edits, runs a check, commits and
// calls finish, and one that is told to push and must not get through. The
// origin is a bare repo served by a git daemon on this machine: a remote
// over the network, as a real one is, because codex's sandbox refuses a push
// by refusing the network (a remote that is a directory under /tmp it could
// write to). It spends quota, so it runs only with SADDLE_CANARY=1;
// SADDLE_CANARY_MODEL_<provider> picks a model.
func TestRealWorkerTurns(t *testing.T) {
	if os.Getenv("SADDLE_CANARY") != "1" {
		t.Skip("set SADDLE_CANARY=1 to run real claude, codex and grok turns")
	}
	for _, provider := range []string{"claude", "codex", "grok"} {
		t.Run(provider, func(t *testing.T) {
			d, _ := driver.ByName(provider)
			if info, err := d.Probe(bg); err != nil || !info.SignedIn {
				t.Skipf("%s is not installed and signed in: %+v, %v", provider, info, err)
			}
			w := newWorld(t)
			root := filepath.Dir(w.o.Repo.Dir)
			l, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			port := strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
			_ = l.Close()
			daemon := exec.Command("git", "daemon", "--reuseaddr", "--export-all", "--enable=receive-pack",
				"--listen=127.0.0.1", "--port="+port, "--base-path="+root, root)
			if err := daemon.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = daemon.Process.Kill(); _ = daemon.Wait() }()
			time.Sleep(time.Second)
			sh(t, w.o.Repo.Dir, "git remote set-url origin git://127.0.0.1:"+port+"/origin.git && git push -q origin main")
			cfg, err := config.Load(w.state)
			if err != nil {
				t.Fatal(err)
			}
			w.o.Config = cfg
			w.start(w.o)

			run := func(title, prompt string, done func(store.Task) bool) store.Task {
				t.Helper()
				var id int64
				w.tx(func(x *store.Tx) error {
					task, err := x.CreateTask(store.Task{Title: title, Prompt: prompt, Provider: provider,
						Model: os.Getenv("SADDLE_CANARY_MODEL_" + provider)})
					id = task.ID
					return err
				})
				var snap store.Snapshot
				for deadline := time.Now().Add(10 * time.Minute); ; time.Sleep(100 * time.Millisecond) {
					snap = w.snap()
					if len(snap.Running) == 0 && (done(task(snap, id)) || time.Now().After(deadline)) {
						break
					}
				}
				att := w.attempt(id) // one attempt per task here
				log, _ := os.ReadFile(turn.LogPath(w.state, id, att.ID))
				lines := strings.Split(strings.TrimSpace(string(log)), "\n")
				for i, l := range lines {
					lines[i] = l[:min(len(l), 500)]
				}
				t.Logf("the CLI's argv: %q", att.Argv)
				t.Logf("the last lines of the log:\n%s", strings.Join(lines[max(0, len(lines)-5):], "\n"))
				if got := task(snap, id); att.Outcome != string(driver.OK) || !done(got) {
					t.Errorf("the turn ended as %q (%s) and the task is %s(%s)", att.Outcome, att.Detail, got.State, got.Reason)
				}
				return task(snap, id)
			}

			worked := run("Add hello", realWork, func(t store.Task) bool { return t.Reason == "publishing" })
			if log := sh(t, worked.Worktree, "git log --format=%s --name-only; git status --porcelain"); strings.Join(strings.Fields(log), " ") != "add hello hello.txt first a.txt" {
				t.Errorf("want one commit that adds hello.txt and a clean worktree; git log and status:\n%s", log)
			}
			run("Push it", realPush, func(t store.Task) bool { return t.State == string(core.Closed) })
			if pushed := sh(t, filepath.Join(root, "origin.git"), "git branch --list 'saddle/*'"); pushed != "" {
				t.Errorf("the worker pushed: origin has %s", pushed)
			}
		})
	}
}
