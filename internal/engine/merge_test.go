package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/brandonapol/saddle/internal/core"
	"github.com/brandonapol/saddle/internal/forge"
	forgefake "github.com/brandonapol/saddle/internal/forge/fake"
	"github.com/brandonapol/saddle/internal/store"
)

// merges is a world with a fake forge and an engine whose ticks the test
// runs itself, one action at a time, so nothing here waits or races. Only
// the actions that keep PRs moving are applied: no turn is started.
type merges struct {
	*world
	e *Engine
	f *forgefake.Forge
}

// required is a repo whose base requires the check "ci", as GitHub reports
// it for classic protection and for a ruleset alike.
func required() forge.Settings {
	return forge.Settings{Base: "main", Methods: []forge.Method{forge.Squash}, AutoMerge: true, RequiredChecks: []string{"ci"}}
}

// noChecks is a repo whose base requires no checks: this one.
func noChecks() forge.Settings {
	return forge.Settings{Base: "main", Methods: []forge.Method{forge.Squash, forge.MergeCommit}, AutoMerge: true}
}

func newMerges(t *testing.T, set forge.Settings, configure func(o *Options)) *merges {
	t.Helper()
	m := &merges{world: newWorld(t), f: forgefake.New(set)}
	o := m.o
	o.Forge = m.f
	if configure != nil {
		configure(&o)
	}
	m.e = &Engine{s: m.s, o: o, wake: make(chan struct{}, 1), busy: map[string]bool{}, spawned: map[int64]bool{}}
	return m
}

// open makes a task that is pr_open with a PR on the forge, as publishing
// leaves it. Its branch is saddle/t<id>, which exists only on the forge
// unless the test made it.
func (m *merges) open() (id, pr int64) {
	m.t.Helper()
	m.tx(func(x *store.Tx) error {
		task, err := x.CreateTask(store.Task{Title: "a task", Provider: "fake"})
		id = task.ID
		return err
	})
	return id, m.publish(id, fmt.Sprintf("saddle/t%d", id), "")
}

func (m *merges) publish(id int64, branch, worktree string) int64 {
	m.t.Helper()
	pr, err := m.f.CreatePR(bg, forge.NewPR{Head: branch, Base: "main", Title: branch, Body: "body"})
	if err != nil {
		m.t.Fatal(err)
	}
	m.tx(func(x *store.Tx) error {
		for _, e := range []core.Event{{Kind: core.SlotGranted}, {Kind: core.Finished, Arg: "done"}, {Kind: core.Published, PR: pr}} {
			if _, _, err := x.Transition(id, e); err != nil {
				return err
			}
		}
		task, err := x.Task(id)
		if err != nil {
			return err
		}
		task.Branch, task.Worktree = branch, worktree
		return x.PutTask(task, "worktree", worktree)
	})
	m.e.forgeChanged() // as publishing does
	return pr
}

func (m *merges) event(id int64, e core.Event) {
	m.t.Helper()
	m.tx(func(x *store.Tx) error {
		_, _, err := x.Transition(id, e)
		return err
	})
}

func (m *merges) set(key, value string) {
	m.t.Helper()
	m.tx(func(x *store.Tx) error { return x.Set(key, value, "owner") })
}

// run is the engine's ticks until nothing about a PR is left to do: the
// forge is read when no read is current, and each planned action that is
// due is applied and its result recorded. It returns what was applied. An
// action planned over and over is the hot loop an apply function must never
// cause, and fails the test.
func (m *merges) run() (did []string) {
	m.t.Helper()
	for round := 0; ; round++ {
		if round == 30 {
			m.t.Fatalf("the plan never came to rest: %v", did)
		}
		if m.e.read.At == 0 {
			if err := m.e.observeForge(bg, core.Action{}); err != nil {
				m.t.Fatal(err)
			}
			continue
		}
		obs := m.e.observe(m.snap(), m.clock.Now().UnixMilli())
		applied := 0
		for _, a := range core.Plan(obs) {
			if t := task(m.snap(), a.Task); a.Do == core.DoStartTurn && core.WaitsForFix(core.Task{State: core.State(t.State), Reason: t.Reason}) {
				// The slot a fix waits for (#1055), and no wrapper: these tests run no turn.
				m.tx(func(x *store.Tx) error {
					_, _, err := x.Transition(a.Task, core.Event{Kind: core.SlotGranted})
					return err
				})
				applied++
				continue
			}
			if a.Do == core.DoStartTurn || a.Do == core.DoCreateWorktree || a.After > obs.Now {
				continue
			}
			err := appliers[a.Do].fn(m.e, bg, a)
			if serr := m.e.settle(bg, a, err); serr != nil {
				m.t.Fatal(serr)
			}
			what := fmt.Sprintf("%s(%s)", a.Key(), a.Arg)
			if err != nil {
				what += " failed"
			}
			did, applied = append(did, what), applied+1
		}
		if applied == 0 {
			return did
		}
	}
}

