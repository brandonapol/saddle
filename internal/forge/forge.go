package forge

import (
	"context"
	"errors"
	"slices"
	"time"
)

// ErrUnsupported is returned for an operation the forge lacks, such as the
// log of a check that the forge's own CI did not run.
var ErrUnsupported = errors.New("the forge does not support this")

// Forge is everything saddle asks of the git host. Numbers are PR or issue
// numbers. Saddle never merges by itself: it asks with EnableAutoMerge and the
// forge merges when the repo's rules are met, or, where base requires no
// checks for the forge to wait on, it asks with Merge once it saw them pass.
type Forge interface {
	// OpenPRs reads every open PR on saddle's branches in one request.
	OpenPRs(ctx context.Context) ([]PR, error)
	// PR reads one PR in any state: how the engine learns that a PR which
	// left OpenPRs was merged or closed.
	PR(ctx context.Context, n int64) (PR, error)
	// CreatePR opens a PR and returns its number.
	CreatePR(ctx context.Context, pr NewPR) (int64, error)
	EditPR(ctx context.Context, n int64, title, body string) error
	// ClosePR closes an open PR without merging it, and ReopenPR opens a
	// closed one again: a killed task's PR, and the same PR when the task is
	// retried. The branch stays where it is.
	ClosePR(ctx context.Context, n int64) error
	ReopenPR(ctx context.Context, n int64) error
	// EnableAutoMerge asks the forge to merge the PR once the repo's rules
	// are met, or to queue it where the repo has a merge queue. It fails if
	// the PR's head is no longer headSHA.
	EnableAutoMerge(ctx context.Context, n int64, headSHA string, method Method) error
	DisableAutoMerge(ctx context.Context, n int64) error
	// Merge asks the forge to merge the PR now, under the repo's rules and
	// never past them. It fails if the PR's head is no longer headSHA.
	Merge(ctx context.Context, n int64, headSHA string, method Method) error
	// UpdateBranch brings a PR that is behind base up to date on the forge,
	// by rebase or by a merge commit. A forge that can only rebase does.
	UpdateBranch(ctx context.Context, n int64, rebase bool) error
	// AddLabel, RemoveLabel and Comment are about a PR. AddIssueLabel and
	// CommentIssue are the same about an issue: not every forge numbers the
	// two in one run.
	AddLabel(ctx context.Context, n int64, label string) error
	RemoveLabel(ctx context.Context, n int64, label string) error
	Comment(ctx context.Context, n int64, body string) error
	AddIssueLabel(ctx context.Context, n int64, label string) error
	CommentIssue(ctx context.Context, n int64, body string) error
	// FailedCheckLog returns the last maxBytes of the failed steps of one
	// check on a PR.
	FailedCheckLog(ctx context.Context, n int64, check string, maxBytes int) (string, error)
	RerunCheck(ctx context.Context, n int64, check string) error
	// Issues lists the open issues that carry a label.
	Issues(ctx context.Context, label string) ([]Issue, error)
	Issue(ctx context.Context, n int64) (Issue, error)
	CloseIssue(ctx context.Context, n int64) error
	// IssueTimeline lists who added and removed which label, oldest first.
	IssueTimeline(ctx context.Context, n int64) ([]LabelEvent, error)
	Permission(ctx context.Context, user string) (Permission, error)
	RepoSettings(ctx context.Context) (Settings, error)
	// BaseChecks reads the checks on the head of base.
	BaseChecks(ctx context.Context) ([]Check, error)
	// Rate is the latest rate-limit reading. Every call that learns one
	// updates it; the zero Rate means none has been read yet.
	Rate() Rate
}

// PRState is whether a PR is open, merged or closed without merging.
type PRState string

const (
	Open   PRState = "open"
	Merged PRState = "merged"
	Closed PRState = "closed"
)

// Mergeable is whether a PR's branch merges into base without a conflict.
type Mergeable string

const (
	MergeUnknown Mergeable = "unknown" // the forge has not worked it out yet
	MergeClean   Mergeable = "clean"
	Conflicting  Mergeable = "conflicting"
)

// Review is the PR's review decision under the repo's rules.
type Review string

const (
	ReviewNone       Review = "" // the repo asks for no review
	ReviewRequired   Review = "required"
	Approved         Review = "approved"
	ChangesRequested Review = "changes_requested"
)

// CheckState is the result of one check, or of several rolled up.
type CheckState string

const (
	Pending CheckState = "pending"
	Passed  CheckState = "passed"
	Failed  CheckState = "failed"
	Skipped CheckState = "skipped"
)

