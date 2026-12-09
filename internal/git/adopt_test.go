package git

import (
	"os"
	"path/filepath"
	"strings"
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
	if d, err := r.Adopt(bg, w); err != nil || d != nil || head(t, w.Dir, "HEAD") != head(t, origin, w.Branch) {
		t.Fatalf("adopting a branch origin has not moved: %v", err)
	}
	pushElsewhere(t, origin, "main", "echo base > c.txt")
	sh(t, t.TempDir(), "git clone -q "+origin+" . && git checkout -q "+w.Branch+" && git rebase -q main && git push -q --force origin "+w.Branch)
	rebased := head(t, origin, w.Branch)

	// Nothing local but what saddle pushed: the worktree takes origin's head.
	if d, err := r.Adopt(bg, w); err != nil || d != nil || head(t, w.Dir, "HEAD") != rebased {
		t.Fatalf("adopting the forge's rebase: %v, HEAD %s, want %s", err, head(t, w.Dir, "HEAD"), rebased)
	}
	commit(t, w, "echo next > d.txt")
	if err := r.Push(bg, w); err != nil || head(t, origin, w.Branch) != head(t, w.Dir, "HEAD") {
		t.Errorf("the push after adopting: %v", err)
	}

	// A branch origin no longer has (its PR merged) is nothing to adopt.
	sh(t, origin, "git branch -D "+w.Branch)
	if _, err := r.Adopt(bg, w); err != nil {
		t.Errorf("adopting a branch origin deleted: %v", err)
	}
}

// A teammate amends the commit saddle pushed and force-pushes it. The
// worktree has nothing of its own, so it takes origin's copy: replaying its
// old copy of the commit onto the new one conflicts with itself (#1051).
func TestAdoptTakesABranchSomeoneRewrote(t *testing.T) {
	r, origin := newRepo(t)
	w, err := r.Create(bg, 12, "rewritten")
	if err != nil {
		t.Fatal(err)
	}
	commit(t, w, "echo mine > b.txt")
	if err := r.Push(bg, w); err != nil {
		t.Fatal(err)
	}
	sh(t, t.TempDir(), "git clone -q "+origin+" . && git checkout -q "+w.Branch+" && echo theirs > b.txt && git add -A && git commit -q --amend -m amended && git push -q --force origin "+w.Branch)
	if d, err := r.Adopt(bg, w); err != nil || d != nil {
		t.Fatalf("Adopt = %+v, %v; want nil, nil", d, err)
	}
	if head(t, w.Dir, "HEAD") != head(t, origin, w.Branch) || sh(t, w.Dir, "cat b.txt") != "theirs" {
		t.Errorf("the worktree is not on origin's head")
	}
}

// A worktree with commits origin never had, or with uncommitted work, keeps
// them: Adopt rebases nothing and says the two have diverged.
func TestAdoptLeavesADivergedWorktreeAlone(t *testing.T) {
	for _, dirty := range []bool{false, true} {
		r, origin := newRepo(t)
		w, err := r.Create(bg, 13, "diverged")
		if err != nil {
			t.Fatal(err)
		}
		commit(t, w, "echo mine > b.txt")
		if err := r.Push(bg, w); err != nil {
			t.Fatal(err)
		}
		if dirty {
			if err := os.WriteFile(filepath.Join(w.Dir, "wip.txt"), []byte("half done\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		} else {
			commit(t, w, "echo unpushed > b.txt")
		}
		sh(t, t.TempDir(), "git clone -q "+origin+" . && git checkout -q "+w.Branch+" && echo theirs > b.txt && git add -A && git commit -q --amend -m amended && git push -q --force origin "+w.Branch)
		before, status := head(t, w.Dir, "HEAD"), sh(t, w.Dir, "git status --porcelain")
		d, err := r.Adopt(bg, w)
		if err != nil || d == nil || d.Local != before || d.Remote != head(t, origin, w.Branch) {
			t.Fatalf("dirty=%v: Adopt = %+v, %v; want a divergence of %s and origin's head", dirty, d, err, before)
		}
		if head(t, w.Dir, "HEAD") != before || sh(t, w.Dir, "git status --porcelain") != status {
			t.Errorf("dirty=%v: the worktree was touched", dirty)
		}
		if _, err := os.Stat(strings.TrimSpace(sh(t, w.Dir, "git rev-parse --git-path rebase-merge"))); err == nil {
			t.Errorf("dirty=%v: a rebase was run", dirty)
		}
	}
}
