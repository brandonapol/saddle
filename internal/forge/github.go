package forge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os/exec"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Runner runs the forge's CLI with args in dir and returns what it printed.
// Tests inject one so they never reach the network.
type Runner func(ctx context.Context, dir string, args ...string) ([]byte, error)

// The CLIs a forge is reached through: what [forge] cli names.
const (
	GH   = "gh"
	GLab = "glab"
)

// Exec is the Runner that runs the CLI's binary. It is the only place that
// runs one.
func Exec(cli string) Runner {
	return func(ctx context.Context, dir string, args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, cli, args...)
		cmd.Dir = dir
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			return out, fmt.Errorf("%s %s: %w: %s", cli, strings.Join(args[:min(2, len(args))], " "), err, strings.TrimSpace(stderr.String()))
		}
		return out, nil
	}
}

// New returns the forge that cli reaches for the repo checked out at dir, or
// nil for any other value ("none": there is no forge). OpenPRs lists the PRs
// whose head branch starts with prefix. A nil run is the CLI itself.
func New(cli, dir, prefix string, run Runner) Forge {
	switch cli {
	case GH:
		return NewGitHub(dir, prefix, run)
	case GLab:
		return NewGitLab(dir, prefix, run)
	}
	return nil
}

// CLIFor is the CLI for the host of a remote's URL: glab when its name says
// GitLab, else gh. A GitLab under another name is set in [forge] cli.
func CLIFor(remote string) string {
	host := "" // a path on this machine has none
	if u, err := url.Parse(remote); err == nil && u.Host != "" {
		host = u.Hostname()
	} else if before, _, ok := strings.Cut(remote, ":"); ok && !strings.Contains(before, "/") { // git@host:path
		host = before[strings.LastIndex(before, "@")+1:]
	}
	if strings.Contains(strings.ToLower(host), "gitlab") {
		return GLab
	}
	return GH
}

// Auth asks the forge who the CLI is signed in as. An error means the CLI is
// missing or signed out. On GitHub it returns the token's scopes too; a
// fine-grained token reports none, and nor does GitLab: known is false. It
// only reads.
func Auth(ctx context.Context, cli string, run Runner, dir string) (scopes []string, known bool, err error) {
	if run == nil {
		run = Exec(cli)
	}
	if cli != GH {
		_, err = run(ctx, dir, "api", "user")
		return nil, false, err
	}
	out, err := run(ctx, dir, "api", "-i", "user")
	for line := range strings.Lines(string(out)) {
		if k, v, ok := strings.Cut(line, ":"); ok && strings.EqualFold(k, "X-Oauth-Scopes") {
			known = err == nil
			scopes = strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == ' ' || r == '\r' || r == '\n' })
		}
	}
	return scopes, known, err
}

// GitHub is the Forge for a GitHub repo, over the gh CLI.
type GitHub struct {
	dir, prefix string
	run         Runner
	mu          sync.Mutex
	rate        Rate
	ruled       []string // the checks base's rulesets require, as RepoSettings last read them
}

// NewGitHub returns the forge for the repo checked out at dir. OpenPRs lists
// the PRs whose head branch starts with prefix. A nil run is gh.
func NewGitHub(dir, prefix string, run Runner) *GitHub {
	if run == nil {
		run = Exec(GH)
	}
	return &GitHub{dir: dir, prefix: prefix, run: run}
}

var _ Forge = (*GitHub)(nil)

