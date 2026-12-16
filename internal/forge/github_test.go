package forge

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

var update = flag.Bool("update", false, "rewrite testdata/gh_transcript.txt")

// gh stands in for the gh binary: it records each argv and answers from the
// recorded output under testdata.
type gh struct {
	t     *testing.T
	calls [][]string
	files map[string]string // overrides: a marker in the argv -> testdata file
	fail  map[string]error  // a marker in the argv -> the error gh ends with
}

func (g *gh) run(_ context.Context, dir string, args ...string) ([]byte, error) {
	g.calls = append(g.calls, args)
	if dir != "/repo" {
		g.t.Errorf("gh ran in %q, want /repo", dir)
	}
	argv := strings.Join(args, " ")
	for marker, err := range g.fail {
		if strings.Contains(argv, marker) {
			return nil, err
		}
	}
	answers := []struct{ marker, file string }{
		{"pullRequests(", "open_prs.json"}, {"pullRequest(", "pr.json"}, {"issues(", "issues.json"},
		{"issue(", "issue.json"}, {"defaultBranchRef", "repo.json"}, {"rules/branches/", "rules_main.json"},
	}
	for _, a := range answers {
		if strings.Contains(argv, a.marker) {
			file := a.file
			if f, ok := g.files[a.marker]; ok {
				file = f
			}
			out, err := os.ReadFile(filepath.Join("testdata", file))
			if err != nil {
				g.t.Fatal(err)
			}
			return out, nil
		}
	}
	switch {
	case strings.HasPrefix(argv, "pr create"):
		return []byte("Creating pull request for saddle/t14 into main\nhttps://github.com/brandonapol/saddle/pull/1002\n"), nil
	case strings.Contains(argv, "/permission"):
		return []byte("admin\n"), nil
	case strings.HasPrefix(argv, "run view"):
		return []byte("lint\tRun make check\t0123456789 FAIL: TestX\n"), nil
	}
	return nil, nil
}

func newGH(t *testing.T) (*GitHub, *gh) {
	fake := &gh{t: t, files: map[string]string{}, fail: map[string]error{}}
	return NewGitHub("/repo", "saddle/", fake.run), fake
}

var ctx = context.Background()

func TestOpenPRsDecodesEveryPageFromOneProcess(t *testing.T) {
	g, fake := newGH(t)
	prs, err := g.OpenPRs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(fake.calls) != 1 {
		t.Fatalf("OpenPRs ran gh %d times, want 1", len(fake.calls))
	}
	// #694 is open but not on a saddle branch.
	want := []PR{
		{Number: 318, Title: "docs: link remote-control follow-up issues (#308-#317)", Body: "## Summary\n\nLinks the follow-ups.",
			URL: "https://github.com/brandonapol/saddle/pull/318", State: Open, Head: "saddle/file-remote-control-follow-up-ti",
			HeadSHA: "ba4b4cbb1459ab26f0d9649f872ca73d6b2bdbab", Base: "main", Mergeable: Conflicting,
			Checks: []Check{
				{Name: "lint", State: Passed, URL: "https://github.com/brandonapol/saddle/actions/runs/39126665776/job/117673365124"},
				{Name: "test (race shard 1/3)", State: Failed, URL: "https://github.com/brandonapol/saddle/actions/runs/39126665776/job/117673365375"},
			}},
		{Number: 1001, Title: "v2: example", Body: "Closes #966", URL: "https://github.com/brandonapol/saddle/pull/1001", State: Open,
			Head: "saddle/t14", HeadSHA: "c6b7259f5a4a9f088b7642166ccb4d3c4822cfb9", Base: "main", Labels: []string{"enhancement", "needs-human"},
			Mergeable: MergeClean, Behind: true, Review: Approved, AutoMerge: true, InQueue: true,
			Checks: []Check{
				{Name: "lint", State: Passed, Required: true, URL: "https://github.com/brandonapol/saddle/actions/runs/46639613214/job/142615018569"},
				{Name: "v2", State: Pending, Required: true, URL: "https://github.com/brandonapol/saddle/actions/runs/46639613214/job/142615018169"},
				{Name: "coverage", State: Skipped, URL: "https://github.com/brandonapol/saddle/actions/runs/46639613214/job/142619608679"},
				{Name: "deploy/preview", State: Pending, URL: "https://example.com/preview"},
				{Name: "legacy-ci", State: Failed, URL: "https://example.com/ci"},
			}},
	}
	if !reflect.DeepEqual(prs, want) {
		t.Errorf("OpenPRs:\n got %+v\nwant %+v", prs, want)
	}
	// Required checks alone: the failed legacy-ci is not required.
	if got := Rollup(prs[1].Checks, true); got != Pending {
		t.Errorf("required rollup = %s, want pending", got)
	}
	if got := Rollup(prs[1].Checks, false); got != Failed {
		t.Errorf("full rollup = %s, want failed", got)
	}
	// The reading is the last page's: 400 of 5000 is under a tenth.
	rate := g.Rate()
	if rate.Limit != 5000 || rate.Remaining != 400 || !rate.Reset.Equal(time.Date(2026, 12, 1, 13, 10, 35, 0, time.UTC)) || !rate.Low() {
		t.Errorf("rate = %+v, low %v", rate, rate.Low())
	}
}

