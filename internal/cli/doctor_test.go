package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/brandonapol/saddle/internal/config"
	"github.com/brandonapol/saddle/internal/core"
	"github.com/brandonapol/saddle/internal/driver"
	"github.com/brandonapol/saddle/internal/store"
)

// probed is a provider's driver that answers Probe from the test.
type probed struct {
	driver.Driver
	name string
	info *driver.Info
}

func (p probed) Name() string                               { return p.name }
func (p probed) Probe(context.Context) (driver.Info, error) { return *p.info, nil }

// machine is what doctor reads in a test: a real checkout with a bare
// origin, a forge that answers from the test, and three providers' probes.
// No test runs the forge's CLI or a provider's.
type machine struct {
	state    string // the state directory, inside the checkout
	origin   string
	scopes   string                  // the token's scopes header
	settings string                  // the forge's answer about the repo
	signedIn error                   // why the forge's CLI is signed out
	info     map[string]*driver.Info // by provider
	asked    []string                // what the forge was asked
}

func newMachine(t *testing.T) *machine {
	t.Helper()
	for k, v := range map[string]string{
		"GIT_CONFIG_GLOBAL": os.DevNull, "GIT_CONFIG_SYSTEM": os.DevNull,
		"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.com", "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@example.com",
	} {
		t.Setenv(k, v)
	}
	root := t.TempDir()
	repo := filepath.Join(root, "main")
	m := &machine{state: filepath.Join(repo, ".saddle"), origin: filepath.Join(root, "origin.git"), scopes: "repo, workflow", info: map[string]*driver.Info{}}
	m.sh(t, root, "git init -q --bare -b main origin.git && git clone -q origin.git main 2>/dev/null")
	m.sh(t, repo, "git checkout -q -b main && mkdir -p .github/workflows && echo 'on: push' > .github/workflows/ci.yml && echo .saddle > .gitignore"+
		" && git add . && git commit -q -m first && git push -q origin main")
	settings, err := os.ReadFile("../forge/testdata/repo_unprotected.json")
	if err != nil {
		t.Fatal(err)
	}
	m.settings = string(settings)
	old := askForge
	askForge = func(_ context.Context, dir string, args ...string) ([]byte, error) {
		m.asked = append(m.asked, strings.Join(args[:2], " "))
		if dir != repo {
			t.Errorf("the forge was asked in %s, want the checkout", dir)
		}
		if args[1] == "-i" {
			return []byte("HTTP/2.0 200 OK\r\nX-Oauth-Scopes: " + m.scopes + "\r\n\r\n{}\n"), m.signedIn
		}
		if strings.Contains(args[1], "/rules/branches/") {
			return []byte("[]"), nil // no ruleset
		}
		return []byte(m.settings), nil
	}
	t.Cleanup(func() { askForge = old })
	for _, name := range []string{"antigravity", "claude", "codex", "grok"} {
		real, _ := driver.ByName(name)
		t.Cleanup(func() { driver.Register(real) })
		m.info[name] = &driver.Info{Installed: true, SignedIn: true, Version: "1.2.3"}
		driver.Register(probed{name: name, info: m.info[name]})
	}
	if err := os.MkdirAll(m.state, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(m.state, "config.toml"), []byte("[repo]\ncheck = \"true --all\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return m
}

func (m *machine) sh(t *testing.T, dir, command string) string {
	t.Helper()
	cmd := exec.Command("sh", "-c", command)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v\n%s", command, err, out)
	}
	return string(out)
}

// doctor runs `saddle doctor --json` and returns its checks by name.
func (m *machine) doctor(t *testing.T, code int) map[string]core.Check {
	t.Helper()
	var out, errb bytes.Buffer
	if got := run([]string{"doctor", "--json", "--state", m.state}, &out, &errb); got != code {
		t.Fatalf("doctor: exit %d, want %d; stderr %q, stdout %s", got, code, errb.String(), out.String())
	}
	var checks []core.Check
	if err := json.Unmarshal(out.Bytes(), &checks); err != nil {
		t.Fatalf("doctor --json printed %q: %v", out.String(), err)
	}
	byName := map[string]core.Check{}
	for _, c := range checks {
		byName[c.Name] = c
	}
	return byName
}

func (m *machine) snap(t *testing.T) store.Snapshot {
	t.Helper()
	snap, err := open(t, m.state).Snapshot(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	return snap
}

func provider(snap store.Snapshot, name string) (store.Provider, bool) {
	for _, p := range snap.Providers {
		if p.Name == name {
			return p, true
		}
	}
	return store.Provider{}, false
}

// On this machine and repo the only finding is the one #996 asked for. The
// text and the JSON are the same checks, the settings row holds them, and
// neither the checkout nor origin has changed.
func TestDoctorOnAHealthyMachine(t *testing.T) {
	m := newMachine(t)
	repo := filepath.Dir(m.state)
	state := func() string {
		return m.sh(t, m.origin, "git for-each-ref") + m.sh(t, repo, "git for-each-ref && git status --porcelain")
	}
	before := state()
	checks := m.doctor(t, 0)
	for name, c := range checks {
		if (c.Status == "ok") == (name == "required checks") || (name == "provider grok") != strings.Contains(c.Detail, "not verified: saddle will not route to it unless named") {
			t.Errorf("%s is %+v; want everything ok but required checks, and only grok not verified", name, c)
		}
	}
	if c := checks["required checks"]; len(checks) != 17 || c.Status != "warn" ||
		c.Detail != "main requires no status checks; saddle is waiting for all of them itself." || c.Fix != "Add required checks to the ruleset to let the forge hold PRs." {
		t.Errorf("got %d checks, and required checks is %+v", len(checks), c)
	}
	if checks["check"].Detail != "true --all" || checks["provider claude"].Detail != "1.2.3" || checks["forge scopes"].Detail != "repo, workflow" {
		t.Errorf("checks say %+v", checks)
	}
	if after := state(); after != before {
		t.Errorf("doctor changed the checkout or origin:\n%s\nwas\n%s", after, before)
	}
	if strings.Join(m.asked, "; ") != "api -i; api graphql; api repos/{owner}/{repo}/rules/branches/main?per_page=100" {
		t.Errorf("the forge was asked %q, want who is signed in, the repo's settings and base's rules, once each", m.asked)
	}
	// The local half, which the engine stores first, asks nothing of the
	// forge, of origin or of a provider's CLI.
	m.asked = nil
	m.sh(t, repo, "git remote set-url origin "+filepath.Join(t.TempDir(), "gone.git"))
	cfg, err := config.Load(m.state)
	if err != nil {
		t.Fatal(err)
	}
	if f := gather(context.Background(), m.snap(t), m.state, cfg, false); len(m.asked) != 0 || f.Providers != nil || f.BaseErr != "" || f.PushErr != "" || len(core.LocalChecks(f)) != 5 {
		t.Errorf("the local facts are %+v, and the forge was asked %q", f, m.asked)
	}
	m.sh(t, repo, "git remote set-url origin "+m.origin)

	text := ok(t, "doctor", "--state", m.state)
	for _, line := range []string{"ok    Jev              off: ", "ok    git ", "ok    provider claude  1.2.3\n", "warn  required checks  main requires no status checks",
		"\n                       fix: Add required checks to the ruleset"} {
		if !strings.Contains(text, line) {
			t.Errorf("doctor printed\n%s\nwithout %q", text, line)
		}
	}
	if n := strings.Count(text, "\n"); n != 18 {
		t.Errorf("doctor printed %d lines, want 17 checks and one fix:\n%s", n, text)
	}
	snap := m.snap(t)
	if bad := core.FailingChecks(snap.Settings[core.DoctorKey].Value); len(bad) != 1 || bad[0].Name != "required checks" || snap.Settings[core.DoctorKey].UpdatedBy != "doctor" {
		t.Errorf("the settings row %s holds %+v", core.DoctorKey, snap.Settings[core.DoctorKey])
	}
	if len(snap.Providers) != 0 {
		t.Errorf("doctor wrote %+v for providers that were never out", snap.Providers)
	}
	// status shows what is not ok, from the row alone.
	if out := ok(t, "status", "--state", m.state); !strings.Contains(out, "\ndoctor: warn: required checks: main requires no status checks") || strings.Contains(out, "provider") {
		t.Errorf("status printed\n%s", out)
	}
	var js struct{ Doctor []core.Check }
	if err := json.Unmarshal([]byte(ok(t, "status", "--json", "--state", m.state)), &js); err != nil || len(js.Doctor) != 1 || js.Doctor[0].Fix == "" {
		t.Errorf("status --json: doctor = %+v, err %v", js.Doctor, err)
	}
}

// What doctor gathers reaches each check: the facts are broken one group at
// a time, and doctor exits 1 when a check fails.
func TestDoctorFindsWhatIsWrong(t *testing.T) {
	m := newMachine(t)
	repo := filepath.Dir(m.state)
	m.sh(t, repo, "echo more >> .gitignore && git remote set-url origin "+filepath.Join(t.TempDir(), "gone.git"))
	if err := os.WriteFile(filepath.Join(m.state, "config.toml"), []byte("[repo]\ncheck = \"no-such-program-982 check\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	m.scopes = "repo"
	protected, err := os.ReadFile("../forge/testdata/repo.json")
	if err != nil {
		t.Fatal(err)
	}
	m.settings = strings.Replace(string(protected), `"autoMergeAllowed":true`, `"autoMergeAllowed":false`, 1)
	if err := open(t, m.state).Tx(context.Background(), func(x *store.Tx) error { return x.Set("automerge", "on", "owner") }); err != nil {
		t.Fatal(err)
	}
	checks := m.doctor(t, 1)
	for name, want := range map[string]string{
		"checkout": "warn", "check": "fail", "base": "fail", "push": "fail", "forge scopes": "fail", "auto-merge": "fail",
		"reviews": "warn", "signed commits": "fail", "required checks": "ok", "git": "ok", "disk": "ok", "forge": "ok",
	} {
		if c := checks[name]; c.Status != want || (want != "ok") != (c.Fix != "") {
			t.Errorf("%s is %+v, want %s", name, c, want)
		}
	}
	if d := checks["check"].Detail; !strings.Contains(d, "`no-such-program-982`") {
		t.Errorf("check says %q", d)
	}

	// Signed out of the forge: nothing more is asked of it.
	m.signedIn, m.asked = errors.New("gh api -i: exit status 4: run gh auth login"), nil
	checks = m.doctor(t, 1)
	if c, more := checks["forge"], checks["auto-merge"]; c.Status != "fail" || !strings.Contains(c.Detail, "gh auth login") || more.Name != "" || len(m.asked) != 1 {
		t.Errorf("forge is %+v, auto-merge %+v, and the forge was asked %q", c, more, m.asked)
	}
	// With no forge at all, none of its checks is run.
	if err := os.WriteFile(filepath.Join(m.state, "config.toml"), []byte("[forge]\ncli = \"none\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	m.asked = nil
	if checks = m.doctor(t, 1); checks["forge"].Name != "" || len(m.asked) != 0 || checks["check"].Status != "warn" || checks["base"].Status != "fail" {
		t.Errorf("with [forge] cli = none: %+v; the forge was asked %q", checks, m.asked)
	}
}

// #971: doctor's provider check writes the providers row. A CLI that is
// signed out is out, and is available again once doctor finds it signed in.
// A provider out until its quota resets is not doctor's to bring back.
func TestDoctorPutsASignedOutProviderOutAndBringsItBack(t *testing.T) {
	m := newMachine(t)
	*m.info["codex"] = driver.Info{Installed: true, Version: "0.9", Detail: "not signed in: run codex login"}
	*m.info["grok"] = driver.Info{Detail: `exec: "grok": executable file not found in $PATH`}
	reset := time.Now().Add(time.Hour).UnixMilli()
	if err := open(t, m.state).Tx(context.Background(), func(x *store.Tx) error {
		return x.PutProvider(store.Provider{Name: "claude", OutUntil: reset, Detail: "quota"})
	}); err != nil {
		t.Fatal(err)
	}
	checks := m.doctor(t, 0)
	if c := checks["provider codex"]; c.Status != "warn" || c.Detail != "out: not signed in: run codex login" || c.Fix == "" {
		t.Errorf("codex is %+v", c)
	}
	if c := checks["provider grok"]; c.Status != "ok" || !strings.Contains(c.Detail, "not verified") || !strings.Contains(c.Detail, "not found") {
		t.Errorf("grok is %+v", c)
	}
	snap := m.snap(t)
	if p, _ := provider(snap, "codex"); p.Available || p.OutUntil != 0 || p.Detail != "doctor: not signed in: run codex login" {
		t.Errorf("codex's row is %+v, want out, by doctor", p)
	}
	if p, _ := provider(snap, "grok"); p.Available || !strings.HasPrefix(p.Detail, "doctor: exec:") {
		t.Errorf("grok's row is %+v, want out, by doctor", p)
	}
	if p, _ := provider(snap, "claude"); p.Available || p.OutUntil != reset || p.Detail != "quota" {
		t.Errorf("claude's row is %+v, want still out until its reset", p)
	}

	*m.info["codex"] = driver.Info{Installed: true, SignedIn: true, Version: "0.9"}
	m.info["claude"].SignedIn = false
	checks = m.doctor(t, 0)
	if checks["provider codex"].Status != "ok" || checks["provider claude"].Status != "warn" {
		t.Errorf("codex is %+v, claude %+v", checks["provider codex"], checks["provider claude"])
	}
	snap = m.snap(t)
	if p, _ := provider(snap, "codex"); !p.Available || p.Detail != "" {
		t.Errorf("codex signed in, and its row is %+v", p)
	}
	if p, _ := provider(snap, "claude"); p.Available || p.OutUntil != 0 || !strings.HasPrefix(p.Detail, "doctor: ") {
		t.Errorf("claude signed out, and its row is %+v", p)
	}
	m.info["codex"].SignedIn, m.info["antigravity"].SignedIn = false, false
	if checks = m.doctor(t, 1); checks["provider codex"].Status != "fail" || checks["provider claude"].Status != "fail" {
		t.Errorf("no verified provider can run a turn: codex is %+v, claude %+v", checks["provider codex"], checks["provider claude"])
	}
}

// A repo on GitLab (#1040). With the config an older init wrote, cli = "gh",
// doctor says the one line to change and never runs gh. With glab it asks
// glab who is signed in and for the project's settings, and nothing fails.
func TestDoctorOnAGitLabRepo(t *testing.T) {
	m := newMachine(t)
	repo := filepath.Dir(m.state)
	m.sh(t, repo, "git remote set-url origin file://gitlab.localhost"+m.origin)
	checks := m.doctor(t, 1)
	if c := checks["forge"]; c.Status != "fail" || c.Detail != "origin is on GitLab, and [forge] cli is gh, which cannot reach it" || c.Fix != `set [forge] cli = "glab" in config.toml` {
		t.Errorf("forge is %+v", c)
	}
	if _, ok := checks["repo settings"]; ok || len(m.asked) != 0 {
		t.Errorf("doctor went on to ask gh (%q) about a GitLab repo: %+v", m.asked, checks)
	}

	if err := os.WriteFile(filepath.Join(m.state, "config.toml"), []byte("[repo]\ncheck = \"true --all\"\n[forge]\ncli = \"glab\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	approvals := "[]"
	askForge = func(_ context.Context, _ string, args ...string) ([]byte, error) {
		m.asked = append(m.asked, strings.Join(args, " "))
		switch args[1] {
		case "user":
			return []byte(`{"username":"ann"}`), m.signedIn
		case "projects/:id":
			return []byte(`{"path_with_namespace":"group/project","default_branch":"main","merge_method":"ff","squash_option":"default_off"}`), nil
		case "projects/:id/approval_rules":
			return []byte(approvals), nil
		}
		return []byte("{}"), nil
	}
	checks = m.doctor(t, 0)
	for name, c := range checks {
		if c.Status != "ok" {
			t.Errorf("%s is %+v; want nothing failing or warning", name, c)
		}
	}
	if checks["forge"].Detail != "glab is signed in" || checks["reviews"].Detail != "none required" {
		t.Errorf("checks say %+v", checks)
	}
	for _, github := range []string{"forge scopes", "auto-merge", "required checks", "signed commits"} {
		if c, ok := checks[github]; ok {
			t.Errorf("%s is a GitHub check, and doctor ran it on GitLab: %+v", github, c)
		}
	}
	if got := strings.Join(m.asked, "; "); got != "api user; api projects/:id; api projects/:id/protected_branches/main; api projects/:id/approval_rules" {
		t.Errorf("glab was asked %q", got)
	}
	// Approvals saddle cannot give are a warning, and a glab that is signed
	// out is named with glab's own fix.
	approvals = `[{"approvals_required":2}]`
	if c := m.doctor(t, 0)["reviews"]; c.Status != "warn" || c.Detail != "main requires 2 approvals, and saddle cannot give them" {
		t.Errorf("reviews is %+v", c)
	}
	m.signedIn = errors.New("glab api: exit status 1: 401 Unauthorized")
	if c := m.doctor(t, 1)["forge"]; c.Status != "fail" || c.Fix != "install glab and run `glab auth login`" {
		t.Errorf("forge, signed out, is %+v", c)
	}
}