const (
	checksQ = `statusCheckRollup{contexts(first:100){nodes{__typename ... on CheckRun{name status conclusion detailsUrl} ... on StatusContext{context state targetUrl}}}}`
	prQ     = `number title body url state isDraft isInMergeQueue headRefName headRefOid baseRefName mergeable mergeStateStatus reviewDecision ` +
		`autoMergeRequest{enabledAt} labels(first:50){nodes{name}} baseRef{branchProtectionRule{requiredStatusCheckContexts}} ` + checksQ + ` ` + queueQ
	// queueQ is the last thing that happened to a PR among: it was queued,
	// the queue removed it, and its head changed. A removal says why, and
	// its commit is base with the PR merged in, where the queue's checks ran.
	queueQ = `timelineItems(itemTypes:[ADDED_TO_MERGE_QUEUE_EVENT,REMOVED_FROM_MERGE_QUEUE_EVENT,HEAD_REF_FORCE_PUSHED_EVENT,PULL_REQUEST_COMMIT],last:1){nodes{` +
		`... on RemovedFromMergeQueueEvent{reason beforeCommit{` + checksQ + `}}}}`
	issueQ    = `number title body url state author{login} editor{login} labels(first:50){nodes{name}}`
	timelineQ = `timelineItems(itemTypes:[LABELED_EVENT,UNLABELED_EVENT],last:100){nodes{__typename ` +
		`... on LabeledEvent{createdAt actor{login} label{name}} ... on UnlabeledEvent{createdAt actor{login} label{name}}}}`
	repoQ = `mergeCommitAllowed squashMergeAllowed rebaseMergeAllowed autoMergeAllowed squashMergeCommitTitle squashMergeCommitMessage mergeQueue{id} ` +
		`defaultBranchRef{name branchProtectionRule{requiredStatusCheckContexts requiresStrictStatusChecks requiredApprovingReviewCount requiresCodeOwnerReviews requiresCommitSignatures} ` +
		`target{... on Commit{` + checksQ + `}}}`
)

// query runs one GraphQL request about the repo and decodes the repository
// object of each page. Every query asks for the rate limit too.
func query[T any](ctx context.Context, g *GitHub, vars, body string, args ...string) ([]T, error) {
	q := "query($owner:String!,$name:String!" + vars + "){rateLimit{limit remaining resetAt} repository(owner:$owner,name:$name){" + body + "}}"
	args = append([]string{"api", "graphql", "-F", "owner={owner}", "-F", "name={repo}", "-f", "query=" + q}, args...)
	if strings.Contains(vars, "$endCursor") {
		args = append(args, "--paginate")
	}
	out, err := g.run(ctx, g.dir, args...)
	if err != nil {
		return nil, err
	}
	var pages []T
	for dec := json.NewDecoder(bytes.NewReader(out)); ; {
		var doc struct {
			Data struct {
				RateLimit struct {
					Limit, Remaining int
					ResetAt          time.Time
				}
				Repository T
			}
		}
		if err := dec.Decode(&doc); errors.Is(err, io.EOF) && len(pages) > 0 {
			return pages, nil
		} else if err != nil {
			return nil, fmt.Errorf("reading gh's answer: %w", err)
		}
		pages = append(pages, doc.Data.Repository)
		r := doc.Data.RateLimit
		g.mu.Lock()
		g.rate = Rate{Limit: r.Limit, Remaining: r.Remaining, Reset: r.ResetAt}
		g.mu.Unlock()
	}
}

// Rate is the reading from the latest GraphQL read. gh's other commands
// don't report one.
func (g *GitHub) Rate() Rate {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.rate
}

type names struct{ Nodes []struct{ Name string } }

func (n names) list() []string {
	var out []string
	for _, x := range n.Nodes {
		out = append(out, x.Name)
	}
	return out
}

type rollup struct {
	Contexts struct {
		Nodes []struct{ Name, Status, Conclusion, DetailsURL, Context, State, TargetURL string }
	}
}

// checks turns a commit's check runs and commit statuses into Checks.
func (r *rollup) checks(required []string) []Check {
	if r == nil {
		return nil
	}
	var out []Check
	for _, n := range r.Contexts.Nodes {
		c := Check{Name: n.Name + n.Context, URL: n.DetailsURL + n.TargetURL, State: Failed}
		switch {
		case c.Name == "":
			continue
		case n.Context == "" && n.Status != "COMPLETED", n.State == "PENDING", n.State == "EXPECTED":
			c.State = Pending
		case n.Conclusion == "SUCCESS", n.State == "SUCCESS":
			c.State = Passed
		case n.Conclusion == "SKIPPED", n.Conclusion == "NEUTRAL":
			c.State = Skipped
		}
		c.Required = slices.Contains(required, c.Name)
		out = append(out, c)
	}
	return out
}

