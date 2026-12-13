package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// load writes text as config.toml in a fresh state directory and loads it.
func load(t *testing.T, text string) (Config, error) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return Load(dir)
}

func defaults() Config {
	provider := Provider{Window: 5 * time.Hour, Verified: true}
	grok, claude := provider, provider
	grok.Verified = false
	claude.Args = []string{"--strict-mcp-config"}
	return Config{
		Repo:      Repo{Base: "main"},
		Limits:    Limits{Workers: 4, Checks: 1, ActionFailures: 5, ActionAlertAfter: 10 * time.Minute},
		Turn:      Turn{IdleTimeout: 20 * time.Minute, Grace: 10 * time.Second},
		Merge:     Merge{FixAttempts: 2},
		Forge:     Forge{CLI: "gh", Interval: 30 * time.Second},
		Tickets:   Tickets{Label: "saddle:ready"},
		Infinite:  Infinite{Every: 15 * time.Minute},
		Questions: Questions{EscalateAfter: 10 * time.Minute},
		Providers: map[string]Provider{"antigravity": provider, "claude": claude, "codex": provider, "grok": grok},
	}
}

func TestDefaultsFromAMissingAndAnEmptyFile(t *testing.T) {
	missing, err := Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if want := defaults(); !reflect.DeepEqual(missing, want) {
		t.Errorf("a missing file gave\n%+v\nwant\n%+v", missing, want)
	}
	empty, err := load(t, "")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(empty, missing) {
		t.Errorf("an empty file gave\n%+v\nwant\n%+v", empty, missing)
	}
}

func TestTheTemplateParsesToTheDefaults(t *testing.T) {
	got, err := load(t, Template())
	if err != nil {
		t.Fatal(err)
	}
	if want := defaults(); !reflect.DeepEqual(got, want) {
		t.Errorf("the template gave\n%+v\nwant\n%+v", got, want)
	}
	for _, word := range []string{"autopilot", "automerge", "pause", "settings table"} {
		if !strings.Contains(Template(), word) {
			t.Errorf("the template's header does not mention %q", word)
		}
	}
}

// unset lists the fields of v, by toml key, that still hold a zero value.
func unset(v reflect.Value, key string) []string {
	if v.Kind() != reflect.Struct || v.Type().PkgPath() != reflect.TypeFor[Config]().PkgPath() || v.Type() == reflect.TypeFor[Required]() {
		if v.IsZero() {
			return []string{key}
		}
		return nil
	}
	var out []string
	for i := range v.NumField() {
		name := v.Type().Field(i).Tag.Get("toml")
		if name == "" {
			out = append(out, key+"."+v.Type().Field(i).Name+" (no toml tag)")
		}
		out = append(out, unset(v.Field(i), strings.TrimPrefix(key+"."+name, "."))...)
	}
	return out
}

// TestEveryKeyRoundTripsFromTheTemplate sets every example in the template
// and checks that each field of Config got a value, so a key that the
// template does not name, or names wrongly, fails here.
func TestEveryKeyRoundTripsFromTheTemplate(t *testing.T) {
	got, err := load(t, everyKey())
	if err != nil {
		t.Fatal(err)
	}
	claude := got.Providers["claude"]
	got.Providers = nil
	missing := append(unset(reflect.ValueOf(got), ""), unset(reflect.ValueOf(claude), "providers.claude")...)
	if want := []string{"providers"}; !reflect.DeepEqual(missing, want) {
		t.Errorf("unset after loading the template with its examples: %v, want only %v", missing, want)
	}

	want := defaults()
	want.Repo = Repo{Base: "main", Check: "make check", Attribution: "none", CommitConvention: "^(feat|fix): .+", TitleConvention: "^(feat|fix): .+"}
	want.Worktree = Worktree{Setup: "npm ci", Include: []string{".env"}}
	want.Merge = Merge{Method: "squash", FixAttempts: 2, Regenerate: map[string]string{"go.sum": "go mod tidy"}}
	want.CI = CI{Flaky: []string{"e2e"}, Required: Required{Names: []string{"test", "lint"}}}
	want.Infinite = Infinite{Approve: "owner", Every: 15 * time.Minute}
	want.Orchestrator.Provider, want.Orchestrator.Model = "claude", "sonnet"
	want.Notify = Notify{Desktop: true, Webhook: "https://hooks.example/x"}
	want.Budget = Budget{Share: 0.8, Until: time.Date(2027, 1, 1, 18, 0, 0, 0, time.UTC), Tasks: 20}
	want.Route = Route{
		Hard:       []string{"claude:opus", "codex:sol"},
		Standard:   []string{"claude:sonnet", "grok", "codex:sol"},
		Mechanical: []string{"codex:luna", "grok", "claude:haiku"},
	}
	want.Providers["claude"] = Provider{
		Window: 5 * time.Hour, Budget: 50, Capabilities: []string{"images"}, Args: []string{"--verbose"},
		Verified: true, Price: Price{In: 3, Out: 15},
	}
	got.Providers = map[string]Provider{"antigravity": want.Providers["antigravity"], "claude": claude, "codex": want.Providers["codex"], "grok": want.Providers["grok"]}
	if !got.Budget.Until.Equal(want.Budget.Until) {
		t.Errorf("budget.until = %v, want %v", got.Budget.Until, want.Budget.Until)
	}
	got.Budget.Until = want.Budget.Until
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the template with its examples gave\n%+v\nwant\n%+v", got, want)
	}
}

