package git

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
)

var bg = context.Background()

// sh runs a shell command in dir and returns its output.
func sh(t *testing.T, dir, command string) string {
	t.Helper()
	out, err := run(bg, dir, "sh", "-c", command)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// newRepo makes a bare origin with one commit on main and a clone of it,
// the main checkout. Nothing outside t.TempDir() is read or written: the
// user's and the system's git config are switched off.
func newRepo(t *testing.T) (r Repo, origin string) {
	t.Helper()
	for k, v := range map[string]string{
		"GIT_CONFIG_GLOBAL": os.DevNull, "GIT_CONFIG_SYSTEM": os.DevNull,
		"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.com",
		"GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@example.com",
	} {
		t.Setenv(k, v)
	}
	root := t.TempDir()
	origin = filepath.Join(root, "origin.git")
	sh(t, root, "git init -q --bare -b main origin.git && git clone -q origin.git main 2>/dev/null")
	r = Repo{Dir: filepath.Join(root, "main"), Worktrees: filepath.Join(root, "worktrees")}
	sh(t, r.Dir, "git checkout -q -b main && echo .env > .gitignore && echo one > a.txt && git add . && git commit -q -m first && git push -q origin main")
	return r, origin
}

// pushElsewhere commits to branch from a second clone and pushes it: the
// rest of the world moving origin.
func pushElsewhere(t *testing.T, origin, branch, command string) {
	t.Helper()
	dir := t.TempDir()
	sh(t, dir, "git clone -q "+origin+" . && git checkout -q "+branch+" && "+command+" && git add -A && git commit -q -m elsewhere && git push -q origin "+branch)
}

func commit(t *testing.T, w Worktree, command string) {
	t.Helper()
	sh(t, w.Dir, command+" && git add -A && git commit -q -m work")
}

func head(t *testing.T, dir, ref string) string {
	t.Helper()
	return sh(t, dir, "git rev-parse "+ref)
}

func TestTaskLife(t *testing.T) {
	r, origin := newRepo(t)
	w, err := r.Create(bg, 14, "Add the thing!")
	if err != nil {
		t.Fatal(err)
	}
	if w.Branch != "saddle/t14-add-the-thing" || w.Dir != filepath.Join(r.Worktrees, "t14-add-the-thing") {
		t.Fatalf("got %+v", w)
	}
	commit(t, w, "echo new > b.txt")
	pushElsewhere(t, origin, "main", "echo two > c.txt")

	conflicts, err := r.Rebase(bg, w)
	if err != nil || conflicts != nil {
		t.Fatalf("clean rebase: %v, %v", conflicts, err)
	}
	if got := sh(t, w.Dir, "git merge-base HEAD origin/main"); got != head(t, origin, "main") {
		t.Fatal("the branch is not on top of origin's main")
	}
	files, err := r.ChangedFiles(bg, w)
	if err != nil || !reflect.DeepEqual(files, []string{"b.txt"}) {
		t.Fatalf("changed files: %v, %v", files, err)
	}
	for i := 0; i < 2; i++ { // the second push has nothing to send
		if err := r.Push(bg, w); err != nil {
			t.Fatal(err)
		}
	}
	if head(t, origin, w.Branch) != head(t, w.Dir, "HEAD") {
		t.Fatal("origin does not have the pushed head")
	}
	// A fix on the same branch, rebased again, replaces what was pushed.
	commit(t, w, "echo fix >> b.txt")
	pushElsewhere(t, origin, "main", "echo three > d.txt")
	if conflicts, err := r.Rebase(bg, w); err != nil || conflicts != nil {
		t.Fatalf("second rebase: %v, %v", conflicts, err)
	}
	if err := r.Push(bg, w); err != nil {
		t.Fatal(err)
	}
	if head(t, origin, w.Branch) != head(t, w.Dir, "HEAD") {
		t.Fatal("origin does not have the rebased head")
	}
	sh(t, w.Dir, "echo junk > uncommitted.txt")
	for i := 0; i < 2; i++ { // the second finds nothing to remove
		if err := r.Remove(bg, w); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(w.Dir); !os.IsNotExist(err) {
		t.Fatalf("the worktree is still there: %v", err)
	}
	if branchExists(bg, r.Dir, "refs/heads/"+w.Branch) {
		t.Fatal("the local branch is still there")
	}
}

func TestCreateCutsFromFreshBaseNotAnotherBranch(t *testing.T) {
	r, origin := newRepo(t)
	other, err := r.Create(bg, 1, "other")
	if err != nil {
		t.Fatal(err)
	}
	commit(t, other, "echo other > other.txt")
	// The main checkout sits on unpushed work of its own, and origin moved.
	sh(t, r.Dir, "git checkout -q -b local && echo l > l.txt && git add . && git commit -q -m local")
	pushElsewhere(t, origin, "main", "echo two > c.txt")

	w, err := r.Create(bg, 2, "mine")
	if err != nil {
		t.Fatal(err)
	}
	if head(t, w.Dir, "HEAD") != head(t, origin, "main") {
		t.Fatal("the branch was not cut from origin's main as it is now")
	}
	if out := sh(t, w.Dir, "git rev-parse --abbrev-ref @{upstream} 2>&1 || true"); !strings.Contains(out, "no upstream") {
		t.Fatalf("the branch tracks %q; it should track nothing", out)
	}
}

func TestCreateTwiceRunsSetupOnceAndCopiesIncluded(t *testing.T) {
	r, _ := newRepo(t)
	sh(t, r.Dir, "echo SECRET=1 > .env && mkdir -p cfg && echo x > cfg/local.ini")
	r.Include = []string{".env", "cfg", "missing.txt", "a.txt"}
	r.Setup = "test -f allowed && echo ran >> setup.log"

	if _, err := r.Create(bg, 3, "setup"); err == nil || !strings.Contains(err.Error(), "[worktree] setup") {
		t.Fatalf("a failing setup command should fail Create, got %v", err)
	}
	dir := filepath.Join(r.Worktrees, "t3-setup")
	sh(t, dir, "touch allowed")
	var w Worktree
	for i := 0; i < 3; i++ { // the first retries the setup; the rest change nothing
		var err error
		if w, err = r.Create(bg, 3, "setup"); err != nil {
			t.Fatal(err)
		}
	}
	if got := sh(t, w.Dir, "cat setup.log"); got != "ran" {
		t.Fatalf("setup ran %q, want once", got)
	}
	if got := sh(t, w.Dir, "cat .env cfg/local.ini a.txt"); got != "SECRET=1\nx\none" {
		t.Fatalf("included files: %q", got)
	}
	r.Include = []string{"../outside"}
	if _, err := r.Create(bg, 4, "escape"); err == nil {
		t.Fatal("an include path outside the repo should be refused")
	}
}

func TestCreateAgainAfterTheDirectoryWasDeletedKeepsTheBranch(t *testing.T) {
	r, _ := newRepo(t)
	w, err := r.Create(bg, 5, "gone")
	if err != nil {
		t.Fatal(err)
	}
	commit(t, w, "echo kept > kept.txt")
	want := head(t, w.Dir, "HEAD")
	if err := os.RemoveAll(w.Dir); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Create(bg, 5, "gone"); err != nil {
		t.Fatal(err)
	}
	if head(t, w.Dir, "HEAD") != want {
		t.Fatal("the branch's commit was lost")
	}
}

func TestConcurrentCreate(t *testing.T) {
	r, _ := newRepo(t)
	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = r.Create(bg, int64(i+1), "")
		}()
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
	if got := sh(t, r.Dir, "git branch --list 'saddle/*' | wc -l"); strings.TrimSpace(got) != "4" {
		t.Fatalf("%s branches, want 4 (saddle/t1 … saddle/t4)", got)
	}
}

func TestRebaseConflictAbortsAndNamesTheFiles(t *testing.T) {
	r, origin := newRepo(t)
	w, err := r.Create(bg, 6, "conflict")
	if err != nil {
		t.Fatal(err)
	}
	commit(t, w, "echo mine > a.txt && echo fine > b.txt")
	before := head(t, w.Dir, "HEAD")
	pushElsewhere(t, origin, "main", "echo theirs > a.txt")

	for i := 0; i < 2; i++ { // the same answer twice, the branch untouched
		conflicts, err := r.Rebase(bg, w)
		if err != nil || !reflect.DeepEqual(conflicts, []string{"a.txt"}) {
			t.Fatalf("got %v, %v; want [a.txt]", conflicts, err)
		}
		if head(t, w.Dir, "HEAD") != before || sh(t, w.Dir, "git status --porcelain") != "" {
			t.Fatal("the aborted rebase changed the worktree")
		}
		if sh(t, w.Dir, "git symbolic-ref --short HEAD") != w.Branch {
			t.Fatal("a rebase is still in progress")
		}
	}
	// A rebase a crash left half done is cleared by the next call.
	sh(t, w.Dir, "git rebase origin/main >/dev/null 2>&1 || true")
	commit2 := "echo theirs > a.txt && git add a.txt && GIT_EDITOR=true git rebase --continue >/dev/null"
	if conflicts, err := r.Rebase(bg, w); err != nil || len(conflicts) != 1 {
		t.Fatalf("after a half-done rebase: %v, %v", conflicts, err)
	}
	// The worker resolves it in its own worktree; then it is clean.
	sh(t, w.Dir, "git rebase origin/main >/dev/null 2>&1 || true; "+commit2)
	if conflicts, err := r.Rebase(bg, w); err != nil || conflicts != nil {
		t.Fatalf("after the fix: %v, %v", conflicts, err)
	}
}

func TestRebaseRegeneratesALockfileInsteadOfMergingIt(t *testing.T) {
	r, origin := newRepo(t)
	// mod/lock.sum is built from mod/deps/*. Both sides add a dependency.
	const tidy = "cat deps/* | sort > lock.sum"
	pushElsewhere(t, origin, "main", "mkdir -p mod/deps && cd mod && echo base > deps/base && "+tidy)
	r.Regenerate = map[string]string{"lock.sum": tidy}
	w, err := r.Create(bg, 7, "lock")
	if err != nil {
		t.Fatal(err)
	}
	commit(t, w, "cd mod && echo mine > deps/mine && "+tidy)
	commit(t, w, "echo later > later.txt")
	pushElsewhere(t, origin, "main", "cd mod && echo theirs > deps/theirs && "+tidy)

	conflicts, err := r.Rebase(bg, w)
	if err != nil || conflicts != nil {
		t.Fatalf("got %v, %v; want a clean rebase", conflicts, err)
	}
	if got := sh(t, w.Dir, "cat mod/lock.sum"); got != "base\nmine\ntheirs" {
		t.Fatalf("lock.sum = %q", got)
	}
	if sh(t, w.Dir, "git status --porcelain") != "" || sh(t, w.Dir, "git rev-list --count origin/main..HEAD") != "2" {
		t.Fatal("the rebase did not finish with both commits on top of base")
	}

	// A real conflict beside the lockfile is still a conflict.
	commit(t, w, "echo mine > a.txt && cd mod && echo more > deps/more && "+tidy)
	pushElsewhere(t, origin, "main", "echo theirs > a.txt && cd mod && echo other > deps/other && "+tidy)
	if conflicts, err := r.Rebase(bg, w); err != nil || !reflect.DeepEqual(conflicts, []string{"a.txt"}) {
		t.Fatalf("got %v, %v; want [a.txt]", conflicts, err)
	}
	// A regenerate command that fails is an error, and the rebase is aborted.
	r.Regenerate = map[string]string{"mod/*.sum": "exit 3", "a.txt": "echo both > a.txt"}
	if _, err := r.Rebase(bg, w); err == nil || !strings.Contains(err.Error(), "[merge] regenerate") {
		t.Fatalf("got %v, want the regenerate failure", err)
	}
	if sh(t, w.Dir, "git symbolic-ref --short HEAD") != w.Branch {
		t.Fatal("a rebase is still in progress")
	}
}

func TestPushLeaseRefusesWhenTheRemoteMoved(t *testing.T) {
	r, origin := newRepo(t)
	w, err := r.Create(bg, 8, "lease")
	if err != nil {
		t.Fatal(err)
	}
	commit(t, w, "echo mine > b.txt")
	if err := r.Push(bg, w); err != nil {
		t.Fatal(err)
	}
	pushElsewhere(t, origin, w.Branch, "echo theirs > c.txt")
	theirs := head(t, origin, w.Branch)
	commit(t, w, "echo more >> b.txt")
	for i := 0; i < 2; i++ {
		if err := r.Push(bg, w); !errors.Is(err, ErrRemoteMoved) {
			t.Fatalf("got %v, want ErrRemoteMoved", err)
		}
	}
	if head(t, origin, w.Branch) != theirs {
		t.Fatal("the refused push replaced the remote branch")
	}

	// A branch origin already has, that this repo never saw, is not replaced:
	// the worktree is made from it (#1029), so the push adds to what is there.
	sh(t, origin, "git branch saddle/t9-taken main")
	pushElsewhere(t, origin, "saddle/t9-taken", "echo theirs > c.txt")
	theirs = head(t, origin, "saddle/t9-taken")
	taken, err := r.Create(bg, 9, "taken")
	if err != nil {
		t.Fatal(err)
	}
	commit(t, taken, "echo mine > b.txt")
	if err := r.Push(bg, taken); err != nil {
		t.Fatal(err)
	}
	if sh(t, origin, "git merge-base --is-ancestor "+theirs+" saddle/t9-taken; echo $?") != "0" {
		t.Fatal("the push replaced commits that were on origin's branch")
	}
}

func TestRemoveAfterTheDirectoryWasDeletedByHand(t *testing.T) {
	r, _ := newRepo(t)
	w, err := r.Create(bg, 10, "by hand")
	if err != nil {
		t.Fatal(err)
	}
	commit(t, w, "echo x > b.txt")
	if err := os.RemoveAll(w.Dir); err != nil {
		t.Fatal(err)
	}
	if err := r.Remove(bg, w); err != nil {
		t.Fatal(err)
	}
	if branchExists(bg, r.Dir, "refs/heads/"+w.Branch) {
		t.Fatal("the local branch is still there")
	}
	if got := sh(t, r.Dir, "git worktree list | wc -l"); strings.TrimSpace(got) != "1" {
		t.Fatalf("%s worktrees are registered, want only the main checkout", got)
	}
	// A plain directory where the worktree was is not a worktree: nothing
	// is run in the checkout around it.
	stray := Worktree{Branch: "saddle/t11", Dir: filepath.Join(r.Dir, "sub")}
	sh(t, r.Dir, "mkdir sub")
	if _, err := r.Rebase(bg, stray); err == nil || !strings.Contains(err.Error(), "no worktree") {
		t.Fatalf("got %v, want no worktree", err)
	}
	if err := r.Remove(bg, stray); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(r.Dir, "a.txt")); err != nil {
		t.Fatal("Remove touched the main checkout")
	}
}

