package forge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// GitLab is the Forge for a GitLab project, over the glab CLI. Every call is
// `glab api`: the REST API's JSON does not change between glab releases the
// way `glab mr` flags have. glab fills in :id, the project, from the
// checkout's remote, on gitlab.com or a host of your own.
//
// What differs from GitHub, behind the interface (ADR 0001):
//   - A PR is a merge request and its number is the MR's iid. Issues are
//     numbered apart from MRs, which is why Forge has AddIssueLabel and
//     CommentIssue.
//   - A PR's checks are the jobs of the MR's head pipeline. GitLab names no
//     required checks, so RequiredChecks is empty and saddle waits for the
//     jobs itself, then asks for the merge.
//   - A project that merges fast-forward or semi-linearly needs each MR
//     rebased first: that is UpToDate, and Behind on the MR.
type GitLab struct {
	dir, prefix string
	run         Runner
	mu          sync.Mutex
	base, path  string // the default branch and the project's full path, as last read
}

// NewGitLab returns the forge for the project checked out at dir. OpenPRs
// lists the MRs whose source branch starts with prefix. A nil run is glab.
func NewGitLab(dir, prefix string, run Runner) *GitLab {
	if run == nil {
		run = Exec(GLab)
	}
	return &GitLab{dir: dir, prefix: prefix, run: run}
}

var _ Forge = (*GitLab)(nil)

const glMRs, glIssues = "projects/:id/merge_requests", "projects/:id/issues"

// raw calls the REST API (v4) and returns what it answered. method "" is GET.
func (g *GitLab) raw(ctx context.Context, method, endpoint string, fields ...string) ([]byte, error) {
	args := []string{"api"}
	if method != "" {
		args = append(args, "-X", method)
	}
	out, err := g.run(ctx, g.dir, append(append(args, endpoint), fields...)...)
	if err != nil { // GitLab says why in the body
		return out, fmt.Errorf("%w %s", err, bytes.TrimSpace(out[:min(len(out), 300)]))
	}
	return out, nil
}

// api is raw, decoded into v unless v is nil.
func (g *GitLab) api(ctx context.Context, v any, method, endpoint string, fields ...string) error {
	out, err := g.raw(ctx, method, endpoint, fields...)
	if err != nil || v == nil {
		return err
	}
	if err := json.Unmarshal(out, v); err != nil {
		return fmt.Errorf("reading glab's answer from %s: %w", endpoint, err)
	}
	return nil
}

// glPages reads every page of a list.
func glPages[T any](ctx context.Context, g *GitLab, endpoint string) ([]T, error) {
	sep := "?"
	if strings.Contains(endpoint, "?") {
		sep = "&"
	}
	var all []T
	for page := 1; page <= 50; page++ {
		var got []T
		if err := g.api(ctx, &got, "", fmt.Sprintf("%s%sper_page=100&page=%d", endpoint, sep, page)); err != nil {
			return nil, err
		}
		if all = append(all, got...); len(got) < 100 {
			return all, nil
		}
	}
	return nil, fmt.Errorf("glab api %s: more than 50 pages", endpoint)
}

func glMissing(err error) bool { return err != nil && strings.Contains(err.Error(), "404") }

// Rate is always zero: GitLab's limits are per minute, and saddle's reads
// are far under them.
func (g *GitLab) Rate() Rate { return Rate{} }

type glJob struct {
	ID           int64
	Name, Status string
	AllowFailure bool   `json:"allow_failure"`
	WebURL       string `json:"web_url"`
}

// check maps a job onto a Check. A failed job that may fail does not count,
// and a manual job never holds a PR.
func (j glJob) check() Check {
	c := Check{Name: j.Name, URL: j.WebURL, State: Pending}
	switch j.Status {
	case "success":
		c.State = Passed
	case "skipped", "manual":
		c.State = Skipped
	case "failed", "canceled", "canceling":
		if c.State = Failed; j.AllowFailure {
			c.State = Skipped
		}
	}
	return c
}

type glPipeline struct {
	ID          int64
	SHA, Status string
	WebURL      string `json:"web_url"`
}