// The ticket's bar: 50 open PRs cost one gh process.
func TestOpenPRsForFiftyPRsIsOneProcess(t *testing.T) {
	var page struct {
		Data struct {
			Repository struct {
				PullRequests struct {
					Nodes []map[string]any `json:"nodes"`
				} `json:"pullRequests"`
			} `json:"repository"`
		} `json:"data"`
	}
	for i := 1; i <= 50; i++ {
		page.Data.Repository.PullRequests.Nodes = append(page.Data.Repository.PullRequests.Nodes,
			map[string]any{"number": i, "state": "OPEN", "headRefName": fmt.Sprintf("saddle/t%d", i)})
	}
	out, err := json.Marshal(page)
	if err != nil {
		t.Fatal(err)
	}
	processes := 0
	g := NewGitHub("/repo", "saddle/", func(context.Context, string, ...string) ([]byte, error) {
		processes++
		return out, nil
	})
	prs, err := g.OpenPRs(ctx)
	if err != nil || len(prs) != 50 || processes != 1 {
		t.Fatalf("got %d PRs from %d gh processes, err %v; want 50 from 1", len(prs), processes, err)
	}
}

func TestPRReadsAMergedPR(t *testing.T) {
	g, _ := newGH(t)
	pr, err := g.PR(ctx, 990)
	if err != nil {
		t.Fatal(err)
	}
	if pr.Number != 990 || pr.State != Merged || pr.Head != "v2-core" || pr.Mergeable != MergeUnknown || pr.Review != ReviewNone || len(pr.Checks) != 2 {
		t.Errorf("PR = %+v", pr)
	}
}

// Auth reads the token's scopes from the headers of one request.
// #1072: the queue's checks run on base with the PR merged in, so a PR that
// is green on its head can fail there. The rejection is read with the PR.
func TestPRReadsAMergeQueueRejectionUntilSomethingHappensToThePR(t *testing.T) {
	g, fake := newGH(t)
	fake.files["pullRequest("] = "pr_rejected.json"
	pr, err := g.PR(ctx, 4950)
	if err != nil {
		t.Fatal(err)
	}
	if state, _ := Counted(pr.Checks, nil, false); state != Passed || pr.InQueue || pr.AutoMerge {
		t.Fatalf("PR = %+v; want it green on its head and out of the queue", pr)
	}
	// Only the required check that failed: test-backend-race failed too, and the queue does not wait for it.
	if len(pr.QueueFailed) != 1 || pr.QueueFailed[0].Name != "check-migrations" || pr.QueueFailed[0].State != Failed {
		t.Fatalf("QueueFailed = %+v; want check-migrations", pr.QueueFailed)
	}
	// The log is the merge queue's job, not the green one on the head.
	if _, err := g.FailedCheckLog(ctx, 4950, "check-migrations", 100); err != nil || !slices.Contains(fake.calls[len(fake.calls)-1], "21") {
		t.Errorf("calls = %q, err %v; want the log of job 21", fake.calls, err)
	}
	// A push, or a new request, is then the last event: the rejection is over.
	fake.files["pullRequest("] = "pr_pushed_after_rejection.json"
	if pr, err = g.PR(ctx, 4950); err != nil || pr.QueueFailed != nil {
		t.Errorf("QueueFailed = %+v, err %v; want none after a push", pr.QueueFailed, err)
	}
	if got := queueFailed([]Check{{Name: "slow", State: Pending}}, "url"); len(got) != 1 || got[0].Name != "merge queue" || got[0].State != Failed {
		t.Errorf("a rejection that names no failed check = %+v; want the queue itself", got)
	}
}

