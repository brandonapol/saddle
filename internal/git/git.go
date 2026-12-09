package git

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Repo is the main checkout and the config that says how its tasks'
// worktrees are made and rebased. Its remote is always origin.
type Repo struct {
	Dir        string            // the main checkout
	Base       string            // the base branch; main when empty
	Worktrees  string            // the directory that holds one worktree per task
	Setup      string            // [worktree] setup: a shell command run once in a fresh worktree
	Include    []string          // [worktree] include: ignored files to copy from the main checkout
	Regenerate map[string]string // [merge] regenerate: path pattern -> the command that rebuilds it
	Timeout    time.Duration     // for a network call whose context has no deadline; 2 minutes when zero
}

// Worktree is one task's branch and directory: the branch and worktree
// columns of its row.
type Worktree struct {
	Branch string
	Dir    string
}

// ErrRemoteMoved is returned by Push when the branch on origin is not where
// this repo last saw it, so the push was refused.
var ErrRemoteMoved = errors.New("the branch on origin moved since it was last seen")

// setupMarker, in a worktree's own git directory, says its include files
// were copied and its setup command ran. It goes away with the worktree.
const setupMarker = "saddle-setup-done"

// fetchMu keeps two tasks from updating origin/<base> at once, which git
// refuses with "cannot lock ref".
var fetchMu, removeMu sync.Mutex

func (r Repo) base() string {
	if r.Base == "" {
		return "main"
	}
	return r.Base
}

// run runs one command in dir and returns its trimmed output. Git never
// prompts, never opens an editor, and never inherits a repository from the
// environment (as it would when saddle is run from a git hook).
func run(ctx context.Context, dir, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	for _, kv := range os.Environ() {
		switch key, _, _ := strings.Cut(kv, "="); key {
		case "GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR":
		default:
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Env = append(cmd.Env, "GIT_TERMINAL_PROMPT=0", "GIT_EDITOR=true", "LC_ALL=C")
	// A cancelled command is told to stop and killed only if it does not:
	// git killed outright leaves its index.lock, which fails every later
	// command in that worktree.
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 5 * time.Second
	out, err := cmd.CombinedOutput()
	text := strings.TrimSpace(string(out))
	if err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return text, fmt.Errorf("%s %s (in %s): %w: %s", name, strings.Join(args, " "), dir, err, text)
	}
	return text, nil
}

// git runs git in dir. A command that fails on a stale index.lock in a
// task's worktree has the lock removed and is run once more.
func git(ctx context.Context, dir string, args ...string) (string, error) {
	args = append([]string{"-c", "core.quotePath=false"}, args...)
	count := func(by int) bool {
		flightMu.Lock()
		defer flightMu.Unlock()
		inFlight[dir] += by
		return inFlight[dir] == 0
	}
	count(1)
	out, err := run(ctx, dir, "git", args...)
	if alone := count(-1); alone && err != nil && ctx.Err() == nil {
		if lock := staleLock(err.Error()); lock != "" && os.Remove(lock) == nil {
			return run(ctx, dir, "git", args...)
		}
	}
	return out, err
}

// inFlight counts this process's git commands by the directory they run in.
var (
	flightMu sync.Mutex
	inFlight = map[string]int{}
	lockPath = regexp.MustCompile(`Unable to create '(.*/\.git/worktrees/[^/]+/index\.lock)': File exists`)
)

// staleLock is the index.lock a failed command names, when it is one a git
// that was killed outright left in a task's worktree: older than a minute,
// which no command of saddle's takes to write an index. The caller has
// checked that no git of this process is running there. The main
// checkout's lock is the owner's, and is never returned.
func staleLock(failure string) string {
	m := lockPath.FindStringSubmatch(failure)
	if m == nil {
		return ""
	}
	if info, err := os.Stat(m[1]); err != nil || time.Since(info.ModTime()) < time.Minute {
		return ""
	}
	return m[1]
}

// CommitDirs are the directories a commit in a worktree writes outside it:
// the worktree's own git directory, and objects, refs and logs in the one
// every worktree shares. The repo's hooks and config are not among them.
func (r Repo) CommitDirs(ctx context.Context, worktree string) ([]string, error) {
	out, err := lines(git(ctx, worktree, "rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir"))
	if err != nil || len(out) != 2 {
		return nil, err
	}
	return []string{out[0], filepath.Join(out[1], "objects"), filepath.Join(out[1], "refs"), filepath.Join(out[1], "logs")}, nil
}

// NoPushURL is where a push from inside a turn goes: nowhere. Git prints it,
// so it says what to do instead.
const NoPushURL = "/saddle: an agent does not push. Call the finish tool and saddle checks, pushes and opens the PR"

// NoPush is the environment that makes a push to origin fail inside a turn,
// whatever command spells it, without a hook and without touching the
// owner's git config: git reads config from GIT_CONFIG_KEY_<n>, after any
// the environment already holds. Every URL of origin, as the repo's config
// spells it, is rewritten for pushes to NoPushURL, so `git push <that url>`
// fails as `git push origin` does, and a remote with another URL (a test's
// scratch origin) is left alone. A pushurl is cleared first: git would push
// to it as well.
func (r Repo) NoPush(ctx context.Context) ([]string, error) {
	out, err := git(ctx, r.Dir, "config", "--get-regexp", `^remote\.origin\.(push)?url$`)
	if err != nil && out != "" { // with no output, origin has no URL: nothing to push to
		return nil, err
	}
	n, _ := strconv.Atoi(os.Getenv("GIT_CONFIG_COUNT"))
	var env []string
	set := func(key, value string) {
		env = append(env, fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", n, key), fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", n, value))
		n++
	}
	if strings.Contains(out, "remote.origin.pushurl ") {
		set("remote.origin.pushurl", "")
	}
	for _, line := range strings.Split(out, "\n") {
		if _, url, ok := strings.Cut(line, " "); ok {
			set("url."+NoPushURL+".pushInsteadOf", url)
		}
	}
	return append(env, "GIT_CONFIG_COUNT="+strconv.Itoa(n)), nil
}

