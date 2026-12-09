package engine

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/brandonapol/saddle/internal/core"
	"github.com/brandonapol/saddle/internal/forge"
	"github.com/brandonapol/saddle/internal/store"
)

// republish is the worker's fix: a turn is given the task's messages, it
// finishes, and saddle pushes a new head to the same PR.
func (m *merges) republish(id, pr int64, sha string) {
	m.t.Helper()
	m.tx(func(x *store.Tx) error {
		attempt, err := x.StartAttempt(store.Attempt{Task: id, Provider: "fake"})
		if err != nil {
			return err
		}
		if pending, err := x.Pending(id); err != nil {
			return err
		} else if len(pending) > 0 {
			if err := x.Deliver(id, pending[len(pending)-1].ID, attempt); err != nil {
				return err
			}
		}
		_, err = x.EndAttempt(attempt, "ok", "")
		return err
	})
	m.event(id, core.Event{Kind: core.Finished, Arg: "done"})
	if sha != "" {
		m.f.Push(pr, sha)
	}
	m.event(id, core.Event{Kind: core.Published, PR: pr})
	m.e.forgeChanged()
}

func TestRedCIGoesBackToItsTaskWithTheLogAndGreenResetsTheCount(t *testing.T) {
	m := newMerges(t, required(), nil)
	m.set("automerge", "off") // so that the green PR stays to be looked at
	id, pr := m.open()
	other, otherPR := m.open()
	m.f.SetLog(pr, "ci", "--- FAIL: TestX (0.01s)\nFAIL")
	m.f.SetCheck(pr, "ci", forge.Failed)
	m.run()
	m.want(id, "working: ci")
	m.want(other, "pr_open: checks") // only the task's own PR is affected
	got := m.inbox(id)
	for _, want := range []string{"ci: CI is red on your PR", "- ci failed", "--- FAIL: TestX", "call finish again"} {
		if !strings.Contains(got, want) {
			t.Errorf("the worker's message lacks %q:\n%s", want, got)
		}
	}
	if n := task(m.snap(), id).FixAttempts; n != 1 || m.calls("RerunCheck") != 0 || m.pr(otherPR).State != forge.Open {
		t.Errorf("%d fixes counted, %d reruns; want one fix and no rerun", n, m.calls("RerunCheck"))
	}
	// The same head red again (the worker finished without a fix) is the
	// same cause: it is not said twice.
	m.republish(id, pr, "")
	m.run()
	if m.want(id, "working: ci"); m.inbox(id) != "" {
		t.Errorf("the same red head was reported twice:\n%s", m.inbox(id))
	}
	m.republish(id, pr, "fixed")
	m.f.SetCheck(pr, "ci", forge.Passed)
	m.run()
	m.want(id, "pr_open: review")
	if n := task(m.snap(), id).FixAttempts; n != 0 {
		t.Errorf("%d fixes counted on a green PR; want the count reset", n)
	}
}

func TestAFlakyCheckIsRerunOnceBeforeItIsTheTasksToFix(t *testing.T) {
	m := newMerges(t, required(), func(o *Options) {
		o.Config.CI.Flaky, o.Config.CI.Required.Names = []string{"e2e"}, []string{"ci", "e2e"}
	})
	id, pr := m.open()
	m.f.SetCheck(pr, "e2e", forge.Failed)
	m.run()
	m.read()
	if m.want(id, "pr_open: checks"); m.calls("RerunCheck") != 1 || m.inbox(id) != "" {
		t.Fatalf("%d reruns, inbox %q; want the flaky check rerun once and the task left alone", m.calls("RerunCheck"), m.inbox(id))
	}
	m.f.SetCheck(pr, "e2e", forge.Failed) // red again, on the same head
	m.read()
	if m.want(id, "working: ci"); m.calls("RerunCheck") != 1 {
		t.Errorf("%d reruns; want one per head", m.calls("RerunCheck"))
	}
	// A failure that is not all flaky is not rerun at all.
	id, pr = m.open()
	m.f.SetCheck(pr, "e2e", forge.Failed)
	m.f.SetCheck(pr, "ci", forge.Failed)
	m.run()
	if m.want(id, "working: ci"); m.calls("RerunCheck") != 1 {
		t.Errorf("%d reruns; want none for a failure [ci] flaky does not cover", m.calls("RerunCheck"))
	}
}

