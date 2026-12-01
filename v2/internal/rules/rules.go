package rules

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/brandonapol/saddle/v2/internal/forge"
	"github.com/brandonapol/saddle/v2/internal/store"
)

// Attribution values: whether a commit or PR may credit an AI tool.
const (
	AttributionNone    = "none"
	AttributionAllowed = "allowed"
)

// Config is what saddle's own config says about the repo's rules. Every
// field is optional; the zero Config means "read it from the repo".
type Config struct {
	Attribution      string       // [repo] attribution: "none" or "allowed"
	CommitConvention string       // [repo] commit_convention: a regex for commit subjects
	TitleConvention  string       // [repo] title_convention: a regex for PR titles
	MergeMethod      forge.Method // [merge] method
}

// Template is one PR template in the repo.
type Template struct {
	Path string // relative to the repo root
	Text string
}

// Convention is a regex a commit subject or PR title must match, and where
// the repo declared it. The zero Convention is no rule.
type Convention struct {
	Pattern string
	Source  string
}

// Rules is what the repo wrote down about PRs, commits and merging.
type Rules struct {
	// Templates holds the repo's PR templates. With several, a PR body
	// follows any one of them.
	Templates []Template
	Commit    Convention
	Title     Convention
	// Attribution is "none" or "allowed"; AttributionSource is where that
	// was written, for example "AGENTS.md:4".
	Attribution       string
	AttributionSource string
	Repo              forge.Settings // merge methods, squash settings, required checks and reviews
	Method            forge.Method   // [merge] method, "" when unset
	Hash              string         // of the files and config the rules were read from
}

// sources is every local input to the rules: what the hash covers.
type sources struct {
	Config     Config
	Templates  []Template
	Agents     []Template // AGENTS.md and CLAUDE.md
	Commitlint Template   // the commitlint config, if the repo has one
}

