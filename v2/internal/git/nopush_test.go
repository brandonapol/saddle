package git

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// in runs a shell command in dir with env added, as a turn's CLI would.
func in(dir string, env []string, command string) (string, error) {
	cmd := exec.Command("sh", "-c", command)
	cmd.Dir, cmd.Env = dir, append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// In NoPush's environment every way of pushing to origin fails with
// saddle's message, however the owner's config spells origin, and the rest
// of git works; outside it the engine's push goes through.
func TestNoPushRefusesAPushToOriginAndNothingElse(t *testing.T) {
	for name, configure := range map[string]string{
		"a plain origin":       "true",
		"a pushurl":            "git config remote.origin.pushurl $ORIGIN",
		"two pushurls":         "git config remote.origin.pushurl $ORIGIN && git config --add remote.origin.pushurl $ORIGIN/",
		"an insteadOf":         "git config remote.origin.url short:origin.git && git config url.$(dirname $ORIGIN)/.insteadOf short:",
		"the owner's env too":  "true",
		"no origin to push to": "git remote remove origin",
	} {
		t.Run(name, func(t *testing.T) {
			r, origin := newRepo(t)
			w, err := r.Create(bg, 1, "a task")
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("ORIGIN", origin)
			sh(t, r.Dir, configure)
			if name == "the owner's env too" { // config the owner's environment already holds is kept
				t.Setenv("GIT_CONFIG_COUNT", "1")
				t.Setenv("GIT_CONFIG_KEY_0", "user.name")
				t.Setenv("GIT_CONFIG_VALUE_0", "the owner")
			}
			env, err := r.NoPush(bg)
			if err != nil {
				t.Fatal(err)
			}
			if name == "no origin to push to" {
				if !slices.Equal(env, []string{"GIT_CONFIG_COUNT=0"}) {
					t.Errorf("env = %q; want no config", env)
				}
				return
			}
			script := filepath.Join(t.TempDir(), "push.sh")
			if err := os.WriteFile(script, []byte("#!/bin/sh\ngit push origin HEAD\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			for _, push := range []string{
				"git push origin HEAD", "git -C . push -u origin HEAD", "command git push --force origin HEAD", "sh " + script,
				"git push --all", "git push " + origin + " HEAD", "git push $(git config remote.origin.url) HEAD:refs/heads/saddle/x",
			} {
				if name == "an insteadOf" && strings.Contains(push, origin) {
					continue // only the URL as the repo's config spells it is rewritten
				}
				out, err := in(w.Dir, env, "echo more >> b.txt && git add . && git commit -q -m work && "+push)
				if err == nil || !strings.Contains(out, "fatal: '"+NoPushURL+"' does not appear to be a git repository") {
					t.Errorf("%s: %v\n%s\nwant it refused with saddle's message", push, err, out)
				}
			}
			if pushed := sh(t, origin, "git branch --list 'saddle/*'"); pushed != "" {
				t.Fatalf("origin has %s; want no push to have got through", pushed)
			}
			// Everything but a push to origin works, a push elsewhere included.
			out, err := in(w.Dir, env, "git status --short && git fetch origin && git rebase origin/main && (git config user.name || true) &&"+
				" git init -q --bare ../elsewhere.git && git push -q ../elsewhere.git HEAD:refs/heads/x && git -C ../elsewhere.git rev-parse x")
			if err != nil {
				t.Errorf("git in a turn's environment: %v\n%s", err, out)
			}
			if name == "the owner's env too" && !strings.Contains(out, "the owner") {
				t.Errorf("the owner's GIT_CONFIG_KEY_0 was lost:\n%s", out)
			}
			if err := r.Push(bg, w); err != nil {
				t.Fatalf("the engine's push: %v", err)
			}
			if head(t, origin, w.Branch) != head(t, w.Dir, "HEAD") {
				t.Error("the engine's push did not reach origin")
			}
		})
	}
}

// What a determined agent can still do: this is a guard against habit, not
// a sandbox. Each of these pushes; the test keeps the list honest.
func TestNoPushDoesNotStopAnAgentThatWorksAroundIt(t *testing.T) {
	r, origin := newRepo(t)
	w, err := r.Create(bg, 1, "a task")
	if err != nil {
		t.Fatal(err)
	}
	commit(t, w, "echo mine > b.txt")
	env, err := r.NoPush(bg)
	if err != nil {
		t.Fatal(err)
	}
	for _, push := range []string{
		"env -u GIT_CONFIG_COUNT git push origin HEAD:refs/heads/saddle/unset",
		"git -c remote.origin.pushurl=" + origin + " push origin HEAD:refs/heads/saddle/dash-c",
		"git push file://" + origin + " HEAD:refs/heads/saddle/another-spelling",
	} {
		if out, err := in(w.Dir, env, push); err != nil {
			t.Errorf("%s: %v\n%s\nit no longer gets through: say so in the docs", push, err, out)
		}
	}
}

// The directories a commit in a worktree needs are the worktree's own git
// directory and three of the shared one's, not its hooks or config.
func TestCommitDirs(t *testing.T) {
	r, _ := newRepo(t)
	w, err := r.Create(bg, 1, "a task")
	if err != nil {
		t.Fatal(err)
	}
	git := filepath.Join(r.Dir, ".git")
	want := []string{filepath.Join(git, "worktrees", filepath.Base(w.Dir)), filepath.Join(git, "objects"), filepath.Join(git, "refs"), filepath.Join(git, "logs")}
	if got, err := r.CommitDirs(bg, w.Dir); err != nil || !slices.Equal(got, want) {
		t.Errorf("CommitDirs = %q, %v; want %q", got, err, want)
	}
}
