package fake

import (
	"testing"

	"github.com/brandonapol/saddle/v2/internal/forge"
)

// Merge is `gh pr merge` with no --auto: it merges what the rules allow now
// and refuses the rest. It never waits.
func TestMergeNowIsHeldToTheReposRules(t *testing.T) {
	f := New(protected())
	n := open(t, f, "saddle/t1")
	head := get(t, f, n).HeadSHA
	if err := f.Merge(ctx, n, head, forge.Squash); err == nil {
		t.Fatal("merged with the required checks pending")
	}
	green(f, n)
	if err := f.Merge(ctx, n, "stale", forge.Squash); err == nil {
		t.Error("merged against a stale head")
	}
	if err := f.Merge(ctx, n, head, forge.Rebase); err == nil {
		t.Error("merged with a method the repo does not allow")
	}
	if err := f.Merge(ctx, n, head, forge.Squash); err != nil || get(t, f, n).State != forge.Merged {
		t.Errorf("green and allowed: %v, %s", err, get(t, f, n).State)
	}
}

// The case #996 is about: a repo that requires no checks merges a PR whose
// CI has not finished, or is red. The forge will not wait, so saddle must.
func TestARepoThatRequiresNoChecksMergesBeforeCI(t *testing.T) {
	f := New(forge.Settings{Base: "main", Methods: []forge.Method{forge.Squash}, AutoMerge: true})
	n := open(t, f, "saddle/t1")
	if pr := get(t, f, n); len(pr.Checks) != 1 || pr.Checks[0].Required || pr.Checks[0].State != forge.Pending {
		t.Fatalf("checks = %+v; want one pending check that is not required", pr.Checks)
	}
	automerge(t, f, n)
	if get(t, f, n).State != forge.Merged {
		t.Error("auto-merge waited for a check the repo does not require")
	}
	m := open(t, f, "saddle/t2")
	f.SetCheck(m, "ci", forge.Failed)
	if err := f.Merge(ctx, m, get(t, f, m).HeadSHA, forge.Squash); err != nil || get(t, f, m).State != forge.Merged {
		t.Errorf("a plain merge with a red, unrequired check: %v", err)
	}
}
