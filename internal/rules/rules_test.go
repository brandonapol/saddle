package rules

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/brandonapol/saddle/internal/forge"
	"github.com/brandonapol/saddle/internal/forge/fake"
	"github.com/brandonapol/saddle/internal/guard"
	"github.com/brandonapol/saddle/internal/store"
)

const (
	template = "## Summary\n\n<!-- What changed and why. -->\n\n## Checklist\n\n- [ ] Tests added.\n"
	footer   = "🤖 Generated with [Claude Code](https://claude.com/claude-code)"
	trailer  = "Co-Authored-By: Claude <noreply@anthropic.com>"
)

// repo writes files into a temp directory and returns it.
func repo(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, text := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func load(t *testing.T, dir string, cfg Config, set forge.Settings) Rules {
	t.Helper()
	r, err := Load(context.Background(), dir, fake.New(set), cfg)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// has reports whether one violation has the rule and source and mentions want.
func has(vs []Violation, rule, source, want string) bool {
	for _, v := range vs {
		if v.Rule == rule && v.Source == source && strings.Contains(v.Detail, want) {
			return true
		}
	}
	return false
}

func TestThisRepo(t *testing.T) {
	mod, err := guard.ModuleRoot(".")
	if err != nil {
		t.Fatal(err)
	}
	r := load(t, mod, Config{}, forge.Settings{Methods: []forge.Method{forge.Squash}, SquashTitle: "pr_title"})
	if len(r.Templates) != 1 || r.Templates[0].Path != ".github/pull_request_template.md" {
		t.Fatalf("templates = %+v, want the one in .github", r.Templates)
	}
	if r.Attribution != AttributionNone {
		t.Fatalf("attribution = %q, want none: unset means none", r.Attribution)
	}
	if want := (Convention{conventional, ".commitlintrc.json"}); r.Commit != want || r.Title != want {
		t.Errorf("this repo's commits and titles are conventional, by .commitlintrc.json: got %+v and %+v", r.Commit, r.Title)
	}
	good := "## Summary\n\nReads the repo's rules. Covered by TestThisRepo.\n\nCloses #967\n\n## Checklist\n\n- [x] New term? None.\n"
	pr := PR{Title: "feat(rules): repo rules (#967)", Body: good, Commits: []string{"feat(rules): repo rules (#967)\n\nPlain."}, Ticket: 967}
	if vs := Validate(r, pr); len(vs) != 0 {
		t.Errorf("a PR that follows the rules has violations: %v", vs)
	}
	plain := pr
	plain.Title, plain.Commits = "Repo rules (#967)", []string{"Repo rules (#967)"}
	if vs := Validate(r, plain); len(vs) != 2 {
		t.Errorf("a title and a commit that are not conventional: got %v, want one violation each", vs)
	}
	pr.Body = good + "\n" + footer + "\n"
	vs := Validate(r, pr)
	if len(vs) != 1 || vs[0].Rule != "attribution" || !strings.Contains(vs[0].String(), "saddle") || !strings.Contains(vs[0].Detail, "Generated with") {
		t.Errorf("a body with a Claude footer: got %v, want one attribution violation from saddle", vs)
	}
	brief := Brief(r)
	for _, want := range []string{r.Templates[0].Text, "No AI attribution", "Closes #", "squash"} {
		if !strings.Contains(brief, strings.TrimSpace(want)) {
			t.Errorf("the brief lacks %q:\n%s", want, brief)
		}
	}
}

func TestTemplates(t *testing.T) {
	bug := "## Bug\n\n## Fix\n"
	body := "## Summary\n\nDone.\n\n## Checklist\n\n- [x] Tests added.\n"
	cases := []struct {
		name  string
		files map[string]string
		body  string
		paths []string // the templates Load finds
		want  []string // a fragment of each violation, in order
	}{
		{"none", nil, "anything", nil, nil},
		{"one, followed", map[string]string{".github/pull_request_template.md": template}, body, []string{".github/pull_request_template.md"}, nil},
		{"upper case in docs", map[string]string{"docs/PULL_REQUEST_TEMPLATE.md": template}, "nothing", []string{"docs/PULL_REQUEST_TEMPLATE.md"},
			[]string{`"## Summary" is missing`, `"## Checklist" is missing`}},
		{"headings reordered", map[string]string{"pull_request_template.md": template}, "## Checklist\n\n## Summary\n", []string{"pull_request_template.md"},
			[]string{`"## Checklist" is out of order: it belongs after "## Summary"`}},
		{"comment left in", map[string]string{".github/pull_request_template.md": template}, strings.Replace(template, "- [ ]", "- [x]", 1), []string{".github/pull_request_template.md"},
			[]string{"What changed and why"}},
		{"the worker's own comment is fine", map[string]string{".github/pull_request_template.md": template}, body + "<!-- note -->\n", []string{".github/pull_request_template.md"}, nil},
		{"a heading in a code fence is not a heading", map[string]string{".github/pull_request_template.md": "## Summary\n\n```\n# not one\n```\n"}, "## Summary\n", []string{".github/pull_request_template.md"}, nil},
		{"several, one followed", map[string]string{".github/PULL_REQUEST_TEMPLATE/bug.md": bug, ".github/PULL_REQUEST_TEMPLATE/feature.md": template}, body,
			[]string{".github/PULL_REQUEST_TEMPLATE/bug.md", ".github/PULL_REQUEST_TEMPLATE/feature.md"}, nil},
		{"several, closest reported", map[string]string{".github/PULL_REQUEST_TEMPLATE/bug.md": bug, ".github/PULL_REQUEST_TEMPLATE/feature.md": template}, "## Summary\n",
			[]string{".github/PULL_REQUEST_TEMPLATE/bug.md", ".github/PULL_REQUEST_TEMPLATE/feature.md"}, []string{`"## Checklist" is missing`}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := load(t, repo(t, c.files), Config{}, forge.Settings{})
			var paths []string
			for _, tpl := range r.Templates {
				paths = append(paths, tpl.Path)
			}
			if !reflect.DeepEqual(paths, c.paths) {
				t.Fatalf("templates = %v, want %v", paths, c.paths)
			}
			vs := Validate(r, PR{Title: "a title", Body: c.body})
			if len(vs) != len(c.want) {
				t.Fatalf("violations = %v, want %d", vs, len(c.want))
			}
			for i, want := range c.want {
				if vs[i].Rule != "template" || !strings.Contains(vs[i].Detail, want) || !slices.Contains(c.paths, vs[i].Source) {
					t.Errorf("violation %d = %v, want a template one saying %q", i, vs[i], want)
				}
			}
			for _, tpl := range r.Templates {
				if !strings.Contains(Brief(r), strings.TrimSpace(tpl.Text)) {
					t.Errorf("the brief lacks the template %s", tpl.Path)
				}
			}
		})
	}
}

func TestConventions(t *testing.T) {
	cases := []struct {
		name          string
		files         map[string]string
		cfg           Config
		title, commit string
		want          [][2]string // rule and source of each violation
	}{
		{"none declared", nil, Config{}, "Anything goes", "wip", nil},
		{"commitlint, met", map[string]string{".commitlintrc.json": "{}"}, Config{}, "feat(api): add it", "fix!: mend it", nil},
		{"commitlint, broken", map[string]string{"commitlint.config.js": "module.exports = {}"}, Config{}, "Add it", "mend it",
			[][2]string{{"title", "commitlint.config.js"}, {"commit", "commitlint.config.js"}}},
		{"commitlint with its own parser is not guessed", map[string]string{".commitlintrc.yml": "parserPreset: ./p.js"}, Config{}, "Add it", "mend it", nil},
		{"config regex wins over commitlint", map[string]string{".commitlintrc": "{}"}, Config{CommitConvention: `^v2: `}, "v2: add it", "fix: mend it",
			[][2]string{{"commit", "[repo] commit_convention"}}},
		{"title convention of its own", nil, Config{CommitConvention: `^v2: `, TitleConvention: `\(#\d+\)$`}, "v2: add it", "v2: add it",
			[][2]string{{"title", "[repo] title_convention"}}},
		{"empty title", nil, Config{}, " ", "ok", [][2]string{{"title", "saddle"}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := load(t, repo(t, c.files), c.cfg, forge.Settings{})
			vs := Validate(r, PR{Title: c.title, Commits: []string{c.commit + "\n\nBody."}})
			var got [][2]string
			for _, v := range vs {
				got = append(got, [2]string{v.Rule, v.Source})
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("violations = %v, want %v", vs, c.want)
			}
			if r.Commit.Pattern != "" && !strings.Contains(Brief(r), r.Commit.Pattern) {
				t.Errorf("the brief lacks the commit convention %s", r.Commit.Pattern)
			}
		})
	}
	for _, cfg := range []Config{{CommitConvention: "("}, {TitleConvention: "["}, {Attribution: "some"}, {MergeMethod: "fast"}} {
		if _, err := Load(context.Background(), t.TempDir(), fake.New(forge.Settings{}), cfg); err == nil {
			t.Errorf("Load accepted the config %+v", cfg)
		}
	}
}

func TestAttribution(t *testing.T) {
	// quark's AGENTS.md says in prose that the footer is rejected. Saddle
	// does not read prose: unset is none whatever the docs say.
	quark := "# Notes\n\n## Commits\n\nIt also installs a commit-msg hook that **rejects AI attribution** in a commit message.\n"
	cases := []struct {
		name  string
		files map[string]string
		cfg   Config
		want  string // the attribution setting
	}{
		{"nothing written", nil, Config{}, AttributionNone},
		{"AGENTS.md says it in prose", map[string]string{"AGENTS.md": quark}, Config{}, AttributionNone},
		{"CLAUDE.md forbids", map[string]string{"CLAUDE.md": "Never add a Generated-with line.\n"}, Config{}, AttributionNone},
		{"config allows", map[string]string{"AGENTS.md": quark}, Config{Attribution: AttributionAllowed}, AttributionAllowed},
		{"config forbids", nil, Config{Attribution: AttributionNone}, AttributionNone},
	}
	pr := PR{
		Title:   "a title",
		Body:    "Adds it.\n\n" + footer + "\n",
		Commits: []string{"add it\n\n" + trailer + "\nClaude-Session: abc\nCo-authored-by: Reviewer <r@example.com>\n", "plain\n\nNothing here."},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := load(t, repo(t, c.files), c.cfg, forge.Settings{})
			if r.Attribution != c.want {
				t.Fatalf("attribution = %q, want %q", r.Attribution, c.want)
			}
			vs := Validate(r, pr)
			if c.want == AttributionAllowed {
				if len(vs) != 0 {
					t.Errorf("attribution is allowed, got %v", vs)
				}
				if strings.Contains(Brief(r), "attribution") {
					t.Errorf("the brief forbids attribution the rules allow:\n%s", Brief(r))
				}
				return
			}
			// The footer and the two AI trailers; the human co-author stays.
			if len(vs) != 3 || !has(vs, "attribution", "saddle", "the PR body") || !has(vs, "attribution", "saddle", trailer) || !has(vs, "attribution", "saddle", "Claude-Session: abc") {
				t.Errorf("violations = %v, want the footer and both trailers", vs)
			}
			if !strings.Contains(Brief(r), "No AI attribution") {
				t.Errorf("the brief does not forbid attribution:\n%s", Brief(r))
			}
		})
	}
}

