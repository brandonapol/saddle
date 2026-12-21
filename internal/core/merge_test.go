package core

import (
	"fmt"
	"strings"
	"testing"
)

// open builds a task that is pr_open with PR #id, in its state since 100*id.
func open(id int64, reason string) ObservedTask {
	t := task(id, "pr_open:"+reason, true)
	t.PR = id
	return t
}

// pr builds PR #n as the forge reports it: "passed auto behind" is its
// checks and what else is true of it.
func pr(n int64, is string, files ...string) ObservedPR {
	words := strings.Fields(is)
	has := func(w string) bool { return strings.Contains(" "+is+" ", " "+w+" ") }
	p := ObservedPR{Number: n, HeadSHA: fmt.Sprintf("sha%d", n), Checks: words[0], Conflicting: has("conflicting"),
		Behind: has("behind"), Review: has("review"), AutoMerge: has("auto"), InQueue: has("queued"), Files: files}
	if p.Checks == "failed" {
		p.Failed = []string{"ci"}
	}
	return p
}

// prBrief prints a plan as "request_merge:t1(now) observe_pr:t2(red)".
func prBrief(plan []Action) string {
	var out []string
	for _, a := range plan {
		out = append(out, fmt.Sprintf("%s(%s)", a.Key(), a.Arg))
	}
	return strings.Join(out, " ")
}

