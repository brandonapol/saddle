package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/brandonapol/saddle/internal/config"
	"github.com/brandonapol/saddle/internal/core"
	"github.com/brandonapol/saddle/internal/driver"
	_ "github.com/brandonapol/saddle/internal/driver/antigravity"
	_ "github.com/brandonapol/saddle/internal/driver/claude" // the drivers register themselves
	_ "github.com/brandonapol/saddle/internal/driver/codex"
	_ "github.com/brandonapol/saddle/internal/driver/grok"
	"github.com/brandonapol/saddle/internal/forge"
	"github.com/brandonapol/saddle/internal/git"
	"github.com/brandonapol/saddle/internal/store"
	"github.com/brandonapol/saddle/internal/triage"
)

func init() {
	register(Command{Name: "doctor", Args: "[--json]", Help: "print the preflight: what is not set up to work, each with its fix", Example: "saddle doctor", Run: func(e *Env) error {
		asJSON := e.Flags.Bool("json", false, "print JSON")
		if _, err := e.Parse(0, 0); err != nil {
			return err
		}
		s, dir, err := e.Open()
		if err != nil {
			return err
		}
		defer s.Close()
		cfg, err := config.Load(dir)
		if err != nil {
			return err
		}
		checks, err := preflight(context.Background(), s, dir, cfg)
		if err != nil {
			return err
		}
		if *asJSON {
			err = json.NewEncoder(e.Stdout).Encode(checks)
		}
		for _, c := range checks {
			if c.Status == "fail" && err == nil {
				err = errSaid // exit 1; the line below says why
			}
			if c.Fix != "" {
				c.Detail += "\n" + strings.Repeat(" ", 23) + "fix: " + c.Fix
			}
			if !*asJSON {
				fmt.Fprintf(e.Stdout, "%-4s  %-15s  %s\n", c.Status, c.Name, c.Detail)
			}
		}
		return err
	}})
}

// askForge runs the forge's CLI for doctor's two reads: nil is the CLI
// itself. Tests replace it.
var askForge forge.Runner

// said is an error as one line, "" for none.
func said(err error) string {
	if err == nil {
		return ""
	}
	return strings.Join(strings.Fields(err.Error()), " ")
}

// gather reads what the preflight decides from, changing nothing. Without
// network it reads only what LocalChecks does: nothing off the machine.
func gather(ctx context.Context, snap store.Snapshot, dir string, cfg config.Config, network bool) core.DoctorFacts {
	repo := filepath.Dir(dir)
	g := git.Repo{Dir: repo, Base: cfg.Repo.Base}.Preflight(ctx, network)
	f := core.DoctorFacts{Git: g.Version, GitErr: said(g.Err), Dirty: g.Dirty, Check: cfg.Repo.Check, Base: cfg.Repo.Base, BaseErr: said(g.Base),
		PushErr: said(g.Push), Signing: g.Signing, Forge: cfg.Forge.CLI != "none", CLI: cfg.Forge.CLI, Automerge: snap.Settings["automerge"].Value == "on"}
	if origin := (git.Repo{Dir: repo}).OriginURL(ctx); origin != "" {
		f.OriginCLI = forge.CLIFor(origin)
	}
	_, f.Jev = triage.Key()
	f.V1Hooks, f.V1Branch, f.V1State = g.V1Hooks, g.V1Branch, filepath.Join(repo, store.V1StateDir)
	if what, _ := store.Foreign(f.V1State); what == "" {
		f.V1State = ""
	}
	if word := strings.Fields(cfg.Repo.Check); len(word) > 0 {
		found := exec.CommandContext(ctx, "sh", "-c", `command -v -- "$1"`, "sh", word[0])
		found.Dir = repo
		f.CheckFound = found.Run() == nil
	}
	var fs syscall.Statfs_t
	if syscall.Statfs(dir, &fs) == nil {
		f.FreeMB = int64(fs.Bavail) * int64(fs.Bsize) >> 20 //nolint:gosec // a disk's size fits
	}
	if !network {
		return f
	}
	for _, name := range slices.Sorted(maps.Keys(cfg.Providers)) {
		if d, ok := driver.ByName(name); ok {
			info, err := d.Probe(ctx)
			if info.Detail == "" {
				info.Detail = said(err)
			}
			f.Providers = append(f.Providers, core.ProviderFacts{Name: name, Usable: err == nil && info.Installed && info.SignedIn,
				Verified: cfg.Providers[name].Verified, Version: info.Version, Detail: info.Detail})
		}
	}
	if !f.Forge {
		return f
	}
	if f.CLI != f.OriginCLI && f.OriginCLI != forge.GH {
		return f // the wrong CLI for origin's host: asking it says nothing
	}
	workflows, _ := filepath.Glob(filepath.Join(repo, ".github", "workflows", "*.y*ml"))
	var err error
	f.Workflows = len(workflows) > 0 && f.CLI == forge.GH
	if f.Scopes, f.ScopesKnown, err = forge.Auth(ctx, f.CLI, askForge, repo); err != nil {
		f.GHErr = said(err)
		return f
	}
	set, err := forge.New(f.CLI, repo, "saddle/", askForge).RepoSettings(ctx)
	f.SettingsErr, f.RepoAutoMerge, f.Reviews, f.CodeOwners = said(err), set.AutoMerge, set.Reviews, set.CodeOwners
	f.SignedCommits, f.RequiredChecks = set.SignedCommits, len(set.RequiredChecks)
	return f
}

// preflight runs doctor's checks and stores them in the settings row
// core.DoctorKey: first the local ones, then all of them. With the second
// it writes each provider's row from its probe: a CLI that cannot run a turn
// is out, and one that is out with no reset time (doctor or an auth failure
// put it out) is available again. One out until a reset time is left alone.
func preflight(ctx context.Context, s *store.Store, dir string, cfg config.Config) (checks []core.Check, err error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	for _, network := range []bool{false, true} {
		snap, err := s.Snapshot(ctx, 0)
		if err != nil {
			return nil, err
		}
		f := gather(ctx, snap, dir, cfg, network)
		if checks = core.LocalChecks(f); network {
			checks = append(checks, core.NetworkChecks(f)...)
		}
		row, _ := json.Marshal(checks)
		err = s.Tx(ctx, func(x *store.Tx) (err error) {
			for _, p := range f.Providers {
				i := slices.IndexFunc(snap.Providers, func(old store.Provider) bool { return old.Name == p.Name })
				if !p.Usable {
					err = x.PutProvider(store.Provider{Name: p.Name, Detail: "doctor: " + p.Detail})
				} else if i >= 0 && !snap.Providers[i].Available && snap.Providers[i].OutUntil == 0 {
					err = x.PutProvider(store.Provider{Name: p.Name, Available: true})
				}
				if err != nil {
					return err
				}
			}
			return x.Set(core.DoctorKey, string(row), "doctor")
		})
		if err != nil {
			return nil, err
		}
	}
	return checks, nil
}
