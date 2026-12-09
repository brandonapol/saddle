package core

import (
	"fmt"
	"strings"
	"testing"
)

// mail gives an observed task undelivered messages.
func mail(t ObservedTask, interrupt bool) ObservedTask {
	t.Pending, t.Interrupt = 9, interrupt
	return t
}

func TestPlanForTheInbox(t *testing.T) {
	alive := []ObservedAttempt{{ID: 7, Task: 1, Alive: true, Started: true}}
	for _, c := range []struct {
		name string
		o    Observation
		want string
	}{
		{"a blocked task and a published one go back to work on their messages",
			Observation{Tasks: []ObservedTask{mail(task(1, "blocked:question", true), false), mail(task(2, "pr_open:checks", true), false),
				task(3, "blocked:gave_up", true)}}, "deliver:t1 deliver:t2"},
		{"a ready worker gets its messages with its first turn: they start nothing",
			Observation{Slots: 0, Tasks: []ObservedTask{mail(task(1, "ready:slot", false), true)}}, ""},
		{"a message wakes the orchestrator",
			Observation{Tasks: []ObservedTask{mail(orchestrator(1, "ready:wake"), false)}}, "start_turn:t1"},
		{"a held orchestrator is not woken: its owner's own session waits on the inbox",
			Observation{Tasks: []ObservedTask{held(mail(orchestrator(1, "ready:held"), false))}}, ""},
		{"a message for a running turn waits for the turn to end",
			Observation{Tasks: []ObservedTask{mail(task(1, "working:new", true), false)}, Attempts: alive}, ""},
		{"an interrupt stops the running turn",
			Observation{Tasks: []ObservedTask{mail(task(1, "working:new", true), true)}, Attempts: alive}, "interrupt:t1(a7)"},
		{"an interrupt for a turn that is not running is a message like any other",
			Observation{Tasks: []ObservedTask{mail(task(1, "working:message", true), true)}}, "start_turn:t1"},
		{"a dead attempt is closed before anything is delivered",
			Observation{Tasks: []ObservedTask{mail(task(1, "blocked:question", true), true)},
				Attempts: []ObservedAttempt{{ID: 7, Task: 1, Started: true}}}, "close_dead_attempt:t1(a7)"},
	} {
		if got := brief(Plan(c.o)); got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
	}
}

// Escalation is a time on the question's row. Plan reads the clock it is
// given, so the fake clock here is Observation.Now.
func TestAQuestionIsTheOwnersOnceTheOrchestratorHasNotAnsweredInTime(t *testing.T) {
	const after = 10 * 60 * 1000
	o := Observation{EscalateAfter: after, Notify: true, Notified: map[string]bool{},
		Tasks:     []ObservedTask{orchestrator(1, "ready:held"), task(2, "blocked:question", true)},
		Questions: []ObservedQuestion{{ID: 5, Task: 2, Asked: 1000, Body: "Which API?"}}}
	if at := (ObservedQuestion{Asked: 1000}).OwnersAt("worker", after); at != 1000+after {
		t.Errorf("a worker's question is the owner's at %d; want escalate_after later", at)
	}
	if at := (ObservedQuestion{Asked: 1000}).OwnersAt(Orchestrator, after); at != 1000 {
		t.Errorf("the orchestrator's question is the owner's at %d; want at once", at)
	}
	notify := func(o Observation) (Action, bool) {
		for _, a := range Plan(o) {
			if a.Do == DoNotifyOwner {
				return a, true
			}
		}
		return Action{}, false
	}
	o.Now = 1000 + after - 1
	if a, ok := notify(o); !ok || a.After != 1000+after {
		t.Errorf("1ms early: %+v, %v; want the action planned for the time the question is the owner's", a, ok)
	}
	if due, _ := Unsent(o); len(due) != 0 {
		t.Errorf("1ms early %v is due", due)
	}
	o.Now = 1000 + after
	a, ok := notify(o)
	if due, _ := Unsent(o); !ok || a.After != 0 || len(due) != 1 || due[0].Key != "question:5" || due[0].Text != "Question 5 from t2: Which API?" {
		t.Errorf("on time: %+v, %v, due %+v; want the question due now", a, ok, due)
	}
	// Sent: it is not planned again. Nothing was set on the question: it
	// is the stored time and the clock that say whose it is.
	o.Notified["question:5"] = true
	if a, ok := notify(o); ok {
		t.Errorf("a notice already sent is planned again: %+v", a)
	}
	// The orchestrator's own question, and a task blocked on no question,
	// are the owner's at once.
	o.Questions = append(o.Questions, ObservedQuestion{ID: 6, Task: 1, Asked: o.Now, Body: "Merge it?"})
	o.Tasks = append(o.Tasks, task(3, "blocked:gave_up", true))
	due, _ := Unsent(o)
	if got := fmt.Sprint(due); got != `[{blocked:t3:300 t3 "task 3" is blocked: gave_up 300} {question:6 Question 6 from t1: Merge it? `+fmt.Sprint(o.Now)+`}]` {
		t.Errorf("due = %s", got)
	}
	o.Notify = false
	if a, ok := notify(o); ok {
		t.Errorf("with no way to tell the owner, %+v is planned", a)
	}
}

// A run of failures that has lasted the alert time is one notice, keyed by
// when the run began; a new run is a new notice.
func TestAFailingActionIsNoticedOncePerRun(t *testing.T) {
	r := ObservedRetry{Key: "start_turn:t3", Attempts: 4, Since: 100 * minute, LastError: "boom"}
	o := Observation{Now: 105 * minute, AlertAfter: 10 * minute, Retries: []ObservedRetry{r}}
	if due, next := Unsent(o); len(due) != 0 || next != 110*minute {
		t.Errorf("after 5 minutes: due %v, next %d; want none, due at 110m", due, next)
	}
	o.Now = 111 * minute
	due, _ := Unsent(o)
	if len(due) != 1 || due[0].Key != "failing:start_turn:t3:6000000" || !strings.Contains(due[0].Text, "start_turn:t3, 4 tries") || !strings.Contains(due[0].Text, "boom") {
		t.Fatalf("after 11 minutes: due %+v", due)
	}
	o.Notified = map[string]bool{due[0].Key: true}
	if due, _ := Unsent(o); len(due) != 0 {
		t.Errorf("sent already: due %+v", due)
	}
	o.Retries[0].Since = 120 * minute
	o.Now = 135 * minute
	if due, _ := Unsent(o); len(due) != 1 {
		t.Errorf("a new run: due %+v; want one", due)
	}
}
