package git

import (
	"fmt"
	"sync"
	"testing"
)

// The engine removes each merged task's worktree in an action of its own,
// so a forge read that finds many PRs merged removes many at once. Each
// `git branch -D` takes the repo's packed-refs lock, and git gives up on it
// after a second: in the soak's seed 208 thirteen of them failed together
// with "Unable to create packed-refs.lock". Removing is one at a time.
func TestManyWorktreesAreRemovedAtOnce(t *testing.T) {
	r, _ := newRepo(t)
	const n = 24
	var ws []Worktree
	for id := int64(1); id <= n; id++ {
		w, err := r.Create(bg, id, "a task")
		if err != nil {
			t.Fatal(err)
		}
		commit(t, w, fmt.Sprintf("echo %d > f%d.txt", id, id))
		ws = append(ws, w)
	}
	sh(t, r.Dir, "git pack-refs --all") // the branches are in packed-refs, as after any gc
	// A git that holds packed-refs.lock for longer than another waits for it.
	sh(t, r.Dir, "git config core.packedRefsTimeout 0")
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i, w := range ws {
		wg.Go(func() { errs[i] = r.Remove(bg, w) })
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("removing %s: %v", ws[i].Branch, err)
		}
	}
	if left := sh(t, r.Dir, "git branch --list 'saddle/*'"); left != "" {
		t.Errorf("branches left:\n%s", left)
	}
}
