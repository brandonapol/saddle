package core

import (
	"math"
	"reflect"
	"testing"
	"time"
)

func TestPricedKeepsAReportedCostAndEstimatesTheRest(t *testing.T) {
	price := Price{In: 2, Out: 10} // dollars per million tokens
	reported := Usage{In: 1_000_000, Out: 1_000_000, Cost: 0.5}
	if got := reported.Priced(price); got != reported {
		t.Errorf("a reported cost: %+v, want it unchanged", got)
	}
	got := Usage{In: 500_000, Out: 100_000}.Priced(price)
	if got.Cost != 2 || !got.Estimate {
		t.Errorf("no reported cost: %+v, want $2 marked an estimate", got)
	}
	if got := (Usage{In: 500}).Priced(Price{}); got.Cost != 0 || got.Estimate {
		t.Errorf("no cost and no price: %+v, want no cost and no estimate", got)
	}
	if got := (Usage{}).Priced(price); got.Estimate {
		t.Errorf("no tokens: %+v, want nothing estimated", got)
	}
}

func TestTotalsPerTaskAndProvider(t *testing.T) {
	rows := []Usage{
		{Minute: 1, Task: 2, Provider: "codex", Model: "a", In: 1_000_000, Out: 100_000},
		{Minute: 1, Task: 1, Provider: "claude", Model: "x", In: 10, Out: 1, Cost: 0.25},
		{Minute: 2, Task: 1, Provider: "claude", Model: "y", In: 20, Out: 2, Cost: 0.5},
		{Minute: 3, Task: 2, Provider: "codex", Model: "a", In: 1_000_000},
		{Minute: 3, Task: 2, Provider: "claude", Model: "x", In: 5, Cost: 1},
	}
	got := Totals(rows, map[string]Price{"codex": {In: 1, Out: 10}})
	want := []Usage{
		{Task: 1, Provider: "claude", In: 30, Out: 3, Cost: 0.75},
		{Task: 2, Provider: "claude", In: 5, Cost: 1},
		{Task: 2, Provider: "codex", In: 2_000_000, Out: 100_000, Cost: 3, Estimate: true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Totals:\n got %+v\nwant %+v", got, want)
	}
	if got := Totals(nil, nil); got == nil || len(got) != 0 {
		t.Errorf("Totals of nothing = %#v, want an empty list", got)
	}
}

func TestWindowSumsTheQuotaPeriodEndingNow(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 30, 0, time.UTC) // the fake clock
	minute := func(ago time.Duration) int64 { return now.Add(-ago).Unix() / 60 }
	rows := []Usage{
		{Minute: minute(6 * time.Hour), Provider: "claude", In: 1000, Cost: 100},             // before the period
		{Minute: minute(5*time.Hour + time.Minute), Provider: "claude", In: 1000, Cost: 100}, // the minute before it
		{Minute: minute(5 * time.Hour), Provider: "claude", In: 1, Out: 1, Cost: 1},          // the minute it starts in
		{Minute: minute(time.Hour), Provider: "claude", In: 10, Out: 2, Cost: 2},
		{Minute: minute(0), Provider: "claude", In: 100, Out: 3, Cost: 3}, // the minute now is in
		{Minute: minute(time.Hour), Provider: "codex", In: 2_000_000, Out: 500_000},
		{Minute: minute(-time.Minute), Provider: "claude", In: 1000, Cost: 100}, // after now
	}
	sum, share := Window(rows, "claude", Quota{Budget: 24}, now)
	if want := (Usage{Provider: "claude", In: 111, Out: 6, Cost: 6}); sum != want || share != 0.25 {
		t.Errorf("claude over the default 5h: %+v share %v, want %+v share 0.25", sum, share, want)
	}
	sum, share = Window(rows, "claude", Quota{Period: 30 * time.Minute}, now)
	if want := (Usage{Provider: "claude", In: 100, Out: 3, Cost: 3}); sum != want || share != 0 {
		t.Errorf("claude over 30m with no budget: %+v share %v, want %+v share 0", sum, share, want)
	}
	// The period moves with the clock: 4h on, the row of its first minute has left it.
	sum, _ = Window(rows, "claude", Quota{}, now.Add(4*time.Hour))
	if want := (Usage{Provider: "claude", In: 1110, Out: 5, Cost: 105}); sum != want {
		t.Errorf("claude 4h later: %+v, want %+v", sum, want)
	}
	// codex reports no cost: priced from config and marked.
	sum, share = Window(rows, "codex", Quota{Period: 2 * time.Hour, Budget: 10, Price: Price{In: 1.5, Out: 4}}, now)
	if sum.In != 2_000_000 || sum.Out != 500_000 || math.Abs(sum.Cost-5) > 1e-9 || !sum.Estimate || math.Abs(share-0.5) > 1e-9 {
		t.Errorf("codex: %+v share %v, want an estimate of $5 and half the budget", sum, share)
	}
}