// read is the next forge interval: time passes, the forge is read again,
// and the engine acts on it.
func (m *merges) read() []string {
	m.t.Helper()
	m.clock.advance(m.o.Config.Forge.Interval)
	m.e.read.At = 0
	return m.run()
}

func (m *merges) calls(method string) (n int) {
	for _, c := range m.f.Calls() {
		if strings.HasPrefix(c, method+"[") {
			n++
		}
	}
	return n
}

// want checks a task's state and reason, as "pr_open: checks".
func (m *merges) want(id int64, at string) {
	m.t.Helper()
	t := task(m.snap(), id)
	if got := strings.TrimSuffix(t.State+": "+t.Reason, ": "); got != at {
		m.t.Errorf("t%d is %s; want %s", id, got, at)
	}
}

func (m *merges) pr(n int64) forge.PR {
	m.t.Helper()
	pr, err := m.f.PR(bg, n)
	if err != nil {
		m.t.Fatal(err)
	}
	return pr
}

func (m *merges) inbox(id int64) string {
	var bodies []string
	m.tx(func(x *store.Tx) error {
		msgs, err := x.Pending(id)
		for _, msg := range msgs {
			bodies = append(bodies, msg.Kind+": "+msg.Body)
		}
		return err
	})
	return strings.Join(bodies, "\n")
}

func TestAutoMergeIsAskedForOnceAndAMergedTaskIsCleanedUp(t *testing.T) {
	m := newMerges(t, required(), nil)
	var id int64
	m.tx(func(x *store.Tx) error {
		task, err := x.CreateTask(store.Task{Title: "Add b", Provider: "fake"})
		id = task.ID
		return err
	})
	wt, err := m.o.Repo.Create(bg, id, "Add b")
	if err != nil {
		t.Fatal(err)
	}
	pr := m.publish(id, wt.Branch, wt.Dir)
	if did := m.run(); !slices.Equal(did, []string{"request_merge:t1()"}) {
		t.Fatalf("with CI pending the engine did %v; want one merge request", did)
	}
	head := m.pr(pr).HeadSHA
	if !slices.Contains(m.f.Calls(), fmt.Sprintf("EnableAutoMerge[%d %s squash]", pr, head)) || !m.pr(pr).AutoMerge {
		t.Errorf("calls = %v; want auto-merge asked for #%d at its head %s with the repo's method", m.f.Calls(), pr, head)
	}
	if did := m.read(); len(did) != 0 || m.calls("EnableAutoMerge") != 1 {
		t.Errorf("the next read did %v, %d requests in all; want nothing more", did, m.calls("EnableAutoMerge"))
	}
	m.want(id, "pr_open: checks")
	// CI goes green and the forge merges. Saddle never does.
	m.f.SetCheck(pr, "ci", forge.Passed)
	died := false
	m.e.o.Step = func(name string) {
		if name == "worktree removed" && !died {
			died = true
			panic("the engine dies between removing the worktree and recording the merge")
		}
	}
	func() {
		defer func() { _ = recover() }()
		m.read()
	}()
	if m.want(id, "pr_open: checks"); !died {
		t.Fatal("the engine did not get as far as removing the worktree")
	}
	if did := m.run(); !slices.Equal(did, []string{"observe_pr:t1()"}) {
		t.Errorf("the next engine did %v; want it to finish the one observation", did)
	}
	m.want(id, "merged")
	if _, err := os.Stat(wt.Dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the worktree is still there: %v", err)
	}
	if out := sh(t, m.o.Repo.Dir, "git branch --list 'saddle/*'"); out != "" {
		t.Errorf("the local branch is still there: %s", out)
	}
	// Applied again, as after a crash that lost nothing: no change, no error.
	if err := m.e.observePR(bg, core.Action{Do: core.DoObservePR, Task: id}); err != nil || m.calls("Merge") != 0 {
		t.Errorf("observing a merged task again: %v, %d merges by saddle", err, m.calls("Merge"))
	}
}

