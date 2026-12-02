package git

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// An engine that stops cancels the git commands it has running. One that is
// killed while it holds the index's lock leaves index.lock behind, and every
// later command in that worktree fails with "File exists" for good: the
// soak's seed 101 retried a publish 838 times against one. A cancelled
// command is told to stop, so git takes its lock away with it.
func TestACancelledCommandLeavesNoIndexLock(t *testing.T) {
	r, _ := newRepo(t)
	holding := filepath.Join(t.TempDir(), "holding")
	// `commit -a` keeps the index locked while its pre-commit hook runs.
	hook := "#!/bin/sh\ntouch " + holding + "\nexec sleep 20 >/dev/null 2>&1\n"
	if err := os.WriteFile(filepath.Join(r.Dir, ".git", "hooks", "pre-commit"), []byte(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	sh(t, r.Dir, "echo two > a.txt")
	ctx, cancel := context.WithCancel(bg)
	done := make(chan error, 1)
	go func() {
		_, err := git(ctx, r.Dir, "commit", "-a", "-m", "second")
		done <- err
	}()
	lock := filepath.Join(r.Dir, ".git", "index.lock")
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(time.Millisecond) {
		if _, err := os.Stat(holding); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the commit never reached its hook")
		}
	}
	if _, err := os.Stat(lock); err != nil {
		t.Fatalf("the commit does not hold the index's lock in its hook, so this test tests nothing: %v", err)
	}
	cancel()
	if err := <-done; err == nil {
		t.Fatal("the cancelled commit succeeded")
	}
	if _, err := os.Stat(lock); err == nil {
		t.Error("the cancelled command left index.lock: the next command in this worktree fails")
	}
	if _, err := git(bg, r.Dir, "commit", "-q", "--no-verify", "-a", "-m", "second"); err != nil {
		t.Errorf("the next command failed: %v", err)
	}
}
