package core

import (
	"strings"
	"testing"
)

func TestPlanFixesInPlace(t *testing.T) {
	gaveUp := task(1, "blocked:gave_up", true)
	gaveUp.PR = 1
	retried := task(1, "ready:slot", true)
	retried.PR = 1
	labelled := func(p ObservedPR) ObservedPR {
		p.NeedsHuman = true
		return p
	}
	for _, c := range []struct {
		name  string
		tasks []ObservedTask
		forge ForgeRead
		want  string
	}{
		{"while base is red no fix starts",
			[]ObservedTask{open(1, "checks"), open(2, "checks")},
			ForgeRead{At: 1000, BaseRed: true, PRs: []ObservedPR{pr(1, "failed"), pr(2, "passed conflicting")}}, ""},
		{"a task that gave up is left alone while its PR has the label",
			[]ObservedTask{gaveUp}, ForgeRead{At: 1000, PRs: []ObservedPR{labelled(pr(1, "failed"))}}, ""},
		{"and goes back to work when the label is taken off",
			[]ObservedTask{gaveUp}, ForgeRead{At: 1000, PRs: []ObservedPR{pr(1, "failed")}}, "retry_fix:t1()"},
		{"a task that was retried loses the label before it starts",
			[]ObservedTask{retried}, ForgeRead{At: 1000, PRs: []ObservedPR{labelled(pr(1, "failed"))}}, "unlabel:t1()"},
		{"so does a published one, after anything its PR must be told",
			[]ObservedTask{open(1, "checks"), open(2, "checks")},
			ForgeRead{At: 1000, PRs: []ObservedPR{labelled(pr(1, "pending auto")), labelled(pr(2, "failed auto"))}}, "unlabel:t1() observe_pr:t2(red)"},
	} {
		if got := prBrief(Plan(Observation{Slots: 1, Tasks: c.tasks, Forge: c.forge, Automerge: true})); got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
	}
}

func TestFlakyAndTheMessages(t *testing.T) {
	flaky := []string{"e2e", "soak"}
	for _, c := range []struct {
		failed []string
		want   bool
	}{{[]string{"e2e"}, true}, {[]string{"soak", "e2e"}, true}, {[]string{"e2e", "lint"}, false}, {nil, false}} {
		if got := Flaky(c.failed, flaky); got != c.want {
			t.Errorf("Flaky(%v) = %v, want %v", c.failed, got, c.want)
		}
	}
	ci := CIMessage(7, "abc", []FailedCheck{{Name: "lint", URL: "https://ci/1", Log: "FAIL: TestX"}, {Name: "ext", URL: "https://ext/2"}})
	for _, want := range []string{"PR #7, at abc", "- lint failed: https://ci/1", "FAIL: TestX", "- ext failed: https://ext/2", "call finish again"} {
		if !strings.Contains(ci, want) {
			t.Errorf("the CI message lacks %q:\n%s", want, ci)
		}
	}
	if strings.Count(ci, "Its log ended") != 1 {
		t.Errorf("a check with no log has a log section:\n%s", ci)
	}
	if got := GaveUp("t3", 2, "the checks lint"); !strings.Contains(got, "after 2 fixes") || !strings.Contains(got, "`saddle2 retry t3`") || !strings.Contains(got, "`needs-human`") {
		t.Errorf("the gave-up comment: %s", got)
	}
}
