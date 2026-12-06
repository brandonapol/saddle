package forge

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

// glab stands in for the glab binary: it records each argv and answers the
// first endpoint whose marker the argv holds, longest marker first.
type glab struct {
	t       *testing.T
	calls   []string
	answers map[string]string
	fail    map[string]error
}

func (g *glab) run(_ context.Context, dir string, args ...string) ([]byte, error) {
	argv := strings.Join(args, " ")
	g.calls = append(g.calls, argv)
	if dir != "/repo" || args[0] != "api" {
		g.t.Errorf("glab ran %q in %q, want `api` in /repo", argv, dir)
	}
	best := ""
	for marker := range g.answers {
		if strings.Contains(argv, marker) && len(marker) > len(best) {
			best = marker
		}
	}
	for marker, err := range g.fail {
		if strings.Contains(argv, marker) && len(marker) >= len(best) {
			return []byte(g.answers[marker]), err
		}
	}
	if best == "" {
		g.t.Errorf("glab was asked %q, which the test has no answer for", argv)
	}
	return []byte(g.answers[best]), nil
}

const (
	glProjectJSON = `{"path_with_namespace":"group/project","default_branch":"master","merge_method":"ff","squash_option":"default_off"}`
	glMRJSON      = `{"iid":12,"title":"Add a thing","description":"Closes #7","state":"opened","web_url":"https://gitlab.com/group/project/-/merge_requests/12",
		"draft":false,"source_branch":"saddle/t3","target_branch":"master","sha":"abc","labels":["needs-human"],"has_conflicts":false,
		"detailed_merge_status":"need_rebase","merge_when_pipeline_succeeds":true,"head_pipeline":{"id":90,"sha":"abc"}}`
	glJobsJSON = `[{"id":501,"name":"test","status":"failed","allow_failure":false,"web_url":"https://gitlab.com/group/project/-/jobs/501"},
		{"id":502,"name":"lint","status":"success","web_url":"https://gitlab.com/group/project/-/jobs/502"},
		{"id":503,"name":"flaky","status":"failed","allow_failure":true,"web_url":"https://gitlab.com/group/project/-/jobs/503"},
		{"id":504,"name":"deploy","status":"manual","web_url":"https://gitlab.com/group/project/-/jobs/504"},
		{"id":505,"name":"e2e","status":"running","web_url":"https://gitlab.com/group/project/-/jobs/505"}]`
)

func newGLab(t *testing.T) (*GitLab, *glab) {
	g := &glab{t: t, fail: map[string]error{}, answers: map[string]string{
		"projects/:id":                glProjectJSON,
		"merge_requests?state=opened": `[` + glMRJSON + `,{"iid":13,"source_branch":"someone/else","state":"opened"}]`,
		"merge_requests/12":           glMRJSON,
		"pipelines/90/jobs":           glJobsJSON,
		"pipelines/91/jobs":           `[]`,
		"repository/commits/master":   `{"id":"abc","last_pipeline":{"id":90,"sha":"abc","status":"running"}}`,
	}}
	return NewGitLab("/repo", "saddle/", g.run), g
}