type protection struct {
	RequiredStatusCheckContexts  []string
	RequiresStrictStatusChecks   bool
	RequiredApprovingReviewCount int
	RequiresCodeOwnerReviews     bool
	RequiresCommitSignatures     bool
}

type prNode struct {
	Number                               int64
	Title, Body, URL, State              string
	IsDraft, IsInMergeQueue              bool
	HeadRefName, HeadRefOid, BaseRefName string
	Mergeable, MergeStateStatus          string
	ReviewDecision                       string
	AutoMergeRequest                     *struct{}
	Labels                               names
	BaseRef                              struct{ BranchProtectionRule *protection }
	StatusCheckRollup                    *rollup
	TimelineItems                        struct {
		Nodes []struct {
			Reason       string
			BeforeCommit struct{ StatusCheckRollup *rollup }
		}
	}
}

// queueFailed is the checks a merge queue's rejection is about: the
// required ones that failed on its commit, else every one that failed, else,
// when the forge names none (a check that timed out), the queue itself.
func queueFailed(ran []Check, url string) []Check {
	failed := slices.DeleteFunc(slices.Clone(ran), func(c Check) bool { return c.State != Failed })
	if required := slices.DeleteFunc(slices.Clone(failed), func(c Check) bool { return !c.Required }); len(required) > 0 {
		return required
	} else if len(failed) > 0 {
		return failed
	}
	return []Check{{Name: "merge queue", State: Failed, URL: url}}
}

// pr turns a node into a PR. ruled is the checks base's rulesets require,
// which a PR's node does not say.
func (n prNode) pr(ruled []string) PR {
	p := PR{Number: n.Number, Title: n.Title, Body: n.Body, URL: n.URL, State: PRState(strings.ToLower(n.State)),
		Draft: n.IsDraft, Head: n.HeadRefName, HeadSHA: n.HeadRefOid, Base: n.BaseRefName, Labels: n.Labels.list(),
		Mergeable: MergeUnknown, Behind: n.MergeStateStatus == "BEHIND", AutoMerge: n.AutoMergeRequest != nil, InQueue: n.IsInMergeQueue}
	switch n.Mergeable {
	case "MERGEABLE":
		p.Mergeable = MergeClean
	case "CONFLICTING":
		p.Mergeable = Conflicting
	}
	switch n.ReviewDecision {
	case "APPROVED":
		p.Review = Approved
	case "CHANGES_REQUESTED":
		p.Review = ChangesRequested
	case "REVIEW_REQUIRED":
		p.Review = ReviewRequired
	}
	if rule := n.BaseRef.BranchProtectionRule; rule != nil {
		ruled = append(ruled, rule.RequiredStatusCheckContexts...)
	}
	p.Checks = n.StatusCheckRollup.checks(ruled)
	// The rejection stands while the removal is the last of queueQ's events (#1072).
	if last := n.TimelineItems.Nodes; len(last) == 1 && strings.EqualFold(last[0].Reason, "failed_checks") {
		p.QueueFailed = queueFailed(last[0].BeforeCommit.StatusCheckRollup.checks(ruled), n.URL)
	}
	return p
}

func num(n int64) string { return strconv.FormatInt(n, 10) }

// OpenPRs is one gh process however many PRs are open: gh follows the pages.
func (g *GitHub) OpenPRs(ctx context.Context) ([]PR, error) {
	pages, err := query[struct{ PullRequests struct{ Nodes []prNode } }](ctx, g, ",$endCursor:String",
		"pullRequests(states:OPEN,first:100,after:$endCursor){pageInfo{hasNextPage endCursor} nodes{"+prQ+"}}")
	var out []PR
	for _, page := range pages {
		for _, n := range page.PullRequests.Nodes {
			if strings.HasPrefix(n.HeadRefName, g.prefix) {
				out = append(out, n.pr(g.ruleChecks()))
			}
		}
	}
	return out, err
}

func (g *GitHub) PR(ctx context.Context, n int64) (PR, error) {
	pages, err := query[struct{ PullRequest prNode }](ctx, g, ",$n:Int!", "pullRequest(number:$n){"+prQ+"}", "-F", "n="+num(n))
	if err != nil {
		return PR{}, err
	}
	return pages[0].PullRequest.pr(g.ruleChecks()), nil
}