func TestCloses(t *testing.T) {
	for body, ok := range map[string]bool{
		"Closes #12": true, "fixes #12.": true, "Resolved: #12": true,
		"Closes #123": false, "See #12": false, "<!-- Closes #12 -->": false, "": false,
	} {
		vs := Validate(Rules{}, PR{Title: "t", Body: body, Ticket: 12})
		if ok != (len(vs) == 0) || (!ok && !has(vs, "closes", "saddle", "Closes #12")) {
			t.Errorf("body %q: violations = %v, want none: %v", body, vs, ok)
		}
	}
	if vs := Validate(Rules{}, PR{Title: "t", Body: "no ticket"}); len(vs) != 0 {
		t.Errorf("a task without a ticket needs no Closes line, got %v", vs)
	}
}

func TestMergeMethod(t *testing.T) {
	all := []forge.Method{forge.MergeCommit, forge.Squash, forge.Rebase}
	cases := []struct {
		name    string
		allowed []forge.Method
		config  forge.Method
		want    forge.Method
	}{
		{"the only one allowed", []forge.Method{forge.Rebase}, forge.Squash, forge.Rebase},
		{"config among several", all, forge.Rebase, forge.Rebase},
		{"config the repo does not allow", []forge.Method{forge.MergeCommit, forge.Squash}, forge.Rebase, forge.Squash},
		{"squash when allowed", all, "", forge.Squash},
		{"no squash, no config", []forge.Method{forge.MergeCommit, forge.Rebase}, "", forge.MergeCommit},
		{"nothing known", nil, "", forge.Squash},
	}
	for _, c := range cases {
		if got := MergeMethod(Rules{Repo: forge.Settings{Methods: c.allowed}, Method: c.config}); got != c.want {
			t.Errorf("%s: got %s, want %s", c.name, got, c.want)
		}
	}
}