func TestGitLabReadsAnMRAndItsPipelineAsAPRAndItsChecks(t *testing.T) {
	f, g := newGLab(t)
	ctx := context.Background()
	prs, err := f.OpenPRs(ctx)
	if err != nil || len(prs) != 1 {
		t.Fatalf("OpenPRs = %v, %v: want saddle's one MR and not someone else's", prs, err)
	}
	want := PR{Number: 12, Title: "Add a thing", Body: "Closes #7", URL: "https://gitlab.com/group/project/-/merge_requests/12", State: Open,
		Head: "saddle/t3", HeadSHA: "abc", Base: "master", Labels: []string{"needs-human"}, Mergeable: MergeClean, Behind: true, AutoMerge: true,
		Checks: []Check{
			{Name: "test", State: Failed, URL: "https://gitlab.com/group/project/-/jobs/501"},
			{Name: "lint", State: Passed, URL: "https://gitlab.com/group/project/-/jobs/502"},
			{Name: "flaky", State: Skipped, URL: "https://gitlab.com/group/project/-/jobs/503"},  // it may fail
			{Name: "deploy", State: Skipped, URL: "https://gitlab.com/group/project/-/jobs/504"}, // manual never holds a PR
			{Name: "e2e", State: Pending, URL: "https://gitlab.com/group/project/-/jobs/505"},
		}}
	if !reflect.DeepEqual(prs[0], want) {
		t.Errorf("the PR is\n%+v, want\n%+v", prs[0], want)
	}
	if state, failed := Counted(prs[0].Checks, nil, true); state != Failed || !reflect.DeepEqual(failed, []string{"test"}) {
		t.Errorf("with no required names every job counts: %s %v, want failed [test]", state, failed)
	}
	base, err := f.BaseChecks(ctx)
	if err != nil || len(base) != 5 {
		t.Errorf("BaseChecks = %v, %v: want the jobs of the pipeline of master's head", base, err)
	}
	// A head that no pipeline ran for has no checks, whatever an older commit's said.
	g.answers["repository/commits/master"] = `{"id":"def","last_pipeline":null}`
	if base, err := f.BaseChecks(ctx); err != nil || base != nil {
		t.Errorf("BaseChecks with no pipeline for the head = %v, %v", base, err)
	}

	// What an MR says about itself, one field at a time.
	for name, c := range map[string]struct {
		json string
		ok   func(PR) bool
	}{
		"merged":           {`{"state":"merged"}`, func(p PR) bool { return p.State == Merged }},
		"closed":           {`{"state":"closed"}`, func(p PR) bool { return p.State == Closed }},
		"a draft":          {`{"state":"opened","draft":true}`, func(p PR) bool { return p.Draft }},
		"a conflict":       {`{"state":"opened","has_conflicts":true,"detailed_merge_status":"conflict"}`, func(p PR) bool { return p.Mergeable == Conflicting }},
		"not worked out":   {`{"state":"opened","detailed_merge_status":"checking"}`, func(p PR) bool { return p.Mergeable == MergeUnknown }},
		"waits on review":  {`{"state":"opened","detailed_merge_status":"not_approved"}`, func(p PR) bool { return p.Review == ReviewRequired }},
		"changes asked":    {`{"state":"opened","detailed_merge_status":"requested_changes"}`, func(p PR) bool { return p.Review == ChangesRequested }},
		"mergeable":        {`{"state":"opened","detailed_merge_status":"mergeable"}`, func(p PR) bool { return p.Mergeable == MergeClean && !p.Behind && p.Review == ReviewNone }},
		"no pipeline yet":  {`{"state":"opened","sha":"new"}`, func(p PR) bool { return p.Checks == nil }},
		"an old pipeline":  {`{"state":"opened","sha":"new","head_pipeline":{"id":90,"sha":"abc"}}`, func(p PR) bool { return p.Checks == nil }},
		"its own pipeline": {`{"state":"opened","sha":"abc","head_pipeline":{"id":90,"sha":"abc"}}`, func(p PR) bool { return len(p.Checks) == 5 }},
		// GitLab would not run it, or its YAML is wrong: it failed with no job to blame.
		"a pipeline that failed with no jobs": {`{"state":"opened","sha":"abc","head_pipeline":{"id":91,"sha":"abc","status":"failed","web_url":"https://gitlab.com/p/91"}}`,
			func(p PR) bool {
				return reflect.DeepEqual(p.Checks, []Check{{Name: "pipeline", State: Failed, URL: "https://gitlab.com/p/91"}})
			}},
		"a failed pipeline with its failed job": {`{"state":"opened","sha":"abc","head_pipeline":{"id":90,"sha":"abc","status":"failed"}}`, func(p PR) bool { return len(p.Checks) == 5 }},
	} {
		g.answers["merge_requests/12"] = c.json
		if p, err := f.PR(ctx, 12); err != nil || !c.ok(p) {
			t.Errorf("%s: PR = %+v, %v", name, p, err)
		}
	}
}

