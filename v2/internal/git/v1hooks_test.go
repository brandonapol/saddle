package git

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// v1Script is a hook as v1 wrote it, its first lines copied from a real one.
// The binary it names runs no v1 command: every call of it fails.
func v1Script(name, why, hooks string) string {
	return "#!/bin/sh\n# saddle refguard: " + why + ".\n" +
		"# Written by saddle; reinstalling overwrites it. A repo hook that was\n" +
		"# here lives at " + name + ".pre-saddle and runs after saddle's check.\n" +
		"bin='/bin/false'\norig='" + hooks + "/" + name + ".pre-saddle'\n" +
		"[ -x \"$bin\" ] && { \"$bin\" refguard \"$@\" || exit 1; }\n[ -x \"$orig\" ] || exit 0\nexec \"$orig\" \"$@\"\n"
}

func TestV1HooksAreRemovedByTheirMarkerAndTheReposOwnPutBack(t *testing.T) {
	r, _ := newRepo(t)
	hooks := filepath.Join(r.Dir, ".git", "hooks")
	own := "#!/bin/sh\n# the repo's own hook\nexit 0\n"
	files := map[string]string{
		"pre-commit":            v1Script("pre-commit", "a hookless task commits only files no other task claims", hooks),
		"pre-commit.pre-saddle": own, // the hook v1 found there and kept
		"pre-push":              v1Script("pre-push", "only the merge train pushes saddle's branches", hooks),
		"reference-transaction": v1Script("reference-transaction", "only the merge train moves saddle's branches", hooks),
		// The repo's own, under a name v1 uses and with v1's words past the
		// second line: neither makes it v1's.
		"commit-msg":             "#!/bin/sh\n# checks the message\n# saddle refguard: quoted, not a marker\nexit 0\n",
		"post-merge.pre-saddle":  own, // kept by someone, with no v1 hook beside it
		"pre-rebase":             v1Script("pre-rebase", "v1's marker under a name it did not use", hooks),
		"pre-rebase.pre-saddle":  v1Script("pre-rebase", "a hook of v1's kept as if the repo's (#691)", hooks),
		"post-commit.pre-saddle": "",
	}
	if err := os.MkdirAll(hooks, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(hooks, name), []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// With v1's hooks in place and its binary gone, a commit fails.
	if out, err := run(bg, r.Dir, "git", "commit", "-q", "--allow-empty", "-m", "blocked"); err == nil {
		t.Fatalf("a commit passed v1's hooks: %s", out)
	}
	at := func(names ...string) string {
		for i, n := range names {
			names[i] = filepath.Join(hooks, n)
		}
		return strings.Join(names, "\n")
	}
	if got := strings.Join(r.V1Hooks(bg), "\n"); got != at("pre-commit", "pre-push", "pre-rebase", "reference-transaction") {
		t.Errorf("v1's hooks are\n%s", got)
	}
	if p := r.Preflight(bg, false); len(p.V1Hooks) != 4 || p.V1Branch {
		t.Errorf("the preflight read %+v; want v1's four hooks and no branch of v1's", p)
	}
	did, err := r.RemoveV1Hooks(bg)
	want := []string{
		"removed " + at("pre-commit") + ": v1's hook",
		"restored " + at("pre-commit") + " from " + at("pre-commit.pre-saddle") + ": the repo's own hook",
		"removed " + at("pre-push") + ": v1's hook",
		"removed " + at("pre-rebase") + ": v1's hook",
		"removed " + at("reference-transaction") + ": v1's hook",
	}
	if err != nil || strings.Join(did, "\n") != strings.Join(want, "\n") {
		t.Errorf("RemoveV1Hooks said, %v:\n%s\nwant:\n%s", err, strings.Join(did, "\n"), strings.Join(want, "\n"))
	}
	left, _ := os.ReadDir(hooks)
	var names []string
	for _, f := range left {
		if !strings.HasSuffix(f.Name(), ".sample") { // git's own
			names = append(names, f.Name())
		}
	}
	if got := strings.Join(names, " "); got != "commit-msg post-commit.pre-saddle post-merge.pre-saddle pre-commit" {
		t.Errorf("the hooks directory holds %s", got)
	}
	for _, name := range []string{"pre-commit", "commit-msg", "post-merge.pre-saddle"} {
		want := own
		if name == "commit-msg" {
			want = files[name]
		}
		if text, _ := os.ReadFile(filepath.Join(hooks, name)); string(text) != want {
			t.Errorf("%s is now %q; want the repo's own hook as it was", name, text)
		}
	}
	if fi, err := os.Stat(filepath.Join(hooks, "pre-commit")); err != nil || fi.Mode().Perm()&0o100 == 0 {
		t.Errorf("the hook put back cannot be run: %v", err)
	}
	// A second run finds nothing, and git works again.
	if did, err := r.RemoveV1Hooks(bg); err != nil || did != nil {
		t.Errorf("a second run said %q, %v; want nothing", did, err)
	}
	sh(t, r.Dir, "git commit -q --allow-empty -m free && git branch saddle/integration && git push -q origin main")
	if p := r.Preflight(bg, false); p.V1Hooks != nil || !p.V1Branch {
		t.Errorf("the preflight read %+v; want no hooks of v1's, and its branch", p)
	}
	// A directory that is not the top of a checkout has no hooks to remove.
	if did, err := (Repo{Dir: filepath.Join(r.Dir, ".git", "hooks")}).RemoveV1Hooks(bg); err != nil || did != nil {
		t.Errorf("below the checkout RemoveV1Hooks said %q, %v", did, err)
	}
}