func (g *GitHub) CreatePR(ctx context.Context, pr NewPR) (int64, error) {
	args := []string{"pr", "create", "--head", pr.Head, "--base", pr.Base, "--title", pr.Title, "--body", pr.Body}
	if pr.Draft {
		args = append(args, "--draft")
	}
	out, err := g.run(ctx, g.dir, args...)
	if err != nil {
		return 0, err
	}
	// gh prints the new PR's URL last.
	fields := strings.Fields(string(out))
	if len(fields) == 0 {
		return 0, errors.New("gh pr create printed no URL")
	}
	n, err := strconv.ParseInt(path.Base(fields[len(fields)-1]), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("gh pr create printed %q, not a PR URL", fields[len(fields)-1])
	}
	return n, nil
}

func (g *GitHub) do(ctx context.Context, args ...string) error {
	_, err := g.run(ctx, g.dir, args...)
	return err
}

// api calls a REST endpoint under the repo's issues, which serve PRs too.
func (g *GitHub) api(ctx context.Context, method string, n int64, rest string, args ...string) error {
	err := g.do(ctx, append([]string{"api", "--silent", "-X", method, "repos/{owner}/{repo}/issues/" + num(n) + "/" + rest}, args...)...)
	if method == "DELETE" && err != nil && strings.Contains(err.Error(), "HTTP 404") {
		return nil // already gone
	}
	return err
}

func (g *GitHub) EditPR(ctx context.Context, n int64, title, body string) error {
	return g.do(ctx, "pr", "edit", num(n), "--title", title, "--body", body)
}

func (g *GitHub) EnableAutoMerge(ctx context.Context, n int64, headSHA string, method Method) error {
	return g.do(ctx, "pr", "merge", num(n), "--auto", "--"+string(method), "--match-head-commit", headSHA)
}

func (g *GitHub) Merge(ctx context.Context, n int64, headSHA string, method Method) error {
	return g.do(ctx, "pr", "merge", num(n), "--"+string(method), "--match-head-commit", headSHA)
}

func (g *GitHub) DisableAutoMerge(ctx context.Context, n int64) error {
	return g.do(ctx, "pr", "merge", num(n), "--disable-auto")
}

func (g *GitHub) UpdateBranch(ctx context.Context, n int64, rebase bool) error {
	args := []string{"pr", "update-branch", num(n)}
	if rebase {
		args = append(args, "--rebase")
	}
	return g.do(ctx, args...)
}

func (g *GitHub) AddLabel(ctx context.Context, n int64, label string) error {
	return g.api(ctx, "POST", n, "labels", "-f", "labels[]="+label)
}

func (g *GitHub) RemoveLabel(ctx context.Context, n int64, label string) error {
	return g.api(ctx, "DELETE", n, "labels/"+url.PathEscape(label))
}

func (g *GitHub) Comment(ctx context.Context, n int64, body string) error {
	return g.api(ctx, "POST", n, "comments", "-f", "body="+body)
}

// An issue and a PR share one run of numbers and one API here.
func (g *GitHub) AddIssueLabel(ctx context.Context, n int64, label string) error {
	return g.AddLabel(ctx, n, label)
}

func (g *GitHub) CommentIssue(ctx context.Context, n int64, body string) error {
	return g.Comment(ctx, n, body)
}

var jobURL = regexp.MustCompile(`/actions/runs/\d+/job/(\d+)`)

// job finds the Actions job behind a check on a PR: the one that failed in
// the merge queue while its rejection stands, else the one on the PR's head.
// A check something else reported has none.
func (g *GitHub) job(ctx context.Context, n int64, check string) (string, error) {
	pr, err := g.PR(ctx, n)
	if err != nil {
		return "", err
	}
	for _, c := range append(pr.QueueFailed, pr.Checks...) {
		if m := jobURL.FindStringSubmatch(c.URL); c.Name == check && m != nil {
			return m[1], nil
		}
	}
	return "", fmt.Errorf("check %q on #%d is not a GitHub Actions job: %w", check, n, ErrUnsupported)
}