func lines(out string, err error) ([]string, error) {
	if err != nil || out == "" {
		return nil, err
	}
	return strings.Split(out, "\n"), nil
}

// deadline gives a network call a deadline when its caller set none.
func (r Repo) deadline(ctx context.Context) (context.Context, context.CancelFunc) {
	if _, ok := ctx.Deadline(); ok {
		return ctx, func() {}
	}
	if r.Timeout > 0 {
		return context.WithTimeout(ctx, r.Timeout)
	}
	return context.WithTimeout(ctx, 2*time.Minute)
}

// fetch moves origin/<base> to where origin has it now.
func (r Repo) fetch(ctx context.Context) error {
	ctx, cancel := r.deadline(ctx)
	defer cancel()
	fetchMu.Lock()
	defer fetchMu.Unlock()
	b := r.base()
	_, err := git(ctx, r.Dir, "fetch", "origin", "+refs/heads/"+b+":refs/remotes/origin/"+b)
	return err
}

// onOrigin fetches a branch and reports whether origin has it.
func (r Repo) onOrigin(ctx context.Context, branch string) bool {
	ctx, cancel := r.deadline(ctx)
	defer cancel()
	fetchMu.Lock()
	defer fetchMu.Unlock()
	_, err := git(ctx, r.Dir, "fetch", "origin", "+refs/heads/"+branch+":refs/remotes/origin/"+branch)
	return err == nil
}

// present reports whether w.Dir is the top of a worktree. A plain directory
// there would make git act on the checkout around it, so every call that
// changes a worktree asks first.
func (w Worktree) present(ctx context.Context) bool {
	top, err := git(ctx, w.Dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return false
	}
	a, _ := filepath.EvalSymlinks(top)
	b, _ := filepath.EvalSymlinks(w.Dir)
	return a != "" && a == b
}

func branchExists(ctx context.Context, dir, ref string) bool {
	_, err := git(ctx, dir, "rev-parse", "--verify", "--quiet", ref)
	return err == nil
}

// slug turns a title into the readable tail of a branch name.
func slug(title string) string {
	var b strings.Builder
	for _, c := range strings.ToLower(title) {
		if b.Len() >= 40 {
			break
		}
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') {
			b.WriteRune(c)
		} else if b.Len() > 0 && !strings.HasSuffix(b.String(), "-") {
			b.WriteByte('-')
		}
	}
	return strings.Trim(b.String(), "-")
}

