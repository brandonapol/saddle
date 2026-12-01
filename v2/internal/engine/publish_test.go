package engine

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/brandonapol/saddle/v2/internal/core"
	"github.com/brandonapol/saddle/v2/internal/driver/fake"
	"github.com/brandonapol/saddle/v2/internal/forge"
	forgefake "github.com/brandonapol/saddle/v2/internal/forge/fake"
	"github.com/brandonapol/saddle/v2/internal/git"
	"github.com/brandonapol/saddle/v2/internal/store"
)

// pub is a world with one task whose worker is about to finish: it has a
// worktree made by git.Repo, a fake forge whose PR heads are read from the
// bare origin, and an engine whose publish the test calls itself. No engine
// loop runs, so every step is the test's own.
type pub struct {
	*world
	e      *Engine
	f      *forgefake.Forge
	id     int64
	wt     git.Worktree
	origin string
	ran    string // a file the check command appends a line to each time it runs
}

func newPub(t *testing.T, configure func(o *Options)) *pub {
	t.Helper()
	p := &pub{world: newWorld(t), f: forgefake.New(forge.Settings{Base: "main", Methods: []forge.Method{forge.Squash}})}
	p.origin = filepath.Join(filepath.Dir(p.o.Repo.Dir), "origin.git")
	p.ran = filepath.Join(t.TempDir(), "ran")
	p.f.Heads = p.pushed
	o := p.o
	o.Forge, o.CheckSlots = p.f, t.TempDir()
	o.Config.Repo.Check = "echo run >> " + p.ran
	if configure != nil {
		configure(&o)
	}
	p.e = &Engine{s: p.s, o: o, wake: make(chan struct{}, 1), busy: map[string]bool{}, spawned: map[int64]bool{}}
	p.tx(func(x *store.Tx) error {
		task, err := x.CreateTask(store.Task{Title: "Add b", Ticket: "7", Provider: "fake"})
		if err != nil {
			return err
		}
		p.id = task.ID
		_, _, err = x.Transition(p.id, core.Event{Kind: core.SlotGranted})
		return err
	})
	var err error
	if p.wt, err = o.Repo.Create(bg, p.id, "Add b"); err != nil {
		t.Fatal(err)
	}
	p.tx(func(x *store.Tx) error {
		task, err := x.Task(p.id)
		if err != nil {
			return err
		}
		task.Branch, task.Worktree = p.wt.Branch, p.wt.Dir
		return x.PutTask(task, "worktree", p.wt.Dir)
	})
	return p
}