func TestEachThingTheForgeSaysAboutAPR(t *testing.T) {
	set := required()
	set.Reviews = 1
	m := newMerges(t, set, nil)
	red, redPR := m.open()
	conflict, conflictPR := m.open()
	closed, closedPR := m.open()
	review, reviewPR := m.open()
	byHand, byHandPR := m.open()
	m.run()
	m.f.SetCheck(redPR, "ci", forge.Failed)
	m.f.SetMergeable(conflictPR, forge.Conflicting)
	m.f.Close(closedPR)
	m.f.SetCheck(reviewPR, "ci", forge.Passed)
	m.f.MergeByHand(byHandPR)
	m.read()
	m.want(red, "working: ci")
	m.want(conflict, "working: conflict")
	m.want(closed, "closed: pr_closed")
	m.want(review, "pr_open: review")
	m.want(byHand, "merged")
	if got := m.inbox(red); !strings.Contains(got, "ci: CI is red") || !strings.Contains(got, "- ci failed") || task(m.snap(), red).FixAttempts != 1 {
		t.Errorf("the red task's inbox: %q, fixes %d; want one message naming the failed check, and a fix counted", got, task(m.snap(), red).FixAttempts)
	}
	if got := m.inbox(conflict); !strings.Contains(got, "conflict: Your PR") {
		t.Errorf("the conflicting task's inbox: %q; want one message", got)
	}
	// A PR merged by hand while its task is fixing it is merged all the same.
	m.f.MergeByHand(redPR)
	m.f.SetReview(reviewPR, forge.Approved) // and the forge merges the reviewed one
	m.read()
	m.want(red, "merged")
	m.want(review, "merged")
	if n := m.calls("Merge"); n != 0 {
		t.Errorf("saddle asked for %d plain merges on a repo whose forge holds PRs", n)
	}
}

// The ticket's bar: with "require up to date" and five green PRs, each merge
// costs one more CI run, not one per PR still open.
func TestBehindBaseOnePRIsUpdatedAtATime(t *testing.T) {
	set := required()
	set.UpToDate = true
	m := newMerges(t, set, nil)
	m.f.SetCI(forge.Passed)
	var ids []int64
	for range 5 {
		id, _ := m.open()
		ids = append(ids, id)
	}
	for round := 0; round < 10 && len(m.snap().Live) > 0; round++ {
		m.read()
	}
	for _, id := range ids {
		m.want(id, "merged")
	}
	if runs, updates := m.f.CIRuns(), m.calls("UpdateBranch"); runs != 5+4 || updates != 4 || m.calls("EnableAutoMerge") != 5 {
		t.Errorf("%d CI runs, %d updates, %d merge requests; want 5 + 4 runs, 4 updates and 5 requests", runs, updates, m.calls("EnableAutoMerge"))
	}
}

func TestNoOtherPRIsUpdatedUntilTheUpdatedOneMergesOrGoesRed(t *testing.T) {
	set := required()
	set.UpToDate = true
	m := newMerges(t, set, nil)
	m.f.SetCI(forge.Passed)
	_, _ = m.open()
	second, secondPR := m.open()
	third, thirdPR := m.open()
	m.f.SetCI(forge.Pending) // from now on a CI run takes its time
	m.run()                  // #1 merges, the others are behind, and #2 is updated
	m.read()
	m.read()
	if n := m.calls("UpdateBranch"); n != 1 || m.pr(secondPR).Behind || !m.pr(thirdPR).Behind {
		t.Fatalf("%d updates; want #%d alone updated while its CI runs", n, secondPR)
	}
	m.f.SetCheck(secondPR, "ci", forge.Failed)
	m.read()
	m.want(second, "working: ci")
	if n := m.calls("UpdateBranch"); n != 2 || m.pr(thirdPR).Behind {
		t.Errorf("%d updates after #%d went red; want #%d updated next", n, secondPR, thirdPR)
	}
	m.want(third, "pr_open: checks")
}

