package forge

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

// testdata/rules_main.json is this repo's own answer to
// `gh api repos/{owner}/{repo}/rules/branches/main`, captured by hand: a
// required_status_checks rule with an empty list. rules_required.json is the
// same shape with checks, reviews and a merge queue filled in.

func TestARulesetThatRequiresNoChecksAddsNone(t *testing.T) {
	g, fake := newGH(t)
	fake.files["defaultBranchRef"] = "repo_unprotected.json"
	s, err := g.RepoSettings(ctx)
	if err != nil || s.RequiredChecks != nil || s.UpToDate || s.MergeQueue || s.Reviews != 0 {
		t.Errorf("settings = %+v, err %v; want no required checks", s, err)
	}
	if last := strings.Join(fake.calls[len(fake.calls)-1], " "); last != "api repos/{owner}/{repo}/rules/branches/main?per_page=100" {
		t.Errorf("the rules were read with gh %s", last)
	}
}

func TestChecksNamedByARulesetAreRequired(t *testing.T) {
	g, fake := newGH(t)
	fake.files["rules/branches/"] = "rules_required.json"
	s, err := g.RepoSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Classic protection names lint and v2; the ruleset adds coverage.
	if want := []string{"lint", "v2", "coverage"}; !reflect.DeepEqual(s.RequiredChecks, want) || !s.UpToDate || !s.MergeQueue || s.Reviews != 2 || !s.CodeOwners {
		t.Errorf("settings = %+v; want required checks %v, up to date, a merge queue, 2 reviews, code owners", s, want)
	}
	required := func(checks []Check) (names []string) {
		for _, c := range checks {
			if c.Required {
				names = append(names, c.Name)
			}
		}
		return names
	}
	prs, err := g.OpenPRs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// #318's base has no classic protection: only the ruleset names lint.
	if got := required(prs[0].Checks); !reflect.DeepEqual(got, []string{"lint"}) {
		t.Errorf("#318's required checks = %v, want [lint]", got)
	}
	if got := required(prs[1].Checks); !reflect.DeepEqual(got, []string{"lint", "v2", "coverage"}) {
		t.Errorf("#1001's required checks = %v, want [lint v2 coverage]", got)
	}
	base, err := g.BaseChecks(ctx)
	if got := required(base); err != nil || !reflect.DeepEqual(got, []string{"lint", "v2", "coverage"}) {
		t.Errorf("base's required checks = %v, %v", got, err)
	}
	// coverage is red on base, and now it is required.
	if Rollup(base, true) != Failed {
		t.Errorf("base's required checks roll up to %s, want failed", Rollup(base, true))
	}
}

func TestARepoWhosePlanHasNoRulesetsReadsClassicProtectionAlone(t *testing.T) {
	g, fake := newGH(t)
	fake.fail["rules/branches/"] = errors.New("gh: Upgrade to GitHub Pro or make this repository public to enable this feature. (HTTP 403)")
	s, err := g.RepoSettings(ctx)
	if err != nil || !reflect.DeepEqual(s.RequiredChecks, []string{"lint", "v2"}) {
		t.Errorf("settings = %+v, err %v", s, err)
	}
	fake.fail["rules/branches/"] = errors.New("gh: connection reset")
	if _, err := g.RepoSettings(ctx); err == nil {
		t.Error("a failed read of the rules is an error: no rules is not what it says")
	}
}

func TestCounted(t *testing.T) {
	checks := []Check{{Name: "lint", State: Passed, Required: true}, {Name: "test", State: Pending}, {Name: "docs", State: Failed}}
	passed := []Check{{Name: "lint", State: Passed}, {Name: "test", State: Skipped}}
	for _, c := range []struct {
		what   string
		checks []Check
		names  []string
		all    bool
		want   CheckState
		failed []string
	}{
		{"the forge's required checks alone", checks, nil, false, Passed, nil},
		{`"forge" on a repo that requires none: nothing counts`, passed, nil, false, Passed, nil},
		{"every check, where the forge requires none", checks, nil, true, Failed, []string{"docs"}},
		{"every check, all passed or skipped", passed, nil, true, Passed, nil},
		{"every check, and none has reported yet", nil, nil, true, Pending, nil},
		{"the named checks: the red one is not named", checks, []string{"lint", "test"}, false, Pending, nil},
		{"the named checks: one is red", checks, []string{"lint", "docs"}, false, Failed, []string{"docs"}},
		{"a named check that has not reported is pending", checks, []string{"lint", "e2e"}, false, Pending, nil},
		{"the named checks passed", checks, []string{"lint"}, true, Passed, nil},
	} {
		if got, failed := Counted(c.checks, c.names, c.all); got != c.want || !reflect.DeepEqual(failed, c.failed) {
			t.Errorf("%s: %s, failed %v; want %s, failed %v", c.what, got, failed, c.want, c.failed)
		}
	}
}
