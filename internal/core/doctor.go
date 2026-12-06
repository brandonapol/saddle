package core

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// DoctorKey is the settings key that holds the last preflight: a JSON array
// of Check, written by the engine when it starts and by `saddle doctor`.
const DoctorKey = "doctor"

// Check is the result of one preflight check.
type Check struct {
	Name   string `json:"name"`
	Status string `json:"status"`        // "ok", "warn" or "fail"
	Detail string `json:"detail"`        // what was found
	Fix    string `json:"fix,omitempty"` // one line: what to do about it
}

// ProviderFacts is what a driver's Probe and config said of one provider.
type ProviderFacts struct {
	Name             string
	Usable, Verified bool   // installed and signed in; [providers.<name>] verified
	Version, Detail  string // Detail: why it is not usable
}

// DoctorFacts is everything the preflight decides from. An Err field is ""
// when the thing was read. LocalChecks reads only the first block and Base.
type DoctorFacts struct {
	Git, GitErr string // what `git version` printed
	Dirty       int    // tracked files with uncommitted changes in the main checkout
	Check       string // [repo] check
	CheckFound  bool   // its program can be run
	FreeMB      int64  // room for worktrees
	Jev         string // where Jev's key comes from, "file" or "env"; "" is none

	V1Hooks  []string // the git hooks v1 left, by path
	V1State  string   // v1's state directory, when it is still there
	V1Branch bool     // v1's saddle/integration is still a branch here

	Base, BaseErr, PushErr  string // the base branch; why origin lacks it; why origin refuses a push
	Providers               []ProviderFacts
	Forge                   bool     // false: [forge] cli = "none", and nothing below is read
	CLI, OriginCLI          string   // [forge] cli; the CLI for origin's host, "" with no origin
	GHErr, SettingsErr      string   // the CLI is missing or signed out; the repo's settings could not be read
	Scopes                  []string // the token's scopes
	ScopesKnown, Workflows  bool     // false: a token that reports no scopes; the repo has workflow files
	Automerge               bool     // the automerge mode is on
	RepoAutoMerge           bool     // the repo allows auto-merge
	CodeOwners              bool     // base requires a code owner's review
	SignedCommits, Signing  bool     // base requires signed commits; commit.gpgsign is on
	Reviews, RequiredChecks int      // the approving reviews and the checks base requires
}

// verdict is ok with detail unless bad: then it is status, problem and fix.
func verdict(name, detail string, bad bool, status, problem, fix string) Check {
	if !bad {
		return Check{Name: name, Status: "ok", Detail: detail}
	}
	return Check{Name: name, Status: status, Detail: problem, Fix: fix}
}

// LocalChecks are the cheap checks: nothing in them leaves the machine.
func LocalChecks(f DoctorFacts) []Check {
	var major, minor int
	_, _ = fmt.Sscanf(f.Git, "git version %d.%d", &major, &minor)
	git := verdict("git", strings.TrimPrefix(f.Git, "git version "), major < 2 || (major == 2 && minor < 30), "fail", f.Git+" is older than 2.30", "install git 2.30 or newer")
	if f.GitErr != "" {
		git.Detail = "git cannot be run: " + f.GitErr
	}
	word, _, _ := strings.Cut(strings.TrimSpace(f.Check), " ")
	check := verdict("check", f.Check, !f.CheckFound, "fail", "`"+word+"`, from [repo] check, cannot be run", "install it, or correct [repo] check in config.toml")
	if word == "" {
		check = verdict("check", "", true, "warn", "[repo] check is unset: branches are pushed unchecked", `set [repo] check in config.toml, such as "make check"`)
	}
	disk := verdict("disk", fmt.Sprintf("%d MB free", f.FreeMB), f.FreeMB < 5120, "warn", fmt.Sprintf("%d MB free for worktrees", f.FreeMB), "free some space: every task has its own worktree")
	if f.FreeMB < 1024 {
		disk.Status = "fail"
	}
	jev := verdict("Jev", "on ("+f.Jev+")", f.Jev == "", "ok", "off: `saddle auth jev` stores a key, and without one a question takes its usual route", "")
	out := []Check{git, verdict("checkout", "the main checkout is clean", f.Dirty > 0, "warn",
		fmt.Sprintf("%d tracked files have uncommitted changes in the main checkout", f.Dirty), "commit or stash them: tasks are cut from origin/"+f.Base+" and will not have them"), check, disk, jev}
	// What v1 left is reported only when it is there.
	if len(f.V1Hooks) > 0 {
		out = append(out, Check{Name: "v1 hooks", Status: "fail", Detail: "v1's git hooks are still installed and call commands this version does not have: " + strings.Join(f.V1Hooks, ", "),
			Fix: "`saddle init` removes them, and puts back the repo's own hooks that v1 kept"})
	}
	if f.V1State != "" {
		out = append(out, Check{Name: "v1 state", Status: "warn", Detail: f.V1State + " is v1's state directory", Fix: "`saddle init` moves it aside, whole, to " + f.V1State + ".v1"})
	}
	if f.V1Branch {
		out = append(out, Check{Name: "v1 branch", Status: "warn", Detail: "v1's branch saddle/integration is still here, and this version does not use it", Fix: "`git branch -D saddle/integration` deletes it"})
	}
	return out
}

