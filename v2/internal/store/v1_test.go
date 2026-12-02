package store

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// v1State makes dir look like the state directory v1 leaves: a state.db with
// tables of v1's and its schema number, JSON and lock files beside it, and a
// worktree. No v1 code makes it.
func v1State(t *testing.T, dir string) {
	t.Helper()
	for path, text := range map[string]string{"autopilot.json": "{}", "train.lock": "", "worktrees/t7/a.txt": "work"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, path)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, path), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	rawSQL(t, dir, `PRAGMA journal_mode = WAL;
		CREATE TABLE tasks(id TEXT PRIMARY KEY, title TEXT, state TEXT);
		CREATE TABLE claims(task TEXT, path TEXT);
		CREATE TABLE train(id INTEGER PRIMARY KEY, task TEXT);
		CREATE TABLE meta(key TEXT PRIMARY KEY, value TEXT);
		INSERT INTO tasks VALUES('t7', 'a v1 task', 'queued');
		PRAGMA user_version = 15`)
}

// rawSQL runs statements on dir's state.db, as something that is not Open.
func rawSQL(t *testing.T, dir, statements string) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, DBFile))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(statements); err != nil {
		t.Fatal(err)
	}
}

func foreign(t *testing.T, dir string) string {
	t.Helper()
	what, err := Foreign(dir)
	if err != nil {
		t.Fatal(err)
	}
	return what
}

// A v1 database is told from this version's by what is in it, never by the
// directory's name, and Open refuses it without changing it.
func TestOpenRefusesAV1Database(t *testing.T) {
	for _, name := range []string{V1StateDir, StateDir, "any-name"} {
		dir := filepath.Join(t.TempDir(), name)
		if what := foreign(t, dir); what != "" {
			t.Errorf("%s: a directory that is not there is %q", name, what)
		}
		v1State(t, dir)
		if what := foreign(t, dir); what != "v1's state.db (schema 15), not this version's" {
			t.Errorf("%s: v1's database is %q", name, what)
		}
		_, err := Open(dir)
		if err == nil || !strings.Contains(err.Error(), dir+" holds v1's state.db (schema 15)") || !strings.Contains(err.Error(), "init` moves it aside to "+dir+".v1") || strings.Contains(err.Error(), "\n") {
			t.Errorf("%s: Open said %v; want one line naming what it found and that init moves it aside", name, err)
		}
		db, _ := sql.Open("sqlite", "file:"+filepath.Join(dir, DBFile))
		var version, tables, task int
		if err := db.QueryRow(`SELECT (SELECT * FROM pragma_user_version), count(*), (SELECT count(*) FROM tasks) FROM sqlite_master`).Scan(&version, &tables, &task); err != nil || version != 15 || tables != 6 || task != 1 {
			t.Errorf("%s: after the refusal v1's database has schema %d, %d tables and indexes, %d tasks (%v); want it untouched", name, version, tables, task, err)
		}
		_ = db.Close()
		if left, _ := filepath.Glob(filepath.Join(dir, DBFile+".bak-*")); len(left) != 0 {
			t.Errorf("%s: Open backed v1's database up to migrate it: %v", name, left)
		}
	}
}

// This version's database is its own under any directory name: by the
// application id Open gives it, and one made before the id by its tables.
func TestThisVersionsDatabaseIsNotForeign(t *testing.T) {
	dir := filepath.Join(t.TempDir(), V1StateDir) // the name proves nothing
	for _, step := range []string{"new", "made before the application id", "marked again"} {
		s, err := Open(dir)
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		var id int
		if err := s.w.QueryRow("PRAGMA application_id").Scan(&id); err != nil || id != appID {
			t.Errorf("%s: application_id is %#x (%v), want %#x", step, id, err, appID)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		if what := foreign(t, dir); what != "" {
			t.Errorf("%s: this version's database is %q", step, what)
		}
		rawSQL(t, dir, "PRAGMA application_id = 0")
		if what := foreign(t, dir); what != "" {
			t.Errorf("%s: a database made before the application id is %q", step, what)
		}
	}
	// An empty file is nobody's yet, and a file that is no database is an
	// error, not v1's.
	empty := t.TempDir()
	rawSQL(t, empty, "PRAGMA user_version = 0")
	if what := foreign(t, empty); what != "" {
		t.Errorf("an empty database is %q", what)
	}
	junk := t.TempDir()
	if err := os.WriteFile(filepath.Join(junk, DBFile), []byte(strings.Repeat("not a database ", 100)), 0o644); err != nil {
		t.Fatal(err)
	}
	if what, err := Foreign(junk); err == nil || what != "" {
		t.Errorf("a file that is no database is %q, %v; want an error", what, err)
	}
}

// SetAside moves v1's directory whole, once, under either name: v1's own,
// beside this version's today, and the one both use after the cutover.
func TestSetAsideMovesV1sStateWholeAndOnce(t *testing.T) {
	for _, name := range []string{V1StateDir, StateDir} {
		repo := t.TempDir()
		if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
			t.Fatal(err)
		}
		dir, aside := filepath.Join(repo, name), filepath.Join(repo, name+".v1")
		v1State(t, dir)
		did, err := SetAside(dir)
		want := []string{
			"moved " + dir + " to " + aside + ": it holds v1's state.db (schema 15), not this version's, and is kept whole",
			"left alone: v1's 1 worktrees moved with it; `git worktree prune` forgets them, `git worktree repair " + aside + "/worktrees/*` keeps them",
		}
		if err != nil || strings.Join(did, "\n") != strings.Join(want, "\n") {
			t.Fatalf("%s: SetAside said %q, %v; want %q", name, did, err, want)
		}
		for _, kept := range []string{DBFile, "autopilot.json", "train.lock", "worktrees/t7/a.txt"} {
			if _, err := os.Stat(filepath.Join(aside, kept)); err != nil {
				t.Errorf("%s: %s did not move with the directory: %v", name, kept, err)
			}
		}
		if what := foreign(t, aside); what == "" {
			t.Errorf("%s: the database set aside is no longer v1's", name)
		}
		if _, err := os.Stat(dir); err == nil {
			t.Errorf("%s: the directory is still there", name)
		}
		if text, _ := os.ReadFile(filepath.Join(repo, ".git", "info", "exclude")); string(text) != "/"+name+".v1/\n" {
			t.Errorf("%s: exclude is %q, want git not to see the directory set aside", name, text)
		}
		// This version's goes where v1's was, and a second run moves nothing.
		if err := Init(dir, "x"); err != nil {
			t.Fatal(err)
		}
		s, err := Open(dir)
		if err != nil {
			t.Fatalf("%s: Open after SetAside and Init: %v", name, err)
		}
		_ = s.Close()
		if did, err := SetAside(dir); err != nil || did != nil {
			t.Errorf("%s: a second SetAside said %q, %v; want nothing", name, did, err)
		}
		// A v1 directory that turns up again cannot take the taken name.
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
		v1State(t, dir)
		if did, err := SetAside(dir); did != nil || err == nil || !strings.Contains(err.Error(), aside+" is already there") {
			t.Errorf("%s: with %s taken SetAside said %q, %v; want it to stop and say so", name, aside, did, err)
		}
		if what := foreign(t, dir); what == "" {
			t.Errorf("%s: the refused move changed the directory", name)
		}
	}
}
