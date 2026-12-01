package git

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// The forge rebases a pushed branch onto a base that moved (`gh pr
// update-branch --rebase`). Until the worktree adopts that, a push from it
// is refused; after, the worker's next commit goes on top of it.
func TestAdoptTakesWhatTheForgePutOnTheBranch(t *testing.T) {
	r, origin := newRepo(t)
	w, err := r.Create(bg, 11, "adopt")
	if err != nil {
		t.Fatal(err)
	}
	commit(t, w, "echo mine > b.txt")
	if err := r.Push(bg, w); err != nil {
		t.Fatal(err)
	}
	if err := r.Adopt(bg, w); err != nil || head(t, w.Dir, "HEAD") != head(t, origin, w.Branch) {
		t.Fatalf("adopting a branch origin has not moved: %v", err)
	}
	pushElsewhere(t, origin, "main", "echo base > c.txt")
	sh(t, t.TempDir(), "git clone -q "+origin+" . && git checkout -q "+w.Branch+" && git rebase -q main && git push -q --force origin "+w.Branch)
	rebased := head(t, origin, w.Branch)

	commit(t, w, "echo unpushed > d.txt")
	if err := r.Push(bg, w); !errors.Is(err, ErrRemoteMoved) {
		t.Fatalf("before adopting: %v, want ErrRemoteMoved", err)
	}
	if err := os.WriteFile(filepath.Join(w.Dir, "b.txt"), []byte("half done\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := r.Adopt(bg, w); err != nil {
		t.Fatal(err)
	}
	// The forge's commits are under the worktree's own, and nothing is lost.
	if head(t, w.Dir, "HEAD~1") != rebased || sh(t, w.Dir, "cat c.txt d.txt b.txt") != "base\nunpushed\nhalf done" {
		t.Errorf("after adopting: HEAD~1 is %s, want %s; files: %s", head(t, w.Dir, "HEAD~1"), rebased, sh(t, w.Dir, "cat c.txt d.txt b.txt"))
	}
	sh(t, w.Dir, "git checkout -q b.txt")
	if err := r.Push(bg, w); err != nil || head(t, origin, w.Branch) != head(t, w.Dir, "HEAD") {
		t.Errorf("the push after adopting: %v", err)
	}

	// A branch origin no longer has (its PR merged) is nothing to adopt.
	sh(t, origin, "git branch -D "+w.Branch)
	if err := r.Adopt(bg, w); err != nil {
		t.Errorf("adopting a branch origin deleted: %v", err)
	}
}