// checks are the jobs of the pipeline. The API leaves retried jobs out. A
// pipeline that failed with no failed job (its YAML is wrong, or GitLab
// would not run it for this user) is one failed check, "pipeline": else
// nothing would say so and its PR would wait for ever.
func (g *GitLab) checks(ctx context.Context, p glPipeline) ([]Check, error) {
	jobs, err := glPages[glJob](ctx, g, "projects/:id/pipelines/"+num(p.ID)+"/jobs")
	var out []Check
	for _, j := range jobs {
		out = append(out, j.check())
	}
	if err == nil && p.Status == "failed" && !slices.ContainsFunc(out, func(c Check) bool { return c.State == Failed }) {
		out = append(out, Check{Name: "pipeline", State: Failed, URL: p.WebURL})
	}
	return out, err
}

type glMR struct {
	IID                int64
	Title, Description string
	State              string // opened, closed, merged, locked
	WebURL             string `json:"web_url"`
	Draft              bool
	WorkInProgress     bool   `json:"work_in_progress"`
	SourceBranch       string `json:"source_branch"`
	TargetBranch       string `json:"target_branch"`
	SHA                string
	Labels             []string
	HasConflicts       bool        `json:"has_conflicts"`
	Status             string      `json:"detailed_merge_status"`
	AutoMerge          bool        `json:"merge_when_pipeline_succeeds"`
	HeadPipeline       *glPipeline `json:"head_pipeline"`
}

func (m glMR) pr() PR {
	p := PR{Number: m.IID, Title: m.Title, Body: m.Description, URL: m.WebURL, State: Open, Draft: m.Draft || m.WorkInProgress,
		Head: m.SourceBranch, HeadSHA: m.SHA, Base: m.TargetBranch, Labels: m.Labels, Mergeable: MergeClean,
		Behind: m.Status == "need_rebase", AutoMerge: m.AutoMerge}
	switch m.State {
	case "merged":
		p.State = Merged
	case "closed":
		p.State = Closed
	}
	switch {
	case m.HasConflicts, m.Status == "conflict":
		p.Mergeable = Conflicting
	case slices.Contains([]string{"", "unchecked", "checking", "preparing", "approvals_syncing"}, m.Status):
		p.Mergeable = MergeUnknown
	}
	switch m.Status { // what waits on a person
	case "not_approved", "discussions_not_resolved":
		p.Review = ReviewRequired
	case "requested_changes":
		p.Review = ChangesRequested
	}
	return p
}

// OpenPRs is one request for the list and two for each of saddle's MRs: the
// list leaves out the head pipeline.
func (g *GitLab) OpenPRs(ctx context.Context) ([]PR, error) {
	mrs, err := glPages[glMR](ctx, g, glMRs+"?state=opened")
	var out []PR
	for _, m := range mrs {
		if err != nil || !strings.HasPrefix(m.SourceBranch, g.prefix) {
			continue
		}
		var pr PR
		if pr, err = g.PR(ctx, m.IID); err == nil {
			out = append(out, pr)
		}
	}
	return out, err
}

// PR reads the MR and, when its head pipeline is of its head commit, that
// pipeline's jobs. Just after a push it is not: there are no checks yet.
func (g *GitLab) PR(ctx context.Context, n int64) (PR, error) {
	var m glMR
	if err := g.api(ctx, &m, "", glMRs+"/"+num(n)); err != nil {
		return PR{}, err
	}
	pr := m.pr()
	if m.HeadPipeline == nil || m.HeadPipeline.SHA != m.SHA {
		return pr, nil
	}
	var err error
	pr.Checks, err = g.checks(ctx, *m.HeadPipeline)
	return pr, err
}

// CreatePR opens the MR, or returns the open one the branch already has.
func (g *GitLab) CreatePR(ctx context.Context, pr NewPR) (int64, error) {
	title := pr.Title
	if pr.Draft {
		title = "Draft: " + title
	}
	var m glMR
	err := g.api(ctx, &m, "POST", glMRs, "-f", "source_branch="+pr.Head, "-f", "target_branch="+pr.Base, "-f", "title="+title, "-f", "description="+pr.Body)
	if err != nil && strings.Contains(err.Error(), "already exists") {
		var open []glMR
		if lerr := g.api(ctx, &open, "", glMRs+"?state=opened&source_branch="+url.QueryEscape(pr.Head)); lerr == nil && len(open) > 0 {
			return open[0].IID, nil
		}
	}
	if err == nil && m.IID == 0 {
		err = errors.New("glab api answered with no merge request")
	}
	return m.IID, err
}

func (g *GitLab) put(ctx context.Context, endpoint string, fields ...string) error {
	return g.api(ctx, nil, "PUT", endpoint, fields...)
}

