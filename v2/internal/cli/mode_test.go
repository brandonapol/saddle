package cli

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/brandonapol/saddle/v2/internal/config"
	"github.com/brandonapol/saddle/v2/internal/core"
	"github.com/brandonapol/saddle/v2/internal/store"
)

// mode writes the setting as the owner, for a mode and for a budget, and
// refuses a value the setting cannot take.
func TestModeSetsAModeOrABudgetAsTheOwner(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir)
	for _, args := range [][]string{{"autopilot", "on"}, {"budget.tasks", "20"}, {"budget.until", "2027-01-01T18:00:00Z"}, {"budget.share", "0.8"}, {"budget.share", "off"}} {
		if out := ok(t, "mode", args[0], args[1], "--state", dir); out != args[0]+" is "+args[1]+"\n" {
			t.Errorf("mode %v printed %q", args, out)
		}
	}
	snap, err := s.Snapshot(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{"autopilot": "on", core.BudgetTasks: "20", core.BudgetUntil: "2027-01-01T18:00:00Z", core.BudgetShare: "off"} {
		if got := snap.Settings[key]; got.Value != want || got.UpdatedBy != "owner" {
			t.Errorf("%s = %+v; want %s, set by the owner", key, got, want)
		}
	}
	events := 0
	for _, e := range snap.Events {
		if e.Kind == "setting" && strings.HasSuffix(e.Data, " by owner") {
			events++
		}
	}
	if events != 4 { // the snapshot's cursor starts after the first
		t.Errorf("%d setting events after the first name the owner; want one for each change", events)
	}
	for _, args := range [][]string{{"autopilot", "maybe"}, {"budget.tasks", "many"}, {"budget.until", "friday"}, {"budget.share", "3"}, {"turbo", "on"}} {
		if msg := fails(t, 1, "mode", args[0], args[1], "--state", dir); !strings.Contains(msg, "off") {
			t.Errorf("mode %v: stderr %q does not say what it takes", args, msg)
		}
	}
	if msg := fails(t, 2, "mode", "pause", "--state", dir); !strings.Contains(msg, "usage: saddle2 mode <name> on|off|<value>") {
		t.Errorf("mode with no value: stderr %q", msg)
	}
}

// status says of each mode its value, who set it and when, and what it is
// waiting for, from the snapshot and [budget] alone.
func TestStatusSaysWhatEachModeIsWaitingFor(t *testing.T) {
	s := open(t, t.TempDir())
	now := time.Now()
	s.Now = func() time.Time { return now.Add(-2 * time.Minute) }
	err := s.Tx(context.Background(), func(x *store.Tx) error {
		for key, value := range map[string]string{"autopilot": "on", "infinite": "on", core.BudgetTasks: "20", core.BudgetShare: "off"} {
			if err := x.Set(key, value, "owner"); err != nil {
				return err
			}
		}
		for key, value := range map[string]string{core.AutopilotDecision: "20 waiting: budget.tasks is reached, 20 tasks made"} {
			if err := x.Set(key, value, "engine"); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	budget := config.Budget{Until: time.Date(2027, 1, 1, 18, 0, 0, 0, time.UTC), Share: 0.5}
	print := func() string {
		snap, err := s.Snapshot(context.Background(), 0)
		if err != nil {
			t.Fatal(err)
		}
		snap.At = now.UnixMilli()
		var text bytes.Buffer
		if err := printStatus(&text, snap, budget); err != nil {
			t.Fatal(err)
		}
		return text.String()
	}
	text := print()
	t.Log("\n" + text)
	for _, want := range []string{
		"MODE          VALUE                 SET BY           WAITING FOR",
		"automerge     on                    default",
		"autopilot     on                    owner, 2m0s ago  20 waiting: budget.tasks is reached, 20 tasks made",
		"infinite      on                    owner, 2m0s ago  an orchestrator task: there is none to wake, so it does nothing (`saddle2 connect` makes one)",
		"pause         off                   default",
		"budget.until  2027-01-01T18:00:00Z  default",
		"budget.tasks  20                    owner, 2m0s ago  reached (tasks made since it was set, or autopilot turned on): raise it or set it off to resume",
		"budget.share  off                   owner, 2m0s ago", // the setting wins over [budget] share
	} {
		if !strings.Contains(text, want) {
			t.Errorf("status lacks %q", want)
		}
	}
	// With an orchestrator that was woken, infinite says when and how often.
	if err := s.Tx(context.Background(), func(x *store.Tx) error {
		if _, err := x.CreateTask(store.Task{Title: "orchestrator", Role: core.Orchestrator}); err != nil {
			return err
		}
		if err := x.Set(core.BudgetShare, "0.5", "owner"); err != nil {
			return err
		}
		if err := x.Set(core.BudgetUntil, "2020-01-01T00:00:00Z", "owner"); err != nil {
			return err
		}
		if err := x.Set("notified", "question:3 budget:share:0.5:claude,codex blocked:t1:5", "engine"); err != nil {
			return err
		}
		return x.Set(core.InfiniteWoke, fmt.Sprint(x.Now(), 2), "engine")
	}); err != nil {
		t.Fatal(err)
	}
	text = print()
	for _, want := range []string{
		"autopilot to run dry; it last woke the orchestrator 2m0s ago, after 2 wakes that filed nothing",
		"reached on claude,codex: raise it or set it off to resume",
		"budget.until  2020-01-01T00:00:00Z  owner, 2m0s ago  reached: raise it or set it off to resume",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("status lacks %q:\n%s", want, text)
		}
	}
}