func (g *GitHub) FailedCheckLog(ctx context.Context, n int64, check string, maxBytes int) (string, error) {
	job, err := g.job(ctx, n, check)
	if err != nil {
		return "", err
	}
	out, err := g.run(ctx, g.dir, "run", "view", "--job", job, "--log-failed")
	if len(out) > maxBytes {
		out = out[len(out)-maxBytes:]
	}
	return strings.ToValidUTF8(string(out), ""), err
}

func (g *GitHub) RerunCheck(ctx context.Context, n int64, check string) error {
	job, err := g.job(ctx, n, check)
	if err != nil {
		return err
	}
	return g.do(ctx, "run", "rerun", "--job", job)
}

type issueNode struct {
	Number         int64
	Title, Body    string
	URL, State     string
	Author, Editor struct{ Login string }
	Labels         names
	TimelineItems  struct {
		Nodes []struct {
			Typename  string `json:"__typename"`
			CreatedAt time.Time
			Actor     struct{ Login string }
			Label     struct{ Name string }
		}
	}
}

func (n issueNode) issue() Issue {
	return Issue{Number: n.Number, Title: n.Title, Body: n.Body, URL: n.URL, Open: n.State == "OPEN",
		Author: n.Author.Login, Editor: n.Editor.Login, Labels: n.Labels.list()}
}

func (g *GitHub) Issues(ctx context.Context, label string) ([]Issue, error) {
	pages, err := query[struct{ Issues struct{ Nodes []issueNode } }](ctx, g, ",$label:String!,$endCursor:String",
		"issues(states:OPEN,labels:[$label],first:100,after:$endCursor){pageInfo{hasNextPage endCursor} nodes{"+issueQ+"}}", "-f", "label="+label)
	var out []Issue
	for _, page := range pages {
		for _, n := range page.Issues.Nodes {
			out = append(out, n.issue())
		}
	}
	return out, err
}

func (g *GitHub) issue(ctx context.Context, n int64, fields string) (issueNode, error) {
	pages, err := query[struct{ Issue issueNode }](ctx, g, ",$n:Int!", "issue(number:$n){"+fields+"}", "-F", "n="+num(n))
	if err != nil {
		return issueNode{}, err
	}
	return pages[0].Issue, nil
}

func (g *GitHub) Issue(ctx context.Context, n int64) (Issue, error) {
	node, err := g.issue(ctx, n, issueQ)
	return node.issue(), err
}

func (g *GitHub) ClosePR(ctx context.Context, n int64) error { return g.do(ctx, "pr", "close", num(n)) }
func (g *GitHub) ReopenPR(ctx context.Context, n int64) error {
	return g.do(ctx, "pr", "reopen", num(n))
}

func (g *GitHub) CloseIssue(ctx context.Context, n int64) error {
	return g.do(ctx, "issue", "close", num(n))
}

// IssueTimeline reads the latest 100 label changes.
func (g *GitHub) IssueTimeline(ctx context.Context, n int64) ([]LabelEvent, error) {
	node, err := g.issue(ctx, n, timelineQ)
	var out []LabelEvent
	for _, e := range node.TimelineItems.Nodes {
		out = append(out, LabelEvent{Label: e.Label.Name, Actor: e.Actor.Login, Added: e.Typename == "LabeledEvent", At: e.CreatedAt})
	}
	return out, err
}

func (g *GitHub) Permission(ctx context.Context, user string) (Permission, error) {
	out, err := g.run(ctx, g.dir, "api", "repos/{owner}/{repo}/collaborators/"+url.PathEscape(user)+"/permission", "--jq", ".permission")
	if err != nil {
		if strings.Contains(err.Error(), "HTTP 404") {
			return PermNone, nil // not a user the repo knows
		}
		return PermNone, err
	}
	switch p := Permission(strings.TrimSpace(string(out))); p {
	case PermAdmin, PermWrite, PermRead:
		return p, nil
	}
	return PermNone, nil
}