// Create fetches and makes the task's worktree on a new branch
// saddle/t<id>-<slug> cut from origin/<base>, never from another task's
// branch. Then, once per worktree, it copies the include files and runs the
// setup command. Called again it finds what is already there and finishes
// what is missing; a branch that outlived its worktree is checked out again
// with its commits.
func (r Repo) Create(ctx context.Context, id int64, title string) (Worktree, error) {
	if r.Worktrees == "" {
		return Worktree{}, errors.New("git.Repo.Worktrees is not set")
	}
	name := fmt.Sprintf("t%d", id)
	if s := slug(title); s != "" {
		name += "-" + s
	}
	w := Worktree{Branch: "saddle/" + name, Dir: filepath.Join(r.Worktrees, name)}
	if err := r.fetch(ctx); err != nil {
		return w, err
	}
	if !w.present(ctx) {
		// Forget a worktree whose directory was deleted by hand.
		if _, err := git(ctx, r.Dir, "worktree", "prune"); err != nil {
			return w, err
		}
		args := []string{"worktree", "add", "--no-track", "-b", w.Branch, w.Dir, "origin/" + r.base()}
		if branchExists(ctx, r.Dir, "refs/heads/"+w.Branch) {
			args = []string{"worktree", "add", w.Dir, w.Branch}
		} else if r.onOrigin(ctx, w.Branch) { // a closed task that is retried: its commits are there
			args[len(args)-1] = "origin/" + w.Branch
		}
		if _, err := git(ctx, r.Dir, args...); err != nil {
			return w, err
		}
	}
	gitDir, err := git(ctx, w.Dir, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return w, err
	}
	marker := filepath.Join(gitDir, setupMarker)
	if _, err := os.Stat(marker); err == nil {
		return w, nil
	}
	if err := r.copyIncluded(w.Dir); err != nil {
		return w, err
	}
	if r.Setup != "" {
		if _, err := run(ctx, w.Dir, "sh", "-c", r.Setup); err != nil {
			return w, fmt.Errorf("[worktree] setup: %w", err)
		}
	}
	return w, os.WriteFile(marker, nil, 0o644)
}

// copyIncluded copies each [worktree] include path (a file, a directory or
// a glob, relative to the main checkout) into the worktree at dst. It never
// replaces a file the worktree already has.
func (r Repo) copyIncluded(dst string) error {
	for _, pattern := range r.Include {
		if !filepath.IsLocal(pattern) {
			return fmt.Errorf("[worktree] include %q is not a path inside the repo", pattern)
		}
		matches, err := filepath.Glob(filepath.Join(r.Dir, pattern))
		if err != nil {
			return fmt.Errorf("[worktree] include %q: %w", pattern, err)
		}
		for _, src := range matches {
			rel, err := filepath.Rel(r.Dir, src)
			if err != nil {
				return err
			}
			to := filepath.Join(dst, rel)
			if _, err := os.Lstat(to); err == nil {
				continue
			}
			info, err := os.Stat(src)
			if err != nil {
				return err
			}
			if info.IsDir() {
				err = os.CopyFS(to, os.DirFS(src))
			} else if err = os.MkdirAll(filepath.Dir(to), 0o755); err == nil {
				var data []byte
				if data, err = os.ReadFile(src); err == nil {
					err = os.WriteFile(to, data, info.Mode().Perm())
				}
			}
			if err != nil {
				return fmt.Errorf("[worktree] include %q: %w", pattern, err)
			}
		}
	}
	return nil
}

// regenerate returns the command that rebuilds file, or "". A pattern
// without a slash matches the file's name in any directory (go.sum).
func (r Repo) regenerate(file string) string {
	for pattern, command := range r.Regenerate {
		target := file
		if !strings.Contains(pattern, "/") {
			target = path.Base(file)
		}
		if ok, _ := path.Match(pattern, target); ok {
			return command
		}
	}
	return ""
}