func (g *GitLab) EditPR(ctx context.Context, n int64, title, body string) error {
	return g.put(ctx, glMRs+"/"+num(n), "-f", "title="+title, "-f", "description="+body)
}

func (g *GitLab) ClosePR(ctx context.Context, n int64) error {
	return g.put(ctx, glMRs+"/"+num(n), "-f", "state_event=close")
}

func (g *GitLab) ReopenPR(ctx context.Context, n int64) error {
	return g.put(ctx, glMRs+"/"+num(n), "-f", "state_event=reopen")
}

// merge asks for the merge of the MR at headSHA. The project's own method
// applies; squash is the one thing a request chooses.
func (g *GitLab) merge(ctx context.Context, n int64, headSHA string, method Method, fields ...string) error {
	return g.put(ctx, glMRs+"/"+num(n)+"/merge", append(fields, "-f", "sha="+headSHA, "-F", "squash="+strconv.FormatBool(method == Squash))...)
}

// EnableAutoMerge sets the MR to merge when its pipeline succeeds.
func (g *GitLab) EnableAutoMerge(ctx context.Context, n int64, headSHA string, method Method) error {
	return g.merge(ctx, n, headSHA, method, "-F", "merge_when_pipeline_succeeds=true")
}

func (g *GitLab) Merge(ctx context.Context, n int64, headSHA string, method Method) error {
	return g.merge(ctx, n, headSHA, method)
}

func (g *GitLab) DisableAutoMerge(ctx context.Context, n int64) error {
	return g.api(ctx, nil, "POST", glMRs+"/"+num(n)+"/cancel_merge_when_pipeline_succeeds")
}

// UpdateBranch rebases the MR on GitLab, whatever rebase says: GitLab has
// no request that merges base into an MR's branch.
func (g *GitLab) UpdateBranch(ctx context.Context, n int64, _ bool) error {
	return g.put(ctx, glMRs+"/"+num(n)+"/rebase")
}

func (g *GitLab) AddLabel(ctx context.Context, n int64, label string) error {
	return g.put(ctx, glMRs+"/"+num(n), "-f", "add_labels="+label)
}

func (g *GitLab) RemoveLabel(ctx context.Context, n int64, label string) error {
	return g.put(ctx, glMRs+"/"+num(n), "-f", "remove_labels="+label)
}

func (g *GitLab) Comment(ctx context.Context, n int64, body string) error {
	return g.api(ctx, nil, "POST", glMRs+"/"+num(n)+"/notes", "-f", "body="+body)
}

func (g *GitLab) AddIssueLabel(ctx context.Context, n int64, label string) error {
	return g.put(ctx, glIssues+"/"+num(n), "-f", "add_labels="+label)
}

func (g *GitLab) CommentIssue(ctx context.Context, n int64, body string) error {
	return g.api(ctx, nil, "POST", glIssues+"/"+num(n)+"/notes", "-f", "body="+body)
}

var (
	glJobURL = regexp.MustCompile(`/-/jobs/(\d+)`)
	glANSI   = regexp.MustCompile(`\x1b\[[0-9;]*[A-Za-z]|section_(start|end):\d+:[^\r\n]*\r`)
)

// job finds the job behind a check on an MR.
func (g *GitLab) job(ctx context.Context, n int64, check string) (string, error) {
	pr, err := g.PR(ctx, n)
	if err != nil {
		return "", err
	}
	for _, c := range pr.Checks {
		if m := glJobURL.FindStringSubmatch(c.URL); c.Name == check && m != nil {
			return m[1], nil
		}
	}
	return "", fmt.Errorf("check %q on !%d is not a job of its pipeline: %w", check, n, ErrUnsupported)
}

// FailedCheckLog is the end of the job's trace, without its colour codes
// and section markers.
func (g *GitLab) FailedCheckLog(ctx context.Context, n int64, check string, maxBytes int) (string, error) {
	job, err := g.job(ctx, n, check)
	if err != nil {
		return "", err
	}
	out, err := g.raw(ctx, "", "projects/:id/jobs/"+job+"/trace")
	out = glANSI.ReplaceAll(out, nil)
	if len(out) > maxBytes {
		out = out[len(out)-maxBytes:]
	}
	return strings.ToValidUTF8(string(out), ""), err
}

func (g *GitLab) RerunCheck(ctx context.Context, n int64, check string) error {
	job, err := g.job(ctx, n, check)
	if err != nil {
		return err
	}
	return g.api(ctx, nil, "POST", "projects/:id/jobs/"+job+"/retry")
}

