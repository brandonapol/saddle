package engine

import (
	"fmt"
	"strings"
	"testing"

	"github.com/brandonapol/saddle/internal/forge"
)

// queued is a repo whose base merges through a merge queue, with one green
// PR that the queue rejects: "ci" passes on its head and fails on base with
// it merged in (#1072: two PRs each added a migration with the same number).
func queued(t *testing.T, configure func(o *Options)) (m *merges, id, pr int64) {
	set := required()
	set.MergeQueue, set.AutoMerge = true, false
	m = newMerges(t, set, configure)
	id, pr = m.open()
	m.f.FailInQueue(pr, "ci")
	m.f.SetLog(pr, "ci", "091_b.up.sql: number 91 is already used by 091_a")
	m.f.SetCheck(pr, "ci", forge.Passed)
	return m, id, pr
}

func TestAPRTheMergeQueueRejectsGoesBackToItsTaskAndIsNotQueuedAgain(t *testing.T) {
	m, id, pr := queued(t, nil)
	m.run()
	for range 5 { // every later read says the same: green on its head, and not in the queue
		m.read()
	}
	if n := m.calls("EnableAutoMerge"); n != 1 {
		t.Errorf("the merge was asked for %d times; want once: the queue's answer stands until the PR changes", n)
	}
	m.want(id, "working: ci")
	got := m.inbox(id)
	for _, want := range []string{"ci: The merge queue removed your PR", "- ci failed", "number 91 is already used", "git rebase origin/main", "call finish again"} {
		if !strings.Contains(got, want) {
			t.Errorf("the worker's message lacks %q:\n%s", want, got)
		}
	}
	if n := task(m.snap(), id).FixAttempts; n != 1 {
		t.Errorf("%d fixes counted; want one", n)
	}

	// The worker's push ends the rejection: the merge is asked for once more.
	m.f.FailInQueue(pr)
	m.f.SetCI(forge.Passed)
	m.republish(id, pr, "renumbered")
	m.run()
	m.read()
	if m.want(id, "merged"); m.calls("EnableAutoMerge") != 2 {
		t.Errorf("calls = %v; want the fixed head queued once", m.f.Calls())
	}
}

func TestARejectedPRThatGaveUpNoLongerHoldsTheYoungerOnes(t *testing.T) {
	m, id, pr := queued(t, func(o *Options) { o.Config.Merge.FixAttempts = 1 })
	younger, youngerPR := m.open()
	for i := range 2 { // both branches change a.txt
		sh(t, m.o.Repo.Dir, fmt.Sprintf("git checkout -q -b saddle/t%d main && echo %d >> a.txt && git add a.txt && git commit -q -m work && git checkout -q main", i+1, i))
	}
	m.f.SetCheck(youngerPR, "ci", forge.Passed)
	m.run()
	m.want(id, "working: ci")
	m.want(younger, "pr_open: queue") // it waits for the older PR, which is being fixed
	m.republish(id, pr, "")           // the worker changed nothing: the queue's answer stands
	m.run()
	m.read()
	m.want(id, "blocked: gave_up")
	m.want(younger, "merged")
}

func TestAFlakyCheckInTheMergeQueueIsAskedForOnceMore(t *testing.T) {
	m, id, pr := queued(t, func(o *Options) { o.Config.CI.Flaky = []string{"ci"} })
	m.run() // asked, rejected, asked once more because the check is flaky, rejected again: it is the task's now
	m.read()
	m.want(id, "working: ci")
	if n := m.calls("EnableAutoMerge"); n != 2 || m.calls("RerunCheck") != 0 || m.pr(pr).State != forge.Open {
		t.Errorf("calls = %v; want the merge asked for twice, and no job rerun on the head, where the check passed", m.f.Calls())
	}
}
