package fake

import (
	"context"
	"testing"

	"github.com/brandonapol/saddle/v2/internal/forge"
)

// ClosePR closes an open PR and takes its merge request with it; ReopenPR
// opens a closed one again and refuses any other.
func TestAPRIsClosedAndReopened(t *testing.T) {
	bg := context.Background()
	f := New(forge.Settings{Base: "main", Methods: []forge.Method{forge.Squash}, AutoMerge: true, RequiredChecks: []string{"ci"}})
	n, err := f.CreatePR(bg, forge.NewPR{Head: "saddle/t1", Base: "main", Title: "t", Body: "b"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.ReopenPR(bg, n); err == nil {
		t.Error("an open PR was reopened")
	}
	head, _ := f.PR(bg, n)
	if err := f.EnableAutoMerge(bg, n, head.HeadSHA, forge.Squash); err != nil {
		t.Fatal(err)
	}
	if err := f.ClosePR(bg, n); err != nil {
		t.Fatal(err)
	}
	f.SetCheck(n, "ci", forge.Passed)
	if pr, _ := f.PR(bg, n); pr.State != forge.Closed || pr.AutoMerge {
		t.Fatalf("after ClosePR the PR is %s, auto-merge %v; want it closed and not merged when its checks pass", pr.State, pr.AutoMerge)
	}
	if err := f.ClosePR(bg, n); err == nil {
		t.Error("a closed PR was closed again without an error")
	}
	if err := f.ReopenPR(bg, n); err != nil {
		t.Fatal(err)
	}
	if open, _ := f.OpenPRs(bg); len(open) != 1 || open[0].Number != n {
		t.Errorf("after ReopenPR the open PRs are %+v; want #%d", open, n)
	}
	f.MergeByHand(n)
	if err := f.ReopenPR(bg, n); err == nil {
		t.Error("a merged PR was reopened")
	}
}