// NetworkChecks are the checks that ask origin, the forge or a provider's
// CLI. The engine runs them in the background.
func NetworkChecks(f DoctorFacts) []Check {
	out := []Check{
		verdict("base", "origin has "+f.Base, f.BaseErr != "", "fail", "origin has no branch "+f.Base+": "+f.BaseErr, "push "+f.Base+" to origin, or set [repo] base in config.toml"),
		verdict("push", "origin accepts a push (dry run)", f.PushErr != "", "fail", "origin refuses a push: "+f.PushErr, "get write access to origin, or fix git's credentials for it"),
	}
	status := "fail" // when no verified provider can run a turn
	if slices.ContainsFunc(f.Providers, func(p ProviderFacts) bool { return p.Verified && p.Usable }) {
		status = "warn"
	}
	for _, p := range f.Providers {
		c := verdict("provider "+p.Name, p.Version, !p.Usable, status, "out: "+p.Detail, "install its CLI and sign in, then run `saddle doctor`")
		if !p.Verified {
			c = Check{Name: c.Name, Status: "ok", Detail: "not verified: saddle will not route to it unless named (" + c.Detail + ")"}
		}
		out = append(out, c)
	}
	if !f.Forge {
		return out
	}
	cli := cmp.Or(f.CLI, "gh")
	// Each CLI reaches one kind of host. Only a GitLab host is told from its
	// name, so gh is never asked for in glab's place.
	if f.OriginCLI != "" && f.OriginCLI != cli && f.OriginCLI != "gh" {
		return append(out, Check{Name: "forge", Status: "fail", Detail: "origin is on GitLab, and [forge] cli is " + cli + ", which cannot reach it",
			Fix: `set [forge] cli = "` + f.OriginCLI + `" in config.toml`})
	}
	if out = append(out, verdict("forge", cli+" is signed in", f.GHErr != "", "fail", f.GHErr, "install "+cli+" and run `"+cli+" auth login`")); f.GHErr != "" {
		return out
	}
	if cli != "gh" { // GitLab: the token reports no scopes, auto-merge needs no setting, and no check is required by name
		if f.SettingsErr != "" {
			return append(out, verdict("repo settings", "", true, "fail", f.SettingsErr, "see that `"+cli+" repo view` works in this checkout"))
		}
		return append(out,
			verdict("reviews", "none required", f.Reviews > 0, "warn",
				fmt.Sprintf("%s requires %d approvals, and saddle cannot give them", f.Base, f.Reviews), "have someone approve each merge request, or stop requiring approvals"))
	}
	var missing []string
	if !slices.Contains(f.Scopes, "repo") && !slices.Contains(f.Scopes, "public_repo") {
		missing = append(missing, "repo")
	}
	if f.Workflows && !slices.Contains(f.Scopes, "workflow") {
		missing = append(missing, "workflow (the repo has workflow files)")
	}
	scopes := verdict("forge scopes", strings.Join(f.Scopes, ", "), len(missing) > 0, "fail", "the token lacks "+strings.Join(missing, " and "), "run `gh auth refresh -s repo,workflow`")
	if !f.ScopesKnown {
		scopes = Check{Name: "forge scopes", Status: "ok", Detail: "the token reports no scopes (fine-grained): not checked"}
	}
	if out = append(out, scopes); f.SettingsErr != "" {
		return append(out, verdict("repo settings", "", true, "fail", f.SettingsErr, "see that `gh repo view` works in this checkout"))
	}
	return append(out,
		verdict("auto-merge", "the repo allows it, or automerge is off", f.Automerge && !f.RepoAutoMerge, "fail", "automerge is on, but the repo does not allow auto-merge",
			"turn on \"Allow auto-merge\" in the repo's settings, or run `saddle mode automerge off`"),
		verdict("reviews", "none required", f.Reviews > 0 || f.CodeOwners, "warn",
			fmt.Sprintf("%s requires %d approving reviews (code owners: %t), and saddle cannot give them", f.Base, f.Reviews, f.CodeOwners), "have someone review each PR, or stop requiring reviews"),
		verdict("signed commits", "not required, or signing is on", f.SignedCommits && !f.Signing, "fail", f.Base+" requires signed commits, and commit.gpgsign is off",
			"set user.signingkey and run `git config commit.gpgsign true`"),
		verdict("required checks", fmt.Sprintf("%s requires %d", f.Base, f.RequiredChecks), f.RequiredChecks == 0, "warn",
			f.Base+" requires no status checks; saddle is waiting for all of them itself.", "Add required checks to the ruleset to let the forge hold PRs."))
}

// FailingChecks are the checks in the settings row DoctorKey that are not ok.
func FailingChecks(row string) (bad []Check) {
	_ = json.Unmarshal([]byte(row), &bad)
	return slices.DeleteFunc(bad, func(c Check) bool { return c.Status == "ok" })
}