func TestAuthReadsTheTokensScopes(t *testing.T) {
	answer := func(out string, err error) Runner {
		return func(_ context.Context, _ string, args ...string) ([]byte, error) {
			if strings.Join(args, " ") != "api -i user" {
				t.Errorf("gh ran with %q", args)
			}
			return []byte(out), err
		}
	}
	scopes, known, err := Auth(ctx, GH, answer("HTTP/2.0 200 OK\r\nX-Oauth-Scopes: gist, read:org, repo, workflow\r\nX-Github-Request-Id: 1\r\n\r\n{\"login\":\"octocat\"}\n", nil), "/repo")
	if err != nil || !known || !reflect.DeepEqual(scopes, []string{"gist", "read:org", "repo", "workflow"}) {
		t.Errorf("scopes = %q, known %v, err %v", scopes, known, err)
	}
	// A fine-grained token sends no such header; a classic one with no scopes sends an empty one.
	if scopes, known, err = Auth(ctx, GH, answer("HTTP/2.0 200 OK\r\n\r\n{}\n", nil), "/repo"); err != nil || known || scopes != nil {
		t.Errorf("no header: scopes = %q, known %v, err %v", scopes, known, err)
	}
	if scopes, known, err = Auth(ctx, GH, answer("HTTP/2.0 200 OK\r\nx-oauth-scopes: \r\n\r\n{}\n", nil), "/repo"); err != nil || !known || len(scopes) != 0 {
		t.Errorf("an empty header: scopes = %q, known %v, err %v", scopes, known, err)
	}
	signedOut := errors.New("gh api -i: exit status 4: To get started with GitHub CLI, please run: gh auth login")
	if _, known, err = Auth(ctx, GH, answer("", signedOut), "/repo"); !errors.Is(err, signedOut) || known {
		t.Errorf("signed out: known %v, err %v", known, err)
	}
}

func TestRepoSettingsAndBaseChecks(t *testing.T) {
	g, fake := newGH(t)
	s, err := g.RepoSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := Settings{Base: "main", Methods: []Method{Squash, Rebase}, AutoMerge: true, SquashTitle: "commit_or_pr_title",
		SquashMessage: "commit_messages", Protected: true, RequiredChecks: []string{"lint", "v2"}, UpToDate: true, Reviews: 1, SignedCommits: true}
	if !reflect.DeepEqual(s, want) {
		t.Errorf("settings:\n got %+v\nwant %+v", s, want)
	}
	checks, err := g.BaseChecks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// coverage is red on base but not required, so base's required checks pass.
	if len(checks) != 3 || !checks[0].Required || checks[2].Required || Rollup(checks, true) != Passed || Rollup(checks, false) != Failed {
		t.Errorf("base checks = %+v", checks)
	}

	fake.files["defaultBranchRef"] = "repo_unprotected.json"
	s, err = g.RepoSettings(ctx)
	if err != nil || s.Protected || s.RequiredChecks != nil || s.UpToDate || s.MergeQueue {
		t.Errorf("unprotected settings = %+v, err %v", s, err)
	}
}

