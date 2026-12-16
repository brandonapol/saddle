package core

import (
	"encoding/json"
	"strings"
	"testing"
)

// healthy is a machine and a repo on which every check passes.
func healthy() DoctorFacts {
	return DoctorFacts{
		Git: "git version 2.47.1", Check: "make check", CheckFound: true, FreeMB: 80_000,
		Base: "main", Forge: true, Scopes: []string{"repo", "workflow"}, ScopesKnown: true, Workflows: true,
		Automerge: true, RepoAutoMerge: true, RequiredChecks: 2,
		Providers: []ProviderFacts{
			{Name: "claude", Usable: true, Verified: true, Version: "2.1.3"},
			{Name: "codex", Usable: true, Verified: true, Version: "0.172.0"},
		},
	}
}

func all(f DoctorFacts) []Check { return append(LocalChecks(f), NetworkChecks(f)...) }

func find(t *testing.T, checks []Check, name string) Check {
	t.Helper()
	for _, c := range checks {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("there is no check %q in %+v", name, checks)
	return Check{}
}

func TestEveryCheckPassesOnAHealthyMachine(t *testing.T) {
	checks := all(healthy())
	want := "git checkout check disk Jev base push provider-claude provider-codex forge forge-scopes auto-merge reviews signed-commits required-checks"
	var names []string
	for _, c := range checks {
		names = append(names, strings.ReplaceAll(c.Name, " ", "-"))
		if c.Status != "ok" || c.Fix != "" || c.Detail == "" {
			t.Errorf("%s is %+v, want ok with what was found and no fix", c.Name, c)
		}
	}
	if got := strings.Join(names, " "); got != want {
		t.Errorf("the checks are\n%s, want\n%s", got, want)
	}
	if got := LocalChecks(healthy()); len(got) != 5 || got[4].Detail != "off: `saddle auth jev` stores a key, and without one a question takes its usual route" {
		t.Errorf("there are %d local checks, want git, checkout, check, disk and Jev, which is off: %+v", len(got), got)
	}
}

// Each check fails, or warns, on the one fact that should trip it, says what
// it found and has a fix of one line. No other check changes.
func TestEachCheckFailsOnItsOwnFact(t *testing.T) {
	cases := []struct {
		name, status, detail string
		break_               func(*DoctorFacts)
	}{
		{"git", "fail", "git cannot be run: exec: \"git\": not found", func(f *DoctorFacts) { f.Git, f.GitErr = "", `exec: "git": not found` }},
		{"git", "fail", "git version 2.25.1 is older than 2.30", func(f *DoctorFacts) { f.Git = "git version 2.25.1" }},
		{"checkout", "warn", "3 tracked files have uncommitted changes", func(f *DoctorFacts) { f.Dirty = 3 }},
		{"check", "warn", "[repo] check is unset", func(f *DoctorFacts) { f.Check, f.CheckFound = "", false }},
		{"check", "fail", "`make`, from [repo] check, cannot be run", func(f *DoctorFacts) { f.CheckFound = false }},
		{"disk", "warn", "3000 MB free", func(f *DoctorFacts) { f.FreeMB = 3000 }},
		{"disk", "fail", "200 MB free", func(f *DoctorFacts) { f.FreeMB = 200 }},
		{"base", "fail", "origin has no branch main: exit status 2", func(f *DoctorFacts) { f.BaseErr = "exit status 2" }},
		{"push", "fail", "origin refuses a push: Permission denied", func(f *DoctorFacts) { f.PushErr = "Permission denied" }},
		{"provider codex", "warn", "out: not signed in: run codex login", func(f *DoctorFacts) {
			f.Providers[1].Usable, f.Providers[1].Detail = false, "not signed in: run codex login"
		}},
		{"provider claude", "fail", "out: not installed", func(f *DoctorFacts) {
			f.Providers = []ProviderFacts{{Name: "claude", Verified: true, Detail: "not installed"}, {Name: "grok", Usable: true}}
		}},
		{"forge", "fail", "not logged in", func(f *DoctorFacts) { f.GHErr = "not logged in" }},
		{"forge scopes", "fail", "the token lacks workflow (the repo has workflow files)", func(f *DoctorFacts) { f.Scopes = []string{"public_repo"} }},
		{"forge scopes", "fail", "the token lacks repo", func(f *DoctorFacts) { f.Scopes, f.Workflows = nil, false }},
		{"repo settings", "fail", "HTTP 502", func(f *DoctorFacts) { f.SettingsErr = "HTTP 502" }},
		{"auto-merge", "fail", "automerge is on, but the repo does not allow auto-merge", func(f *DoctorFacts) { f.RepoAutoMerge = false }},
		{"reviews", "warn", "main requires 2 approving reviews", func(f *DoctorFacts) { f.Reviews = 2 }},
		{"reviews", "warn", "code owners: true", func(f *DoctorFacts) { f.CodeOwners = true }},
		{"signed commits", "fail", "main requires signed commits, and commit.gpgsign is off", func(f *DoctorFacts) { f.SignedCommits = true }},
		{"required checks", "warn", "main requires no status checks; saddle is waiting for all of them itself.", func(f *DoctorFacts) { f.RequiredChecks = 0 }},
	}
	for _, tc := range cases {
		f := healthy()
		tc.break_(&f)
		checks := all(f)
		c := find(t, checks, tc.name)
		if c.Status != tc.status || !strings.Contains(c.Detail, tc.detail) || c.Fix == "" || strings.Contains(c.Fix+c.Detail, "\n") {
			t.Errorf("%s: got %+v, want %s saying %q, with a one-line fix", tc.name, c, tc.status, tc.detail)
		}
		for _, other := range checks {
			if other.Name != tc.name && other.Status != "ok" {
				t.Errorf("%s: %s is %s too: %s", tc.name, other.Name, other.Status, other.Detail)
			}
		}
	}
}

// What stops a failing fact from failing: each is a fact of its own.
func TestWhatIsNotAProblem(t *testing.T) {
	f := healthy()
	f.Automerge, f.RepoAutoMerge = false, false // automerge is off: the repo's setting does not matter
	f.SignedCommits, f.Signing = true, true
	f.ScopesKnown, f.Scopes = false, nil // a fine-grained token
	// An unverified provider ([providers.<name>] verified = false) is listed as such and never fails.
	f.Providers = append(f.Providers, ProviderFacts{Name: "grok", Detail: "not signed in: run grok login"})
	checks := all(f)
	for _, c := range checks {
		if c.Status != "ok" {
			t.Errorf("%s is %s: %s", c.Name, c.Status, c.Detail)
		}
	}
	grok := find(t, checks, "provider grok").Detail
	if !strings.Contains(grok, "not verified: saddle will not route to it unless named") || !strings.Contains(grok, "not signed in") {
		t.Errorf("grok is listed as %q", grok)
	}
	if got := find(t, checks, "forge scopes").Detail; !strings.Contains(got, "not checked") {
		t.Errorf("gh scopes says %q of a token that reports none", got)
	}

	// Without a forge nothing is asked of one; with gh signed out the
	// repo's settings are not judged.
	f.Forge = false
	if n := len(NetworkChecks(f)); n != 5 {
		t.Errorf("with [forge] cli = none there are %d networked checks, want base, push and 3 providers", n)
	}
	f.Forge, f.GHErr = true, "not logged in"
	if last := NetworkChecks(f); last[len(last)-1].Name != "forge" {
		t.Errorf("after a failing gh comes %+v", last[len(last)-1])
	}
}

func TestFailingChecksReadsTheSettingsRow(t *testing.T) {
	f := healthy()
	f.Dirty, f.RequiredChecks = 1, 0
	row, err := json.Marshal(all(f))
	if err != nil {
		t.Fatal(err)
	}
	bad := FailingChecks(string(row))
	if len(bad) != 2 || bad[0].Name != "checkout" || bad[1].Name != "required checks" || bad[1].Fix == "" {
		t.Errorf("failing = %+v, want checkout and required checks", bad)
	}
	for _, row := range []string{"", "not json", "[]"} {
		if bad := FailingChecks(row); len(bad) != 0 {
			t.Errorf("FailingChecks(%q) = %+v, want none", row, bad)
		}
	}
}
