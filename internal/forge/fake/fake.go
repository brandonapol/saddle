// Package fake is an in-memory forge for tests. It behaves like GitHub where
// saddle depends on it: a PR with auto-merge on merges once its required
// checks are green and the repo's rules are met, and merging one PR leaves
// the others behind base. Tests script everything else: CI results,
// conflicts, reviews, pushes, issues and who labelled them.
package fake

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/brandonapol/saddle/internal/forge"
)

// Actor is the user the fake acts as when saddle adds or removes a label.
const Actor = "saddle"

// Forge is the fake. The zero value is not usable; call New.
type Forge struct {
	// Heads, when set before use, tells the fake the pushed head of a branch
	// (a test with a real git repo reads it from there). A changed head is a
	// push: checks start again.
	Heads func(branch string) string
	// Lands, when set before use, is asked to put a PR's branch into base
	// when the fake merges it (a test with a real git repo merges it there).
	// False means the branch conflicts: the PR is Conflicting and stays open.
	Lands func(pr forge.PR) bool

	mu       sync.Mutex
	settings forge.Settings
	prs      map[int64]*forge.PR
	issues   map[int64]*forge.Issue
	events   map[int64][]forge.LabelEvent
	perms    map[string]forge.Permission
	logs     map[string]string
	fail     map[string]error
	seen     map[int64]string // the last head Heads reported, by PR
	rejects  map[int64][]string
	base     []forge.Check
	rate     forge.Rate
	ci       forge.CheckState
	next     int64
	runs     int
	calls    []string
}

var _ forge.Forge = (*Forge)(nil)

// New returns a fake forge for a repo with these settings. CI stays pending
// until the test reports a result.
func New(s forge.Settings) *Forge {
	return &Forge{settings: s, ci: forge.Pending, next: 1, prs: map[int64]*forge.PR{}, issues: map[int64]*forge.Issue{},
		events: map[int64][]forge.LabelEvent{}, perms: map[string]forge.Permission{}, logs: map[string]string{},
		fail: map[string]error{}, seen: map[int64]string{}, rejects: map[int64][]string{}}
}

// script runs a test's change under the lock.
func (f *Forge) script(fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn()
}

// SetSettings changes the repo's settings: branch protection, the merge
// queue switch, allowed methods.
func (f *Forge) SetSettings(s forge.Settings) { f.script(func() { f.settings = s }) }

// SetCI makes every CI run from now on end at once in state. Pending, the
// default, leaves each run waiting for SetCheck.
func (f *Forge) SetCI(state forge.CheckState) { f.script(func() { f.ci = state }) }

// SetCheck reports one check's result on a PR, adding the check if new.
func (f *Forge) SetCheck(n int64, name string, state forge.CheckState) {
	f.script(func() {
		pr := f.prs[n]
		i := slices.IndexFunc(pr.Checks, func(c forge.Check) bool { return c.Name == name })
		if i < 0 {
			pr.Checks = append(pr.Checks, forge.Check{Name: name, Required: slices.Contains(f.settings.RequiredChecks, name)})
			i = len(pr.Checks) - 1
		}
		pr.Checks[i].State = state
	})
}

// FailInQueue makes these checks fail in the merge queue for a PR, whatever
// they say on its head: the queue removes the PR each time it gets there.
// With no checks the queue takes it again.
func (f *Forge) FailInQueue(n int64, checks ...string) { f.script(func() { f.rejects[n] = checks }) }

// SetMergeable makes a PR conflict with base, or stop conflicting.
func (f *Forge) SetMergeable(n int64, m forge.Mergeable) { f.script(func() { f.prs[n].Mergeable = m }) }

// SetReview records a review decision on a PR.
func (f *Forge) SetReview(n int64, r forge.Review) { f.script(func() { f.prs[n].Review = r }) }

// Push records a push to a PR's branch: a new head, and CI starts again.
func (f *Forge) Push(n int64, sha string) { f.script(func() { f.newHead(f.prs[n], sha) }) }