func TestNetworkCallsStopAtTheDeadline(t *testing.T) {
	r, _ := newRepo(t)
	ctx, cancel := context.WithCancel(bg)
	cancel()
	if _, err := r.Create(ctx, 12, "late"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Create: got %v, want context.Canceled", err)
	}
	if err := r.Push(ctx, Worktree{Branch: "saddle/t12-late"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("Push: got %v, want context.Canceled", err)
	}
	r.Timeout = 1 // a nanosecond: a context without a deadline gets one
	if _, err := r.Rebase(bg, Worktree{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Rebase: got %v, want context.DeadlineExceeded", err)
	}
}

// Preflight reads what doctor asks of git, and changes nothing: the push is
// a dry run.
func TestPreflightReadsAndChangesNothing(t *testing.T) {
	r, origin := newRepo(t)
	state := func() string {
		return sh(t, origin, "git for-each-ref") + sh(t, r.Dir, "git for-each-ref && git status --porcelain")
	}
	before := state()
	p := r.Preflight(bg, true)
	if !strings.HasPrefix(p.Version, "git version 2.") || p.Err != nil || p.Dirty != 0 || p.Signing || p.Base != nil || p.Push != nil {
		t.Errorf("a clean checkout of a repo with its base: %+v", p)
	}
	if after := state(); after != before {
		t.Errorf("Preflight changed the repo or its origin:\n%s\nwas\n%s", after, before)
	}

	sh(t, r.Dir, "echo two > a.txt && echo new > untracked.txt && git config commit.gpgsign true")
	r.Base = "trunk"
	if p = r.Preflight(bg, true); p.Dirty != 1 || !p.Signing || p.Base == nil || p.Push != nil {
		t.Errorf("one changed file, signing on, no trunk on origin: %+v", p)
	}
	// Without network origin is not asked: one that is gone is not noticed.
	sh(t, r.Dir, "git remote set-url origin "+filepath.Join(t.TempDir(), "gone.git"))
	if p = r.Preflight(bg, false); p.Base != nil || p.Push != nil || p.Dirty != 1 {
		t.Errorf("local only: %+v", p)
	}
	if p = r.Preflight(bg, true); p.Base == nil || p.Push == nil {
		t.Errorf("origin is gone, and Preflight says %+v", p)
	}
	if p = (Repo{Dir: filepath.Join(r.Dir, "nowhere")}).Preflight(bg, true); p.Err == nil {
		t.Errorf("git cannot run in a directory that is not there, and Preflight says %+v", p)
	}
}

func TestSlug(t *testing.T) {
	for title, want := range map[string]string{
		"":                            "",
		"Fix: the TUI's reader (#12)": "fix-the-tui-s-reader-12",
		"  --  ":                      "",
		"v2: worktrees and branches: one per task, cut from fresh main": "v2-worktrees-and-branches-one-per-task-c",
		"ünïcode only → ok": "n-code-only-ok",
	} {
		if got := slug(title); got != want {
			t.Errorf("slug(%q) = %q, want %q", title, got, want)
		}
	}
}
