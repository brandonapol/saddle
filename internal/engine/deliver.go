package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os/exec"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/brandonapol/saddle/internal/core"
	"github.com/brandonapol/saddle/internal/store"
	"github.com/brandonapol/saddle/internal/turn"
)

// notified is the setting that holds the keys of the notices already sent,
// separated by spaces. It keeps only those that could still be sent again.
const notified = "notified"

// observeInbox adds what the inbox's actions are planned from.
func (e *Engine) observeInbox(o *core.Observation, snap store.Snapshot) {
	for _, p := range snap.Pending {
		if i := slices.IndexFunc(o.Tasks, func(t core.ObservedTask) bool { return t.ID == p.Task }); i >= 0 {
			o.Tasks[i].Pending, o.Tasks[i].Interrupt, o.Tasks[i].Others = p.Last, p.Interrupt, p.Others
		}
	}
	for _, q := range snap.Questions {
		o.Questions = append(o.Questions, core.ObservedQuestion{ID: q.ID, Task: q.Task, Asked: q.Asked, Body: q.Body, Triage: q.Triage})
	}
	n := e.cfg().Notify
	o.EscalateAfter, o.Notify = e.cfg().Questions.EscalateAfter.Milliseconds(), n.Desktop || n.Webhook != ""
	o.Connected, _ = strconv.ParseInt(snap.Settings[store.Connected].Value, 10, 64)
	o.Notified, o.Triage = map[string]bool{}, e.hasKey()
	for _, key := range strings.Fields(snap.Settings[notified].Value) {
		o.Notified[key] = true
	}
}

// brief is what startTurn adds to a new attempt's messages, in the
// transaction that records the attempt, so each is said once: the messages
// of an attempt whose CLI never started, which nothing read, and a note to
// an agent whose last turn ended without finish or ask. A provider taking
// the task over was told that instead: the turn was not its own.
func brief(x *store.Tx, t store.Task, same bool) error {
	if err := x.Requeue(t.ID); err != nil || t.Reason != "unfinished" || !same {
		return err
	}
	_, err := x.Send(store.Message{To: t.ID, Sender: "saddle", Kind: "unfinished", Body: core.Unfinished,
		Dedup: fmt.Sprintf("unfinished:%d", t.Since)})
	return err
}

// deliver sends a blocked or published task back to work on its undelivered
// messages: StartTurn then gives them to its next turn. The transition is
// legal once, and a task that moved on since the plan is left alone.
func (e *Engine) deliver(ctx context.Context, a core.Action) error {
	return e.s.Tx(ctx, func(x *store.Tx) error {
		t, err := x.Task(a.Task)
		if err != nil || (t.State != string(core.Blocked) && t.State != string(core.PROpen)) {
			return err
		}
		if pending, err := x.Pending(a.Task); err != nil || len(pending) == 0 {
			return err
		}
		_, _, err = x.Transition(a.Task, core.Event{Kind: core.Message})
		return err
	})
}

// interrupt stops a task's running turn: SIGTERM to its wrapper, which ends
// the attempt as interrupted, and the next turn resumes the session with
// the message. The interrupt messages then become ordinary ones, which is
// what stops the action being planned again; a crash between the two sends
// the signal twice, and the wrapper stops once.
func (e *Engine) interrupt(ctx context.Context, a core.Action) error {
	var att store.Attempt
	err := e.s.Tx(ctx, func(x *store.Tx) (err error) {
		att, err = x.Attempt(a.Attempt)
		return err
	})
	if err != nil {
		return err
	}
	e.logMu.Lock()
	alive, _ := probe(turn.LogPath(e.o.StateDir, a.Task, a.Attempt))
	if alive && att.Ended == 0 && att.PID == 0 {
		err = fmt.Errorf("the turn of attempt %d has not started its CLI yet", a.Attempt)
	} else if alive && att.Ended == 0 { // the lock says this pid is still the wrapper
		err = syscall.Kill(att.PID, syscall.SIGTERM)
	}
	e.logMu.Unlock()
	if err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	e.step("turn interrupted")
	return e.s.Tx(ctx, func(x *store.Tx) error { return x.Interrupted(a.Task) })
}

// notifyOwner sends each notice that is due and records it in the notified
// setting, so it is sent once. One that fails stays unsent and the action
// is retried; a crash between a send and the write sends that one again.
func (e *Engine) notifyOwner(ctx context.Context, _ core.Action) error {
	snap, err := e.s.Snapshot(ctx, 0)
	if err != nil {
		return err
	}
	o, err := e.observed(ctx, snap, e.o.Clock.Now()) // with the modes: a budget that is reached is a notice
	if err != nil {
		return err
	}
	var keep []string // sent, and still something Notices returns
	for _, n := range core.Notices(o) {
		if o.Notified[n.Key] {
			keep = append(keep, n.Key)
		}
	}
	due, _ := core.Unsent(o)
	for _, n := range due {
		if err = e.send(ctx, n.Text); err != nil {
			break
		}
		keep = append(keep, n.Key)
	}
	e.step("owner notified")
	return errors.Join(err, e.s.Tx(ctx, func(x *store.Tx) error { return x.Set(notified, strings.Join(keep, " "), "engine") }))
}

// send tells the owner one thing, each way [notify] names.
func (e *Engine) send(ctx context.Context, text string) error {
	var errs []error
	if n := e.cfg().Notify; n.Desktop {
		errs = append(errs, e.o.desktop(ctx, text))
	}
	if url := e.cfg().Notify.Webhook; url != "" {
		body, _ := json.Marshal(map[string]string{"text": text})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
		if err == nil {
			req.Header.Set("Content-Type", "application/json")
			var resp *http.Response
			if resp, err = http.DefaultClient.Do(req); err == nil {
				if _ = resp.Body.Close(); resp.StatusCode >= 300 {
					err = fmt.Errorf("the [notify] webhook answered %s", resp.Status)
				}
			}
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// desktop shows a desktop notification: notify-send, or osascript on macOS.
func desktop(ctx context.Context, text string) error {
	cmd := exec.CommandContext(ctx, "notify-send", "saddle", text)
	if runtime.GOOS == "darwin" {
		cmd = exec.CommandContext(ctx, "osascript", "-e", "display notification "+strconv.Quote(text)+` with title "saddle"`)
	}
	return cmd.Run()
}