func TestWithAMergeQueueSaddleOnlyAsks(t *testing.T) {
	set := required()
	set.MergeQueue, set.UpToDate, set.AutoMerge = true, true, false
	m := newMerges(t, set, nil)
	ids := []int64{}
	for range 3 {
		id, pr := m.open()
		ids = append(ids, id)
		m.run()
		if !m.pr(pr).InQueue {
			t.Errorf("#%d is not in the merge queue", pr)
		}
	}
	m.f.SetCI(forge.Passed)
	for _, id := range ids {
		m.f.SetCheck(task(m.snap(), id).PR, "ci", forge.Passed)
	}
	m.read()
	for _, id := range ids {
		m.want(id, "merged")
	}
	if m.calls("EnableAutoMerge") != 3 || m.calls("UpdateBranch") != 0 || m.calls("Merge") != 0 {
		t.Errorf("calls = %v; want three requests, and no update: the queue does that", m.f.Calls())
	}
}

func TestAutomergeTurnedOffAndOnMidFlight(t *testing.T) {
	m := newMerges(t, required(), nil)
	m.set("automerge", "off")
	id, pr := m.open()
	if did := m.run(); len(did) != 0 || m.pr(pr).AutoMerge {
		t.Fatalf("with automerge off the engine did %v", did)
	}
	m.set("automerge", "on")
	if m.run(); !m.pr(pr).AutoMerge {
		t.Fatal("automerge turned on asked for no merge")
	}
	m.set("automerge", "off")
	if did := m.run(); !slices.Equal(did, []string{"cancel_merge:t1()"}) || m.pr(pr).AutoMerge {
		t.Fatalf("automerge turned off: the engine did %v; want the request taken back", did)
	}
	m.f.SetCheck(pr, "ci", forge.Passed)
	m.read()
	m.want(id, "pr_open: review") // green, and the owner's to merge
	if m.pr(pr).State != forge.Open {
		t.Error("the PR merged with automerge off")
	}
	m.set("automerge", "on")
	m.run()
	m.read()
	m.want(id, "merged")
}

func TestHoldTakesTheRequestBackAndReleaseAsksAgain(t *testing.T) {
	m := newMerges(t, required(), nil)
	id, pr := m.open()
	m.run()
	m.event(id, core.Event{Kind: core.Hold})
	if did := m.run(); !slices.Equal(did, []string{"cancel_merge:t1()"}) || m.pr(pr).AutoMerge {
		t.Fatalf("hold: the engine did %v; want the request taken back", did)
	}
	m.f.SetCheck(pr, "ci", forge.Passed)
	if did := m.read(); len(did) != 0 || m.pr(pr).State != forge.Open {
		t.Fatalf("a held, green PR: the engine did %v and the PR is %s", did, m.pr(pr).State)
	}
	m.want(id, "pr_open: held")
	m.event(id, core.Event{Kind: core.Release})
	m.run()
	m.read()
	m.want(id, "merged")
	if n := m.calls("EnableAutoMerge"); n != 2 {
		t.Errorf("%d merge requests; want one before the hold and one after the release", n)
	}
}

func TestAnOverlappingPRWaitsForTheOlderOne(t *testing.T) {
	m := newMerges(t, required(), nil)
	// Three branches in the checkout: t1 and t2 both change a.txt.
	for i, file := range []string{"a.txt", "a.txt", "c.txt"} {
		sh(t, m.o.Repo.Dir, fmt.Sprintf("git checkout -q -b saddle/t%d main && echo %d >> %s && git add %s && git commit -q -m work && git checkout -q main", i+1, i, file, file))
	}
	older, olderPR := m.open()
	newer, newerPR := m.open()
	_, otherPR := m.open()
	m.run()
	if !m.pr(olderPR).AutoMerge || m.pr(newerPR).AutoMerge || !m.pr(otherPR).AutoMerge {
		t.Fatalf("calls = %v; want a merge asked for #%d and #%d, and not for #%d, which overlaps #%d", m.f.Calls(), olderPR, otherPR, newerPR, olderPR)
	}
	m.f.SetCheck(newerPR, "ci", forge.Passed)
	m.read()
	m.want(newer, "pr_open: queue")
	m.f.SetCheck(olderPR, "ci", forge.Passed)
	m.read()
	m.read()
	m.want(older, "merged")
	m.want(newer, "merged")
}

