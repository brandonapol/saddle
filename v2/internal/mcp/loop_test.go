package mcp

import (
	"context"
	"strings"
	"testing"

	"github.com/brandonapol/saddle/v2/internal/core"
)

func TestLoopStartsListsAndStopsALoop(t *testing.T) {
	w := newWorld(t)
	me := w.working("Add a thing")
	w.refused(me, "loop", Args{"prompt": "look", "every": "30m"}, "not a tool the worker has")
	for _, bad := range []struct {
		a    Args
		says string
	}{
		{Args{"prompt": "look"}, "loop needs a prompt, every (30m; a minute or more)"},
		{Args{"every": "30m"}, "loop needs a prompt"},
		{Args{"prompt": "look", "every": "30"}, "missing unit in duration"},
		{Args{"prompt": "look", "every": "59s"}, "a minute or more"},
		{Args{"prompt": "look", "every": "30m", "max": -1}, "max, a count"},
		{Args{"prompt": "look", "every": "30m", "max": "many"}, "invalid syntax"},
		{Args{"prompt": "look", "every": "30m", "until": "green"}, "want merged:<task|#issue>, closed:#issue, main-green, idle or time:<RFC 3339>"},
		{Args{"prompt": "look", "every": "30m", "to": "everyone"}, `"everyone" is not a task`},
		{Args{"prompt": "look", "every": "30m", "to": "t99"}, "task t99: not found"},
		{Args{"stop": "1"}, `"1" is not the id of an active loop`},
	} {
		w.refused(w.orch, "loop", bad.a, bad.says)
	}
	if r := w.do(w.orch, "loop", Args{}); r.Summary != "0 active loops" || len(r.Rows) != 0 {
		t.Errorf("with no loops, loop lists %+v", r)
	}
	// As JSON gives them: max is a number. The first run is due at once.
	r := w.do(w.orch, "loop", Args{"prompt": "look at the PRs", "every": "30m", "until": "merged:#12", "max": float64(20)})
	if r.ID != 1 || r.Summary != "loop 1: every 30m0s to orchestrator, starting now" {
		t.Errorf("loop said %+v", r)
	}
	if r := w.do(w.orch, "loop", Args{"prompt": "are you stuck?", "every": "1m", "to": me.Task}); r.ID != 2 || !strings.Contains(r.Summary, "to "+name(me)) {
		t.Errorf("a loop to a task said %+v", r)
	}
	snap := w.snap()
	want := core.Loop{ID: 1, Prompt: "look at the PRs", Target: core.Orchestrator, Every: 30 * 60 * 1000, Until: "merged:#12", Max: 20, NextAt: snap.Loops[0].NextAt}
	if len(snap.Loops) != 2 || snap.Loops[0] != want || snap.Loops[0].NextAt > snap.At || snap.Loops[1].Target != name(me) || snap.Loops[1].Every != 60_000 {
		t.Fatalf("the loops are %+v; want %+v and one to %s", snap.Loops, want, name(me))
	}
	list := w.do(w.orch, "loop", Args{})
	if list.Summary != "2 active loops" || len(list.Rows) != 2 || list.Rows[0] != `loop 1: every 30m0s to orchestrator, until "merged:#12", max 20, run 0 times: look at the PRs` {
		t.Errorf("loop lists %+v", list)
	}
	// The owner stops one from the command line: the row says who and why, and so does an event.
	if r := w.do(Caller{Role: "owner"}, "loop", Args{"stop": "1"}); r.Summary != "Loop 1 ended: stopped by the owner" {
		t.Errorf("stop said %+v", r)
	}
	snap, err := w.s.Snapshot(context.Background(), snap.Cursor)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Loops) != 1 || snap.Loops[0].ID != 2 {
		t.Errorf("after stop the active loops are %+v; want loop 2 alone", snap.Loops)
	}
	if last := snap.Events[len(snap.Events)-1]; len(snap.Events) != 1 || last.Kind != "loop_ended" || last.Data != "Loop 1 ended: stopped by the owner" {
		t.Errorf("the last event is %+v; want loop_ended, saying why", last)
	}
	w.refused(w.orch, "loop", Args{"stop": float64(1)}, "not the id of an active loop")
}