type repoNode struct {
	MergeCommitAllowed, SquashMergeAllowed, RebaseMergeAllowed, AutoMergeAllowed bool
	SquashMergeCommitTitle, SquashMergeCommitMessage                             string
	MergeQueue                                                                   *struct{}
	DefaultBranchRef                                                             struct {
		Name                 string
		BranchProtectionRule *protection
		Target               struct{ StatusCheckRollup *rollup }
	}
}

func (g *GitHub) repo(ctx context.Context) (repoNode, protection, error) {
	pages, err := query[repoNode](ctx, g, "", repoQ)
	if err != nil {
		return repoNode{}, protection{}, err
	}
	if rule := pages[0].DefaultBranchRef.BranchProtectionRule; rule != nil {
		return pages[0], *rule, nil
	}
	return pages[0], protection{}, nil
}

func (g *GitHub) ruleChecks() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.ruled)
}

// branchRule is one rule that a ruleset applies to a branch.
type branchRule struct {
	Type       string
	Parameters struct {
		Strict     bool                       `json:"strict_required_status_checks_policy"`
		Checks     []struct{ Context string } `json:"required_status_checks"`
		Reviews    int                        `json:"required_approving_review_count"`
		CodeOwners bool                       `json:"require_code_owner_review"`
	}
}

// RepoSettings reads classic branch protection and, in one more request,
// the rules that rulesets apply to base. The checks those require are kept
// for the PR reads, whose query cannot ask for them.
func (g *GitHub) RepoSettings(ctx context.Context) (Settings, error) {
	r, rule, err := g.repo(ctx)
	s := Settings{Base: r.DefaultBranchRef.Name, AutoMerge: r.AutoMergeAllowed, MergeQueue: r.MergeQueue != nil,
		SquashTitle: strings.ToLower(r.SquashMergeCommitTitle), SquashMessage: strings.ToLower(r.SquashMergeCommitMessage),
		Protected: r.DefaultBranchRef.BranchProtectionRule != nil, RequiredChecks: rule.RequiredStatusCheckContexts,
		UpToDate: rule.RequiresStrictStatusChecks, Reviews: rule.RequiredApprovingReviewCount, CodeOwners: rule.RequiresCodeOwnerReviews, SignedCommits: rule.RequiresCommitSignatures}
	for _, m := range []struct {
		ok bool
		m  Method
	}{{r.SquashMergeAllowed, Squash}, {r.MergeCommitAllowed, MergeCommit}, {r.RebaseMergeAllowed, Rebase}} {
		if m.ok {
			s.Methods = append(s.Methods, m.m)
		}
	}
	if err != nil {
		return s, err
	}
	var rs []branchRule
	out, err := g.run(ctx, g.dir, "api", "repos/{owner}/{repo}/rules/branches/"+url.PathEscape(s.Base)+"?per_page=100")
	if err != nil && (strings.Contains(err.Error(), "HTTP 403") || strings.Contains(err.Error(), "HTTP 404")) {
		return s, nil // rulesets are not on the repo's plan: classic protection is all there is
	} else if err != nil {
		return s, err
	} else if err := json.Unmarshal(out, &rs); err != nil {
		return s, fmt.Errorf("reading the rules of %s: %w", s.Base, err)
	}
	var ruled []string
	for _, br := range rs {
		p := br.Parameters
		for _, c := range p.Checks {
			ruled = append(ruled, c.Context)
			if !slices.Contains(s.RequiredChecks, c.Context) {
				s.RequiredChecks = append(s.RequiredChecks, c.Context)
			}
		}
		s.UpToDate, s.CodeOwners = s.UpToDate || p.Strict, s.CodeOwners || p.CodeOwners
		s.Reviews, s.MergeQueue = max(s.Reviews, p.Reviews), s.MergeQueue || br.Type == "merge_queue"
	}
	g.mu.Lock()
	g.ruled = ruled
	g.mu.Unlock()
	return s, nil
}

func (g *GitHub) BaseChecks(ctx context.Context) ([]Check, error) {
	r, rule, err := g.repo(ctx)
	return r.DefaultBranchRef.Target.StatusCheckRollup.checks(append(g.ruleChecks(), rule.RequiredStatusCheckContexts...)), err
}
