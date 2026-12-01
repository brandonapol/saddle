package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"text/tabwriter"
	"time"

	"github.com/brandonapol/saddle/v2/internal/core"
	"github.com/brandonapol/saddle/v2/internal/store"
)

// usage prints tokens and cost per task and provider, read from the usage
// table. A cost priced from config rather than reported is marked with ~.
func usage(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("usage", flag.ContinueOnError)
	fs.SetOutput(stderr)
	state := fs.String("state", store.StateDir, "the state directory")
	since := fs.Duration("since", 24*time.Hour, "how far back to sum")
	asJSON := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 {
		fmt.Fprintln(stderr, "usage: saddle2 usage [--since 24h] [--json]")
		return 2
	}
	s, err := store.Open(*state)
	if err != nil {
		fmt.Fprintln(stderr, "saddle2 usage:", err)
		return 1
	}
	defer s.Close()
	rows, err := s.Usage(context.Background(), time.Now().Add(-*since).UnixMilli())
	if err != nil {
		fmt.Fprintln(stderr, "saddle2 usage:", err)
		return 1
	}
	// The prices are config's [providers.<name>.price], once config is read here (#980).
	totals := core.Totals(rows, nil)
	if *asJSON {
		return printed(json.NewEncoder(stdout).Encode(totals), stderr)
	}
	w := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "TASK\tPROVIDER\tIN\tOUT\tCOST")
	for _, u := range totals {
		mark := ""
		if u.Estimate {
			mark = "~"
		}
		fmt.Fprintf(w, "t%d\t%s\t%d\t%d\t%s$%.2f\n", u.Task, u.Provider, u.In, u.Out, mark, u.Cost)
	}
	return printed(w.Flush(), stderr)
}

func printed(err error, stderr io.Writer) int {
	if err != nil {
		fmt.Fprintln(stderr, "saddle2 usage:", err)
		return 1
	}
	return 0
}
