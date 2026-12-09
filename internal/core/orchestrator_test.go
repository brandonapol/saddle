package core

import (
	"flag"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite testdata/digest_*.txt")

const minute = int64(60_000)

// digestCases are the states the golden digests are of. Now is 10 hours in.
var digestCases = map[string]struct {
	o     Observation
	ended []ObservedTask
	last  int64
}{
	"first": {o: Observation{Now: 600 * minute, Slots: 4, Tasks: []ObservedTask{orchestrator(1, "working:new")}}},
	"busy": {
		o: Observation{Now: 600 * minute, Slots: 3, EscalateAfter: 10 * minute, Modes: Modes{Autopilot: true, Tasks: 5, Made: 5},
			Providers: []Provider{{Name: "claude"}, {Name: "codex", Out: true, OutUntil: 642 * minute}, {Name: "grok", Out: true}},
			Attempts:  []ObservedAttempt{{ID: 1, Task: 2, Alive: true}},
			Tasks: []ObservedTask{
				orchestrator(1, "working:new"),
				digestTask(2, "working:new", 588, "Add a retry to the forge client", func(t *ObservedTask) { t.Route.Provider = "claude" }),
				digestTask(3, "ready:after:t2", 590, "Use the retry in the ticket sync", nil),
				digestTask(4, "pr_open:checks", 597, "Fix the flaky snapshot test", func(t *ObservedTask) { t.PR, t.Route.Provider = 12, "codex" }),
				digestTask(5, "blocked:question", 599, "Rename the --state flag\nand its docs", func(t *ObservedTask) { t.Route.Provider = "claude" }),
				digestTask(6, "ready:held", 300, "Drop the v1 importer", func(t *ObservedTask) { t.Held = true }),
				digestTask(7, "blocked:gave_up", 480, strings.Repeat("A very long title ", 8), nil),
			},
			Questions: []ObservedQuestion{
				{ID: 3, Task: 5, Asked: 599 * minute, Body: "Keep --state as an alias,\n or remove it?"},
				{ID: 2, Task: 7, Asked: 480 * minute, Body: "Which of the two APIs?"},
				{ID: 1, Task: 1, Asked: 100 * minute, Body: "May I turn automerge on?"},
			}},

		ended: []ObservedTask{
			digestTask(9, "closed:no_change", 596, "Tidy go.mod", nil),
			digestTask(8, "merged", 593, "Add the usage command", nil),
			digestTask(10, "merged", 200, "Long ago", nil),
		},
		last: 586 * minute,
	},
	// t63's turn cannot start: the digest says so, and quotes why.
	"failing": {
		o: Observation{Now: 600 * minute, Slots: 4, Tasks: []ObservedTask{orchestrator(1, "working:new"),
			digestTask(63, "working:conflict", 480, "Rebase onto base", func(t *ObservedTask) { t.PR = 4562 }),
			digestTask(64, "working:new", 590, "Has a turn", nil)},
			Attempts: []ObservedAttempt{{ID: 9, Task: 64, Alive: true}},
			Retries: []ObservedRetry{{Key: "start_turn:t63", Attempts: 36, Since: 420 * minute,
				LastError: "git rebase origin/main: exit 1\nCONFLICT (content): Merge conflict in a.go\nerror: could not apply abc123\nhint: more\nhint: and more"}}},
		last: 400 * minute,
	},
	"quiet": {
		o: Observation{Now: 600 * minute, Slots: 4, Automerge: true, Tasks: []ObservedTask{orchestrator(1, "working:new"),
			digestTask(2, "pr_open:review", 100, "Add the usage command", func(t *ObservedTask) { t.PR = 7 })}},

		last: 400 * minute,
	},
}

func digestTask(id int64, at string, sinceMinute int64, title string, with func(*ObservedTask)) ObservedTask {
	t := task(id, at, false)
	t.Title, t.Since, t.Route = title, sinceMinute*minute, RouteTask{}
	if with != nil {
		with(&t)
	}
	return t
}

// The digest of each state is the golden file. Run with -update and read the
// diff when the format changes: it is the first thing every orchestrator
// turn reads.
func TestDigestGolden(t *testing.T) {
	for name, c := range digestCases {
		got := Digest(c.o, c.ended, c.last)
		golden := filepath.Join("testdata", "digest_"+name+".txt")
		if *update {
			if err := os.WriteFile(golden, []byte(got), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		want, err := os.ReadFile(golden)
		if err != nil {
			t.Fatal(err)
		}
		if got != string(want) {
			t.Errorf("the %s digest changed (run with -update and read the diff):\n got:\n%s\nwant:\n%s", name, got, want)
		}
		if again := Digest(c.o, c.ended, c.last); again != got {
			t.Errorf("the %s digest is not the same twice", name)
		}
	}
}

// Whatever the database holds, the digest is under DigestLines lines of at
// most a few hundred characters, and says how much it left out.
func TestDigestIsShortHoweverMuchThereIs(t *testing.T) {
	o := Observation{Now: 6000 * minute, Slots: 4, EscalateAfter: 10 * minute}
	var ended []ObservedTask
	for id := int64(1); id <= 500; id++ {
		o.Tasks = append(o.Tasks, digestTask(id, "working:new", 5000+id, strings.Repeat("word ", 400), nil))
		o.Questions = append(o.Questions, ObservedQuestion{ID: id, Task: id, Asked: 5000 * minute, Body: strings.Repeat("why\n", 4000)})
		ended = append(ended, digestTask(500+id, "merged", 5000+id, strings.Repeat("word ", 400), nil))
	}
	got := Digest(o, ended, 4000*minute)
	lines := strings.Split(strings.TrimSuffix(got, "\n"), "\n")
	if len(lines) >= DigestLines {
		t.Errorf("the digest has %d lines; want fewer than %d", len(lines), DigestLines)
	}
	for _, l := range lines {
		if len([]rune(l)) > 300 {
			t.Errorf("a digest line has %d characters: %.80s...", len([]rune(l)), l)
		}
	}
	for _, want := range []string{"Live tasks, 500:", "- and 470 more: status lists them all", "Open questions, 500:", "- and 492 more", "- and 990 more"} {
		if !strings.Contains(got, want) {
			t.Errorf("the digest does not say %q:\n%s", want, got)
		}
	}
}

// The brief is one short text for every CLI: it names every tool the
// orchestrator has and no provider, and says how to write a task.
func TestTheBriefIsShortNamesEveryToolAndNoProvider(t *testing.T) {
	b := Brief()
	if n := strings.Count(b, "\n"); n >= 150 || n < 40 {
		t.Errorf("the brief has %d lines; want under 150, and a brief", n)
	}
	for _, want := range []string{"`status`", "`tickets`", "`spawn`", "`message`", "`answer`", "`kill`", "`retry`", "`hold`", "`release`", "`mode`",
		"`ask_owner`", "`wait`", "**title:**", "**prompt:**", "**touches:**", "**after:**", "**difficulty:**", "Saddle digest"} {
		if !strings.Contains(b, want) {
			t.Errorf("the brief does not mention %s", want)
		}
	}
	if m := regexp.MustCompile(`(?i)\b(claude|codex|grok|anthropic|openai|xai|gpt|sonnet|opus|haiku)\b`).FindString(b); m != "" {
		t.Errorf("the brief names %q: it is the same for every CLI, and routing is saddle's", m)
	}
}

// Wakes are batched by the inbox: while the orchestrator's turn runs,
// however many messages arrive plan nothing, and when it has ended they are
// one turn. While the owner's own session is active the wake waits for it.
func TestWakesDuringATurnAreOneTurnAfterIt(t *testing.T) {
	woken := func(pending int64, o Observation) Observation {
		orch := orchestrator(1, "working:new")
		if len(o.Attempts) == 0 {
			orch = orchestrator(1, "ready:wake")
		}
		orch.Pending = pending
		o.Tasks, o.Slots = []ObservedTask{orch}, 4
		return o
	}
	running := Observation{Attempts: []ObservedAttempt{{ID: 3, Task: 1, Alive: true, Started: true}}}
	for _, pending := range []int64{4, 5, 9} { // three more messages arrive during the turn
		if plan := Plan(woken(pending, running)); len(plan) != 0 {
			t.Errorf("with a turn running and messages up to %d the plan is %s; want nothing", pending, brief(plan))
		}
	}
	if plan := Plan(woken(9, Observation{Now: 50})); brief(plan) != "start_turn:t1" || plan[0].After > 50 {
		t.Errorf("after the turn the plan is %s (%+v); want one turn for all of them, now", brief(plan), plan)
	}
	if plan := Plan(woken(0, Observation{})); len(plan) != 0 {
		t.Errorf("with an empty inbox the plan is %s; want nothing", brief(plan))
	}
	plan := Plan(woken(9, Observation{Now: 50, Connected: 80}))
	if brief(plan) != "start_turn:t1" || plan[0].After != 80 {
		t.Errorf("with the owner's session active until 80 the plan is %s after %d; want the wake to wait until 80", brief(plan), plan[0].After)
	}
	if plan := Plan(woken(9, Observation{Now: 81, Connected: 80})); plan[0].After > 81 {
		t.Errorf("once the owner's session has gone quiet the wake still waits: %+v", plan)
	}
}
