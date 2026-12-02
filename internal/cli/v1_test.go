package cli

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/brandonapol/saddle/internal/store"
)

// leaveV1 makes m's checkout one v1 set up, with nothing of v1's code: its
// state directory at v1 (a database with v1's tables and schema number, a
// JSON file, a worktree), its branch, and its hooks, their first lines
// copied from real ones. pre-commit had a hook of the repo's, which v1 kept
// beside its own; commit-msg is the repo's own and was never v1's.
func leaveV1(t *testing.T, m *machine, v1 string) (hooks string) {
	t.Helper()
	repo := filepath.Dir(m.state)
	hooks = filepath.Join(repo, ".git", "hooks")
	files := map[string]string{
		filepath.Join(v1, "autopilot.json"):            "{}",
		filepath.Join(v1, "worktrees", "t7", "a.txt"):  "work",
		filepath.Join(hooks, "commit-msg"):             "#!/bin/sh\n# the repo's own\nexit 0\n",
		filepath.Join(hooks, "pre-commit.pre-saddle"):  "#!/bin/sh\n# the repo's own, kept by v1\nexit 0\n",
		filepath.Join(hooks, "pre-commit"):             "#!/bin/sh\n# saddle refguard: a hookless task commits only files no other task claims.\nbin='/bin/false'\n\"$bin\" refguard pre-commit\n",
		filepath.Join(hooks, "pre-push"):               "#!/bin/sh\n# saddle refguard: only the merge train pushes saddle's branches.\nbin='/bin/false'\n\"$bin\" refguard pre-push\n",
		filepath.Join(hooks, "reference-transaction"):  "#!/bin/sh\n# saddle refguard: only the merge train moves saddle's branches.\nbin='/bin/false'\n[ \"$1\" != prepared ] || \"$bin\" refguard \"$@\"\n",
		filepath.Join(v1, "state.db.bak-schema11-old"): "",
	}
	m.sh(t, repo, "git branch -f saddle/integration") // before the hook that would refuse it
	for path, text := range files {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	db, err := sql.Open("sqlite", "file:"+filepath.Join(v1, store.DBFile))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE tasks(id TEXT PRIMARY KEY, state TEXT); CREATE TABLE claims(task TEXT, path TEXT);
		CREATE TABLE train(id INTEGER PRIMARY KEY, task TEXT); INSERT INTO tasks VALUES('t7', 'queued'); PRAGMA user_version = 15`); err != nil {
		t.Fatal(err)
	}
	return hooks
}

// init and doctor in a checkout v1 set up, with this version's state
// directory under each of two names: v1's own, which is the default since
// the cutover and where the two collide, and one beside v1's, as --state
// names it.
func TestInitAndDoctorHandleACheckoutV1SetUp(t *testing.T) {
	for _, name := range []string{store.StateDir, ".beside"} {
		m := newMachine(t)
		repo := filepath.Dir(m.state)
		v1, collide := filepath.Join(repo, store.V1StateDir), name == store.V1StateDir
		if collide { // nothing of this version's is there yet
			if err := os.RemoveAll(m.state); err != nil {
				t.Fatal(err)
			}
			m.state = v1
		} else { // this version's is beside where v1's goes
			if err := os.Rename(m.state, filepath.Join(repo, name)); err != nil {
				t.Fatal(err)
			}
			m.state = filepath.Join(repo, name)
		}
		hooks := leaveV1(t, m, v1)
		if out, err := os.ReadFile(filepath.Join(hooks, "commit-msg")); err != nil || m.sh(t, repo, "git commit -q --allow-empty -m blocked 2>&1 || echo refused") != "refused\n" {
			t.Fatalf("%s: a commit passed v1's hooks (%s, %v)", name, out, err)
		}

		// Before init: where the state directory is v1's every command
		// refuses in one line; beside it, doctor has three findings.
		if collide {
			for _, args := range [][]string{{"status"}, {"doctor"}, {"usage"}, {"spawn", "a task"}} {
				want := "saddle " + args[0] + ": " + v1 + " holds v1's state.db (schema 15), not this version's: `saddle init` moves it aside to " + v1 + ".v1\n"
				if msg := fails(t, 1, append(args, "--state", m.state)...); msg != want {
					t.Errorf("%s on v1's state directory said %q, want %q", args[0], msg, want)
				}
			}
		} else {
			checks := m.doctor(t, 1)
			c := checks["v1 hooks"]
			if c.Status != "fail" || !strings.HasPrefix(c.Detail, "v1's git hooks are still installed and call commands this version does not have: "+filepath.Join(hooks, "pre-commit")+", ") ||
				strings.Contains(c.Detail, "commit-msg") || !strings.Contains(c.Fix, "`saddle init` removes them") {
				t.Errorf("v1 hooks is %+v", c)
			}
			if c := checks["v1 state"]; c.Status != "warn" || c.Detail != v1+" is v1's state directory" || !strings.Contains(c.Fix, "`saddle init` moves it aside, whole, to "+v1+".v1") {
				t.Errorf("v1 state is %+v", c)
			}
			if c := checks["v1 branch"]; c.Status != "warn" || !strings.Contains(c.Detail, "saddle/integration") || c.Fix != "`git branch -D saddle/integration` deletes it" {
				t.Errorf("v1 branch is %+v", c)
			}
		}

		// init says what it moved, removed and restored, a line each.
		pre := filepath.Join(hooks, "pre-commit")
		want := strings.Join([]string{
			"moved " + v1 + " to " + v1 + ".v1: it holds v1's state.db (schema 15), not this version's, and is kept whole",
			"left alone: v1's 1 worktrees moved with it; `git worktree prune` forgets them, `git worktree repair " + v1 + ".v1/worktrees/*` keeps them",
			"removed " + pre + ": v1's hook",
			"restored " + pre + " from " + pre + ".pre-saddle: the repo's own hook",
			"removed " + filepath.Join(hooks, "pre-push") + ": v1's hook",
			"removed " + filepath.Join(hooks, "reference-transaction") + ": v1's hook",
			m.state + " is ready: config.toml there holds every setting. Next: `saddle spawn` creates a task, `saddle up` shows them.\n",
		}, "\n")
		out := ok(t, "init", "--state", m.state)
		if t.Logf("%s: init printed:\n%s", name, out); out != want {
			t.Errorf("%s: want:\n%s", name, want)
		}
		for path, text := range map[string]string{
			pre: "#!/bin/sh\n# the repo's own, kept by v1\nexit 0\n", filepath.Join(hooks, "commit-msg"): "#!/bin/sh\n# the repo's own\nexit 0\n",
			filepath.Join(v1+".v1", "autopilot.json"): "{}", filepath.Join(v1+".v1", "worktrees", "t7", "a.txt"): "work", filepath.Join(v1+".v1", "state.db.bak-schema11-old"): "",
		} {
			if got, err := os.ReadFile(path); err != nil || string(got) != text {
				t.Errorf("%s: after init %s is %q (%v), want %q", name, path, got, err, text)
			}
		}
		if what, err := store.Foreign(v1 + ".v1"); what == "" || err != nil {
			t.Errorf("%s: v1's database was not kept as it was: %q, %v", name, what, err)
		}
		// A second init does nothing, every command works, and doctor is
		// left with the branch, which nothing deleted.
		if out := ok(t, "init", "--state", m.state); strings.Count(out, "\n") != 1 || !strings.Contains(out, "is ready") {
			t.Errorf("%s: a second init printed %q, want only that the directory is ready", name, out)
		}
		if out := ok(t, "status", "--state", m.state); !strings.Contains(out, "engine: never started") {
			t.Errorf("%s: status after init printed %q", name, out)
		}
		checks := m.doctor(t, 0)
		if _, hooks := checks["v1 hooks"]; hooks || checks["v1 state"].Status != "" || checks["v1 branch"].Status != "warn" {
			t.Errorf("%s: after init doctor says %+v", name, checks)
		}
		if got := m.sh(t, repo, "git commit -q --allow-empty -m free && git branch --list saddle/integration"); !strings.Contains(got, "saddle/integration") {
			t.Errorf("%s: v1's branch is gone: %q", name, got)
		}
		// With the name it moves v1's to taken, init stops and moves nothing.
		if err := os.RemoveAll(v1); err != nil {
			t.Fatal(err)
		}
		leaveV1(t, m, v1)
		if msg := fails(t, 1, "init", "--state", m.state); !strings.Contains(msg, v1+".v1 is already there") {
			t.Errorf("%s: init with %s.v1 taken said %q", name, v1, msg)
		}
		if what, _ := store.Foreign(v1); what == "" {
			t.Errorf("%s: the refused init moved v1's state anyway", name)
		}
	}
}