func TestBriefSaysHowThePRMerges(t *testing.T) {
	r := Rules{Repo: forge.Settings{Methods: []forge.Method{forge.Rebase}, RequiredChecks: []string{"check", "v2"}, Reviews: 1, CodeOwners: true}}
	brief := Brief(r)
	for _, want := range []string{"merges by rebase", "check, v2", "1 approving review", "code owner", "no PR template"} {
		if !strings.Contains(brief, want) {
			t.Errorf("the brief lacks %q:\n%s", want, brief)
		}
	}
	if strings.Contains(brief, "attribution") {
		t.Errorf("the brief forbids attribution the rules allow:\n%s", brief)
	}
}

// TestCurrent covers the cache: the rules live in settings with the hash of
// their sources and are read again only when a source changes.
func TestCurrent(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	dir := repo(t, map[string]string{".github/pull_request_template.md": template})
	f := fake.New(forge.Settings{Methods: []forge.Method{forge.Squash}})
	reads := func() (n int) {
		for _, c := range f.Calls() {
			if strings.HasPrefix(c, "RepoSettings") {
				n++
			}
		}
		return n
	}
	current := func(cfg Config, reload bool) Rules {
		t.Helper()
		r, err := Current(ctx, st, dir, f, cfg, reload)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	first := current(Config{}, false)
	if again := current(Config{}, false); !reflect.DeepEqual(first, again) || reads() != 1 {
		t.Fatalf("unchanged sources: %d forge reads, want 1 (rules equal: %v)", reads(), reflect.DeepEqual(first, again))
	}
	// A file the rules do not read changes: nothing is read again.
	if err := os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte("No AI co-author trailers.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if changed := current(Config{}, false); changed.Hash != first.Hash || reads() != 1 {
		t.Fatalf("after AGENTS.md changed: %d forge reads, want 1 and the same hash", reads())
	}
	// The config changes.
	if r := current(Config{Attribution: AttributionAllowed}, false); r.Attribution != AttributionAllowed || reads() != 2 {
		t.Fatalf("after the config changed: attribution %q, %d forge reads, want allowed and 2", r.Attribution, reads())
	}
	// The forge's settings change: seen on reload, which the engine asks for at start.
	f.SetSettings(forge.Settings{Methods: []forge.Method{forge.Rebase}})
	if r := current(Config{Attribution: AttributionAllowed}, false); MergeMethod(r) != forge.Squash {
		t.Fatalf("without reload the cached method is %s, want squash", MergeMethod(r))
	}
	if r := current(Config{Attribution: AttributionAllowed}, true); MergeMethod(r) != forge.Rebase {
		t.Fatalf("after reload the method is %s, want rebase", MergeMethod(r))
	}
	// A forge that fails is an error, not empty rules.
	boom := errors.New("boom")
	f.Fail("RepoSettings", boom)
	if _, err := Current(ctx, st, dir, f, Config{}, true); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want boom", err)
	}
	if _, err := Load(ctx, dir, f, Config{}); !errors.Is(err, boom) {
		t.Fatalf("Load err = %v, want boom", err)
	}
}

// AttributionFor is the rule the config gives, with no files and no forge:
// unset is none, and anything but none or allowed is an error.
func TestAttributionFor(t *testing.T) {
	for in, want := range map[string]string{"": AttributionNone, AttributionNone: AttributionNone, AttributionAllowed: AttributionAllowed} {
		if got, err := AttributionFor(in); err != nil || got != want {
			t.Errorf("AttributionFor(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	if _, err := AttributionFor("some"); err == nil {
		t.Error(`AttributionFor("some") accepted a value that is neither none nor allowed`)
	}
}