func TestGitLabAsksForEachChangeThroughTheAPI(t *testing.T) {
	f, g := newGLab(t)
	ctx := context.Background()
	g.answers["-X POST projects/:id/merge_requests"] = `{"iid":14}`
	for name, c := range map[string]struct {
		do   func() error
		want string
	}{
		"edit":     {func() error { return f.EditPR(ctx, 12, "T", "B") }, "api -X PUT projects/:id/merge_requests/12 -f title=T -f description=B"},
		"close":    {func() error { return f.ClosePR(ctx, 12) }, "api -X PUT projects/:id/merge_requests/12 -f state_event=close"},
		"reopen":   {func() error { return f.ReopenPR(ctx, 12) }, "api -X PUT projects/:id/merge_requests/12 -f state_event=reopen"},
		"merge":    {func() error { return f.Merge(ctx, 12, "abc", Squash) }, "api -X PUT projects/:id/merge_requests/12/merge -f sha=abc -F squash=true"},
		"merge ff": {func() error { return f.Merge(ctx, 12, "abc", Rebase) }, "api -X PUT projects/:id/merge_requests/12/merge -f sha=abc -F squash=false"},
		"auto": {func() error { return f.EnableAutoMerge(ctx, 12, "abc", Squash) },
			"api -X PUT projects/:id/merge_requests/12/merge -F merge_when_pipeline_succeeds=true -f sha=abc -F squash=true"},
		"cancel":        {func() error { return f.DisableAutoMerge(ctx, 12) }, "api -X POST projects/:id/merge_requests/12/cancel_merge_when_pipeline_succeeds"},
		"update":        {func() error { return f.UpdateBranch(ctx, 12, true) }, "api -X PUT projects/:id/merge_requests/12/rebase"},
		"label":         {func() error { return f.AddLabel(ctx, 12, "needs-human") }, "api -X PUT projects/:id/merge_requests/12 -f add_labels=needs-human"},
		"unlabel":       {func() error { return f.RemoveLabel(ctx, 12, "needs-human") }, "api -X PUT projects/:id/merge_requests/12 -f remove_labels=needs-human"},
		"comment":       {func() error { return f.Comment(ctx, 12, "hi") }, "api -X POST projects/:id/merge_requests/12/notes -f body=hi"},
		"issue label":   {func() error { return f.AddIssueLabel(ctx, 7, "needs-human") }, "api -X PUT projects/:id/issues/7 -f add_labels=needs-human"},
		"issue comment": {func() error { return f.CommentIssue(ctx, 7, "hi") }, "api -X POST projects/:id/issues/7/notes -f body=hi"},
		"issue close":   {func() error { return f.CloseIssue(ctx, 7) }, "api -X PUT projects/:id/issues/7 -f state_event=close"},
		"rerun":         {func() error { return f.RerunCheck(ctx, 12, "test") }, "api -X POST projects/:id/jobs/501/retry"},
	} {
		g.calls = nil
		if err := c.do(); err != nil || g.calls[len(g.calls)-1] != c.want {
			t.Errorf("%s: glab ran %q (%v), want %q", name, g.calls, err, c.want)
		}
	}
	n, err := f.CreatePR(ctx, NewPR{Head: "saddle/t4", Base: "master", Title: "T", Body: "B", Draft: true})
	if want := "api -X POST projects/:id/merge_requests -f source_branch=saddle/t4 -f target_branch=master -f title=Draft: T -f description=B"; err != nil || n != 14 || g.calls[len(g.calls)-1] != want {
		t.Errorf("CreatePR = %d, %v after %q", n, err, g.calls[len(g.calls)-1])
	}
	// A branch that has its open MR gets that one back, not an error.
	g.fail["-X POST projects/:id/merge_requests"] = errors.New("glab api: exit status 1: HTTP 409")
	g.answers["-X POST projects/:id/merge_requests"] = `{"message":["Another open merge request already exists for this source branch: !12"]}`
	g.answers["source_branch=saddle%2Ft3"] = `[{"iid":12}]`
	if n, err := f.CreatePR(ctx, NewPR{Head: "saddle/t3", Base: "master", Title: "T"}); err != nil || n != 12 {
		t.Errorf("CreatePR for a branch with an open MR = %d, %v, want 12", n, err)
	}
	if err := f.RerunCheck(ctx, 12, "not-a-job"); !errors.Is(err, ErrUnsupported) {
		t.Errorf("rerunning a check that is no job: %v, want ErrUnsupported", err)
	}
	g.answers["jobs/501/trace"] = "section_start:1700000000:step_script\r\x1b[0K\x1b[32;1m$ make test\x1b[0;m\nFAIL: TestThing\n"
	if log, err := f.FailedCheckLog(ctx, 12, "test", 16); err != nil || log != "FAIL: TestThing\n" {
		t.Errorf("FailedCheckLog = %q, %v: want the end of the trace without its codes", log, err)
	}
}