func TestValuesThatAreNotTheDefault(t *testing.T) {
	got, err := load(t, `
[repo]
base = "trunk"
attribution = "allowed"
[limits]
workers = 9
checks = 3
[turn]
idle_timeout = "1h30m"
grace = "2s"
[merge]
method = "rebase"
fix_attempts = 0
[ci]
required = "forge"
[forge]
cli = "none"
interval = "1m"
[tickets]
label = "go"
[questions]
escalate_after = "90s"
[providers.grok]
verified = true
[providers.local]
window = "24h"
args = ["-q"]
[providers.codex.price]
in = 1.5
`)
	if err != nil {
		t.Fatal(err)
	}
	want := defaults()
	want.Repo = Repo{Base: "trunk", Attribution: "allowed"}
	want.Limits = Limits{Workers: 9, Checks: 3, ActionFailures: 5, ActionAlertAfter: 10 * time.Minute}
	want.Turn = Turn{IdleTimeout: 90 * time.Minute, Grace: 2 * time.Second}
	want.Merge = Merge{Method: "rebase"}
	want.CI.Required = Required{Forge: true}
	want.Forge = Forge{CLI: "none", Interval: time.Minute}
	want.Tickets.Label = "go"
	want.Questions.EscalateAfter = 90 * time.Second
	want.Providers["grok"] = Provider{Window: 5 * time.Hour, Verified: true}
	want.Providers["local"] = Provider{Window: 24 * time.Hour, Args: []string{"-q"}, Verified: true}
	want.Providers["codex"] = Provider{Window: 5 * time.Hour, Verified: true, Price: Price{In: 1.5}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got\n%+v\nwant\n%+v", got, want)
	}
}

func TestErrorsNameTheKeyAndWhatIsAccepted(t *testing.T) {
	for name, tc := range map[string]struct {
		text string
		want []string // each must be in the error
	}{
		"unknown key":               {"[limits]\nworkrs = 2\n", []string{"unknown key limits.workrs", "nearest known key is limits.workers"}},
		"unknown section":           {"[turns]\nidle_timeout = \"5m\"\n", []string{"unknown key turns", "nearest known key is turn"}},
		"unknown top-level key":     {"bass = \"main\"\n", []string{"unknown key bass", "nearest known key is"}},
		"unknown provider key":      {"[providers.local]\nwindw = \"1h\"\n", []string{"unknown key providers.local.windw", "nearest known key is providers.local.window"}},
		"unknown price key":         {"[providers.grok.price]\ninn = 1.0\n", []string{"unknown key providers.grok.price.inn", "nearest known key is providers.grok.price.in"}},
		"bad duration":              {"[turn]\nidle_timeout = \"20 minutes\"\n", []string{"turn.idle_timeout", `"20 minutes"`, "want a Go duration string", `"20m"`}},
		"duration as a number":      {"[forge]\ninterval = 30\n", []string{"forge.interval", "want a Go duration string"}},
		"bad provider duration":     {"[providers.local]\nwindow = 5\n", []string{"providers.local.window", "want a Go duration string"}},
		"bad attribution":           {"[repo]\nattribution = \"some\"\n", []string{`repo.attribution = "some"`, `"none"`, `"allowed"`}},
		"bad merge method":          {"[merge]\nmethod = \"ff\"\n", []string{`merge.method = "ff"`, `"merge"`, `"squash"`, `"rebase"`}},
		"bad forge cli":             {"[forge]\ncli = \"hub\"\n", []string{`forge.cli = "hub"`, `"gh"`, `"glab"`, `"none"`}},
		"bad infinite approve":      {"[infinite]\napprove = \"me\"\n", []string{`infinite.approve = "me"`, `"owner"`}},
		"bad ci required":           {"[ci]\nrequired = \"all\"\n", []string{"ci.required = all", `"forge"`, "a list of check names"}},
		"ci required of numbers":    {"[ci]\nrequired = [1]\n", []string{"ci.required", "a list of check names"}},
		"a value of the wrong type": {"[limits]\nworkers = \"four\"\n", []string{"limits.workers", "line 2"}},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := load(t, tc.text)
			if err == nil {
				t.Fatal("no error")
			}
			for _, want := range append(tc.want, "config.toml") {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not contain %q", err, want)
				}
			}
		})
	}
}

func TestLoadReadsNothingFromTheEnvironmentAndWritesNothing(t *testing.T) {
	t.Setenv("SADDLE_BASE", "env")
	t.Setenv("SADDLE_LIMITS_WORKERS", "99")
	dir := t.TempDir()
	got, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got.Repo.Base != "main" || got.Limits.Workers != 4 {
		t.Errorf("the environment changed the config: %+v", got)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("Load created %v in the state directory", entries)
	}
}

// claude's default argument keeps the owner's own MCP servers out of
// saddle's turns; setting args, even to nothing, replaces it.
func TestClaudeArgsReplaceTheDefault(t *testing.T) {
	for text, want := range map[string][]string{
		"":                                  {"--strict-mcp-config"},
		"[providers.claude]\nargs = []":     {},
		"[providers.claude]\nargs = ['-x']": {"-x"},
		"[providers.claude]\nwindow = '1h'": {"--strict-mcp-config"},
	} {
		c, err := parse(text)
		if got := c.Providers["claude"].Args; err != nil || !reflect.DeepEqual(append([]string{}, got...), want) {
			t.Errorf("%q: claude args = %q, %v; want %q", text, got, err, want)
		}
	}
}