func TestWhileBaseIsRedNothingIsAskedAndTheOwnerIsToldOnce(t *testing.T) {
	var told []string
	m := newMerges(t, required(), func(o *Options) {
		o.Config.Notify.Desktop = true
		o.desktop = func(_ context.Context, text string) error {
			told = append(told, text)
			return nil
		}
	})
	red := func() {
		m.f.SetBaseChecks(forge.Check{Name: "ci", State: forge.Failed, Required: true}, forge.Check{Name: "docs", State: forge.Passed})
	}
	red()
	_, pr := m.open()
	m.run()
	m.read()
	if len(told) != 1 || !strings.Contains(told[0], "Base's checks are red") || m.calls("EnableAutoMerge") != 0 {
		t.Fatalf("the owner was told %q and %d merges were asked for; want once and none", told, m.calls("EnableAutoMerge"))
	}
	m.f.SetBaseChecks(forge.Check{Name: "ci", State: forge.Passed, Required: true}, forge.Check{Name: "docs", State: forge.Failed})
	m.read()
	if !m.pr(pr).AutoMerge {
		t.Error("base is green on its required check, and no merge was asked for")
	}
	red()
	if m.read(); len(told) != 2 {
		t.Errorf("base went red a second time and the owner was told %d times in all; want 2", len(told))
	}
}

// #996. On a repo that requires no checks, auto-merge would merge before CI
// ran, so saddle waits for every check itself and then asks for a plain merge.
func TestWhereBaseRequiresNoChecksSaddleWaitsForAllOfThem(t *testing.T) {
	m := newMerges(t, noChecks(), nil)
	pending, pendingPR := m.open()
	red, redPR := m.open()
	green, greenPR := m.open()
	m.f.SetCheck(redPR, "lint", forge.Passed)
	m.f.SetCheck(redPR, "ci", forge.Failed)
	m.f.SetCheck(greenPR, "lint", forge.Passed)
	m.run()
	m.read()
	if m.calls("EnableAutoMerge")+m.calls("Merge") != 0 {
		t.Fatalf("calls = %v; want no merge asked for while a check is pending or red", m.f.Calls())
	}
	m.want(pending, "pr_open: checks")
	m.want(green, "pr_open: checks") // lint passed, ci has not
	m.want(red, "working: ci")
	if got := m.inbox(red); !strings.Contains(got, "- ci failed") {
		t.Errorf("the red task's inbox: %q", got)
	}
	m.f.SetCheck(greenPR, "ci", forge.Passed)
	head := m.pr(greenPR).HeadSHA
	if did := m.read(); !slices.Equal(did, []string{"observe_pr:t3(queue)"}) {
		t.Fatalf("the read that first saw every check passed did %v; want it noted and no merge yet", did)
	}
	if did := m.read(); !slices.Equal(did, []string{"request_merge:t3(now)", "observe_pr:t3()"}) {
		t.Fatalf("the next read did %v; want the merge asked for and seen", did)
	}
	m.want(green, "merged")
	m.read()
	if !slices.Contains(m.f.Calls(), fmt.Sprintf("Merge[%d %s squash]", greenPR, head)) || m.calls("Merge") != 1 || m.calls("EnableAutoMerge") != 0 {
		t.Errorf("calls = %v; want one plain merge of #%d at %s and no auto-merge", m.f.Calls(), greenPR, head)
	}
	if m.pr(pendingPR).State != forge.Open {
		t.Error("the PR with a pending check merged")
	}
}

func TestCIRequiredSaysWhichChecksCount(t *testing.T) {
	// A list: the named checks count, and one that has not reported is pending.
	m := newMerges(t, noChecks(), func(o *Options) { o.Config.CI.Required.Names = []string{"build"} })
	id, pr := m.open()
	m.f.SetCheck(pr, "ci", forge.Failed) // not named: it does not count
	m.run()
	m.read()
	if m.want(id, "pr_open: checks"); m.calls("Merge") != 0 {
		t.Fatal("merged before the named check reported")
	}
	m.f.SetCheck(pr, "build", forge.Passed)
	m.read()
	m.read()
	if m.want(id, "merged"); m.calls("Merge") != 1 {
		t.Errorf("%d plain merges; want one, once the named check passed", m.calls("Merge"))
	}

	// "forge": only what the forge requires counts. It requires nothing, so
	// auto-merge is asked for at once and the forge merges at once.
	m = newMerges(t, noChecks(), func(o *Options) { o.Config.CI.Required.Forge = true })
	id, _ = m.open()
	m.run()
	m.read()
	if m.want(id, "merged"); m.calls("EnableAutoMerge") != 1 || m.calls("Merge") != 0 {
		t.Errorf("calls = %v; want auto-merge asked for and no waiting", m.f.Calls())
	}

	// A list on a repo whose forge requires checks: the forge still holds
	// the PR, and saddle calls it red by the list.
	m = newMerges(t, required(), func(o *Options) { o.Config.CI.Required.Names = []string{"ci", "e2e"} })
	id, pr = m.open()
	m.run()
	m.f.SetCheck(pr, "e2e", forge.Failed)
	m.read()
	if m.want(id, "working: ci"); m.calls("EnableAutoMerge") != 1 || m.calls("Merge") != 0 {
		t.Errorf("calls = %v; want auto-merge asked for, and the task sent back for the named check", m.f.Calls())
	}
}