type glIssue struct {
	IID                int64
	Title, Description string
	State              string
	WebURL             string `json:"web_url"`
	Author             struct{ Username string }
	Labels             []string
}

func (i glIssue) issue(editor string) Issue {
	return Issue{Number: i.IID, Title: i.Title, Body: i.Description, URL: i.WebURL, Open: i.State == "opened",
		Author: i.Author.Username, Editor: editor, Labels: i.Labels}
}

// project reads the project: its settings, and the full path that GraphQL
// asks for.
func (g *GitLab) project(ctx context.Context) (p glProject, err error) {
	if err = g.api(ctx, &p, "", "projects/:id"); err == nil {
		g.mu.Lock()
		g.base, g.path = p.DefaultBranch, p.Path
		g.mu.Unlock()
	}
	return p, err
}

// editors asks who last edited the text of the issues that match filter, by
// number; "" is nobody. Only GraphQL says, on the issue as a work item, and
// what an issue says is trusted by who wrote it, so a failure here is an
// error, never "nobody". A GitLab older than 19.7 has the description under
// widgets, not features.
func (g *GitLab) editors(ctx context.Context, filter string) (map[int64]string, error) {
	g.mu.Lock()
	path := g.path
	g.mu.Unlock()
	if path == "" {
		p, err := g.project(ctx)
		if err != nil {
			return nil, err
		}
		path = p.Path
	}
	type by struct {
		LastEditedBy *struct{ Username string }
	}
	var doc struct {
		Data struct {
			Project *struct {
				WorkItems struct {
					Nodes []struct {
						IID      string
						Features *struct{ Description *by }
						Widgets  []map[string]*struct{ Username string }
					}
				}
			}
		}
	}
	ask := func(description string) error {
		q := fmt.Sprintf(`{project(fullPath:%q){workItems(%s,first:100){nodes{iid %s}}}}`, path, filter, description)
		return g.api(ctx, &doc, "", "graphql", "-f", "query="+q)
	}
	err := ask("features{description{lastEditedBy{username}}}")
	if err != nil && strings.Contains(err.Error(), "doesn't exist") {
		err = ask("widgets{... on WorkItemWidgetDescription{lastEditedBy{username}}}")
	}
	if err != nil {
		return nil, err
	}
	if doc.Data.Project == nil {
		return nil, errors.New("glab api graphql did not say who edited the issues of " + path)
	}
	out := map[int64]string{}
	for _, n := range doc.Data.Project.WorkItems.Nodes {
		iid, err := strconv.ParseInt(n.IID, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("glab api graphql: issue iid %q", n.IID)
		}
		var editor *struct{ Username string }
		known := n.Features != nil && n.Features.Description != nil
		if known {
			editor = n.Features.Description.LastEditedBy
		}
		for _, w := range n.Widgets {
			if e, ok := w["lastEditedBy"]; ok {
				known, editor = true, e
			}
		}
		if !known {
			continue // GitLab did not say: the caller takes that as an error
		}
		if out[iid] = ""; editor != nil {
			out[iid] = editor.Username
		}
	}
	return out, nil
}

// editor is editors for one issue.
func (g *GitLab) editor(ctx context.Context, n int64) (string, error) {
	by, err := g.editors(ctx, fmt.Sprintf("iid:%q", num(n)))
	if _, ok := by[n]; err == nil && !ok {
		err = fmt.Errorf("glab api graphql did not say who edited issue #%d", n)
	}
	return by[n], err
}

func (g *GitLab) Issues(ctx context.Context, label string) ([]Issue, error) {
	issues, err := glPages[glIssue](ctx, g, glIssues+"?state=opened&labels="+url.QueryEscape(label))
	if err != nil || len(issues) == 0 {
		return nil, err
	}
	by, err := g.editors(ctx, fmt.Sprintf("state:opened,labelName:[%q]", label))
	if err != nil {
		return nil, err
	}
	var out []Issue
	for _, i := range issues {
		editor, ok := by[i.IID]
		if !ok { // past the first hundred
			if editor, err = g.editor(ctx, i.IID); err != nil {
				return nil, err
			}
		}
		out = append(out, i.issue(editor))
	}
	return out, nil
}

func (g *GitLab) Issue(ctx context.Context, n int64) (Issue, error) {
	var i glIssue
	if err := g.api(ctx, &i, "", glIssues+"/"+num(n)); err != nil {
		return Issue{}, err
	}
	editor, err := g.editor(ctx, n)
	return i.issue(editor), err
}

