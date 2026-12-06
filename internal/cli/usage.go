package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"text/tabwriter"
	"time"

	"github.com/brandonapol/saddle/internal/config"
	"github.com/brandonapol/saddle/internal/core"
	"github.com/brandonapol/saddle/internal/forge"
	"github.com/brandonapol/saddle/internal/git"
	"github.com/brandonapol/saddle/internal/store"
	"github.com/brandonapol/saddle/internal/triage"
)

func init() {
	register(Command{Name: "init", Help: "create " + store.StateDir + "/ with a commented config.toml, and keep git from seeing it", Example: "saddle init", Run: runInit})
	register(Command{Name: "usage", Args: "[--since 24h] [--json]", Help: "print tokens and cost per task and provider", Example: "saddle usage --since 5h", Run: usage})
}

// runInit is `saddle init`. store makes the directory: it owns it.
func runInit(e *Env) error {
	if _, err := e.Parse(0, 0); err != nil {
		return err
	}
	dir, err := e.State()
	if err != nil {
		return err
	}
	// What v1 left goes first: its state directory aside, its hooks away.
	repo := filepath.Dir(dir)
	did, err := store.SetAside(filepath.Join(repo, store.V1StateDir))
	if err != nil {
		return err
	}
	hooks, err := git.Repo{Dir: repo}.RemoveV1Hooks(context.Background())
	for _, line := range append(did, hooks...) {
		fmt.Fprintln(e.Stdout, line)
	}
	if err != nil {
		return err
	}
	// A new config's base is origin's default branch, so a repo on master
	// needs no hand edit. One that is there already is left as it is.
	// Its forge CLI is the one for origin's host: glab on GitLab.
	origin := git.Repo{Dir: repo}
	cli := forge.GH
	if u := origin.OriginURL(context.Background()); u != "" {
		cli = forge.CLIFor(u)
	}
	if err := store.Init(dir, config.TemplateFor(origin.DefaultBranch(context.Background()), cli)); err != nil {
		return err
	}
	_, err = fmt.Fprintf(e.Stdout, "%s is ready: config.toml there holds every setting. Next: `saddle spawn` creates a task, `saddle up` shows them.\n", dir)
	return err
}

// usage prints tokens and cost per task and provider, read from the usage
// table. A cost priced from config's [providers.<name>.price] rather than
// reported is marked with ~. The last row is Jev's calls, if any; not in --json.
func usage(e *Env) error {
	since := e.Flags.Duration("since", 24*time.Hour, "how far back to sum")
	asJSON := e.Flags.Bool("json", false, "print JSON")
	if _, err := e.Parse(0, 0); err != nil {
		return err
	}
	s, dir, err := e.Open()
	if err != nil {
		return err
	}
	defer s.Close()
	rows, err := s.Usage(context.Background(), time.Now().Add(-*since).UnixMilli())
	if err != nil {
		return err
	}
	cfg, err := config.Load(dir)
	if err != nil {
		return err
	}
	prices := map[string]core.Price{}
	for name, p := range cfg.Providers {
		prices[name] = core.Price(p.Price)
	}
	totals := core.Totals(rows, prices)
	if *asJSON {
		return json.NewEncoder(e.Stdout).Encode(totals)
	}
	w := tabwriter.NewWriter(e.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "TASK\tPROVIDER\tIN\tOUT\tCOST")
	for _, u := range totals {
		mark := ""
		if u.Estimate {
			mark = "~"
		}
		fmt.Fprintf(w, "t%d\t%s\t%d\t%d\t%s$%.2f\n", u.Task, u.Provider, u.In, u.Out, mark, u.Cost)
	}
	calls, err := s.TriageCalls(context.Background(), time.Now().Add(-*since).UnixMilli())
	var tokens int64
	for _, c := range calls {
		tokens += c.TokensIn
	}
	if len(calls) > 0 { // priced at Jev's list price: it reports tokens, not cost
		fmt.Fprintf(w, "Jev\ttriage\t%d\t%d calls\t~$%.6f\n", tokens, len(calls), float64(tokens)/1e6*triage.InputUSDPerMillion)
	}
	return errors.Join(err, w.Flush())
}