func TestAConflictGoesBackWithTheFilesAndHowToRebase(t *testing.T) {
	m := newMerges(t, required(), nil)
	sh(t, m.o.Repo.Dir, "git checkout -q -b saddle/t1 main && echo mine > a.txt && echo new > b.txt && git add a.txt b.txt && git commit -q -m work && git checkout -q main")
	sh(t, t.TempDir(), "git clone -q "+m.o.Repo.Dir+"/../origin.git . && echo theirs > a.txt && git add a.txt && git commit -q -m base && git push -q origin main")
	id, pr := m.open()
	m.f.SetMergeable(pr, forge.Conflicting)
	m.run()
	m.want(id, "working: conflict")
	got := m.inbox(id)
	for _, want := range []string{"conflict: Your PR #1 conflicts with origin/main", "git fetch origin && git rebase origin/main", "\na.txt", "call finish again"} {
		if !strings.Contains(got, want) {
			t.Errorf("the worker's message lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "b.txt") || sh(t, m.o.Repo.Dir, "git status --porcelain --untracked-files=no") != "" {
		t.Errorf("the message names a file that does not conflict, or the checkout was touched:\n%s", got)
	}
}

func TestPastTheCapTheTaskGivesUpUntilRetryOrTheLabelIsRemoved(t *testing.T) {
	m := newMerges(t, required(), func(o *Options) { o.Config.Merge.FixAttempts = 1 })
	gaveUp := func() (id, pr int64) {
		id, pr = m.open()
		m.f.SetCheck(pr, "ci", forge.Failed)
		m.run()
		m.want(id, "working: ci")
		m.republish(id, pr, fmt.Sprintf("second-%d", pr))
		m.f.SetCheck(pr, "ci", forge.Failed)
		m.run()
		m.want(id, "blocked: gave_up")
		return id, pr
	}
	id, pr := gaveUp()
	comments := func() (out []string) {
		for _, c := range m.f.Calls() {
			if strings.HasPrefix(c, "Comment[") {
				out = append(out, c)
			}
		}
		return out
	}
	if cs := comments(); len(cs) != 1 || !strings.Contains(cs[0], "gave up on this PR after 1 fixes") || !strings.Contains(cs[0], "the checks ci") ||
		!slices.Contains(m.pr(pr).Labels, core.NeedsHuman) {
		t.Fatalf("comments %v, labels %v; want one comment naming what failed, and the label", cs, m.pr(pr).Labels)
	}
	if did := m.read(); len(did) != 0 || m.inbox(id) != "" {
		t.Errorf("a task that gave up: the engine did %v, inbox %q; want it left alone", did, m.inbox(id))
	}
	// Someone takes the label off: the task goes back to work.
	m.f.Label(pr, core.NeedsHuman, "owner", false)
	m.read()
	m.want(id, "ready: slot")
	if n := task(m.snap(), id).FixAttempts; n != 0 || !strings.Contains(m.inbox(id), "label was taken off your PR") {
		t.Errorf("%d fixes counted, inbox %q; want the count reset and the worker told", n, m.inbox(id))
	}
	// `saddle retry` does the same, and saddle takes the label off.
	id, pr = gaveUp()
	m.event(id, core.Event{Kind: core.Retry})
	m.run()
	if m.want(id, "ready: slot"); slices.Contains(m.pr(pr).Labels, core.NeedsHuman) || len(comments()) != 2 {
		t.Errorf("labels %v, %d comments; want the label gone and one comment per task that gave up", m.pr(pr).Labels, len(comments()))
	}
}

func TestWhileBaseIsRedNoFixStarts(t *testing.T) {
	m := newMerges(t, required(), nil)
	m.f.SetBaseChecks(forge.Check{Name: "ci", State: forge.Failed, Required: true})
	red, redPR := m.open()
	conflict, conflictPR := m.open()
	m.f.SetCheck(redPR, "ci", forge.Failed)
	m.f.SetMergeable(conflictPR, forge.Conflicting)
	m.run()
	m.read()
	m.want(red, "pr_open: checks")
	m.want(conflict, "pr_open: checks")
	if m.inbox(red)+m.inbox(conflict) != "" {
		t.Errorf("a worker was told to fix while base is red: %q %q", m.inbox(red), m.inbox(conflict))
	}
	m.f.SetBaseChecks(forge.Check{Name: "ci", State: forge.Passed, Required: true})
	m.read()
	m.want(red, "working: ci")
	m.want(conflict, "working: conflict")
}

// The provider no longer has the worker's session: the turn that resumed it
// crashed. The next one is a new session, told again why it is working.
func TestAFixWhoseSessionIsGoneStartsAFreshOne(t *testing.T) {
	p := newPub(t, func(o *Options) { o.Exe = "/bin/true" }) // a wrapper that does nothing
	p.commit("b.txt", "two", "Add b")
	p.finish("Add b", body)
	if err := p.publish(); err != nil {
		t.Fatal(err)
	}
	p.tx(func(x *store.Tx) error {
		task, err := x.Task(p.id)
		if err != nil {
			return err
		}
		task.Session = "gone"
		if err := x.PutTask(task, "session", "gone"); err != nil {
			return err
		}
		if _, _, err := x.Transition(p.id, core.Event{Kind: core.PRObserved, Arg: "red"}); err != nil {
			return err
		}
		if _, err := x.Send(store.Message{To: p.id, Sender: "saddle", Kind: "ci", Body: "CI is red on your PR #1"}); err != nil {
			return err
		}
		crashed, err := x.StartAttempt(store.Attempt{Task: p.id, Provider: "fake"})
		if err != nil {
			return err
		}
		pending, err := x.Pending(p.id)
		if err != nil {
			return err
		}
		if err := x.Deliver(p.id, pending[len(pending)-1].ID, crashed); err != nil {
			return err
		}
		if _, err := x.EndAttempt(crashed, "crash", "no conversation found with session id gone"); err != nil {
			return err
		}
		_, _, err = x.Transition(p.id, core.Event{Kind: core.TurnEnded, Arg: "crash"})
		return err
	})
	if err := p.e.startTurn(bg, core.Action{Do: core.DoStartTurn, Task: p.id}); err != nil {
		t.Fatal(err)
	}
	var given []string
	p.tx(func(x *store.Tx) error {
		last, err := x.LastAttempt(p.id)
		if err != nil {
			return err
		}
		msgs, err := x.Delivered(last.ID)
		for _, msg := range msgs {
			given = append(given, msg.Body)
		}
		return err
	})
	all := strings.Join(given, "\n")
	if p.task().Session != "" || !strings.Contains(all, "CI is red on your PR #1") || !strings.Contains(all, "could not be resumed") || !strings.Contains(all, "git log") {
		t.Errorf("session %q, the new turn's messages:\n%s\nwant no session, the reason again, and a pointer to git log", p.task().Session, all)
	}
}

// What the screens show of the forge is written after each read, and
// nothing is decided from it.
func TestAForgeReadIsWrittenForDisplay(t *testing.T) {
	m := newMerges(t, required(), nil)
	m.f.SetBaseChecks(forge.Check{Name: "ci", State: forge.Failed, Required: true})
	id, pr := m.open()
	m.f.SetCheck(pr, "ci", forge.Passed)
	m.f.SetCheck(pr, "docs", forge.Failed)
	m.run()
	snap := m.snap()
	if got := snap.Settings[baseChecks].Value; got != "red" {
		t.Errorf("%s = %q, want red", baseChecks, got)
	}
	want := store.PR{Task: id, Number: pr, HeadSHA: m.pr(pr).HeadSHA, State: "open", Mergeable: "clean",
		Checks: []store.Check{{Name: "ci", State: "pass"}, {Name: "docs", State: "fail"}}}
	if len(snap.PRs) != 1 {
		t.Fatalf("prs = %+v, want the one row", snap.PRs)
	}
	got := snap.PRs[0]
	got.Observed = 0
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("prs row:\n got %+v\nwant %+v", got, want)
	}
	m.f.SetBaseChecks(forge.Check{Name: "ci", State: forge.Pending, Required: true})
	m.read()
	if got := m.snap().Settings[baseChecks].Value; got != "pending" {
		t.Errorf("%s = %q, want pending", baseChecks, got)
	}
}

// #1055: a fix takes a slot like any other turn. With one worker, of two
// PRs that conflict at once the older is fixed and the younger waits in
// pr_open with its message held; the owner's message is not held behind it.
func TestConflictFixesWaitForASlot(t *testing.T) {
	m := newMerges(t, required(), func(o *Options) { o.Config.Limits.Workers = 1 })
	older, olderPR := m.open()
	younger, youngerPR := m.open()
	m.f.SetMergeable(olderPR, forge.Conflicting)
	m.f.SetMergeable(youngerPR, forge.Conflicting)
	m.run()
	m.want(older, "working: conflict")
	m.want(younger, "pr_open: conflict")
	if got := m.inbox(younger); !strings.Contains(got, "conflict: Your PR #2 conflicts") {
		t.Errorf("the waiting fix's message is not kept for its turn:\n%s", got)
	}
	if did := m.read(); slices.ContainsFunc(did, func(d string) bool { return strings.HasPrefix(d, "observe_pr:t2") || strings.HasPrefix(d, "deliver") }) {
		t.Errorf("the waiting fix was observed or delivered again: %v", did)
	}
	m.want(younger, "pr_open: conflict")
	if n := task(m.snap(), younger).FixAttempts; n != 1 {
		t.Errorf("the waiting fix counted %d fixes; want 1", n)
	}
	// The older one's fix ends: its slot goes to the younger.
	m.republish(older, olderPR, "fixed")
	m.f.SetMergeable(olderPR, forge.MergeClean)
	m.read()
	m.want(younger, "working: conflict")

	// The owner's message to a fix that waits is delivered at once.
	third, thirdPR := m.open()
	m.f.SetMergeable(thirdPR, forge.Conflicting)
	m.read()
	m.want(third, "pr_open: conflict")
	m.tx(func(x *store.Tx) error {
		_, err := x.Send(store.Message{To: third, Sender: "owner", Body: "look at this first"})
		return err
	})
	m.run()
	m.want(third, "working: message")
}

// #1055: a start planned before another start took the last slot gives no
// slot: the grant counts the working tasks in its own transaction.
func TestAStartPlannedBeforeTheLastSlotWentWaits(t *testing.T) {
	m := newMerges(t, required(), func(o *Options) { o.Config.Limits.Workers = 1 })
	busy, _ := m.open()
	waiting, _ := m.open()
	m.tx(func(x *store.Tx) error {
		for _, id := range []int64{busy, waiting} {
			if _, _, err := x.Transition(id, core.Event{Kind: core.PRObserved, Arg: "conflicting"}); err != nil {
				return err
			}
		}
		_, _, err := x.Transition(busy, core.Event{Kind: core.SlotGranted})
		return err
	})
	if err := m.e.startTurn(bg, core.Action{Do: core.DoStartTurn, Task: waiting}); err != nil {
		t.Fatal(err)
	}
	m.want(busy, "working: conflict")
	m.want(waiting, "pr_open: conflict")
}