func TestIssuesAndTimeline(t *testing.T) {
	g, _ := newGH(t)
	issues, err := g.Issues(ctx, "area:merge")
	if err != nil {
		t.Fatal(err)
	}
	if len(issues) != 2 || issues[0].Number != 27 || !issues[0].Open || issues[0].Author != "brandonapol" || issues[0].Editor != "" ||
		issues[1].Editor != "octocat" || !reflect.DeepEqual(issues[1].Labels, []string{"enhancement", "area:merge"}) {
		t.Errorf("issues = %+v", issues)
	}
	issue, err := g.Issue(ctx, 966)
	if err != nil || issue.Number != 966 || issue.Body != "Part of #955." || !issue.Open {
		t.Errorf("issue = %+v, err %v", issue, err)
	}
	events, err := g.IssueTimeline(ctx, 966)
	if err != nil {
		t.Fatal(err)
	}
	want := []LabelEvent{
		{Label: "enhancement", Actor: "brandonapol", Added: true, At: time.Date(2026, 11, 23, 21, 49, 20, 0, time.UTC)},
		{Label: "area:merge", Actor: "brandonapol", Added: true, At: time.Date(2026, 11, 23, 21, 49, 21, 0, time.UTC)},
		{Label: "saddle:ready", Actor: "octocat", Added: false, At: time.Date(2026, 11, 23, 21, 50, 0, 0, time.UTC)},
	}
	if !reflect.DeepEqual(events, want) {
		t.Errorf("timeline:\n got %+v\nwant %+v", events, want)
	}
}

func TestPermission(t *testing.T) {
	g, fake := newGH(t)
	if p, err := g.Permission(ctx, "brandonapol"); err != nil || p != PermAdmin || !p.CanWrite() {
		t.Errorf("permission = %q, err %v", p, err)
	}
	fake.fail["/permission"] = errors.New("gh api repos: exit status 1: gh: Not Found (HTTP 404)")
	if p, err := g.Permission(ctx, "nobody"); err != nil || p != PermNone || p.CanWrite() {
		t.Errorf("unknown user: permission = %q, err %v", p, err)
	}
	fake.fail["/permission"] = errors.New("gh api repos: exit status 1: HTTP 502")
	if _, err := g.Permission(ctx, "brandonapol"); err == nil {
		t.Error("a forge failure read as a permission")
	}
	if PermRead.CanWrite() || !PermWrite.CanWrite() {
		t.Error("CanWrite is wrong for read or write")
	}
}

func TestCreatePRReturnsTheNumberGHPrints(t *testing.T) {
	g, _ := newGH(t)
	n, err := g.CreatePR(ctx, NewPR{Head: "saddle/t14", Base: "main", Title: "t", Body: "b"})
	if err != nil || n != 1002 {
		t.Errorf("CreatePR = %d, %v; want 1002", n, err)
	}
}

func TestFailedCheckLog(t *testing.T) {
	g, _ := newGH(t)
	log, err := g.FailedCheckLog(ctx, 990, "lint", 14)
	if err != nil || log != "9 FAIL: TestX\n" {
		t.Errorf("log = %q, err %v; want the last 14 bytes", log, err)
	}
	// GitGuardian's check is not an Actions job: no log, no rerun.
	if _, err := g.FailedCheckLog(ctx, 990, "GitGuardian Security Checks", 100); !errors.Is(err, ErrUnsupported) {
		t.Errorf("log of a third-party check: err = %v, want ErrUnsupported", err)
	}
	if err := g.RerunCheck(ctx, 990, "GitGuardian Security Checks"); !errors.Is(err, ErrUnsupported) {
		t.Errorf("rerun of a third-party check: err = %v, want ErrUnsupported", err)
	}
}

