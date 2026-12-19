package config

import (
	"slices"
	"strings"
	"testing"
)

func TestSetEditsOneLineAndKeepsTheRest(t *testing.T) {
	const file = "# my config\n[repo]\nbase = \"main\"  # the base\n#check = \"make check\" # run before a push\n\n[limits]\nworkers = 4 # at once\n"
	for _, c := range []struct{ name, key, value, want string }{
		{"replace, keep the comment", "limits.workers", "8",
			"# my config\n[repo]\nbase = \"main\"  # the base\n#check = \"make check\" # run before a push\n\n[limits]\nworkers = 8 # at once\n"},
		{"quote a string", "repo.base", "trunk",
			"# my config\n[repo]\nbase = \"trunk\"  # the base\n#check = \"make check\" # run before a push\n\n[limits]\nworkers = 4 # at once\n"},
		{"turn on the example in place", "repo.check", "go test ./...",
			"# my config\n[repo]\nbase = \"main\"  # the base\ncheck = \"go test ./...\" # run before a push\n\n[limits]\nworkers = 4 # at once\n"},
		{"insert into the section", "limits.checks", "2",
			"# my config\n[repo]\nbase = \"main\"  # the base\n#check = \"make check\" # run before a push\n\n[limits]\nworkers = 4 # at once\nchecks = 2\n"},
		{"insert into the middle section", "repo.attribution", "allowed",
			"# my config\n[repo]\nbase = \"main\"  # the base\n#check = \"make check\" # run before a push\nattribution = \"allowed\"\n\n[limits]\nworkers = 4 # at once\n"},
		{"add a missing section", "orchestrator.provider", "codex",
			file + "\n[orchestrator]\nprovider = \"codex\"\n"},
		{"a list", "route.hard", "claude:opus, codex:sol",
			file + "\n[route]\nhard = [\"claude:opus\", \"codex:sol\"]\n"},
		{"a provider's table", "providers.codex.window", "1h",
			file + "\n[providers.codex]\nwindow = \"1h\"\n"},
		{"raw TOML", "merge.regenerate", `{ "go.sum" = "go mod tidy" }`,
			file + "\n[merge]\nregenerate = { \"go.sum\" = \"go mod tidy\" }\n"},
		{"raw that is not TOML is a string", "ci.required", "forge",
			file + "\n[ci]\nrequired = \"forge\"\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := Set(file, c.key, c.value)
			if err != nil {
				t.Fatal(err)
			}
			if got != c.want {
				t.Errorf("got\n%s\nwant\n%s", got, c.want)
			}
		})
	}
}

