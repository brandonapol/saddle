package store

import (
	"os"
	"os/exec"
	"testing"
)

// deadPID is the pid of a process that has exited and been reaped.
func deadPID(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	return cmd.Process.Pid
}

// A marker counts only while the process that wrote it lives: one from a
// dead pid, or from a pid that now belongs to another process, is ignored.
func TestAnAttachedMarkerCountsOnlyWhileItsProcessLives(t *testing.T) {
	s := open(t)
	me := Attached{PID: os.Getpid(), Started: ProcessStart(os.Getpid())}
	if me.Started == "" {
		t.Fatal("ProcessStart does not know this process")
	}
	if got := ProcessStart(deadPID(t)); got != "" {
		t.Errorf("ProcessStart of a dead pid = %q, want nothing", got)
	}
	attached := func(task int64) bool {
		t.Helper()
		var inTx bool
		tx(t, s, func(x *Tx) (err error) {
			var a Attached
			if a, inTx, err = x.Attached(task); inTx && a != me {
				t.Errorf("t%d's marker reads %+v, want %+v", task, a, me)
			}
			return err
		})
		snap, err := s.Snapshot(t.Context(), 0)
		if err != nil {
			t.Fatal(err)
		}
		if snap.Attached(task) != inTx {
			t.Errorf("t%d: the snapshot says attached %v, the transaction %v", task, snap.Attached(task), inTx)
		}
		return inTx
	}
	if attached(1) {
		t.Error("a task nobody attached to reads as attached")
	}
	tx(t, s, func(x *Tx) error { return x.SetAttached(1, &me) })
	if !attached(1) || attached(2) {
		t.Error("want t1 attached by this process, and t2 not")
	}
	for name, stale := range map[string]Attached{
		"a dead pid":                    {PID: deadPID(t), Started: me.Started},
		"a pid that was reused":         {PID: os.Getpid(), Started: "Mon Jan  1 00:00:00 2001"},
		"a marker with no start time":   {PID: os.Getpid()},
		"a marker from before it began": {},
	} {
		tx(t, s, func(x *Tx) error { return x.SetAttached(1, &stale) })
		if attached(1) {
			t.Errorf("%s: its marker still counts", name)
		}
	}
	tx(t, s, func(x *Tx) error { return x.SetAttached(1, &me) })
	tx(t, s, func(x *Tx) error { return x.SetAttached(1, nil) })
	if attached(1) {
		t.Error("a cleared marker still counts")
	}
}

func TestLastAttemptIsTheTasksNewest(t *testing.T) {
	s := open(t)
	tx(t, s, func(x *Tx) error {
		task, err := x.CreateTask(Task{Title: "a task"})
		if err != nil {
			return err
		}
		if a, err := x.LastAttempt(task.ID); err != nil || a.ID != 0 {
			t.Errorf("no attempt yet: got %+v, %v", a, err)
		}
		for _, provider := range []string{"claude", "codex"} {
			if _, err := x.StartAttempt(Attempt{Task: task.ID, Provider: provider}); err != nil {
				return err
			}
		}
		other, err := x.CreateTask(Task{Title: "another"})
		if err != nil {
			return err
		}
		if _, err := x.StartAttempt(Attempt{Task: other.ID, Provider: "grok"}); err != nil {
			return err
		}
		a, err := x.LastAttempt(task.ID)
		if a.ID != 2 || a.Provider != "codex" {
			t.Errorf("last attempt = %+v, want the second, on codex", a)
		}
		return err
	})
}
