package store

import (
	"context"
	"fmt"
	"reflect"
	"testing"

	"github.com/brandonapol/saddle/v2/internal/core"
)

func TestLoopsAreReadWithWhatTheirUntilNamesAndWhetherTheirLastMessageWaits(t *testing.T) {
	s := open(t)
	// subjects prints each active loop as "id until=subject", with "!" when
	// an undelivered message from it waits, from the snapshot, which must
	// agree with the transaction's read.
	subjects := func() (out string) {
		t.Helper()
		snap, err := s.Snapshot(context.Background(), 0)
		if err != nil {
			t.Fatal(err)
		}
		tx(t, s, func(x *Tx) error {
			loops, err := x.Loops()
			if !reflect.DeepEqual(loops, snap.Loops) {
				t.Errorf("the snapshot's loops are %+v, the transaction's %+v", snap.Loops, loops)
			}
			return err
		})
		for _, l := range snap.Loops {
			out += fmt.Sprintf("%d %s=%s", l.ID, l.Until, l.Subject)
			if l.Waiting {
				out += "!"
			}
			out += " "
		}
		return out
	}
	var first core.Loop
	tx(t, s, func(x *Tx) error {
		for i := range 12 { // t1 is the orchestrator; t11 is the task a loop waits for
			if _, err := x.CreateTask(Task{Title: fmt.Sprintf("task %d", i+1), Role: map[bool]string{true: core.Orchestrator, false: "worker"}[i == 0]}); err != nil {
				return err
			}
		}
		for i, until := range []string{"", "merged:t11", "merged:#11", "closed:#7", "idle", "main-green", "time:2026-12-01T10:00:00Z"} {
			l := core.Loop{Prompt: "look", Target: core.Orchestrator, Every: 60_000, Until: until, Max: 5, NextAt: 1234}
			id, err := x.PutLoop(l)
			if err != nil || id != int64(i+1) {
				t.Fatalf("PutLoop = %d, %v; want id %d", id, err, i+1)
			}
			if l.ID = id; i == 0 {
				first = l
			}
		}
		return nil
	})
	if got, want := subjects(), "1 = 2 merged:t11=ready 3 merged:#11= 4 closed:#7= 5 idle= 6 main-green= 7 time:2026-12-01T10:00:00Z= "; got != want {
		t.Errorf("new loops:\n got %q\nwant %q", got, want)
	}
	tx(t, s, func(x *Tx) error {
		if loops, _ := x.Loops(); len(loops) != 7 || !reflect.DeepEqual(loops[0], first) {
			t.Errorf("the first loop reads back as %+v; want %+v", loops[0], first)
		}
		// A ticket for issue 11, not the task t11, and one nobody has begun.
		if err := x.PutTicket(Ticket{ForgeID: "11", Title: "Eleven", State: "open"}); err != nil {
			return err
		}
		if _, err := x.CreateTask(Task{Title: "Eleven", Ticket: "11"}); err != nil {
			return err
		}
		// Loop 2's message waits; loop 20's would not be loop 2's.
		for _, sender := range []string{"loop 2", "loop 20", "owner"} {
			if _, err := x.Send(Message{To: 1, Sender: sender, Body: "look"}); err != nil {
				return err
			}
		}
		_, _, err := x.Transition(11, core.Event{Kind: core.PRObserved, Arg: "merged"})
		return err
	})
	if got, want := subjects(), "1 = 2 merged:t11=merged! 3 merged:#11=open 4 closed:#7= 5 idle= 6 main-green= 7 time:2026-12-01T10:00:00Z= "; got != want {
		t.Errorf("a merged task, a ticket with a task and a waiting message:\n got %q\nwant %q", got, want)
	}
	tx(t, s, func(x *Tx) error {
		if err := x.PutTicket(Ticket{ForgeID: "7", Title: "Seven", State: "open"}); err != nil {
			return err
		}
		if err := x.PutTicket(Ticket{ForgeID: "11", Title: "Eleven", State: "done"}); err != nil {
			return err
		}
		first.Runs, first.NextAt, first.Ended = 3, 99_000, "stopped by the owner"
		if id, err := x.PutLoop(first); err != nil || id != first.ID {
			t.Errorf("PutLoop of loop 1 = %d, %v", id, err)
		}
		return x.Deliver(1, 1<<40, 0)
	})
	// Ticket 7 is open with no task: for idle, that is work nobody has begun.
	if got, want := subjects(), "2 merged:t11=merged 3 merged:#11=done 4 closed:#7=open 5 idle=open 6 main-green= 7 time:2026-12-01T10:00:00Z= "; got != want {
		t.Errorf("an ended loop, a done ticket and a delivered message:\n got %q\nwant %q", got, want)
	}
	var runs, next int64
	var ended, prompt string
	if err := s.r.QueryRow("SELECT runs, next_at, ended, prompt FROM loops WHERE id = 1").Scan(&runs, &next, &ended, &prompt); err != nil ||
		runs != 3 || next != 99_000 || ended != "stopped by the owner" || prompt != "look" {
		t.Errorf("loop 1's row is runs %d, next_at %d, ended %q, prompt %q (%v)", runs, next, ended, prompt, err)
	}
}
