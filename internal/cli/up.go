package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/brandonapol/saddle/internal/config"
	"github.com/brandonapol/saddle/internal/core"
	"github.com/brandonapol/saddle/internal/mcp"
	"github.com/brandonapol/saddle/internal/store"
	"github.com/brandonapol/saddle/internal/tui"
	"github.com/brandonapol/saddle/internal/tui/views"
)

// screen is the TUI's config: the views, themed, over the store. NO_COLOR
// draws without colour and SADDLE_THEME=light with the light palette. A
// write the owner asks for runs as the same tool the command line runs,
// and like it makes sure an engine is running to act on the rows.
// Attach and OpenPR stay nil until `saddle attach` exists (#981).
func screen(s *store.Store, dir, build string) (tui.Config, error) {
	c, err := config.Load(dir)
	if err != nil {
		return tui.Config{}, err
	}
	theme := themeFromEnv()
	quotas := map[string]core.Quota{}
	for name, p := range c.Providers {
		quotas[name] = core.Quota{Period: p.Window, Budget: p.Budget, Price: core.Price(p.Price)}
	}
	var budget []string
	if c.Budget.Share > 0 {
		budget = append(budget, fmt.Sprintf("at %.0f%% of any provider's quota period", c.Budget.Share*100))
	}
	if !c.Budget.Until.IsZero() {
		budget = append(budget, "at "+c.Budget.Until.Local().Format("15:04"))
	}
	if c.Budget.Tasks > 0 {
		budget = append(budget, fmt.Sprintf("after %d tasks", c.Budget.Tasks))
	}
	words := ""
	if len(budget) > 0 {
		words = "no new turn starts " + strings.Join(budget, ", or ")
	}
	repo, _ := os.Getwd()
	return tui.Config{
		Source: s, LogPath: tui.NewestLog(filepath.Join(dir, "logs")), Theme: theme, Readable: views.Readable(time.Local),
		Screen: views.New(views.Config{Theme: theme, Repo: filepath.Base(repo), Base: c.Repo.Base, Slots: c.Limits.Workers,
			Beat: c.Forge.Interval, Quotas: quotas, Budget: words, Zone: time.Local}),
		Tool: func(ctx context.Context, name string, args map[string]any) (string, error) {
			r, err := mcp.Do(ctx, s, mcp.Caller{Role: "owner"}, name, mcp.Args(args))
			if err == nil {
				err = ensure(ctx, s, dir, build)
			}
			return r.Summary, err
		},
	}, nil
}

// themeFromEnv is the TUI's theme: NO_COLOR draws without colour and
// SADDLE_THEME=light with the light palette.
func themeFromEnv() *tui.Theme {
	if os.Getenv("NO_COLOR") != "" {
		return tui.Plain()
	} else if os.Getenv("SADDLE_THEME") == "light" {
		return tui.NewTheme(tui.Light)
	}
	return tui.NewTheme(tui.Dark)
}
