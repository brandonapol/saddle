package store

import (
	"os"
	"path/filepath"
	"testing"
)

func TestInitKeepsWhatIsThere(t *testing.T) {
	repo := t.TempDir()
	dir := filepath.Join(repo, StateDir)
	exclude := filepath.Join(repo, ".git", "info", "exclude")
	if err := os.MkdirAll(filepath.Dir(exclude), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exclude, []byte("*.swp"), 0o644); err != nil { // no final newline
		t.Fatal(err)
	}
	if err := Init(dir, "first\n"); err != nil {
		t.Fatal(err)
	}
	if err := Init(dir, "second\n"); err != nil {
		t.Fatal(err)
	}
	if text, _ := os.ReadFile(filepath.Join(dir, "config.toml")); string(text) != "first\n" {
		t.Errorf("config.toml is %q: a second init must not overwrite the owner's config", text)
	}
	if text, _ := os.ReadFile(exclude); string(text) != "*.swp\n/.saddle2/\n" {
		t.Errorf("exclude is %q, want the owner's line kept and the state directory added once", text)
	}
	// Outside a git checkout there is nothing to exclude it from.
	lone := filepath.Join(t.TempDir(), "state")
	if err := Init(lone, "x"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(lone), ".git")); err == nil {
		t.Error("init made a .git directory")
	}
}
