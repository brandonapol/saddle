package store

import "testing"

func TestFinishIsKeptPerTaskAndReplaced(t *testing.T) {
	s := open(t)
	tx(t, s, func(x *Tx) error {
		task, err := x.CreateTask(Task{Title: "a change", Difficulty: "hard"})
		if err != nil {
			return err
		}
		if got, _ := x.Task(task.ID); got.Difficulty != "hard" {
			t.Errorf("difficulty = %q, want hard", got.Difficulty)
		}
		if _, ok, err := x.Finish(task.ID); ok || err != nil {
			t.Errorf("a task that never finished has a finish (%v, %v)", ok, err)
		}
		for _, f := range []Finish{
			{Task: task.ID, Status: "blocked", Summary: "stuck"},
			{Task: task.ID, Status: "done", Summary: "did it", PRTitle: "A change", PRBody: "What changed."},
		} {
			if err := x.PutFinish(f); err != nil {
				return err
			}
			if got, ok, err := x.Finish(task.ID); !ok || err != nil || got != f {
				t.Errorf("finish = %+v (%v, %v), want %+v", got, ok, err, f)
			}
		}
		return nil
	})
}

func TestADatabaseFromBeforeFinishMigrates(t *testing.T) {
	old := migrations
	defer func() { migrations = old }()
	migrations = old[:len(old)-1]
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.w.Exec("INSERT INTO tasks(title, state, since, created) VALUES('before', 'ready', 1, 1)"); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()

	migrations = old
	if s, err = Open(dir); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	tx(t, s, func(x *Tx) error {
		task, err := x.Task(1)
		if err != nil || task.Title != "before" || task.Difficulty != "" {
			t.Errorf("the old task = %+v (%v), want it kept with no difficulty", task, err)
		}
		return x.PutFinish(Finish{Task: 1, Status: "done"})
	})
}