// Rebase fetches and rebases the task's branch onto origin/<base>. It
// returns nil when the branch is now on top of base. When files conflict it
// aborts, leaving the branch as it was, and returns them. A conflict in a
// file with a [merge] regenerate command is not a conflict: the command
// rebuilds the file, in the file's directory, from base's copy.
func (r Repo) Rebase(ctx context.Context, w Worktree) (conflicts []string, err error) {
	if err := r.fetch(ctx); err != nil {
		return nil, err
	}
	if !w.present(ctx) {
		return nil, fmt.Errorf("no worktree at %s", w.Dir)
	}
	_, _ = git(ctx, w.Dir, "rebase", "--abort") // one a crash left half done
	_, err = git(ctx, w.Dir, "rebase", "origin/"+r.base())
	for err != nil {
		unmerged, lerr := lines(git(ctx, w.Dir, "diff", "--name-only", "--diff-filter=U"))
		for _, f := range unmerged {
			if r.regenerate(f) == "" {
				conflicts = append(conflicts, f)
			}
		}
		if lerr == nil && len(unmerged) > 0 && len(conflicts) == 0 {
			for _, f := range unmerged {
				if lerr = r.rebuild(ctx, w, f); lerr != nil {
					break
				}
			}
			if lerr == nil {
				_, err = git(ctx, w.Dir, "rebase", "--continue")
				continue
			}
		}
		// Abort with a context of its own: a cancelled ctx must not leave
		// the worktree in the middle of a rebase.
		abort, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		_, aerr := git(abort, w.Dir, "rebase", "--abort")
		cancel()
		switch {
		case len(conflicts) > 0 && aerr == nil:
			sort.Strings(conflicts)
			return conflicts, nil
		case lerr != nil:
			return nil, lerr
		}
		return nil, errors.Join(err, aerr)
	}
	return nil, nil
}

// rebuild resolves a conflicted generated file: take base's copy, run the
// file's command, stage the result.
func (r Repo) rebuild(ctx context.Context, w Worktree, file string) error {
	// Base's copy is "ours" in a rebase. It is missing when base deleted the
	// file; the command then starts from the task's copy.
	_, _ = git(ctx, w.Dir, "checkout", "--ours", "--", file)
	command := r.regenerate(file)
	if _, err := run(ctx, filepath.Join(w.Dir, filepath.Dir(file)), "sh", "-c", command); err != nil {
		return fmt.Errorf("[merge] regenerate %s: %w", file, err)
	}
	_, err := git(ctx, w.Dir, "add", "-A", "--", file)
	return err
}

// ChangedFiles lists the files the task's branch changed since it left
// base, as of the last fetch. It needs no network and no worktree.
func (r Repo) ChangedFiles(ctx context.Context, w Worktree) ([]string, error) {
	return lines(git(ctx, r.Dir, "diff", "--name-only", "origin/"+r.base()+"..."+w.Branch))
}

// Head is the tip of a task's worktree, as publishing reads it.
type Head struct {
	Branch  string   // what the worktree has checked out
	Tree    string   // the tree hash of its last commit
	Dirty   []string // `git status --porcelain`: what is changed or new and not committed
	Commits []string // each commit ahead of origin/<base>, its whole message, oldest first
}

// Head reads the tip of the task's worktree. It needs no network.
func (r Repo) Head(ctx context.Context, w Worktree) (h Head, err error) {
	if h.Dirty, err = lines(git(ctx, w.Dir, "status", "--porcelain")); err != nil {
		return h, err
	}
	if h.Branch, err = git(ctx, w.Dir, "rev-parse", "--abbrev-ref", "HEAD"); err != nil {
		return h, err
	}
	if h.Tree, err = git(ctx, w.Dir, "rev-parse", "HEAD^{tree}"); err != nil {
		return h, err
	}
	log, err := git(ctx, w.Dir, "log", "--reverse", "-z", "--format=%B", "origin/"+r.base()+"..HEAD")
	for _, msg := range strings.Split(log, "\x00") {
		if msg = strings.TrimSpace(msg); msg != "" {
			h.Commits = append(h.Commits, msg)
		}
	}
	return h, err
}

// Push sends the task's branch to origin, replacing what is there only if
// origin's branch is where this repo last saw it (its own last push, or
// absent). Otherwise nothing is pushed and the error is ErrRemoteMoved.
// Pushing a branch that is already there succeeds.
func (r Repo) Push(ctx context.Context, w Worktree) error {
	ctx, cancel := r.deadline(ctx)
	defer cancel()
	seen, _ := git(ctx, r.Dir, "rev-parse", "--verify", "--quiet", "refs/remotes/origin/"+w.Branch)
	ref := "refs/heads/" + w.Branch
	_, err := git(ctx, r.Dir, "push", "--porcelain", "--force-with-lease="+ref+":"+seen, "origin", ref+":"+ref)
	if err != nil && strings.Contains(err.Error(), "(stale info)") {
		return fmt.Errorf("%w: %w", ErrRemoteMoved, err)
	}
	return err
}