func TestPlanKeepsPRsMoving(t *testing.T) {
	const at = 1000 // the forge read: after every task here entered its state
	type forge = ForgeRead
	waiting := task(1, "ready:overlap:t2", true) // its PR went red; its fix waits for t2, which overlaps it (#1084)
	waiting.PR, waiting.Touches = 1, []string{"a.go"}
	merging := open(2, "queue")
	merging.Touches = []string{"a.go"}
	publishing := task(1, "working:publishing", true)
	publishing.PR = 1
	fixing := task(1, "working:ci", true)
	fixing.PR = 1
	for _, c := range []struct {
		name  string
		off   bool // automerge is off
		tasks []ObservedTask
		forge ForgeRead
		want  string
	}{
		{"with no current read of the forge every PR is left alone", false,
			[]ObservedTask{open(1, "checks")}, forge{PRs: []ObservedPR{pr(1, "passed")}}, ""},
		{"a PR that left the open ones is read by itself", false,
			[]ObservedTask{open(1, "checks"), open(2, "held")}, forge{At: at}, "observe_pr:t1() observe_pr:t2()"},
		{"whatever its task is doing, and before anything else for it", false,
			[]ObservedTask{publishing}, forge{At: at}, "observe_pr:t1()"},
		{"a task that is fixing its open PR gets its turn", false,
			[]ObservedTask{fixing}, forge{At: at, PRs: []ObservedPR{pr(1, "failed")}}, "start_turn:t1()"},
		{"a merge is asked for as soon as the PR is open: the forge waits for the checks", false,
			[]ObservedTask{open(1, "checks")}, forge{At: at, PRs: []ObservedPR{pr(1, "pending")}}, "request_merge:t1()"},
		{"and once", false,
			[]ObservedTask{open(1, "checks"), open(2, "checks")}, forge{At: at, PRs: []ObservedPR{pr(1, "pending auto"), pr(2, "pending queued")}}, ""},
		{"a red check and a conflict go back to the task; a held one's waits for release (#1055)", false,
			[]ObservedTask{open(1, "checks"), held(open(2, "held")), open(3, "queue")},
			forge{At: at, PRs: []ObservedPR{pr(1, "failed auto"), pr(2, "passed conflicting"), pr(3, "failed conflicting")}},
			"observe_pr:t1(red) observe_pr:t3(conflicting)"},
		{"and is said once: a fix that waits for its slot is not observed again", false,
			[]ObservedTask{open(1, "ci"), open(2, "conflict")},
			forge{At: at, PRs: []ObservedPR{pr(1, "failed auto"), pr(2, "passed conflicting")}}, ""},
		{"a fix that waits is dropped when the PR no longer needs it", false,
			[]ObservedTask{open(1, "conflict")}, forge{At: at, PRs: []ObservedPR{pr(1, "pending")}}, "observe_pr:t1(checks)"},
		{"green is queue, or review when a person must act", false,
			[]ObservedTask{open(1, "checks"), open(2, "checks"), open(3, "queue"), open(4, "review")},
			forge{At: at, PRs: []ObservedPR{pr(1, "passed auto"), pr(2, "passed auto review"), pr(3, "pending auto"), pr(4, "passed auto review")}},
			"observe_pr:t1(queue) observe_pr:t2(review) observe_pr:t3(checks)"},
		{"with automerge off nothing is asked, and a green PR waits for the owner", true,
			[]ObservedTask{open(1, "checks"), open(2, "checks"), open(3, "review")},
			forge{At: at, Serial: true, PRs: []ObservedPR{pr(1, "pending"), pr(2, "passed"), pr(3, "passed behind")}}, "observe_pr:t2(review)"},
		{"automerge turned off takes the request back", true,
			[]ObservedTask{open(1, "checks")}, forge{At: at, PRs: []ObservedPR{pr(1, "pending auto")}}, "cancel_merge:t1()"},
		{"so does a hold, and a held PR is asked nothing", false,
			[]ObservedTask{held(open(1, "held")), held(open(2, "held"))},
			forge{At: at, Serial: true, PRs: []ObservedPR{pr(1, "passed auto"), pr(2, "passed behind")}}, "cancel_merge:t1()"},
		{"a PR whose files overlap an older open PR waits, with no merge asked for", false,
			[]ObservedTask{fixing, open(2, "checks"), open(3, "checks"), open(4, "queue")},
			forge{At: at, PRs: []ObservedPR{pr(1, "failed", "a.go", "b.go"), pr(2, "pending", "c.go", "b.go"), pr(3, "pending", "d.go"), pr(4, "passed", "a.go")}},
			"start_turn:t1() request_merge:t3()"},
		{"but not one whose task has yet to start its fix: that task waits for this PR, so this PR merges (#1084)", false,
			[]ObservedTask{waiting, merging},
			forge{At: at, Serial: true, PRs: []ObservedPR{pr(1, "failed", "a.go"), pr(2, "passed", "a.go")}},
			"request_merge:t2()"},
		{"while base is red no merge and no update is asked for", false,
			[]ObservedTask{open(1, "checks"), open(2, "queue")},
			forge{At: at, Serial: true, BaseRed: true, PRs: []ObservedPR{pr(1, "pending"), pr(2, "passed auto behind")}}, ""},
		{"and it resumes by itself when base is green", false,
			[]ObservedTask{open(1, "checks")}, forge{At: at, PRs: []ObservedPR{pr(1, "pending")}}, "request_merge:t1()"},

		{"behind: the oldest green PR is updated, and only it", false,
			[]ObservedTask{open(2, "queue"), open(3, "queue"), open(4, "queue")},
			forge{At: at, Serial: true, PRs: []ObservedPR{pr(4, "passed auto behind"), pr(2, "passed auto behind"), pr(3, "passed auto behind")}},
			"update_branch:t2()"},
		{"none is updated while one that is up to date is on its way to merge", false,
			[]ObservedTask{open(2, "checks"), open(3, "queue")},
			forge{At: at, Serial: true, PRs: []ObservedPR{pr(2, "pending auto"), pr(3, "passed auto behind")}}, ""},
		{"one that went red, waits for a review or is still running on old base does not hold the others", false,
			[]ObservedTask{fixing, open(2, "review"), open(3, "checks"), open(4, "queue"), open(5, "queue")},
			forge{At: at, Serial: true, PRs: []ObservedPR{pr(1, "failed auto"), pr(2, "passed auto review"), pr(3, "pending auto behind"),
				pr(4, "passed auto behind"), pr(5, "passed auto behind")}},
			"start_turn:t1() update_branch:t4()"},
		{"a PR is asked to merge before it is updated", false,
			[]ObservedTask{open(1, "queue"), open(2, "queue")},
			forge{At: at, Serial: true, PRs: []ObservedPR{pr(1, "passed behind"), pr(2, "passed auto behind")}}, "request_merge:t1()"},
		{"with a merge queue saddle only asks: the queue updates", false,
			[]ObservedTask{open(1, "queue"), open(2, "queue")},
			forge{At: at, PRs: []ObservedPR{pr(1, "passed behind"), pr(2, "passed queued behind")}}, "request_merge:t1()"},

		{"base requires no checks: nothing is asked while a check runs", false,
			[]ObservedTask{open(1, "checks")}, forge{At: at, Direct: true, PRs: []ObservedPR{pr(1, "pending")}}, ""},
		{"a red one goes back to the task", false,
			[]ObservedTask{open(1, "checks")}, forge{At: at, Direct: true, PRs: []ObservedPR{pr(1, "failed")}}, "observe_pr:t1(red)"},
		{"all passed is noted first", false,
			[]ObservedTask{open(1, "checks")}, forge{At: at, Direct: true, PRs: []ObservedPR{pr(1, "passed")}}, "observe_pr:t1(queue)"},
		{"and the merge waits for a read later than that", false,
			[]ObservedTask{open(1, "queue")}, forge{At: 100, Direct: true, PRs: []ObservedPR{pr(1, "passed")}}, ""},
		{"which asks for a plain merge", false,
			[]ObservedTask{open(1, "queue")}, forge{At: at, Direct: true, PRs: []ObservedPR{pr(1, "passed")}}, "request_merge:t1(now)"},
		{"but not for a held PR, one in review, or with automerge off", true,
			[]ObservedTask{open(1, "review")}, forge{At: at, Direct: true, PRs: []ObservedPR{pr(1, "passed")}}, ""},
		{"where base must be in a PR too (a fast-forward project), a green one that is behind is updated, not merged", false,
			[]ObservedTask{open(1, "queue")}, forge{At: at, Direct: true, Serial: true, PRs: []ObservedPR{pr(1, "passed behind")}}, "update_branch:t1()"},
		{"and one at a time: the one that is up to date merges, the one behind it waits", false,
			[]ObservedTask{open(1, "queue"), open(2, "queue")},
			forge{At: at, Direct: true, Serial: true, PRs: []ObservedPR{pr(1, "passed"), pr(2, "passed behind")}}, "request_merge:t1(now)"},
	} {
		o := Observation{Tasks: c.tasks, Forge: c.forge, Automerge: !c.off}
		if got := prBrief(Plan(o)); got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
	}
}