// MergeByHand merges a PR as an admin would, whatever the rules say.
func (f *Forge) MergeByHand(n int64) { f.script(func() { f.merge(f.prs[n]) }) }

// Close closes a PR without merging it.
func (f *Forge) Close(n int64) { f.script(func() { f.prs[n].State = forge.Closed }) }

// SetBaseChecks sets the checks on base's head.
func (f *Forge) SetBaseChecks(checks ...forge.Check) { f.script(func() { f.base = checks }) }

// SetPermission sets a user's access. Unknown users have none.
func (f *Forge) SetPermission(user string, p forge.Permission) {
	f.script(func() { f.perms[user] = p })
}

// SetLog sets the failed log of a check on a PR.
func (f *Forge) SetLog(n int64, check, log string) {
	f.script(func() { f.logs[fmt.Sprint(n, check)] = log })
}

// SetRate sets the rate-limit reading.
func (f *Forge) SetRate(r forge.Rate) { f.script(func() { f.rate = r }) }

// Fail makes a method, named as in forge.Forge, return err until it is
// cleared with nil.
func (f *Forge) Fail(method string, err error) { f.script(func() { f.fail[method] = err }) }

// AddIssue opens an issue and returns its number. Its labels are recorded
// as added by its author.
func (f *Forge) AddIssue(i forge.Issue) (n int64) {
	f.script(func() {
		labels := i.Labels
		i.Number, i.Open, i.Labels = f.next, true, nil
		f.next++
		f.issues[i.Number] = &i
		for _, l := range labels {
			f.label(i.Number, l, i.Author, true)
		}
		n = i.Number
	})
	return n
}

// EditIssue changes an issue: its body and editor, or whether it is open.
func (f *Forge) EditIssue(n int64, fn func(*forge.Issue)) { f.script(func() { fn(f.issues[n]) }) }

// Label adds or removes a label on an issue or PR as actor.
func (f *Forge) Label(n int64, label, actor string, add bool) {
	f.script(func() { f.label(n, label, actor, add) })
}

// Calls lists the forge methods called so far, with their arguments.
func (f *Forge) Calls() (calls []string) {
	f.script(func() { calls = slices.Clone(f.calls) })
	return calls
}

// CIRuns counts the CI runs started: one per new PR and one per new head.
func (f *Forge) CIRuns() (runs int) {
	f.script(func() { runs = f.runs })
	return runs
}

// newHead starts a CI run on a new head: the required checks, or one check
// named "ci" where the repo requires none. An empty sha makes one up.
func (f *Forge) newHead(pr *forge.PR, sha string) {
	f.runs++
	if sha == "" {
		sha = fmt.Sprintf("%040x", f.runs)
	}
	pr.HeadSHA, pr.Checks, pr.QueueFailed = sha, nil, nil
	names := f.settings.RequiredChecks
	if len(names) == 0 {
		names = []string{"ci"}
	}
	for _, name := range names {
		pr.Checks = append(pr.Checks, forge.Check{Name: name, State: f.ci, Required: len(f.settings.RequiredChecks) > 0})
	}
}

// merge puts a PR into base. Where the repo requires up to date, every
// other open PR is now behind.
func (f *Forge) merge(pr *forge.PR) {
	if f.Lands != nil && !f.Lands(clone(*pr)) {
		pr.Mergeable = forge.Conflicting
		return
	}
	pr.State, pr.AutoMerge, pr.InQueue = forge.Merged, false, false
	for _, other := range f.open() {
		other.Behind = f.settings.UpToDate
	}
}

func (f *Forge) open() []*forge.PR {
	var out []*forge.PR
	for _, pr := range f.prs {
		if pr.State == forge.Open {
			out = append(out, pr)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Number < out[j].Number })
	return out
}

