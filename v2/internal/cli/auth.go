package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/charmbracelet/x/term"

	"github.com/brandonapol/saddle/v2/internal/triage"
)

func init() {
	register(Command{Name: "auth", Args: "jev [--status | --clear]", Help: "store Jev's key for triage in your own config directory; it is read from stdin and never printed",
		Example: "saddle2 auth jev < key.txt", Run: auth})
}

// auth is `saddle2 auth jev`: it stores the key it reads, says whether one
// is set (--status) or removes the stored one (--clear). It needs no repo,
// and nothing it prints holds the key.
func auth(e *Env) error {
	status := e.Flags.Bool("status", false, "say whether a key is set and where it comes from")
	clear := e.Flags.Bool("clear", false, "remove the stored key")
	if args, err := e.Parse(1, 1); err != nil {
		return err
	} else if args[0] != "jev" {
		return e.usagef("saddle keeps no key for %q: jev is the only one", args[0])
	}
	if *clear {
		if err := triage.Clear(); err != nil {
			return err
		}
	} else if !*status {
		key, err := []byte(nil), error(nil)
		if f, ok := e.Stdin.(*os.File); ok && term.IsTerminal(f.Fd()) {
			fmt.Fprint(e.Stderr, "Jev's key (it is not shown): ")
			key, err = term.ReadPassword(f.Fd())
			fmt.Fprintln(e.Stderr)
		} else {
			key, err = io.ReadAll(io.LimitReader(e.Stdin, 4096))
		}
		if err != nil {
			return err
		} else if strings.TrimSpace(string(key)) == "" {
			return errors.New("no key was given: type it at the prompt, or pipe it in")
		} else if err := triage.Save(strings.TrimSpace(string(key))); err != nil {
			return err
		}
	}
	_, source := triage.Key()
	_, err := fmt.Fprintln(e.Stdout, map[string]string{
		"":     "Jev is off: no key is set. `saddle2 auth jev` stores one.",
		"env":  "Jev is on: its key is in the environment (JEV_TOKEN or TYPESAFE_API_KEY), which comes before the one `saddle2 auth jev` stores.",
		"file": "Jev is on: its key is in " + triage.Path() + ".",
	}[source])
	return err
}