func TestGitLabReadsTheProjectsSettings(t *testing.T) {
	f, g := newGLab(t)
	ctx := context.Background()
	g.answers["protected_branches/master"] = `{"name":"master"}`
	g.answers["approval_rules"] = `[{"approvals_required":1},{"approvals_required":2}]`
	got, err := f.RepoSettings(ctx)
	want := Settings{Base: "master", Methods: []Method{Squash, Rebase}, AutoMerge: true, SquashTitle: "commit_or_pr_title", SquashMessage: "commit_messages",
		Protected: true, UpToDate: true, Reviews: 2}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("RepoSettings =\n%+v, %v, want\n%+v", got, err, want)
	}
	// What needs more access or a paid plan is left out, not an error.
	g.fail["protected_branches/master"] = errors.New("HTTP 404")
	g.fail["approval_rules"] = errors.New("HTTP 403")
	g.answers["projects/:id"] = `{"default_branch":"master","merge_method":"merge","squash_option":"always"}`
	got, err = f.RepoSettings(ctx)
	want = Settings{Base: "master", Methods: []Method{Squash}, AutoMerge: true, SquashTitle: "commit_or_pr_title", SquashMessage: "commit_messages"}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("RepoSettings on a merge-commit project =\n%+v, %v, want\n%+v", got, err, want)
	}
	g.answers["projects/:id"] = `{"default_branch":"master","merge_method":"rebase_merge","squash_option":"never"}`
	if got, _ = f.RepoSettings(ctx); !reflect.DeepEqual(got.Methods, []Method{MergeCommit}) || !got.UpToDate {
		t.Errorf("a semi-linear project that never squashes: %+v", got)
	}
	g.fail["projects/:id"] = errors.New("HTTP 401")
	if _, err = f.RepoSettings(ctx); err == nil {
		t.Error("a project that cannot be read is an error")
	}
}

func TestGitLabReadsTicketsAndWhoMayApproveThem(t *testing.T) {
	f, g := newGLab(t)
	ctx := context.Background()
	issue := `{"iid":7,"title":"Do it","description":"the text","state":"opened","web_url":"https://gitlab.com/group/project/-/issues/7","author":{"username":"ann"},"labels":["saddle:ready","bug"]}`
	g.answers["issues?state=opened&labels=saddle%3Aready"] = `[` + issue + `]`
	g.answers["projects/:id/issues/7"] = issue
	g.answers["graphql"] = `{"data":{"project":{"workItems":{"nodes":[{"iid":"7","features":{"description":{"lastEditedBy":{"username":"mallory"}}}}]}}}}`
	want := Issue{Number: 7, Title: "Do it", Body: "the text", URL: "https://gitlab.com/group/project/-/issues/7", Open: true, Author: "ann", Editor: "mallory",
		Labels: []string{"saddle:ready", "bug"}}
	if got, err := f.Issues(ctx, "saddle:ready"); err != nil || len(got) != 1 || !reflect.DeepEqual(got[0], want) {
		t.Errorf("Issues = %+v, %v, want %+v", got, err, want)
	}
	if q := g.calls[len(g.calls)-1]; !strings.Contains(q, `project(fullPath:"group/project"){workItems(state:opened,labelName:["saddle:ready"],first:100){nodes{iid features{description{lastEditedBy{username}}}}}`) {
		t.Errorf("the editors were asked for with %q", q)
	}
	if got, err := f.Issue(ctx, 7); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("Issue = %+v, %v", got, err)
	}
	// Who edited the text decides whether it is trusted: not knowing is an
	// error, never "nobody".
	g.answers["graphql"] = `{"data":{"project":{"workItems":{"nodes":[]}}}}`
	if _, err := f.Issue(ctx, 7); err == nil {
		t.Error("an issue whose editor GitLab did not report was read without an error")
	}
	g.answers["graphql"] = `{"errors":[{"message":"nope"}],"data":{"project":null}}`
	if _, err := f.Issues(ctx, "saddle:ready"); err == nil {
		t.Error("issues whose editors GitLab did not report were read without an error")
	}
	g.answers["graphql"] = `{"data":{"project":{"workItems":{"nodes":[{"iid":"7","features":{"description":null}}]}}}}`
	if _, err := f.Issue(ctx, 7); err == nil {
		t.Error("an issue with no description to ask about was read without an error")
	}
	g.answers["graphql"] = `{"data":{"project":{"workItems":{"nodes":[{"iid":"7","features":{"description":{"lastEditedBy":null}}}]}}}}`
	if got, err := f.Issue(ctx, 7); err != nil || got.Editor != "" {
		t.Errorf("an issue nobody edited: editor %q, %v", got.Editor, err)
	}
	// A GitLab before 19.7 has no features: the same is asked of widgets.
	g.fail["features{"] = errors.New("glab: Field 'features' doesn't exist on type 'WorkItem'")
	g.answers["widgets{"] = `{"data":{"project":{"workItems":{"nodes":[{"iid":"7","widgets":[{},{"lastEditedBy":{"username":"mallory"}},{}]}]}}}}`
	if got, err := f.Issue(ctx, 7); err != nil || got.Editor != "mallory" {
		t.Errorf("on an older GitLab: editor %q, %v", got.Editor, err)
	}
	g.answers["widgets{"] = `{"data":{"project":{"workItems":{"nodes":[{"iid":"7","widgets":[{},{"lastEditedBy":null}]}]}}}}`
	if got, err := f.Issue(ctx, 7); err != nil || got.Editor != "" {
		t.Errorf("on an older GitLab, an issue nobody edited: editor %q, %v", got.Editor, err)
	}
	g.answers["widgets{"] = `{"data":{"project":{"workItems":{"nodes":[{"iid":"7","widgets":[{},{}]}]}}}}`
	if _, err := f.Issue(ctx, 7); err == nil {
		t.Error("on an older GitLab, an issue with no description widget was read without an error")
	}

	g.answers["issues/7/resource_label_events"] = `[
		{"user":{"username":"bob"},"created_at":"2026-12-02T10:00:00Z","label":{"name":"saddle:ready"},"action":"remove"},
		{"user":{"username":"ann"},"created_at":"2026-12-01T10:00:00Z","label":{"name":"saddle:ready"},"action":"add"},
		{"user":{"username":"ann"},"created_at":"2026-12-03T10:00:00Z","label":null,"action":"add"}]`
	at := func(day int) time.Time { return time.Date(2026, 12, day, 10, 0, 0, 0, time.UTC) }
	events, err := f.IssueTimeline(ctx, 7)
	if wantEvents := []LabelEvent{{Label: "saddle:ready", Actor: "ann", Added: true, At: at(1)}, {Label: "saddle:ready", Actor: "bob", At: at(2)}}; err != nil || !reflect.DeepEqual(events, wantEvents) {
		t.Errorf("IssueTimeline = %+v, %v, want oldest first without the deleted label", events, err)
	}

	g.answers["users?username=ann"] = `[{"id":41}]`
	g.answers["users?username=ghost"] = `[]`
	for level, want := range map[string]Permission{"50": PermAdmin, "40": PermAdmin, "30": PermWrite, "20": PermRead, "10": PermRead, "5": PermNone} {
		g.answers["members/all/41"] = `{"access_level":` + level + `}`
		if p, err := f.Permission(ctx, "ann"); err != nil || p != want {
			t.Errorf("access level %s is %s (%v), want %s", level, p, err, want)
		}
	}
	if p, err := f.Permission(ctx, "ghost"); err != nil || p != PermNone {
		t.Errorf("a user GitLab does not know: %s, %v", p, err)
	}
	g.fail["members/all/41"] = errors.New("glab api: exit status 1: 404 Not found (HTTP 404)")
	if p, err := f.Permission(ctx, "ann"); err != nil || p != PermNone {
		t.Errorf("someone who is not a member: %s, %v", p, err)
	}
	g.fail["members/all/41"] = errors.New("HTTP 500")
	if _, err := f.Permission(ctx, "ann"); err == nil {
		t.Error("a failed lookup is an error, never a permission")
	}
}

