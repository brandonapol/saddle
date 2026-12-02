package git

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func plant(t *testing.T, lock string, age time.Duration) {
	t.Helper()
	if err := os.WriteFile(lock, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-age)
	if err := os.Chtimes(lock, at, at); err != nil {
		t.Fatal(err)
	}
}

// A git that was killed outright (the engine was, or the power went) leaves
// index.lock in the task's worktree, and every later command there fails
// with "File exists" for good (#1029). A lock older than a minute, with no
// git of this engine running in that worktree, is removed and the command
// run once more. A young lock may be another git's, and the main checkout's
// lock is never saddle's to remove.
func TestAStaleIndexLockInAWorktreeIsRemovedAndTheCommandRunAgain(t *testing.T) {
	r, _ := newRepo(t)
	w, err := r.Create(bg, 1, "a task")
	if err != nil {
		t.Fatal(err)
	}
	commit(t, w, "echo two > b.txt")
	gitDir := sh(t, w.Dir, "git rev-parse --absolute-git-dir")
	lock := filepath.Join(gitDir, "index.lock")

	plant(t, lock, 2*time.Second)
	if _, err := git(bg, w.Dir, "reset", "-q", "--hard"); err == nil || !strings.Contains(err.Error(), "index.lock") {
		t.Fatalf("with a lock two seconds old the command gave %v; want git's own failure: it may be another git's", err)
	}
	plant(t, lock, 2*time.Minute)
	if _, err := git(bg, w.Dir, "reset", "-q", "--hard"); err != nil {
		t.Errorf("with a lock two minutes old: %v; want it removed and the command run again", err)
	}
	if _, err := os.Stat(lock); err == nil {
		t.Error("the stale lock is still there")
	}

	main := filepath.Join(r.Dir, ".git", "index.lock")
	plant(t, main, 2*time.Minute)
	if _, err := git(bg, r.Dir, "reset", "-q", "--hard"); err == nil {
		t.Error("a lock in the main checkout was removed: that one is never saddle's")
	}
	if _, err := os.Stat(main); err != nil {
		t.Errorf("the main checkout's lock is gone: %v", err)
	}
}

// A closed task's worktree and local branch are removed. When it is retried
// the worktree is made again from its branch on origin, with its commits;
// a branch that never reached origin is cut from base afresh.
func TestAWorktreeIsMadeAgainFromItsBranchOnOrigin(t *testing.T) {
	r, _ := newRepo(t)
	pushed, err := r.Create(bg, 1, "pushed")
	if err != nil {
		t.Fatal(err)
	}
	commit(t, pushed, "echo two > b.txt")
	if err := r.Push(bg, pushed); err != nil {
		t.Fatal(err)
	}
	local, err := r.Create(bg, 2, "local")
	if err != nil {
		t.Fatal(err)
	}
	commit(t, local, "echo three > c.txt")
	for _, w := range []Worktree{pushed, local} {
		if err := r.Remove(bg, w); err != nil {
			t.Fatal(err)
		}
	}
	if pushed, err = r.Create(bg, 1, "pushed"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(pushed.Dir, "b.txt")); err != nil {
		t.Errorf("the worktree made again lacks the commit that is on origin: %v", err)
	}
	if err := r.Push(bg, pushed); err != nil {
		t.Errorf("the branch made from origin cannot be pushed: %v", err)
	}
	if local, err = r.Create(bg, 2, "local"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(local.Dir, "c.txt")); err == nil {
		t.Error("the branch that never reached origin came back with its commit")
	}
	if files, err := r.ChangedFiles(bg, local); err != nil || len(files) != 0 {
		t.Errorf("the worktree cut afresh differs from base: %v, %v", files, err)
	}
}