// Method is how the forge merges a PR.
type Method string

const (
	Squash      Method = "squash"
	MergeCommit Method = "merge"
	Rebase      Method = "rebase"
)

// Check is one CI result on a commit.
type Check struct {
	Name     string
	State    CheckState
	Required bool   // base's branch protection or a ruleset names it
	URL      string // where a person reads the run
}

// Rollup is the one state of several checks: failed if any failed, else
// pending if any is pending, else passed. With requiredOnly it looks at
// required checks alone, so a repo that requires none is always passed.
func Rollup(checks []Check, requiredOnly bool) CheckState {
	state := Passed
	for _, c := range checks {
		if requiredOnly && !c.Required {
			continue
		}
		switch c.State {
		case Failed:
			return Failed
		case Pending:
			state = Pending
		}
	}
	return state
}

// Counted rolls up the checks that count on a commit ([ci] required) and
// names the ones that failed. With names it is those checks, and one that
// has not reported yet is pending. Without names it is the checks the forge
// requires, or with all, where the forge requires none, every check: then a
// commit with no check yet is pending, because nothing would wait for one.
func Counted(checks []Check, names []string, all bool) (state CheckState, failed []string) {
	var counted []Check
	for _, c := range checks {
		if (len(names) == 0 && (all || c.Required)) || slices.Contains(names, c.Name) {
			counted = append(counted, c)
			if c.State == Failed {
				failed = append(failed, c.Name)
			}
		}
	}
	state = Rollup(counted, false)
	if state == Passed && (len(counted) < len(names) || (all && len(counted) == 0)) {
		state = Pending
	}
	return state, failed
}

// PR is a pull request as the forge reports it now.
type PR struct {
	Number    int64
	Title     string
	Body      string
	URL       string
	State     PRState
	Draft     bool
	Head      string // branch
	HeadSHA   string
	Base      string
	Labels    []string
	Mergeable Mergeable
	Behind    bool // base has commits the branch lacks, and the repo requires it up to date
	Review    Review
	AutoMerge bool // the forge has been asked to merge it when ready
	InQueue   bool // it is in the forge's merge queue
	Checks    []Check
	// QueueFailed is set while the merge queue's rejection of the PR stands:
	// the queue removed it because these checks failed on base with the PR
	// merged in, and since then nothing was pushed to it and nobody asked
	// for the merge again. The same checks may be green in Checks, which
	// are the head's.
	QueueFailed []Check
}

// NewPR is what CreatePR needs.
type NewPR struct {
	Head, Base  string
	Title, Body string
	Draft       bool
}

// Issue is an issue on the forge's tracker.
type Issue struct {
	Number int64
	Title  string
	Body   string
	URL    string
	Open   bool
	Author string
	Editor string // who last edited the body; "" if nobody did
	Labels []string
}

// LabelEvent is one label added to or removed from an issue.
type LabelEvent struct {
	Label string
	Actor string
	Added bool // false: removed
	At    time.Time
}

// Permission is a user's access to the repo.
type Permission string

const (
	PermNone  Permission = "none"
	PermRead  Permission = "read"
	PermWrite Permission = "write"
	PermAdmin Permission = "admin"
)

// CanWrite reports whether the user may push to the repo, which is what
// approving a ticket takes.
func (p Permission) CanWrite() bool { return p == PermWrite || p == PermAdmin }

// Settings is what the repo's own configuration says about merging.
type Settings struct {
	Base           string   // the default branch
	Methods        []Method // the merge methods the repo allows
	AutoMerge      bool     // the repo allows auto-merge
	SquashTitle    string   // where a squash commit's title comes from: "pr_title" or "commit_or_pr_title"
	SquashMessage  string   // and its message: "pr_body", "commit_messages" or "blank"
	MergeQueue     bool     // base merges through the forge's merge queue
	Protected      bool     // base has branch protection
	RequiredChecks []string
	UpToDate       bool // a PR must contain base's head to merge
	Reviews        int  // approving reviews required
	CodeOwners     bool // a code owner's review is required
	SignedCommits  bool // commits on base must be signed
}

// Rate is a reading of the forge's request allowance.
type Rate struct {
	Limit     int
	Remaining int
	Reset     time.Time
}

// Low reports whether under a tenth of the allowance is left. The engine
// lengthens its poll while it is.
func (r Rate) Low() bool { return r.Limit > 0 && r.Remaining*10 < r.Limit }