func TestNewPicksTheForgeForTheCLIAndCLIForTheCLIForTheHost(t *testing.T) {
	if _, ok := New(GH, "/repo", "saddle/", nil).(*GitHub); !ok {
		t.Error("gh is not GitHub")
	}
	if _, ok := New(GLab, "/repo", "saddle/", nil).(*GitLab); !ok {
		t.Error("glab is not GitLab")
	}
	if f := New("none", "/repo", "saddle/", nil); f != nil {
		t.Errorf("none is %v, want no forge", f)
	}
	for remote, want := range map[string]string{
		"git@gitlab.com:group/project.git":                GLab,
		"https://gitlab.com/group/project.git":            GLab,
		"ssh://git@gitlab.example.com:2222/group/project": GLab,
		"git@github.com:gitlab-fans/project.git":          GH, // the host decides, not the path
		"https://github.com/brandonapol/saddle":           GH,
		"https://git.example.com/group/project.git":       GH,
		"/srv/git/origin.git":                             GH,
		"/srv/gitlab/origin.git":                          GH, // a path has no host
		"gitlab.com:group/project.git":                    GLab,
	} {
		if got := CLIFor(remote); got != want {
			t.Errorf("CLIFor(%q) = %s, want %s", remote, got, want)
		}
	}
	// Signed in to GitLab is one read that works; it reports no scopes.
	run := func(_ context.Context, _ string, args ...string) ([]byte, error) {
		if strings.Join(args, " ") != "api user" {
			t.Errorf("glab ran with %q", args)
		}
		return []byte(`{"username":"ann"}`), nil
	}
	if scopes, known, err := Auth(context.Background(), GLab, run, "/repo"); err != nil || known || scopes != nil {
		t.Errorf("Auth on GitLab = %v, %v, %v", scopes, known, err)
	}
}
