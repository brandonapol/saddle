package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestVersionPrintsTheBuildID(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{"version"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
	got := strings.TrimSpace(out.String())
	if !strings.HasPrefix(got, "saddle2 ") || len(got) <= len("saddle2 ") {
		t.Fatalf("version output %q has no build id", got)
	}
}

func TestUnknownCommandSaysWhatToRun(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{"nope"}, &out, &errb); code != 2 {
		t.Fatalf("exit %d, want 2", code)
	}
	if !strings.Contains(errb.String(), "usage: saddle2 version") {
		t.Fatalf("stderr %q does not say what to run", errb.String())
	}
}

func TestTurnNeedsAnAttempt(t *testing.T) {
	for _, args := range [][]string{{"turn"}, {"turn", "t14"}, {"turn", "-no-such-flag", "1"}} {
		var out, errb bytes.Buffer
		if code := run(args, &out, &errb); code != 2 || errb.Len() == 0 {
			t.Errorf("%q: exit %d, stderr %q; want 2 and the usage", args, code, errb.String())
		}
	}
}

func TestStatesPrintsTheTransitionTable(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{"states"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
	for _, want := range []string{"| State | Meaning | Reasons |", "| `pr_open` |", "| From | Event | To | Also |"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("states output lacks %q", want)
		}
	}
}
