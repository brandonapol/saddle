package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/term"

	"github.com/brandonapol/saddle/internal/config"
	"github.com/brandonapol/saddle/internal/store"
	"github.com/brandonapol/saddle/internal/tui/configedit"
)

func init() {
	help := "edit config.toml in a screen that lists every key; or print a key, or set it, keeping the file's comments"
	register(Command{Name: "config", Args: "[<key> [<value>]]", Help: help, Example: "saddle config orchestrator.provider codex", Run: configure})
}

// configure is `saddle config`. With no key it opens the editor on a
// terminal, and prints every key elsewhere. The engine reads a saved file
// at its next tick.
func configure(e *Env) error {
	unset := e.Flags.Bool("unset", false, "unset the key: its default holds again")
	args, err := e.Parse(0, 2)
	if err != nil {
		return err
	}
	dir, err := e.State()
	if err != nil {
		return err
	}
	text, err := os.ReadFile(filepath.Join(dir, "config.toml"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	old := string(text)
	save := func(old, text string) error { return store.WriteConfig(dir, old, text) }
	fields := config.Fields(old)
	switch {
	case *unset && len(args) != 1:
		return e.usagef("--unset takes one key")
	case *unset:
		next, err := config.Unset(old, args[0])
		if err != nil {
			return err
		}
		return save(old, next)
	case len(args) == 2:
		next, err := config.Set(old, args[0], args[1])
		if err != nil {
			return err
		}
		return save(old, next)
	case len(args) == 1:
		i := slices.IndexFunc(fields, func(f config.Field) bool { return f.Key == args[0] })
		if i < 0 {
			return fmt.Errorf("there is no key %s: `saddle config` lists them", args[0])
		}
		fmt.Fprintln(e.Stdout, fields[i].Input())
		return nil
	}
	if f, ok := e.Stdout.(*os.File); !ok || !term.IsTerminal(f.Fd()) {
		for _, f := range fields {
			switch {
			case f.Value != "":
				fmt.Fprintf(e.Stdout, "%s = %s\n", f.Key, f.Value)
			case f.Default != "":
				fmt.Fprintf(e.Stdout, "%s = %s (default)\n", f.Key, f.Default)
			default:
				fmt.Fprintf(e.Stdout, "%s (unset)\n", f.Key)
			}
		}
		return nil
	}
	_, err = tea.NewProgram(configedit.New(old, save, themeFromEnv()), tea.WithContext(context.Background())).Run()
	return err
}
