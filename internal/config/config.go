// Package config reads <state dir>/config.toml into one typed value. It only
// reads: init writes Template, and settings that change at run time
// (autopilot, automerge, pause) are rows in the settings table.
package config

import (
	_ "embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

// Config is one read of config.toml with the defaults filled in. It is a
// value: the engine loads a new one when the file's mtime changes.
type Config struct {
	Repo      Repo      `toml:"repo"`
	Limits    Limits    `toml:"limits"`
	Worktree  Worktree  `toml:"worktree"`
	Turn      Turn      `toml:"turn"`
	Merge     Merge     `toml:"merge"`
	CI        CI        `toml:"ci"`
	Forge     Forge     `toml:"forge"`
	Tickets   Tickets   `toml:"tickets"`
	Infinite  Infinite  `toml:"infinite"`
	Questions Questions `toml:"questions"`
	Notify    Notify    `toml:"notify"`
	Budget    Budget    `toml:"budget"`
	Route     Route     `toml:"route"`
	// Orchestrator is the provider, and its model, the orchestrator's turns
	// try first. While it is out they go down [route] standard.
	Orchestrator struct {
		Provider string `toml:"provider"`
		Model    string `toml:"model"`
	} `toml:"orchestrator"`
	Providers map[string]Provider `toml:"providers"` // always holds antigravity, claude, codex and grok
}

type (
	Repo struct {
		Base             string `toml:"base"`              // the base branch
		Check            string `toml:"check"`             // run before a push; "" = no check
		Attribution      string `toml:"attribution"`       // "none", "allowed", or "" = "none"
		CommitConvention string `toml:"commit_convention"` // a regex for commit subjects; "" = from the repo's rules
		TitleConvention  string `toml:"title_convention"`  // a regex for PR titles; "" = from the repo's rules
	}
	Limits struct {
		Workers int `toml:"workers"` // tasks working at once
		Checks  int `toml:"checks"`  // checks running at once across the machine
		// ActionFailures is how many times in a row a task's action may fail with the same inputs
		// before the task is blocked: action_failed; 0 = never.
		ActionFailures int `toml:"action_failures"`
		// ActionAlertAfter is how long an action may keep failing before the owner is told
		// and the orchestrator is woken, once per run of failures; 0 = never.
		ActionAlertAfter time.Duration `toml:"action_alert_after"`
	}
	Worktree struct {
		Setup   string   `toml:"setup"`   // a shell command run once in a fresh worktree
		Include []string `toml:"include"` // ignored files to copy from the main checkout
	}
	Turn struct {
		IdleTimeout time.Duration `toml:"idle_timeout"` // no output for this long ends the turn as timeout
		Grace       time.Duration `toml:"grace"`        // how long a CLI that reported its end has to exit
	}
	Merge struct {
		Method      string            `toml:"method"`       // "merge", "squash", "rebase", or "" = the repo's default
		FixAttempts int               `toml:"fix_attempts"` // fixes per PR before blocked: gave_up
		Regenerate  map[string]string `toml:"regenerate"`   // path pattern -> the command that rebuilds it
	}
	CI struct {
		Flaky    []string `toml:"flaky"`    // checks rerun once before a red one goes back to the task
		Required Required `toml:"required"` // which checks count
	}
	// Required is [ci] required: "forge" (only the checks the forge requires), a
	// list of check names, or unset (the forge's, or every check when it has none).
	Required struct {
		Forge bool
		Names []string
	}
	Forge struct {
		CLI      string        `toml:"cli"`      // "gh" (GitHub), "glab" (GitLab) or "none"
		Interval time.Duration `toml:"interval"` // how often the forge is observed
	}
	Tickets struct {
		Label string `toml:"label"` // the label that approves a ticket
	}
	Infinite struct {
		Approve string        `toml:"approve"` // "owner" = filed tickets wait for the owner; "" = approved
		Every   time.Duration `toml:"every"`   // the least time between two wakes to find work
	}
	Questions struct {
		EscalateAfter time.Duration `toml:"escalate_after"` // a worker's question is the owner's after this long unanswered
	}
	// Notify is how the owner is told, once, of a question that is theirs or a blocked task.
	Notify struct {
		Desktop bool   `toml:"desktop"` // a desktop notification
		Webhook string `toml:"webhook"` // a URL that is sent {"text": ...}; "" = none
	}
	// Budget is the limit past which no new turn starts. Zero is no budget.
	Budget struct {
		Share float64   `toml:"share"` // of a provider's budget, 0 to 1
		Until time.Time `toml:"until"`
		Tasks int       `toml:"tasks"`
	}
	// Route maps each difficulty to the provider:model list to route by, in order.
	Route struct {
		Hard       []string `toml:"hard"`
		Standard   []string `toml:"standard"`
		Mechanical []string `toml:"mechanical"`
	}
	Provider struct {
		Window       time.Duration `toml:"window"`       // the length of its quota period
		Budget       float64       `toml:"budget"`       // dollars of usage one quota period allows; 0 = unset
		Capabilities []string      `toml:"capabilities"` // what a ticket's Needs is matched against
		Args         []string      `toml:"args"`         // extra arguments for its CLI
		Verified     bool          `toml:"verified"`     // false = route here only when a task names this provider
		Price        Price         `toml:"price"`
	}
	// Price is dollars per million tokens, for a CLI that reports no cost.
	Price struct {
		In  float64 `toml:"in"`
		Out float64 `toml:"out"`
	}
)

//go:embed template.toml
var template string

// Template is the commented config.toml that init writes: the defaults.
func Template() string { return template }

// TemplateFor is Template with [repo] base set to the checkout's default
// branch and [forge] cli to the CLI for origin's host. An empty one leaves
// the default.
func TemplateFor(base, cli string) string {
	t := template
	if base != "" {
		t = strings.Replace(t, `base = "main"`, fmt.Sprintf("base = %q", base), 1)
	}
	if cli != "" {
		t = strings.Replace(t, `cli = "gh"`, fmt.Sprintf("cli = %q", cli), 1)
	}
	return t
}

const wantDuration = `want a Go duration string such as "90s", "20m" or "5h"`

// Load reads <stateDir>/config.toml. A missing file is the defaults.
func Load(stateDir string) (Config, error) {
	path := filepath.Join(stateDir, "config.toml")
	text, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return Config{}, err
	}
	c, err := parse(string(text))
	if err != nil {
		return Config{}, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

func parse(text string) (Config, error) {
	c := Config{
		Repo:      Repo{Base: "main"},
		Limits:    Limits{Workers: 4, Checks: 1, ActionFailures: 5, ActionAlertAfter: 10 * time.Minute},
		Turn:      Turn{IdleTimeout: 20 * time.Minute, Grace: 10 * time.Second},
		Merge:     Merge{FixAttempts: 2},
		Forge:     Forge{CLI: "gh", Interval: 30 * time.Second},
		Tickets:   Tickets{Label: "saddle:ready"},
		Infinite:  Infinite{Every: 15 * time.Minute},
		Questions: Questions{EscalateAfter: 10 * time.Minute},
		Providers: map[string]Provider{"antigravity": {}, "claude": {}, "codex": {}, "grok": {}},
	}
	md, err := toml.Decode(text, &c)
	if err != nil && strings.Contains(err.Error(), "invalid duration") {
		return c, fmt.Errorf("%w: %s", err, wantDuration)
	}
	if err != nil {
		return c, err
	}
	if u := md.Undecoded(); len(u) > 0 {
		return c, fmt.Errorf("unknown key %s; the nearest known key is %s", u[0], nearest(u[0]))
	}
	durations := []toml.Key{{"turn", "idle_timeout"}, {"turn", "grace"}, {"forge", "interval"}, {"infinite", "every"}, {"questions", "escalate_after"}, {"limits", "action_alert_after"}}
	for name, p := range c.Providers {
		if !md.IsDefined("providers", name, "window") {
			p.Window = 5 * time.Hour
		}
		if !md.IsDefined("providers", name, "verified") {
			p.Verified = true
		}
		if name == "claude" && !md.IsDefined("providers", name, "args") {
			p.Args = []string{"--strict-mcp-config"} // the owner's own MCP servers stay out of saddle's turns
		}
		c.Providers[name] = p
		durations = append(durations, toml.Key{"providers", name, "window"})
	}
	for _, k := range durations { // the library reads a bare 20 as 20ns
		if md.IsDefined(k...) && md.Type(k...) != "String" {
			return c, fmt.Errorf("%s: %s", k, wantDuration)
		}
	}
	if _, ok := c.Providers[c.Orchestrator.Provider]; !ok && c.Orchestrator.Provider != "" {
		return c, fmt.Errorf("orchestrator.provider = %q: want antigravity, claude, codex, grok or another [providers.<name>]", c.Orchestrator.Provider)
	}
	for key, e := range map[string][]string{ // each key's value, then the values it accepts
		"repo.attribution": {c.Repo.Attribution, "", "none", "allowed"},
		"merge.method":     {c.Merge.Method, "", "merge", "squash", "rebase"},
		"forge.cli":        {c.Forge.CLI, "gh", "glab", "none"},
		"infinite.approve": {c.Infinite.Approve, "", "owner"},
	} {
		if !slices.Contains(e[1:], e[0]) {
			return c, fmt.Errorf("%s = %q: want one of %q", key, e[0], e[1:])
		}
	}
	return c, nil
}

// UnmarshalTOML reads [ci] required: "", "forge" or a list of check names.
func (r *Required) UnmarshalTOML(v any) error {
	list, ok := v.([]any)
	for _, item := range list {
		name, isName := item.(string)
		ok = ok && isName
		r.Names = append(r.Names, name)
	}
	if r.Forge = v == "forge"; !ok && !r.Forge && v != "" {
		return fmt.Errorf(`ci.required = %v: want "", "forge" or a list of check names`, v)
	}
	return nil
}

var example = regexp.MustCompile(`(?m)^#(\S)`)

// everyKey is the template with its examples set, so it holds every key.
func everyKey() string { return example.ReplaceAllString(template, "$1") }

// nearest is the known key closest to an unknown one. The known keys are
// the template's, with the unknown key's provider name in place of claude.
func nearest(unknown toml.Key) string {
	md, _ := toml.Decode(everyKey(), &map[string]any{})
	best, bestDist := "", -1
	for _, k := range md.Keys() {
		if k[0] == "providers" && unknown[0] == "providers" && len(k) > 1 && len(unknown) > 1 {
			k[1] = unknown[1]
		}
		if d := distance(unknown.String(), k.String()); bestDist < 0 || d < bestDist {
			best, bestDist = k.String(), d
		}
	}
	return best
}

// distance is the edit distance between two keys.
func distance(a, b string) int {
	row := make([]int, len(b)+1)
	for j := range row {
		row[j] = j
	}
	for i := 1; i <= len(a); i++ {
		diag := row[0]
		row[0] = i
		for j := 1; j <= len(b); j++ {
			next := diag
			if a[i-1] != b[j-1] {
				next = min(diag, row[j], row[j-1]) + 1
			}
			diag, row[j] = row[j], next
		}
	}
	return row[len(b)]
}