func TestRemovingALabelThatIsGoneSucceeds(t *testing.T) {
	g, fake := newGH(t)
	fake.fail["-X DELETE"] = errors.New("gh api: exit status 1: gh: Label does not exist (HTTP 404)")
	if err := g.RemoveLabel(ctx, 7, "needs-human"); err != nil {
		t.Errorf("RemoveLabel = %v, want nil", err)
	}
	fake.fail["-X POST"] = errors.New("gh api: exit status 1: gh: Not Found (HTTP 404)")
	if err := g.AddLabel(ctx, 7, "needs-human"); err == nil {
		t.Error("AddLabel on a missing issue succeeded")
	}
}

func TestAnErrorOrGarbageFromGHIsAnError(t *testing.T) {
	g := NewGitHub("/repo", "", func(context.Context, string, ...string) ([]byte, error) { return []byte("not json"), nil })
	if _, err := g.OpenPRs(ctx); err == nil {
		t.Error("OpenPRs decoded garbage")
	}
	g = NewGitHub("/repo", "", func(context.Context, string, ...string) ([]byte, error) { return nil, nil })
	if _, err := g.PR(ctx, 1); err == nil {
		t.Error("PR decoded nothing")
	}
	if g.Rate().Low() {
		t.Error("no reading yet reads as low")
	}
}

// Every method's argv, against the recorded transcript. Run with -update
// after changing a command, and read the diff.
func TestArgumentsMatchTheTranscript(t *testing.T) {
	g, fake := newGH(t)
	var b strings.Builder
	step := func(name string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		fmt.Fprintf(&b, "# %s\n", name)
		for _, call := range fake.calls {
			fmt.Fprintf(&b, "gh %q\n", call)
		}
		fake.calls = nil
	}
	_, err := g.OpenPRs(ctx)
	step("OpenPRs", err)
	_, err = g.PR(ctx, 990)
	step("PR", err)
	_, err = g.CreatePR(ctx, NewPR{Head: "saddle/t14", Base: "main", Title: "v2: example", Body: "## Summary\n\nCloses #966", Draft: true})
	step("CreatePR", err)
	step("EditPR", g.EditPR(ctx, 1001, "new title", "new body"))
	step("ClosePR", g.ClosePR(ctx, 1001))
	step("ReopenPR", g.ReopenPR(ctx, 1001))
	step("EnableAutoMerge", g.EnableAutoMerge(ctx, 1001, "c6b7259f", Squash))
	step("Merge", g.Merge(ctx, 1001, "c6b7259f", Squash))
	step("DisableAutoMerge", g.DisableAutoMerge(ctx, 1001))
	step("UpdateBranch rebase", g.UpdateBranch(ctx, 1001, true))
	step("UpdateBranch merge", g.UpdateBranch(ctx, 1001, false))
	step("AddLabel", g.AddLabel(ctx, 1001, "needs-human"))
	step("RemoveLabel", g.RemoveLabel(ctx, 1001, "needs human/now"))
	step("Comment", g.Comment(ctx, 1001, "saddle gave up: @file is not read"))
	_, err = g.FailedCheckLog(ctx, 990, "lint", 4096)
	step("FailedCheckLog", err)
	step("RerunCheck", g.RerunCheck(ctx, 990, "lint"))
	_, err = g.Issues(ctx, "saddle:ready")
	step("Issues", err)
	_, err = g.Issue(ctx, 966)
	step("Issue", err)
	step("CloseIssue", g.CloseIssue(ctx, 966))
	_, err = g.IssueTimeline(ctx, 966)
	step("IssueTimeline", err)
	_, err = g.Permission(ctx, "brandonapol")
	step("Permission", err)
	_, err = g.RepoSettings(ctx)
	step("RepoSettings", err)
	_, err = g.BaseChecks(ctx)
	step("BaseChecks", err)

	const golden = "testdata/gh_transcript.txt"
	if *update {
		if err := os.WriteFile(golden, []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if b.String() != string(want) {
		t.Errorf("gh arguments changed (run with -update and read the diff):\n got:\n%s\nwant:\n%s", b.String(), want)
	}
}
