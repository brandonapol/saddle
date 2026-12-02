package store

import (
	"context"
	"testing"
	"time"
)

// Each call to Jev is one row, a failed one too, and what it advised is on
// the question's row, which a snapshot reads. Prune drops old calls.
func TestEachTriageCallIsARowAndItsAdviceIsOnTheQuestion(t *testing.T) {
	s := open(t)
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	s.Now = func() time.Time { return now }
	var task, first, second int64
	tx(t, s, func(x *Tx) error {
		k, err := x.CreateTask(Task{Title: "a"})
		if task = k.ID; err != nil {
			return err
		}
		if first, err = x.Ask(task, "Drop the table?", nil); err != nil {
			return err
		}
		second, err = x.Ask(task, "Which API?", nil)
		return err
	})
	if snap, _ := s.Snapshot(context.Background(), 0); len(snap.Questions) != 2 || snap.Questions[0].Triage != "" {
		t.Fatalf("before any call the open questions are %+v", snap.Questions)
	}
	sure := TriageCall{Purpose: "question", Task: task, Verdict: "owner", Confidence: 0.9, Route: "owner", LatencyMS: 160, TokensIn: 444}
	failed := TriageCall{Purpose: "question", Task: task, Route: "orchestrator", LatencyMS: 8000, Error: "jev answered 500"}
	tx(t, s, func(x *Tx) error { return x.Triaged(first, sure) })
	now = now.Add(time.Hour)
	tx(t, s, func(x *Tx) error { return x.Triaged(second, failed) })
	snap, _ := s.Snapshot(context.Background(), 0)
	if q := snap.Questions; q[0].Triage != "owner" || q[1].Triage != "orchestrator" {
		t.Errorf("the open questions are %+v", q)
	}
	sure.At, failed.At = now.Add(-time.Hour).UnixMilli(), now.UnixMilli()
	calls, err := s.TriageCalls(context.Background(), 0)
	if err != nil || len(calls) != 2 || calls[0] != sure || calls[1] != failed {
		t.Errorf("the calls are %+v, %v; want %+v and %+v", calls, err, sure, failed)
	}
	if calls, _ = s.TriageCalls(context.Background(), failed.At); len(calls) != 1 || calls[0] != failed {
		t.Errorf("the calls of the last hour are %+v", calls)
	}
	now = now.Add(30*24*time.Hour - time.Minute) // the first is 30 days old, the second is not
	if _, err := s.Prune(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls, _ = s.TriageCalls(context.Background(), 0); len(calls) != 1 || calls[0] != failed {
		t.Errorf("after Prune the calls are %+v, want the newer one", calls)
	}
}