// settle is the forge acting by itself: it notices pushes, then merges
// every PR that has auto-merge on and meets the repo's rules, oldest first.
// A merge queue brings a PR up to date itself; without one, a PR that is
// behind waits.
func (f *Forge) settle() {
	for _, pr := range f.open() {
		if f.Heads != nil {
			if sha := f.Heads(pr.Head); sha != "" && sha != f.seen[pr.Number] {
				f.seen[pr.Number] = sha
				f.newHead(pr, sha)
			}
		}
		if failed := f.rejects[pr.Number]; pr.AutoMerge && f.mergeable(pr) && f.settings.MergeQueue && len(failed) > 0 {
			pr.AutoMerge, pr.InQueue = false, false
			for _, name := range failed {
				pr.QueueFailed = append(pr.QueueFailed, forge.Check{Name: name, State: forge.Failed, Required: true})
			}
		} else if pr.AutoMerge && f.mergeable(pr) {
			f.merge(pr)
		}
	}
}

// mergeable reports whether the repo's rules let a PR merge now.
func (f *Forge) mergeable(pr *forge.PR) bool {
	s := f.settings
	return !pr.Draft && pr.Mergeable != forge.Conflicting && forge.Rollup(pr.Checks, true) == forge.Passed &&
		(s.Reviews == 0 || pr.Review == forge.Approved) && (s.MergeQueue || !pr.Behind)
}

// call runs one forge method: under the lock, recorded, failing as scripted,
// with the forge settling before and after.
func call[T any](f *Forge, method string, fn func() (T, error), args ...any) (T, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, fmt.Sprintf("%s%v", method, args))
	f.settle()
	defer f.settle()
	if err := f.fail[method]; err != nil {
		var zero T
		return zero, err
	}
	return fn()
}

func (f *Forge) act(method string, fn func() error, args ...any) error {
	_, err := call(f, method, func() (struct{}, error) { return struct{}{}, fn() }, args...)
	return err
}

// change runs fn on an open PR as one forge call.
func (f *Forge) change(method string, n int64, fn func(pr *forge.PR) error, args ...any) error {
	return f.act(method, func() error {
		pr := f.prs[n]
		if pr == nil || pr.State != forge.Open {
			return fmt.Errorf("no open PR #%d", n)
		}
		return fn(pr)
	}, append([]any{n}, args...)...)
}

func (f *Forge) OpenPRs(context.Context) ([]forge.PR, error) {
	return call(f, "OpenPRs", func() (out []forge.PR, _ error) {
		for _, pr := range f.open() {
			out = append(out, clone(*pr))
		}
		return out, nil
	})
}

func clone(pr forge.PR) forge.PR {
	pr.Labels, pr.Checks, pr.QueueFailed = slices.Clone(pr.Labels), slices.Clone(pr.Checks), slices.Clone(pr.QueueFailed)
	return pr
}

func (f *Forge) PR(_ context.Context, n int64) (forge.PR, error) {
	return call(f, "PR", func() (forge.PR, error) {
		if pr := f.prs[n]; pr != nil {
			return clone(*pr), nil
		}
		return forge.PR{}, fmt.Errorf("no PR #%d", n)
	}, n)
}

// CreatePR refuses a second open PR for the same head, as GitHub does.
func (f *Forge) CreatePR(_ context.Context, in forge.NewPR) (int64, error) {
	return call(f, "CreatePR", func() (int64, error) {
		for _, pr := range f.open() {
			if pr.Head == in.Head {
				return 0, fmt.Errorf("a PR for %s already exists: #%d", in.Head, pr.Number)
			}
		}
		pr := &forge.PR{Number: f.next, Title: in.Title, Body: in.Body, Head: in.Head, Base: in.Base, Draft: in.Draft,
			State: forge.Open, Mergeable: forge.MergeClean, URL: fmt.Sprintf("https://forge.test/pr/%d", f.next)}
		if f.settings.Reviews > 0 {
			pr.Review = forge.ReviewRequired
		}
		f.next++
		f.prs[pr.Number] = pr
		if f.Heads != nil {
			f.seen[pr.Number] = f.Heads(in.Head)
		}
		f.newHead(pr, f.seen[pr.Number])
		return pr.Number, nil
	}, in.Head, in.Base)
}

func (f *Forge) EditPR(_ context.Context, n int64, title, body string) error {
	return f.change("EditPR", n, func(pr *forge.PR) error { pr.Title, pr.Body = title, body; return nil })
}