// A request the forge refused backs off while the PR's head stays the same,
// and is made again at once for a new head.
func TestAMergeRequestBacksOffUntilTheHeadChanges(t *testing.T) {
	o := Observation{Now: 5000, Automerge: true, Tasks: []ObservedTask{open(1, "checks")},
		Forge: ForgeRead{At: 1000, PRs: []ObservedPR{pr(1, "pending")}}}
	first := Plan(o)[0]
	o.Retries = []ObservedRetry{{Key: first.Key(), Hash: first.Hash(), NextAt: 9000}}
	if a := Plan(o)[0]; a.Do != DoRequestMerge || a.After != 9000 {
		t.Errorf("after a failure: %+v; want the request due at 9000", a)
	}
	o.Forge.PRs[0].HeadSHA = "pushed"
	if a := Plan(o)[0]; a.After != 0 {
		t.Errorf("after a push: %+v; want the request due now", a)
	}
}

// Base going red is one of the things the owner is told once (#970's
// notices): its key is there while base is red and gone when it is green.
func TestBaseGoingRedIsANoticeToTheOwner(t *testing.T) {
	o := Observation{Now: 5000, Notify: true, Forge: ForgeRead{At: 1000, BaseRed: true}}
	if due, _ := Unsent(o); len(due) != 1 || due[0].Key != "base_red" || !strings.Contains(due[0].Text, "red") {
		t.Fatalf("due = %+v; want the one notice that base is red", due)
	}
	if got := prBrief(Plan(o)); got != "notify_owner()" {
		t.Errorf("the plan is %q; want notify_owner", got)
	}
	o.Notified = map[string]bool{"base_red": true}
	if due, _ := Unsent(o); len(due) != 0 {
		t.Errorf("told once, and due again: %+v", due)
	}
	o.Forge.BaseRed = false
	if len(Notices(o)) != 0 {
		t.Error("base is green and the notice is still there: the next red would not be told")
	}
}