func (g *GitLab) CloseIssue(ctx context.Context, n int64) error {
	return g.put(ctx, glIssues+"/"+num(n), "-f", "state_event=close")
}

func (g *GitLab) IssueTimeline(ctx context.Context, n int64) ([]LabelEvent, error) {
	events, err := glPages[struct {
		User      struct{ Username string }
		CreatedAt time.Time `json:"created_at"`
		Label     *struct{ Name string }
		Action    string
	}](ctx, g, glIssues+"/"+num(n)+"/resource_label_events")
	var out []LabelEvent
	for _, e := range events {
		if e.Label != nil { // nil: the label was deleted since
			out = append(out, LabelEvent{Label: e.Label.Name, Actor: e.User.Username, Added: e.Action == "add", At: e.CreatedAt})
		}
	}
	slices.SortStableFunc(out, func(a, b LabelEvent) int { return a.At.Compare(b.At) })
	return out, err
}

// Permission maps the member's access level: Developer may push, which is
// write, and Maintainer and Owner are admin. Someone who is not a member
// has none.
func (g *GitLab) Permission(ctx context.Context, user string) (Permission, error) {
	var users []struct{ ID int64 }
	if err := g.api(ctx, &users, "", "users?username="+url.QueryEscape(user)); err != nil || len(users) == 0 {
		return PermNone, err
	}
	var member struct {
		AccessLevel int `json:"access_level"`
	}
	if err := g.api(ctx, &member, "", "projects/:id/members/all/"+num(users[0].ID)); glMissing(err) {
		return PermNone, nil
	} else if err != nil {
		return PermNone, err
	}
	switch {
	case member.AccessLevel >= 40:
		return PermAdmin, nil
	case member.AccessLevel >= 30:
		return PermWrite, nil
	case member.AccessLevel >= 10:
		return PermRead, nil
	}
	return PermNone, nil
}

type glProject struct {
	Path          string `json:"path_with_namespace"`
	DefaultBranch string `json:"default_branch"`
	MergeMethod   string `json:"merge_method"`  // merge, rebase_merge (semi-linear) or ff
	SquashOption  string `json:"squash_option"` // never, always, default_on or default_off
	MergeTrains   bool   `json:"merge_trains_enabled"`
}

// RepoSettings reads the project, then whether base is protected and how
// many approvals its rules ask for. The last two are best effort: they need
// more access, or a paid plan, than the rest of saddle does.
func (g *GitLab) RepoSettings(ctx context.Context) (Settings, error) {
	p, err := g.project(ctx)
	if err != nil {
		return Settings{}, err
	}
	// A squash commit takes the MR's title, and an MR of one commit keeps it.
	s := Settings{Base: p.DefaultBranch, AutoMerge: true, MergeQueue: p.MergeTrains, UpToDate: p.MergeMethod != "merge",
		SquashTitle: "commit_or_pr_title", SquashMessage: "commit_messages"}
	own := MergeCommit
	if p.MergeMethod == "ff" {
		own = Rebase
	}
	switch p.SquashOption {
	case "always":
		s.Methods = []Method{Squash}
	case "never":
		s.Methods = []Method{own}
	default:
		s.Methods = []Method{Squash, own}
	}
	s.Protected = g.api(ctx, nil, "", "projects/:id/protected_branches/"+url.PathEscape(s.Base)) == nil
	var rules []struct {
		Approvals int `json:"approvals_required"`
	}
	if g.api(ctx, &rules, "", "projects/:id/approval_rules") == nil {
		for _, r := range rules {
			s.Reviews = max(s.Reviews, r.Approvals)
		}
	}
	return s, nil
}

// BaseChecks are the jobs of the pipeline of the default branch's head
// commit. An older commit's pipeline says nothing about base as it is.
func (g *GitLab) BaseChecks(ctx context.Context) ([]Check, error) {
	g.mu.Lock()
	base := g.base
	g.mu.Unlock()
	if base == "" {
		p, err := g.project(ctx)
		if err != nil {
			return nil, err
		}
		base = p.DefaultBranch
	}
	var head struct {
		Pipeline *glPipeline `json:"last_pipeline"`
	}
	if err := g.api(ctx, &head, "", "projects/:id/repository/commits/"+url.PathEscape(base)); err != nil || head.Pipeline == nil {
		return nil, err
	}
	return g.checks(ctx, *head.Pipeline)
}