// EnableAutoMerge refuses what GitHub refuses: a stale head, a method the
// repo doesn't allow, and a repo with neither auto-merge nor a merge queue.
func (f *Forge) EnableAutoMerge(_ context.Context, n int64, headSHA string, method forge.Method) error {
	return f.change("EnableAutoMerge", n, func(pr *forge.PR) error {
		s := f.settings
		switch {
		case headSHA != pr.HeadSHA:
			return fmt.Errorf("PR #%d: head is %s, not %s", n, pr.HeadSHA, headSHA)
		case !s.AutoMerge && !s.MergeQueue:
			return fmt.Errorf("PR #%d: the repo does not allow auto-merge", n)
		case !s.MergeQueue && !slices.Contains(s.Methods, method):
			return fmt.Errorf("PR #%d: the repo does not allow %s merges", n, method)
		}
		pr.AutoMerge, pr.InQueue, pr.QueueFailed = true, s.MergeQueue, nil
		return nil
	}, headSHA, method)
}

// Merge merges at once what the repo's rules allow and refuses the rest. A
// repo that requires no checks lets a PR with a red check through, as
// GitHub does: waiting for the checks is then the caller's business.
func (f *Forge) Merge(_ context.Context, n int64, headSHA string, method forge.Method) error {
	return f.change("Merge", n, func(pr *forge.PR) error {
		switch {
		case headSHA != pr.HeadSHA:
			return fmt.Errorf("PR #%d: head is %s, not %s", n, pr.HeadSHA, headSHA)
		case !slices.Contains(f.settings.Methods, method):
			return fmt.Errorf("PR #%d: the repo does not allow %s merges", n, method)
		case !f.mergeable(pr):
			return fmt.Errorf("PR #%d: the repo's rules are not met", n)
		}
		if f.merge(pr); pr.State != forge.Merged {
			return fmt.Errorf("PR #%d conflicts with %s", n, pr.Base)
		}
		return nil
	}, headSHA, method)
}

func (f *Forge) DisableAutoMerge(_ context.Context, n int64) error {
	return f.change("DisableAutoMerge", n, func(pr *forge.PR) error { pr.AutoMerge, pr.InQueue = false, false; return nil })
}

// UpdateBranch gives a PR that is behind a new head, which runs CI again.
func (f *Forge) UpdateBranch(_ context.Context, n int64, rebase bool) error {
	return f.change("UpdateBranch", n, func(pr *forge.PR) error {
		if pr.Mergeable == forge.Conflicting {
			return fmt.Errorf("PR #%d conflicts with %s", n, pr.Base)
		}
		if pr.Behind {
			pr.Behind = false
			f.newHead(pr, "")
		}
		return nil
	}, rebase)
}

// label changes a label on a PR or an issue and records who did it. Adding
// one that is there, or removing one that isn't, is not an event.
func (f *Forge) label(n int64, label, actor string, add bool) {
	labels := &[]string{}
	if pr := f.prs[n]; pr != nil {
		labels = &pr.Labels
	} else if issue := f.issues[n]; issue != nil {
		labels = &issue.Labels
	}
	i := slices.Index(*labels, label)
	switch {
	case add == (i >= 0):
		return
	case add:
		*labels = append(*labels, label)
	default:
		*labels = slices.Delete(*labels, i, i+1)
	}
	f.events[n] = append(f.events[n], forge.LabelEvent{Label: label, Actor: actor, Added: add, At: time.Unix(int64(len(f.calls)), 0)})
}

func (f *Forge) AddLabel(_ context.Context, n int64, label string) error {
	return f.act("AddLabel", func() error { f.label(n, label, Actor, true); return nil }, n, label)
}

func (f *Forge) RemoveLabel(_ context.Context, n int64, label string) error {
	return f.act("RemoveLabel", func() error { f.label(n, label, Actor, false); return nil }, n, label)
}

// An issue and a PR share one run of numbers here, as on GitHub.
func (f *Forge) AddIssueLabel(ctx context.Context, n int64, label string) error {
	return f.AddLabel(ctx, n, label)
}