// pushed is the head of a branch on origin, "" when origin has none.
func (p *pub) pushed(branch string) string {
	out, err := exec.Command("git", "-C", p.origin, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// commit is the worker committing a change to file in its worktree.
func (p *pub) commit(file, content, subject string) {
	p.t.Helper()
	sh(p.t, p.wt.Dir, fmt.Sprintf("echo %s > %s && git add . && git commit -q -m '%s'", content, file, subject))
}

// finish is the worker calling finish(done), as the MCP server records it.
func (p *pub) finish(title, body string) {
	p.t.Helper()
	p.tx(func(x *store.Tx) error {
		if _, _, err := x.Transition(p.id, core.Event{Kind: core.Finished, Arg: "done"}); err != nil {
			return err
		}
		return x.PutFinish(store.Finish{Task: p.id, Status: "done", Summary: "did it", PRTitle: title, PRBody: body})
	})
}

func (p *pub) publish() error {
	return p.e.publish(bg, core.Action{Do: core.DoPublish, Task: p.id})
}

func (p *pub) task() store.Task { return task(p.snap(), p.id) }

// inbox is the bodies of the messages waiting for the worker's next turn.
func (p *pub) inbox() string {
	var bodies []string
	p.tx(func(x *store.Tx) error {
		msgs, err := x.Pending(p.id)
		for _, m := range msgs {
			bodies = append(bodies, m.Sender+": "+m.Body)
		}
		return err
	})
	return strings.Join(bodies, "\n---\n")
}

func (p *pub) calls(method string) (n int) {
	for _, c := range p.f.Calls() {
		if strings.HasPrefix(c, method+"[") {
			n++
		}
	}
	return n
}

func (p *pub) checks() int {
	data, _ := os.ReadFile(p.ran)
	return strings.Count(string(data), "run")
}

// wantSentBack checks that publishing stopped at a step: the task is working
// with the reason, its worker has a message that says why, and nothing
// reached origin or the forge.
func (p *pub) wantSentBack(err error, reason string, says ...string) {
	p.t.Helper()
	if err != nil {
		p.t.Fatalf("publish returned %v; a fault of the branch is the worker's, not a retry", err)
	}
	if t := p.task(); t.State != "working" || t.Reason != reason || t.FixAttempts != 1 || t.PR != 0 {
		p.t.Errorf("task is %s: %s, fixes %d, PR %d; want working: %s with one fix counted and no PR", t.State, t.Reason, t.FixAttempts, t.PR, reason)
	}
	inbox := p.inbox()
	for _, s := range says {
		if !strings.Contains(inbox, s) {
			p.t.Errorf("the worker's message does not say %q:\n%s", s, inbox)
		}
	}
	if head := p.pushed(p.wt.Branch); head != "" || p.calls("CreatePR") != 0 {
		p.t.Errorf("origin has the branch at %q and %d PRs were opened; want nothing pushed", head, p.calls("CreatePR"))
	}
}

const body = "What changed.\n\nCloses #7"

func TestPublishChecksRebasesPushesAndOpensThePR(t *testing.T) {
	p := newPub(t, nil)
	p.commit("b.txt", "two", "Add b")
	// Base moves on after the task left it.
	sh(t, p.o.Repo.Dir, "echo more > c.txt && git add . && git commit -q -m second && git push -q origin main")
	p.finish("Add b", body)
	if err := p.publish(); err != nil {
		t.Fatal(err)
	}
	task := p.task()
	if task.State != "pr_open" || task.Reason != "checks" || task.PR == 0 {
		t.Fatalf("task is %s: %s with PR %d; want pr_open: checks with its PR stored", task.State, task.Reason, task.PR)
	}
	pr, err := p.f.PR(bg, task.PR)
	if err != nil || pr.Head != p.wt.Branch || pr.Base != "main" || pr.Title != "Add b" || pr.Body != body {
		t.Errorf("PR = %+v, %v; want the task's branch against main with the worker's title and body", pr, err)
	}
	if local := sh(t, p.wt.Dir, "git rev-parse HEAD"); p.pushed(p.wt.Branch) != local || pr.HeadSHA != local {
		t.Errorf("origin has %q and the PR %q; want the worktree's head %s", p.pushed(p.wt.Branch), pr.HeadSHA, local)
	}
	sh(t, p.wt.Dir, "git merge-base --is-ancestor origin/main HEAD && test -f c.txt") // rebased onto the new base
	if p.checks() != 1 || p.inbox() != "" {
		t.Errorf("%d checks ran and the worker was told %q; want one check and no message", p.checks(), p.inbox())
	}
	// Planned again by mistake, it does nothing: the task has left publishing.
	if err := p.publish(); err != nil || p.calls("CreatePR") != 1 || p.calls("EditPR") != 0 {
		t.Errorf("a second publish: %v, %d PRs opened, %d edits; want nothing done", err, p.calls("CreatePR"), p.calls("EditPR"))
	}
}

func TestARedCheckGoesBackToTheWorkerAndNothingIsPushed(t *testing.T) {
	p := newPub(t, func(o *Options) { o.Config.Repo.Check = "echo the tests failed; exit 3" })
	p.commit("b.txt", "two", "Add b")
	p.finish("Add b", body)
	p.wantSentBack(p.publish(), "check", "the tests failed", "exit status 3", "saddle: ")
}

// A check the machine stopped says nothing about the branch: the action
// fails, to be retried, and the worker hears nothing.
func TestACheckKilledByTheMachineIsRetriedNotBlamedOnTheBranch(t *testing.T) {
	for name, check := range map[string]string{
		"killed":    "kill -9 $$",
		"oom child": "sh -c 'kill -9 $$'",
		"disk full": "echo 'write /tmp/x: no space left on device'; exit 1",
	} {
		t.Run(name, func(t *testing.T) {
			p := newPub(t, func(o *Options) { o.Config.Repo.Check = check })
			p.commit("b.txt", "two", "Add b")
			p.finish("Add b", body)
			err := p.publish()
			if err == nil || !strings.Contains(err.Error(), "did not run to its end") {
				t.Errorf("publish returned %v; want the error that makes it a retry", err)
			}
			if task := p.task(); task.Reason != "publishing" || task.FixAttempts != 0 || p.inbox() != "" {
				t.Errorf("task is %s: %s, fixes %d, inbox %q; want it still publishing and the worker told nothing", task.State, task.Reason, task.FixAttempts, p.inbox())
			}
		})
	}
}

func TestUncommittedWorkIsRefusedBeforeTheCheck(t *testing.T) {
	p := newPub(t, nil)
	p.commit("b.txt", "two", "Add b")
	sh(t, p.wt.Dir, "echo forgotten > new.txt && echo edited >> a.txt")
	p.finish("Add b", body)
	p.wantSentBack(p.publish(), "check", "not committed", "new.txt", "a.txt")
	if p.checks() != 0 {
		t.Errorf("the check ran %d times on a tree that is not what would be pushed", p.checks())
	}
}

func TestABranchWithNothingAheadOfBaseIsClosedAsNoChange(t *testing.T) {
	p := newPub(t, nil)
	p.finish("Add b", body)
	if err := p.publish(); err != nil {
		t.Fatal(err)
	}
	if task := p.task(); task.State != "closed" || task.Reason != "no_change" || task.FixAttempts != 0 {
		t.Errorf("task is %s: %s, fixes %d; want closed: no_change", task.State, task.Reason, task.FixAttempts)
	}
	if p.checks() != 0 || p.pushed(p.wt.Branch) != "" || p.calls("CreatePR") != 0 {
		t.Errorf("%d checks, origin at %q, %d PRs; want nothing run, pushed or opened", p.checks(), p.pushed(p.wt.Branch), p.calls("CreatePR"))
	}
}

func TestAConflictGoesBackToTheWorkerAndTheWorktreeIsLeftAsItWas(t *testing.T) {
	p := newPub(t, nil)
	p.commit("a.txt", "mine", "Change a")
	sh(t, p.o.Repo.Dir, "echo theirs > a.txt && git commit -q -am second && git push -q origin main")
	head := sh(t, p.wt.Dir, "git rev-parse HEAD")
	p.finish("Change a", body)
	p.wantSentBack(p.publish(), "conflict", "a.txt", "git rebase origin/main")
	if now := sh(t, p.wt.Dir, "git rev-parse HEAD && git status --porcelain"); now != head {
		t.Errorf("the worktree is at %q; want its head %s, clean, with the rebase aborted", now, head)
	}
}

func TestARuleViolationGoesBackToTheWorkerWithTheRuleNamed(t *testing.T) {
	p := newPub(t, func(o *Options) {
		o.Config.Repo.TitleConvention, o.Config.Repo.CommitConvention = "^feat: ", "^(feat|fix): "
	})
	p.commit("b.txt", "two", "Add b")
	p.finish("Add b", "What changed.")
	p.wantSentBack(p.publish(), "rules",
		"title ([repo] title_convention)", `commit ([repo] commit_convention): the commit subject "Add b"`, "closes (saddle)", "#7")
	// The worker fixes all three and finishes again: the same task publishes.
	sh(t, p.wt.Dir, "git commit -q --amend -m 'feat: add b'")
	p.finish("feat: add b", body)
	if err := p.publish(); err != nil || p.task().State != "pr_open" {
		t.Errorf("after the fix: %v, task %s: %s; want pr_open", err, p.task().State, p.task().Reason)
	}
}

// The test the ticket turns on: cut publish short after each of its steps,
// run it again, and the task has one PR, one check and one push's worth of
// work. Cut short after the PR was opened and before its number was stored,
// the PR on the branch is found and the task takes it.
func TestPublishCutShortAtEveryStepOpensOnePR(t *testing.T) {
	crash := errors.New("the engine died")
	for _, at := range []string{"checked", "rebased", "pushed", "pr opened"} {
		t.Run(at, func(t *testing.T) {
			p := newPub(t, nil)
			p.commit("b.txt", "two", "Add b")
			p.finish("Add b", body)
			p.e.o.step = func(name string) {
				if name == at {
					panic(crash)
				}
			}
			func() {
				defer func() {
					if r := recover(); r != crash {
						t.Fatalf("publish did not reach the step %q: recovered %v", at, r)
					}
				}()
				_ = p.publish()
			}()
			if task := p.task(); task.Reason != "publishing" || task.PR != 0 {
				t.Fatalf("after the crash the task is %s: %s with PR %d; want it still publishing", task.State, task.Reason, task.PR)
			}
			if at == "pr opened" && p.calls("CreatePR") != 1 {
				t.Fatalf("%d PRs opened before the crash; want the one whose number was never stored", p.calls("CreatePR"))
			}
			p.e.o.step = nil
			if err := p.publish(); err != nil {
				t.Fatal(err)
			}
			task := p.task()
			prs, err := p.f.OpenPRs(bg)
			if err != nil || len(prs) != 1 || p.calls("CreatePR") != 1 {
				t.Fatalf("%d open PRs after %d CreatePR calls (%v); want exactly one", len(prs), p.calls("CreatePR"), err)
			}
			if task.State != "pr_open" || task.PR != prs[0].Number || prs[0].Head != p.wt.Branch {
				t.Errorf("task is %s with PR %d; the forge has #%d on %s", task.State, task.PR, prs[0].Number, prs[0].Head)
			}
			if local := sh(t, p.wt.Dir, "git rev-parse HEAD"); p.pushed(p.wt.Branch) != local || prs[0].HeadSHA != local {
				t.Errorf("origin has %q, the PR %q; want %s", p.pushed(p.wt.Branch), prs[0].HeadSHA, local)
			}
			if p.checks() != 1 {
				t.Errorf("the check ran %d times; want once: the tree had passed", p.checks())
			}
		})
	}
}

func TestASecondFinishAfterAFixUpdatesTheSamePR(t *testing.T) {
	p := newPub(t, nil)
	p.commit("b.txt", "two", "Add b")
	p.finish("Add b", body)
	if err := p.publish(); err != nil {
		t.Fatal(err)
	}
	first := p.task().PR
	// A reviewer's message starts a turn; the worker fixes and finishes.
	p.tx(func(x *store.Tx) error {
		_, _, err := x.Transition(p.id, core.Event{Kind: core.Message})
		return err
	})
	p.commit("b.txt", "three", "Fix b")
	p.finish("Add b, fixed", body+"\n\nNow with the fix.")
	if err := p.publish(); err != nil {
		t.Fatal(err)
	}
	task := p.task()
	pr, err := p.f.PR(bg, first)
	if err != nil || task.State != "pr_open" || task.PR != first || p.calls("CreatePR") != 1 || p.calls("EditPR") != 1 {
		t.Fatalf("task %s with PR %d (first %d), %d created, %d edited, %v; want the same PR edited", task.State, task.PR, first, p.calls("CreatePR"), p.calls("EditPR"), err)
	}
	if local := sh(t, p.wt.Dir, "git rev-parse HEAD"); pr.Title != "Add b, fixed" || !strings.Contains(pr.Body, "Now with the fix.") || pr.HeadSHA != local {
		t.Errorf("PR = %q at %s; want the new title and body at the new head %s", pr.Title, pr.HeadSHA, local)
	}
	if p.checks() != 2 {
		t.Errorf("the check ran %d times; want twice: the fix is a new tree", p.checks())
	}
	// The PR is closed on the forge and the worker finishes once more: the
	// task gets no second PR.
	p.f.Close(first)
	p.tx(func(x *store.Tx) error {
		_, _, err := x.Transition(p.id, core.Event{Kind: core.Message})
		return err
	})
	p.finish("Add b, again", body)
	if err := p.publish(); err == nil || !strings.Contains(err.Error(), "never gets a second PR") || p.calls("CreatePR") != 1 {
		t.Errorf("publish with its PR closed: %v, %d PRs created; want an error and no second PR", err, p.calls("CreatePR"))
	}
}

// A worker's first turn is given the repo's rules for its PR and the number
// of the ticket it closes, once.
func TestTheFirstTurnIsGivenTheReposRulesAndItsTicket(t *testing.T) {
	w := newWorld(t)
	o := w.o
	o.Forge = forgefake.New(forge.Settings{Base: "main", Methods: []forge.Method{forge.Squash}})
	o.Config.Repo.TitleConvention = "^feat: "
	var id int64
	w.tx(func(x *store.Tx) error {
		task, err := x.CreateTask(store.Task{Title: "Add a thing", Ticket: "7", Prompt: fake.Unfinished().Prompt(), Provider: "fake"})
		id = task.ID
		return err
	})
	w.start(o)
	w.until("both turns ended", func(snap store.Snapshot) bool { return task(snap, id).State == "blocked" })
	w.tx(func(x *store.Tx) error {
		first, err := x.Delivered(1)
		if len(first) != 1 || first[0].Sender != "saddle" {
			t.Fatalf("attempt 1 was given %+v; want saddle's rules", first)
		}
		for _, s := range []string{"This repo's rules for your PR", "must match `^feat: `", "Closes #7"} {
			if !strings.Contains(first[0].Body, s) {
				t.Errorf("the rules message does not say %q:\n%s", s, first[0].Body)
			}
		}
		if second, _ := x.Delivered(2); len(second) != 1 || second[0].Kind != "unfinished" {
			t.Errorf("attempt 2 was given %+v: the rules are sent once", second)
		}
		return err
	})
}