func TestSetKeepsAHashInsideAString(t *testing.T) {
	const file = "[notify]\nwebhook = \"https://x/#a\" # where\n"
	got, err := Set(file, "notify.webhook", "https://y/#b")
	if err != nil {
		t.Fatal(err)
	}
	if want := "[notify]\nwebhook = \"https://y/#b\" # where\n"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	got, err = Set("[ci]\nflaky = [\"a#1\", \"b\"] # rerun\n", "ci.flaky", "c")
	if err != nil {
		t.Fatal(err)
	}
	if want := "[ci]\nflaky = [\"c\"] # rerun\n"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestSetRefusesWhatWouldNotLoad(t *testing.T) {
	const file = "[turn]\nidle_timeout = \"20m\"\n"
	for _, c := range []struct{ key, value, says string }{
		{"turn.idle_timeout", "soon", "duration"},
		{"forge.cli", "svn", "want one of"},
		{"orchestrator.provider", "nobody", "orchestrator.provider"},
		{"limits.workers", "many", "limits.workers"},
		{"turn.nap", "1m", "no key turn.nap"},
	} {
		got, err := Set(file, c.key, c.value)
		if err == nil || !strings.Contains(err.Error(), c.says) {
			t.Errorf("Set(%s, %q) = %q, %v; want an error saying %q", c.key, c.value, got, err, c.says)
		}
	}
	if _, err := Set("[ci]\nflaky = [\n  \"a\",\n]\n", "ci.flaky", "b"); err == nil || !strings.Contains(err.Error(), "by hand") {
		t.Errorf("a value over several lines: %v; want it left to be edited by hand", err)
	}
}

func TestUnsetTurnsTheLineBackIntoAnExample(t *testing.T) {
	const file = "[orchestrator]\nprovider = \"codex\" # first\nmodel = \"sol\"\n"
	got, err := Unset(file, "orchestrator.provider")
	if err != nil {
		t.Fatal(err)
	}
	if want := "[orchestrator]\n#provider = \"codex\" # first\nmodel = \"sol\"\n"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	again, err := Unset(got, "orchestrator.provider")
	if err != nil || again != got {
		t.Errorf("unsetting an unset key changed the file: %q, %v", again, err)
	}
	back, err := Set(got, "orchestrator.provider", "claude")
	if want := "[orchestrator]\nprovider = \"claude\" # first\nmodel = \"sol\"\n"; err != nil || back != want {
		t.Errorf("setting it again gave %q, %v; want %q", back, err, want)
	}
}

func TestEveryTemplateKeyIsAFieldAndSetsOnTheTemplate(t *testing.T) {
	fields := Fields(Template())
	byKey := map[string]Field{}
	for _, f := range fields {
		byKey[f.Key] = f
	}
	for _, key := range []string{"repo.base", "repo.check", "limits.workers", "merge.regenerate", "ci.required", "budget.until",
		"orchestrator.provider", "orchestrator.model", "providers.codex.window", "providers.grok.price.in", "providers.claude.verified"} {
		if _, ok := byKey[key]; !ok {
			t.Errorf("no field %s", key)
		}
	}
	if f := byKey["orchestrator.provider"]; f.Kind != Choice || !slices.Equal(f.Choices, []string{"antigravity", "claude", "codex", "grok"}) || f.Help == "" {
		t.Errorf("orchestrator.provider = %+v; want a choice of the providers, with help", f)
	}
	if f := byKey["limits.workers"]; f.Kind != Number || f.Value != "4" || f.Default != "4" {
		t.Errorf("limits.workers = %+v", f)
	}
	if f := byKey["turn.grace"]; f.Kind != Duration || f.Input() != "10s" {
		t.Errorf("turn.grace = %+v, input %q", f, f.Input())
	}
	if f := byKey["route.hard"]; f.Kind != List || f.Value != "" {
		t.Errorf("route.hard = %+v; want an unset list", f)
	}
	if f := byKey["providers.codex.verified"]; f.Kind != Switch || f.Default != "true" {
		t.Errorf("providers.codex.verified = %+v", f)
	}
	if f := byKey["forge.cli"]; f.Kind != Choice || !slices.Equal(f.Choices, []string{"gh", "glab", "none"}) {
		t.Errorf("forge.cli = %+v", f)
	}
	example := map[Kind]string{Text: "x", Duration: "1m", Number: "3", Switch: "false", List: "a, b", Raw: `"forge"`}
	for _, f := range fields {
		value := example[f.Kind]
		if f.Kind == Choice {
			value = f.Choices[len(f.Choices)-1]
		}
		if f.Key == "budget.until" {
			value = "2027-01-01T18:00:00Z"
		}
		if f.Key == "merge.regenerate" {
			value = `{ "go.sum" = "go mod tidy" }`
		}
		text, err := Set(Template(), f.Key, value)
		if err != nil {
			t.Errorf("Set(template, %s, %q): %v", f.Key, value, err)
			continue
		}
		if got := field(Fields(text), f.Key); got.Value == "" {
			t.Errorf("after Set(%s, %q) the field reads unset", f.Key, value)
		}
		if strings.Count(text, "\n") > strings.Count(Template(), "\n")+3 {
			t.Errorf("Set(%s) grew the template by more than one line and a section", f.Key)
		}
	}
}

func TestInputRoundTrips(t *testing.T) {
	text, err := Set(Template(), "route.standard", "claude:sonnet, grok")
	if err != nil {
		t.Fatal(err)
	}
	f := field(Fields(text), "route.standard")
	if f.Input() != "claude:sonnet, grok" {
		t.Errorf("input %q", f.Input())
	}
	if again, err := Set(text, f.Key, f.Input()); err != nil || again != text {
		t.Errorf("setting its own input changed the file: %v", err)
	}
}

func field(fs []Field, key string) Field {
	i := slices.IndexFunc(fs, func(f Field) bool { return f.Key == key })
	if i < 0 {
		return Field{}
	}
	return fs[i]
}
