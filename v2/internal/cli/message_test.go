package cli

import (
	"context"
	"strings"
	"testing"

	"github.com/brandonapol/saddle/v2/internal/core"
	"github.com/brandonapol/saddle/v2/internal/store"
)

func TestMessageAndAnswerWriteTheOwnersRows(t *testing.T) {
	if _, stood := commands["message"]; !stood || commands["answer"].Run == nil {
		t.Fatal("message and answer are not registered: the placeholders are standing in")
	}
	dir := t.TempDir()
	s := open(t, dir)
	err := s.Tx(context.Background(), func(x *store.Tx) (err error) {
		task, _ := x.CreateTask(store.Task{Title: "Add a thing"})
		for _, k := range []core.Kind{core.SlotGranted, core.Asked} {
			if _, _, err = x.Transition(task.ID, core.Event{Kind: k}); err != nil {
				return err
			}
		}
		_, err = x.Ask(task.ID, "Which API?", nil)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if out := ok(t, "answer", "1", "the", "second", "--state", dir); !strings.Contains(out, "question 1 is answered") {
		t.Errorf("answer said %q", out)
	}
	if out := ok(t, "message", "--interrupt", "t1", "stop", "now", "--state", dir); !strings.Contains(out, "stopped to deliver it") {
		t.Errorf("message --interrupt said %q", out)
	}
	if out := ok(t, "message", "--state", dir, "t1", "and carry on"); !strings.Contains(out, "delivered when the current turn ends") {
		t.Errorf("message said %q", out)
	}
	if got := task(t, s, 1); got.State != "working" || got.Reason != "message" {
		t.Errorf("the asker is %s: %s; want it back at work on the answer", got.State, got.Reason)
	}
	err = s.Tx(context.Background(), func(x *store.Tx) error {
		msgs, err := x.Pending(1)
		var got []string
		for _, m := range msgs {
			got = append(got, m.Sender+"/"+m.Kind+": "+m.Body)
		}
		want := "owner/answer: You asked: Which API?\nThe answer: the second; owner/interrupt: stop now; owner/message: and carry on"
		if strings.Join(got, "; ") != want {
			t.Errorf("the inbox is\n%q\nwant\n%q", strings.Join(got, "; "), want)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		args string
		code int
		says string
	}{
		{"message t1", 2, "usage: saddle2 message [--interrupt] <task> <body...>"},
		{"answer 1", 2, "usage: saddle2 answer <question> <answer...>"},
		{"answer --interrupt 1 x", 2, "usage: saddle2 answer"},
		{"message t9 hello", 1, "task t9: not found"},
		{"answer 7 yes", 1, "not the id of an open question"},
	} {
		if errs := fails(t, c.code, append(strings.Fields(c.args), "--state", dir)...); !strings.Contains(errs, c.says) {
			t.Errorf("saddle2 %s said %q; want %q", c.args, errs, c.says)
		}
	}
}
