package fake

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/brandonapol/saddle/v2/internal/forge"
)

var ctx = context.Background()

func protected() forge.Settings {
	return forge.Settings{Base: "main", Methods: []forge.Method{forge.Squash}, AutoMerge: true, Protected: true,
		RequiredChecks: []string{"lint", "test"}}
}

func open(t *testing.T, f *Forge, head string) int64 {
	t.Helper()
	n, err := f.CreatePR(ctx, forge.NewPR{Head: head, Base: "main", Title: head, Body: "body"})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func get(t *testing.T, f *Forge, n int64) forge.PR {
	t.Helper()
	pr, err := f.PR(ctx, n)
	if err != nil {
		t.Fatal(err)
	}
	return pr
}

func automerge(t *testing.T, f *Forge, n int64) {
	t.Helper()
	if err := f.EnableAutoMerge(ctx, n, get(t, f, n).HeadSHA, forge.Squash); err != nil {
		t.Fatal(err)
	}
}

func green(f *Forge, n int64) {
	f.SetCheck(n, "lint", forge.Passed)
	f.SetCheck(n, "test", forge.Passed)
}

func TestAutoMergeWaitsForGreen(t *testing.T) {
	f := New(protected())
	n := open(t, f, "saddle/t1")
	automerge(t, f, n)
	if pr := get(t, f, n); pr.State != forge.Open || !pr.AutoMerge || forge.Rollup(pr.Checks, true) != forge.Pending {
		t.Fatalf("with CI pending: %+v", pr)
	}
	f.SetCheck(n, "lint", forge.Passed)
	if pr := get(t, f, n); pr.State != forge.Open {
		t.Fatalf("merged with one of two required checks green: %+v", pr)
	}
	f.SetCheck(n, "test", forge.Failed)
	if pr := get(t, f, n); pr.State != forge.Open {
		t.Fatalf("merged with a red required check: %+v", pr)
	}
	f.SetCheck(n, "test", forge.Passed)
	if pr := get(t, f, n); pr.State != forge.Merged {
		t.Fatalf("green with auto-merge on, not merged: %+v", pr)
	}
	prs, err := f.OpenPRs(ctx)
	if err != nil || len(prs) != 0 {
		t.Errorf("OpenPRs after the merge = %+v, %v", prs, err)
	}
}

func TestGreenWithoutAutoMergeDoesNotMerge(t *testing.T) {
	f := New(protected())
	n := open(t, f, "saddle/t1")
	green(f, n)
	if pr := get(t, f, n); pr.State != forge.Open {
		t.Fatalf("merged a PR nobody asked to merge: %+v", pr)
	}
	automerge(t, f, n)
	if err := f.DisableAutoMerge(ctx, n); err == nil {
		t.Error("the PR merged at once, so disabling auto-merge should find it merged")
	}
}

func TestAConflictingPRDoesNotMerge(t *testing.T) {
	f := New(protected())
	n := open(t, f, "saddle/t1")
	f.SetMergeable(n, forge.Conflicting)
	green(f, n)
	automerge(t, f, n)
	if pr := get(t, f, n); pr.State != forge.Open || pr.Mergeable != forge.Conflicting {
		t.Fatalf("a conflicting PR: %+v", pr)
	}
	if err := f.UpdateBranch(ctx, n, true); err == nil {
		t.Error("UpdateBranch on a conflicting PR succeeded")
	}
	f.SetMergeable(n, forge.MergeClean)
	if pr := get(t, f, n); pr.State != forge.Merged {
		t.Fatalf("the conflict is gone, not merged: %+v", pr)
	}
}

func TestARequiredReviewHoldsTheMerge(t *testing.T) {
	s := protected()
	s.Reviews = 1
	f := New(s)
	n := open(t, f, "saddle/t1")
	green(f, n)
	automerge(t, f, n)
	if pr := get(t, f, n); pr.State != forge.Open || pr.Review != forge.ReviewRequired {
		t.Fatalf("unreviewed: %+v", pr)
	}
	f.SetReview(n, forge.Approved)
	if pr := get(t, f, n); pr.State != forge.Merged {
		t.Fatalf("approved, not merged: %+v", pr)
	}
}

// Branch protection that requires up to date: each merge leaves the rest
// behind, and updating them one at a time costs 5 + 4 CI runs (#973).
func TestRequireUpToDateMergesOneUpdateAtATime(t *testing.T) {
	s := protected()
	s.UpToDate = true
	f := New(s)
	f.SetCI(forge.Passed)
	var prs []int64
	for i := 1; i <= 5; i++ {
		prs = append(prs, open(t, f, fmt.Sprintf("saddle/t%d", i)))
	}
	for _, n := range prs {
		automerge(t, f, n)
	}
	for i, n := range prs {
		if i > 0 {
			pr := get(t, f, n)
			if pr.State != forge.Open || !pr.Behind {
				t.Fatalf("#%d should wait behind base: %+v", n, pr)
			}
			if err := f.UpdateBranch(ctx, n, true); err != nil {
				t.Fatal(err)
			}
		}
		if pr := get(t, f, n); pr.State != forge.Merged {
			t.Fatalf("#%d up to date and green, not merged: %+v", n, pr)
		}
	}
	if f.CIRuns() != 9 {
		t.Errorf("CI ran %d times, want 5 + 4", f.CIRuns())
	}
}

func TestTheMergeQueueSwitch(t *testing.T) {
	s := protected()
	s.UpToDate, s.MergeQueue, s.AutoMerge = true, true, false
	f := New(s)
	a, b := open(t, f, "saddle/t1"), open(t, f, "saddle/t2")
	automerge(t, f, a)
	automerge(t, f, b)
	if pr := get(t, f, b); !pr.InQueue || pr.State != forge.Open {
		t.Fatalf("queued and pending: %+v", pr)
	}
	green(f, a)
	green(f, b)
	// The queue brings the second PR up to date itself.
	if get(t, f, a).State != forge.Merged || get(t, f, b).State != forge.Merged {
		t.Errorf("the queue left a green PR open")
	}
	// Switched off, with auto-merge not allowed either, the forge refuses.
	s.MergeQueue = false
	f.SetSettings(s)
	c := open(t, f, "saddle/t3")
	if err := f.EnableAutoMerge(ctx, c, get(t, f, c).HeadSHA, forge.Squash); err == nil {
		t.Error("auto-merge enabled on a repo that allows neither it nor a queue")
	}
}

func TestWhatTheForgeRefuses(t *testing.T) {
	f := New(protected())
	n := open(t, f, "saddle/t1")
	if _, err := f.CreatePR(ctx, forge.NewPR{Head: "saddle/t1", Base: "main"}); err == nil {
		t.Error("a second open PR for the same branch was created")
	}
	if err := f.EnableAutoMerge(ctx, n, "stale", forge.Squash); err == nil {
		t.Error("auto-merge enabled against a stale head")
	}
	if err := f.EnableAutoMerge(ctx, n, get(t, f, n).HeadSHA, forge.Rebase); err == nil {
		t.Error("auto-merge enabled with a method the repo does not allow")
	}
	if _, err := f.PR(ctx, 99); err == nil {
		t.Error("read a PR that does not exist")
	}
	f.Close(n)
	if pr := get(t, f, n); pr.State != forge.Closed {
		t.Errorf("closed by hand: %+v", pr)
	}
	if err := f.EditPR(ctx, n, "t", "b"); err == nil {
		t.Error("edited a closed PR")
	}
	// The branch is free again once its PR is closed.
	if m := open(t, f, "saddle/t1"); m == n {
		t.Error("a new PR reused a number")
	}
}

func TestAPushStartsCIAgain(t *testing.T) {
	f := New(protected())
	heads := map[string]string{"saddle/t1": "aaa"}
	f.Heads = func(branch string) string { return heads[branch] }
	n := open(t, f, "saddle/t1")
	if pr := get(t, f, n); pr.HeadSHA != "aaa" {
		t.Fatalf("head = %s, want the pushed one", pr.HeadSHA)
	}
	green(f, n)
	heads["saddle/t1"] = "bbb"
	pr := get(t, f, n)
	if pr.HeadSHA != "bbb" || forge.Rollup(pr.Checks, true) != forge.Pending || f.CIRuns() != 2 {
		t.Errorf("after a push: %+v, %d CI runs", pr, f.CIRuns())
	}
	f.Push(n, "ccc")
	if pr := get(t, f, n); pr.HeadSHA != "ccc" || f.CIRuns() != 3 {
		t.Errorf("after Push: %+v, %d CI runs", pr, f.CIRuns())
	}
	// A rerun is the same head: no new run, the check goes back to pending.
	f.SetCheck(n, "lint", forge.Failed)
	if err := f.RerunCheck(ctx, n, "lint"); err != nil {
		t.Fatal(err)
	}
	if pr := get(t, f, n); pr.Checks[0].State != forge.Pending || f.CIRuns() != 3 {
		t.Errorf("after a rerun: %+v, %d CI runs", pr, f.CIRuns())
	}
}

func TestIssuesLabelsAndWhoAppliedThem(t *testing.T) {
	f := New(protected())
	f.SetPermission("owner", forge.PermAdmin)
	n := f.AddIssue(forge.Issue{Title: "a ticket", Body: "Difficulty: standard", Author: "outsider"})
	f.Label(n, "saddle:ready", "outsider", true)
	f.Label(n, "saddle:ready", "outsider", false)
	f.Label(n, "saddle:ready", "owner", true)
	f.EditIssue(n, func(i *forge.Issue) { i.Body, i.Editor = "edited", "outsider" })

	issues, err := f.Issues(ctx, "saddle:ready")
	if err != nil || len(issues) != 1 || issues[0].Number != n || issues[0].Editor != "outsider" || issues[0].Body != "edited" {
		t.Fatalf("issues = %+v, %v", issues, err)
	}
	events, err := f.IssueTimeline(ctx, n)
	if err != nil || len(events) != 3 {
		t.Fatalf("timeline = %+v, %v", events, err)
	}
	last := events[2]
	if last.Label != "saddle:ready" || last.Actor != "owner" || !last.Added || events[1].Added {
		t.Errorf("timeline = %+v", events)
	}
	for user, want := range map[string]bool{"owner": true, "outsider": false} {
		if p, err := f.Permission(ctx, user); err != nil || p.CanWrite() != want {
			t.Errorf("%s: permission %q, err %v", user, p, err)
		}
	}

	// Saddle's own labels are recorded as the fake's actor, once.
	for range 2 {
		if err := f.AddLabel(ctx, n, "needs-human"); err != nil {
			t.Fatal(err)
		}
	}
	events, _ = f.IssueTimeline(ctx, n)
	if len(events) != 4 || events[3].Actor != Actor {
		t.Errorf("timeline after AddLabel twice = %+v", events)
	}
	if err := f.RemoveLabel(ctx, n, "needs-human"); err != nil {
		t.Fatal(err)
	}
	if issue, err := f.Issue(ctx, n); err != nil || !reflect.DeepEqual(issue.Labels, []string{"saddle:ready"}) {
		t.Errorf("issue = %+v, %v", issue, err)
	}

	// A closed issue leaves the list, however it was closed.
	f.EditIssue(n, func(i *forge.Issue) { i.Open = false })
	if issues, _ := f.Issues(ctx, "saddle:ready"); len(issues) != 0 {
		t.Errorf("a closed issue is still listed: %+v", issues)
	}
	other := f.AddIssue(forge.Issue{Title: "another", Labels: []string{"saddle:ready"}, Author: "owner"})
	if err := f.CloseIssue(ctx, other); err != nil {
		t.Fatal(err)
	}
	if issue, _ := f.Issue(ctx, other); issue.Open {
		t.Error("CloseIssue left it open")
	}
}

func TestScriptedFailuresLogsBaseAndRate(t *testing.T) {
	f := New(protected())
	n := open(t, f, "saddle/t1")
	f.Fail("OpenPRs", errors.New("HTTP 502"))
	if _, err := f.OpenPRs(ctx); err == nil {
		t.Error("the scripted failure did not happen")
	}
	f.Fail("OpenPRs", nil)
	if prs, err := f.OpenPRs(ctx); err != nil || len(prs) != 1 {
		t.Errorf("after clearing the failure: %+v, %v", prs, err)
	}
	f.Fail("FailedCheckLog", forge.ErrUnsupported)
	if _, err := f.FailedCheckLog(ctx, n, "lint", 10); !errors.Is(err, forge.ErrUnsupported) {
		t.Errorf("err = %v, want ErrUnsupported", err)
	}
	f.Fail("FailedCheckLog", nil)
	f.SetLog(n, "lint", "line one\nFAIL: TestX")
	if log, err := f.FailedCheckLog(ctx, n, "lint", 11); err != nil || log != "FAIL: TestX" {
		t.Errorf("log = %q, %v", log, err)
	}

	f.SetBaseChecks(forge.Check{Name: "lint", State: forge.Failed, Required: true})
	if checks, err := f.BaseChecks(ctx); err != nil || forge.Rollup(checks, true) != forge.Failed {
		t.Errorf("base checks = %+v, %v", checks, err)
	}
	if s, err := f.RepoSettings(ctx); err != nil || !reflect.DeepEqual(s, protected()) {
		t.Errorf("settings = %+v, %v", s, err)
	}
	f.SetRate(forge.Rate{Limit: 5000, Remaining: 100})
	if !f.Rate().Low() {
		t.Error("100 of 5000 left is low")
	}
	if err := f.Comment(ctx, n, "gave up on lint"); err != nil {
		t.Fatal(err)
	}
	calls := f.Calls()
	if last := calls[len(calls)-1]; !strings.HasPrefix(last, "Comment[") || !strings.Contains(last, "gave up on lint") {
		t.Errorf("last call = %q", last)
	}
}

// A PR someone merges by hand is simply what the next read sees.
func TestMergedByHand(t *testing.T) {
	f := New(protected())
	n := open(t, f, "saddle/t1")
	f.MergeByHand(n)
	if pr := get(t, f, n); pr.State != forge.Merged {
		t.Errorf("merged by hand: %+v", pr)
	}
}