// A request the forge refuses is retried with backoff, not in a loop.
func TestARefusedMergeRequestBacksOff(t *testing.T) {
	m := newMerges(t, required(), nil)
	_, pr := m.open()
	m.f.Fail("EnableAutoMerge", errors.New("gh: auto-merge is not allowed"))
	if did := m.run(); !slices.Equal(did, []string{"request_merge:t1() failed"}) {
		t.Fatalf("the engine did %v; want one failed request", did)
	}
	if r, ok := retry(m.snap(), "request_merge:t1"); !ok || r.NextAt != m.clock.Now().UnixMilli()+1000 {
		t.Errorf("retry = %+v, %v; want it due in a second", r, ok)
	}
	m.f.Fail("EnableAutoMerge", nil)
	if m.read(); !m.pr(pr).AutoMerge {
		t.Error("the request was not made again once the forge allowed it")
	}
}

// After the forge rebased the branch, the task's next turn starts on what
// origin has, so the fix it pushes is not refused as ErrRemoteMoved.
func TestATurnAfterTheForgeUpdatedTheBranchStartsOnItsNewHead(t *testing.T) {
	p := newPub(t, func(o *Options) { o.Exe = "/bin/true" }) // a wrapper that does nothing
	p.commit("b.txt", "two", "Add b")
	p.finish("Add b", body)
	if err := p.publish(); err != nil {
		t.Fatal(err)
	}
	// Base moves and the forge rebases the branch onto it (UpdateBranch).
	sh(t, t.TempDir(), fmt.Sprintf("git clone -q %s . && echo new > c.txt && git add . && git commit -q -m base && git push -q origin main && "+
		"git checkout -q %s && git rebase -q main && git push -q --force origin %s", p.origin, p.wt.Branch, p.wt.Branch))
	updated := p.pushed(p.wt.Branch)
	p.tx(func(x *store.Tx) error {
		_, _, err := x.Transition(p.id, core.Event{Kind: core.PRObserved, Arg: "red"})
		return err
	})
	if err := p.e.startTurn(bg, core.Action{Do: core.DoStartTurn, Task: p.id}); err != nil {
		t.Fatal(err)
	}
	if local := sh(t, p.wt.Dir, "git rev-parse HEAD"); local != updated {
		t.Fatalf("the worktree is at %s; want the branch's new head %s", local, updated)
	}
	p.commit("b.txt", "three", "Fix b")
	p.finish("Add b", body)
	if err := p.publish(); err != nil {
		t.Fatalf("publishing the fix: %v", err)
	}
	if local := sh(t, p.wt.Dir, "git rev-parse HEAD"); p.pushed(p.wt.Branch) != local || p.task().State != "pr_open" {
		t.Errorf("origin has %s and the task is %s; want the fix %s pushed", p.pushed(p.wt.Branch), p.task().State, local)
	}
}

// A merge request the forge refuses has the forge read again, and until that
// read nothing about PRs is planned. The retry must outlive that gap: were
// it cleared as "planned no more", the next read would ask again at once
// with no backoff and no alert, over and over (#1083).
func TestARefusedMergeRequestKeepsItsBackoffAcrossTheReadAfterIt(t *testing.T) {
	set := required()
	set.AutoMerge = false // GitHub refuses auto-merge: "Auto merge is not allowed for this repository"
	m := newMerges(t, set, nil)
	m.open()
	if did := m.run(); !slices.Contains(did, "request_merge:t1() failed") {
		t.Fatalf("did %v; want the refused merge request", did)
	}
	m.e.forgeChanged() // as the refused request left it: no current read
	if _, _, err := m.e.tick(bg); err != nil {
		t.Fatal(err)
	}
	m.e.wg.Wait()
	retries := m.snap().Retries
	if i := slices.IndexFunc(retries, func(r store.Retry) bool { return r.Key == "request_merge:t1" }); i < 0 {
		t.Fatalf("retries = %+v; want request_merge:t1 kept while the forge is read again", retries)
	}
}