// Conflicts fetches and lists the files in which the task's branch conflicts
// with origin/<base>, with base's head. It merges in memory: no worktree and
// no branch is touched.
func (r Repo) Conflicts(ctx context.Context, w Worktree) (base string, files []string, err error) {
	if err = r.fetch(ctx); err != nil {
		return "", nil, err
	}
	if base, err = git(ctx, r.Dir, "rev-parse", "origin/"+r.base()); err != nil {
		return "", nil, err
	}
	// It prints the merged tree and then, when it exits 1, the conflicted files.
	out, err := git(ctx, r.Dir, "merge-tree", "--write-tree", "--name-only", "--no-messages", base, w.Branch)
	if _, rest, _ := strings.Cut(out, "\n"); err != nil && rest != "" {
		return base, strings.Split(rest, "\n"), nil
	}
	return base, nil, err
}

// Divergence says a worktree and its branch on origin each have what the
// other lacks, and that Adopt left the worktree as it was.
type Divergence struct{ Local, Remote string }

// Adopt fetches the task's branch from origin and, when the worktree has
// nothing of its own, puts it on what is there. After the forge updated the
// branch (UpdateBranch), or someone pushed to it or rewrote it, origin's
// head may not be one the worktree has, and Push would refuse as
// ErrRemoteMoved. It changes nothing when origin has nothing new, or no such
// branch. It never rebases: a worktree that is clean and on a commit saddle
// pushed or saw on origin moves to origin's head, and anything else (commits
// origin never had, or uncommitted work) is the worker's, and is reported as
// a Divergence.
func (r Repo) Adopt(ctx context.Context, w Worktree) (*Divergence, error) {
	ctx, cancel := r.deadline(ctx)
	defer cancel()
	remote := "refs/remotes/origin/" + w.Branch
	fetchMu.Lock()
	_, err := git(ctx, r.Dir, "fetch", "origin", "+refs/heads/"+w.Branch+":"+remote)
	fetchMu.Unlock()
	if err != nil {
		if strings.Contains(err.Error(), "couldn't find remote ref") {
			return nil, nil
		}
		return nil, err
	}
	if _, err := git(ctx, w.Dir, "merge-base", "--is-ancestor", remote, "HEAD"); err == nil {
		return nil, nil
	}
	local, err := git(ctx, w.Dir, "rev-parse", "HEAD")
	if err != nil {
		return nil, err
	}
	theirs, err := git(ctx, w.Dir, "rev-parse", remote)
	if err != nil {
		return nil, err
	}
	changes, err := git(ctx, w.Dir, "status", "--porcelain")
	if err != nil {
		return nil, err
	}
	diverged := &Divergence{Local: local, Remote: theirs}
	if changes != "" {
		return diverged, nil
	}
	// Everything the worktree has is origin's, or was: it is behind, not apart.
	if _, err := git(ctx, w.Dir, "merge-base", "--is-ancestor", "HEAD", remote); err != nil {
		seen, _ := git(ctx, r.Dir, "log", "-g", "--format=%H", remote)
		if !slices.Contains(strings.Fields(seen), local) {
			return diverged, nil
		}
	}
	_, err = git(ctx, w.Dir, "reset", "--hard", theirs)
	return nil, err
}

// Remove deletes the task's worktree, with anything uncommitted in it, and
// its local branch. Either may already be gone. The branch on origin is the
// forge's to delete. One at a time: deleting a branch takes the repo's
// packed-refs lock, which git waits a second for and then fails.
func (r Repo) Remove(ctx context.Context, w Worktree) error {
	removeMu.Lock()
	defer removeMu.Unlock()
	if w.present(ctx) {
		if _, err := git(ctx, r.Dir, "worktree", "remove", "--force", w.Dir); err != nil {
			return err
		}
	}
	if _, err := git(ctx, r.Dir, "worktree", "prune"); err != nil {
		return err
	}
	if !branchExists(ctx, r.Dir, "refs/heads/"+w.Branch) {
		return nil
	}
	_, err := git(ctx, r.Dir, "branch", "-D", w.Branch)
	return err
}