func (s sources) hash() string {
	b, _ := json.Marshal(s)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// entries lists a directory; a missing directory is empty.
func entries(dir string) ([]os.DirEntry, error) {
	es, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	return es, err
}

func readSources(repo string, cfg Config) (sources, error) {
	src := sources{Config: cfg}
	read := func(rel string) (Template, error) {
		b, err := os.ReadFile(filepath.Join(repo, rel))
		return Template{Path: rel, Text: string(b)}, err
	}
	// The forge looks for a template in .github, the root and docs, as one
	// file or a directory of several, under any letter case.
	for _, dir := range []string{".github", "", "docs"} {
		es, err := entries(filepath.Join(repo, dir))
		if err != nil {
			return src, err
		}
		for _, e := range es {
			name := strings.ToLower(e.Name())
			rel := path.Join(dir, e.Name())
			var files []string
			switch {
			case e.IsDir() && name == "pull_request_template":
				sub, err := entries(filepath.Join(repo, rel))
				if err != nil {
					return src, err
				}
				for _, s := range sub {
					if !s.IsDir() && strings.HasSuffix(strings.ToLower(s.Name()), ".md") {
						files = append(files, path.Join(rel, s.Name()))
					}
				}
			case !e.IsDir() && strings.TrimSuffix(name, ".md") == "pull_request_template":
				files = []string{rel}
			}
			for _, f := range files {
				t, err := read(f)
				if err != nil {
					return src, err
				}
				src.Templates = append(src.Templates, t)
			}
		}
	}
	root, err := entries(repo)
	if err != nil {
		return src, err
	}
	for _, e := range root {
		name := e.Name()
		agents := name == "AGENTS.md" || name == "CLAUDE.md"
		commitlint := strings.HasPrefix(name, ".commitlintrc") || strings.HasPrefix(name, "commitlint.config.")
		if e.IsDir() || (!agents && !commitlint) {
			continue
		}
		t, err := read(name)
		if err != nil {
			return src, err
		}
		if agents {
			src.Agents = append(src.Agents, t)
		} else if src.Commitlint.Path == "" {
			src.Commitlint = t
		}
	}
	return src, nil
}

// conventional is the subject commitlint's default parser accepts:
// type(scope)!: subject.
const conventional = `^[a-z]+(\([^)]+\))?!?: \S`

// forbidsRe finds a sentence in AGENTS.md or CLAUDE.md that forbids
// crediting an AI: a negation and then "co-author", "generated with" or
// "attribution", before the sentence or paragraph ends.
var forbidsRe = regexp.MustCompile(`(?i)\b(no|not|never|don't|without|forbid\w*|omit)\b(?:[^.\n]|\n[^.\n])*?(co-?author|generated[ -]with|attribution)`)

func build(src sources, set forge.Settings) (Rules, error) {
	cfg := src.Config
	r := Rules{Templates: src.Templates, Repo: set, Method: cfg.MergeMethod, Hash: src.hash()}
	if _, err := regexp.Compile(cfg.CommitConvention); err != nil {
		return r, fmt.Errorf("[repo] commit_convention: %w", err)
	}
	if _, err := regexp.Compile(cfg.TitleConvention); err != nil {
		return r, fmt.Errorf("[repo] title_convention: %w", err)
	}
	if m := cfg.MergeMethod; m != "" && m != forge.Squash && m != forge.MergeCommit && m != forge.Rebase {
		return r, fmt.Errorf("[merge] method = %q: want squash, merge or rebase", m)
	}
	switch {
	case cfg.CommitConvention != "":
		r.Commit = Convention{cfg.CommitConvention, "[repo] commit_convention"}
	case src.Commitlint.Path != "" && !strings.Contains(src.Commitlint.Text, "parserPreset"):
		// A custom parser means a format this package cannot know.
		r.Commit = Convention{conventional, src.Commitlint.Path}
	}
	// A PR title becomes a commit subject when the forge squashes, so it
	// follows the commit convention unless the repo says otherwise.
	r.Title = r.Commit
	if cfg.TitleConvention != "" {
		r.Title = Convention{cfg.TitleConvention, "[repo] title_convention"}
	}
	switch cfg.Attribution {
	case AttributionNone, AttributionAllowed:
		r.Attribution, r.AttributionSource = cfg.Attribution, "[repo] attribution"
	case "":
		r.Attribution = AttributionAllowed
		for _, a := range src.Agents {
			if loc := forbidsRe.FindStringIndex(a.Text); loc != nil {
				line := 1 + strings.Count(a.Text[:loc[0]], "\n")
				r.Attribution, r.AttributionSource = AttributionNone, fmt.Sprintf("%s:%d", a.Path, line)
				break
			}
		}
	default:
		return r, fmt.Errorf("[repo] attribution = %q: want %q or %q", cfg.Attribution, AttributionNone, AttributionAllowed)
	}
	return r, nil
}

// Load reads the repo's rules from the files under repo, the forge's
// settings and saddle's config.
func Load(ctx context.Context, repo string, f forge.Forge, cfg Config) (Rules, error) {
	src, err := readSources(repo, cfg)
	if err != nil {
		return Rules{}, err
	}
	set, err := f.RepoSettings(ctx)
	if err != nil {
		return Rules{}, err
	}
	return build(src, set)
}

// SettingKey is the settings row that caches the rules.
const SettingKey = "rules"

// Current returns the rules cached in settings while the files and config
// they were read from are unchanged, and loads and caches them otherwise.
// The forge's settings are not a file, so the engine passes reload when it
// starts to read them again.
func Current(ctx context.Context, st *store.Store, repo string, f forge.Forge, cfg Config, reload bool) (Rules, error) {
	src, err := readSources(repo, cfg)
	if err != nil {
		return Rules{}, err
	}
	var cached string
	err = st.Tx(ctx, func(t *store.Tx) error {
		s, _, err := t.Setting(SettingKey)
		cached = s.Value
		return err
	})
	if err != nil {
		return Rules{}, err
	}
	var r Rules
	if !reload && json.Unmarshal([]byte(cached), &r) == nil && r.Hash == src.hash() {
		return r, nil
	}
	set, err := f.RepoSettings(ctx)
	if err != nil {
		return Rules{}, err
	}
	if r, err = build(src, set); err != nil {
		return Rules{}, err
	}
	b, err := json.Marshal(r)
	if err != nil || string(b) == cached {
		return r, err
	}
	return r, st.Tx(ctx, func(t *store.Tx) error { return t.Set(SettingKey, string(b), "engine") })
}

// MergeMethod is the method to ask the forge for: the repo's only allowed
// one, else [merge] method when the repo allows it, else squash when
// allowed, else the first the repo allows.
func MergeMethod(r Rules) forge.Method {
	allowed := r.Repo.Methods
	switch {
	case len(allowed) == 1:
		return allowed[0]
	case r.Method != "" && (len(allowed) == 0 || slices.Contains(allowed, r.Method)):
		return r.Method
	case len(allowed) == 0 || slices.Contains(allowed, forge.Squash):
		return forge.Squash
	}
	return allowed[0]
}
