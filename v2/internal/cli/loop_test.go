package cli

import (
	"context"
	"strings"
	"testing"

	"github.com/brandonapol/saddle/v2/internal/store"
)

func TestLoopAddListAndStop(t *testing.T) {
	if _, stood := commands["loop"]; !stood {
		t.Fatal("loop is not registered: the placeholder is standing in")
	}
	dir := t.TempDir()
	s := open(t, dir)
	if err := s.Tx(context.Background(), func(x *store.Tx) error {
		_, err := x.CreateTask(store.Task{Title: "Add a thing"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if out := ok(t, "loop", "list", "--state", dir); out != "0 active loops\n" {
		t.Errorf("with no loops, loop list printed %q", out)
	}
	ensured = 0
	out := ok(t, "loop", "add", "look at the open PRs", "--every", "30m", "--until", "merged:#12", "--max", "20", "--state", dir)
	if out != "loop 1: every 30m0s to orchestrator, starting now\n" || ensured != 1 {
		t.Errorf("loop add printed %q and asked for an engine %d times; want once", out, ensured)
	}
	// Flags may come first, and a prompt may be several words.
	if out := ok(t, "loop", "--state", dir, "--to", "t1", "--every", "1h", "add", "are", "you", "stuck?"); out != "loop 2: every 1h0m0s to t1, starting now\n" {
		t.Errorf("loop add --to printed %q", out)
	}
	want := `2 active loops
loop 1: every 30m0s to orchestrator, until "merged:#12", max 20, run 0 times: look at the open PRs
loop 2: every 1h0m0s to t1, until "", max 0, run 0 times: are you stuck?
`
	if out := ok(t, "loop", "list", "--state", dir); out != want {
		t.Errorf("loop list printed\n%q\nwant\n%q", out, want)
	}
	// status lists each active loop in one line.
	if out := ok(t, "status", "--state", dir); !strings.Contains(out, "\n"+strings.SplitN(want, "\n", 2)[1]) {
		t.Errorf("status does not list the loops:\n%s", out)
	}
	if out := ok(t, "loop", "stop", "1", "--state", dir); out != "Loop 1 ended: stopped by the owner\n" {
		t.Errorf("loop stop printed %q", out)
	}
	if out := ok(t, "status", "--state", dir); strings.Contains(out, "loop 1:") || !strings.Contains(out, "loop 2: every 1h0m0s to t1") {
		t.Errorf("after stop, status lists the loops as:\n%s", out)
	}
	for _, c := range []struct {
		args string
		code int
		says string
	}{
		{"loop", 2, "usage: saddle2 loop add"},
		{"loop add", 2, "loop takes add with a prompt, list, or stop with a loop's id"},
		{"loop stop", 2, "usage: saddle2 loop add"},
		{"loop list all", 2, "usage: saddle2 loop add"},
		{"loop pause 1", 2, "loop takes add"},
		{"loop add look", 1, "every (30m; a minute or more)"},
		{"loop add look --every 30m --until green", 1, "want merged:<task|#issue>, closed:#issue, main-green, idle or time:<RFC 3339>"},
		{"loop add look --every 30m --to t9", 1, "task t9: not found"},
		{"loop stop 1", 1, "not the id of an active loop"},
	} {
		if errs := fails(t, c.code, append(strings.Fields(c.args), "--state", dir)...); !strings.Contains(errs, c.says) {
			t.Errorf("saddle2 %s said %q; want %q", c.args, errs, c.says)
		}
	}
}