func (f *Forge) CommentIssue(ctx context.Context, n int64, body string) error {
	return f.Comment(ctx, n, body)
}

// Comment only records the call; read it back from Calls.
func (f *Forge) Comment(_ context.Context, n int64, body string) error {
	return f.act("Comment", func() error { return nil }, n, body)
}

func (f *Forge) FailedCheckLog(_ context.Context, n int64, check string, maxBytes int) (string, error) {
	return call(f, "FailedCheckLog", func() (string, error) {
		log := f.logs[fmt.Sprint(n, check)]
		return log[max(0, len(log)-maxBytes):], nil
	}, n, check)
}

// RerunCheck sets the check pending again, or to what SetCI said.
func (f *Forge) RerunCheck(_ context.Context, n int64, check string) error {
	return f.change("RerunCheck", n, func(pr *forge.PR) error {
		i := slices.IndexFunc(pr.Checks, func(c forge.Check) bool { return c.Name == check })
		if i < 0 {
			return fmt.Errorf("PR #%d has no check %q", n, check)
		}
		pr.Checks[i].State = f.ci
		return nil
	}, check)
}

func (f *Forge) Issues(_ context.Context, label string) ([]forge.Issue, error) {
	return call(f, "Issues", func() (out []forge.Issue, _ error) {
		for _, issue := range f.issues {
			if issue.Open && slices.Contains(issue.Labels, label) {
				out = append(out, *issue)
				out[len(out)-1].Labels = slices.Clone(issue.Labels)
			}
		}
		sort.Slice(out, func(i, j int) bool { return out[i].Number < out[j].Number })
		return out, nil
	}, label)
}

func (f *Forge) Issue(_ context.Context, n int64) (forge.Issue, error) {
	return call(f, "Issue", func() (forge.Issue, error) {
		issue := f.issues[n]
		if issue == nil {
			return forge.Issue{}, fmt.Errorf("no issue #%d", n)
		}
		out := *issue
		out.Labels = slices.Clone(issue.Labels)
		return out, nil
	}, n)
}

func (f *Forge) ClosePR(_ context.Context, n int64) error {
	return f.change("ClosePR", n, func(pr *forge.PR) error { pr.State, pr.AutoMerge, pr.InQueue = forge.Closed, false, false; return nil })
}

// ReopenPR refuses a PR that is not closed: a merged one stays merged.
func (f *Forge) ReopenPR(_ context.Context, n int64) error {
	return f.act("ReopenPR", func() error {
		pr := f.prs[n]
		if pr == nil || pr.State != forge.Closed {
			return fmt.Errorf("no closed PR #%d", n)
		}
		pr.State = forge.Open
		return nil
	}, n)
}

func (f *Forge) CloseIssue(_ context.Context, n int64) error {
	return f.act("CloseIssue", func() error {
		if f.issues[n] == nil {
			return fmt.Errorf("no issue #%d", n)
		}
		f.issues[n].Open = false
		return nil
	}, n)
}

func (f *Forge) IssueTimeline(_ context.Context, n int64) ([]forge.LabelEvent, error) {
	return call(f, "IssueTimeline", func() ([]forge.LabelEvent, error) { return slices.Clone(f.events[n]), nil }, n)
}

// Permission is none for a user SetPermission never named.
func (f *Forge) Permission(_ context.Context, user string) (forge.Permission, error) {
	return call(f, "Permission", func() (forge.Permission, error) {
		return cmp.Or(f.perms[user], forge.PermNone), nil
	}, user)
}

func (f *Forge) RepoSettings(context.Context) (forge.Settings, error) {
	return call(f, "RepoSettings", func() (forge.Settings, error) { return f.settings, nil })
}

func (f *Forge) BaseChecks(context.Context) ([]forge.Check, error) {
	return call(f, "BaseChecks", func() ([]forge.Check, error) { return slices.Clone(f.base), nil })
}

func (f *Forge) Rate() (r forge.Rate) {
	f.script(func() { r = f.rate })
	return r
}