// Preflight is what doctor reads from git. Reading it changes neither the
// repo nor the remote: the push is a dry run that runs no hook.
type Preflight struct {
	Version         string   // what `git version` printed
	Dirty           int      // tracked files with uncommitted changes in the main checkout
	Signing         bool     // commit.gpgsign is on
	Err, Base, Push error    // git cannot be run; origin lacks the base branch; origin would refuse a push
	V1Hooks         []string // the hooks v1 left
	V1Branch        bool     // v1's saddle/integration is still a branch here
}

// Preflight reads it. Without network it asks origin nothing.
func (r Repo) Preflight(ctx context.Context, network bool) (p Preflight) {
	if p.Version, p.Err = git(ctx, r.Dir, "version"); p.Err != nil {
		return p
	}
	changed, _ := lines(git(ctx, r.Dir, "status", "--porcelain", "--untracked-files=no"))
	sign, _ := git(ctx, r.Dir, "config", "--type=bool", "--get", "commit.gpgsign")
	_, none := git(ctx, r.Dir, "rev-parse", "--verify", "--quiet", "refs/heads/saddle/integration")
	p.V1Hooks, p.V1Branch = r.V1Hooks(ctx), none == nil
	if p.Dirty, p.Signing = len(changed), sign == "true"; !network {
		return p
	}
	ctx, cancel := r.deadline(ctx)
	defer cancel()
	_, p.Base = git(ctx, r.Dir, "ls-remote", "--exit-code", "origin", "refs/heads/"+r.base())
	_, p.Push = git(ctx, r.Dir, "push", "--dry-run", "--no-verify", "origin", "HEAD:refs/heads/saddle/doctor")
	return p
}

// v1Own is where v1 kept the repo's own hook, beside the one it wrote.
const v1Own = ".pre-saddle"

// v1Hook reports whether v1 wrote the hook at path: its second line is v1's
// marker. The name is never the test.
func v1Hook(path string) bool {
	text, _ := os.ReadFile(path)
	return strings.HasPrefix(string(text), "#!/bin/sh\n# saddle refguard:")
}

// DefaultBranch is the branch origin's HEAD names as this checkout last saw
// it, or "" when it never did (a checkout that was not cloned). It asks
// nothing off the machine.
func (r Repo) DefaultBranch(ctx context.Context) string {
	head, err := git(ctx, r.Dir, "symbolic-ref", "--short", "refs/remotes/origin/HEAD")
	if err != nil {
		return ""
	}
	return strings.TrimPrefix(head, "origin/")
}

// OriginURL is origin's URL, or "" when the checkout has no origin.
func (r Repo) OriginURL(ctx context.Context) string {
	u, _ := git(ctx, r.Dir, "remote", "get-url", "origin")
	return u
}

// V1Hooks lists, by path, the git hooks v1 wrote in the checkout. They call
// v1's commands on every commit, push and ref update. A directory that is
// not the top of a checkout has none.
func (r Repo) V1Hooks(ctx context.Context) (paths []string) {
	if _, err := os.Stat(filepath.Join(r.Dir, ".git")); err != nil {
		return nil
	}
	dir, _ := git(ctx, r.Dir, "rev-parse", "--path-format=absolute", "--git-path", "hooks")
	all, _ := os.ReadDir(dir)
	for _, f := range all {
		if path := filepath.Join(dir, f.Name()); !strings.HasSuffix(path, v1Own) && v1Hook(path) {
			paths = append(paths, path)
		}
	}
	return paths
}

// RemoveV1Hooks removes each of them, for `init`, and puts back the repo's
// own hook where v1 kept one. It says what it did, a line each.
func (r Repo) RemoveV1Hooks(ctx context.Context) (did []string, err error) {
	for _, path := range r.V1Hooks(ctx) {
		if err := os.Remove(path); err != nil {
			return did, err
		}
		did = append(did, "removed "+path+": v1's hook")
		if own := path + v1Own; v1Hook(own) {
			err = os.Remove(own) // v1 kept a hook of its own there (#691)
		} else if err = os.Rename(own, path); err == nil {
			did = append(did, "restored "+path+" from "+own+": the repo's own hook")
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return did, err
		}
	}
	return did, nil
}
