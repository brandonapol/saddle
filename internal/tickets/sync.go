package tickets

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/brandonapol/saddle/internal/core"
	"github.com/brandonapol/saddle/internal/forge"
	"github.com/brandonapol/saddle/internal/store"
)

// A ticket's state.
const (
	Open       = "open"        // approved; Title and Body are safe to put in a prompt
	Unapproved = "unapproved"  // carries the label, but the approval check failed; Reason says why
	NeedsHuman = "needs-human" // its tasks ended closed too often; also the label saddle adds
	Done       = "done"        // its task merged, or its issue closed
)

// Respawns is how often a ticket whose task ended closed is offered again.
const Respawns = 2

// Why a ticket is unapproved, or why an open one keeps its older text.
const (
	noRecord    = "nothing records who added the label"
	noWrite     = "labelled by someone without write access"
	editNoWrite = "body edited by someone without write access; someone with write access must edit it to approve the text"
	staleBody   = "body edited after approval by someone without write access; using the approved text"
	noCheck     = "could not check who approved it"
	gaveUp      = "its tasks ended closed; remove the needs-human label to try again"
)

// Sync brings the tickets table up to date with the open issues that carry
// label. An issue becomes an open ticket only when the label's last adder has
// write access, and its text is stored only as someone with write access left
// it; any other labelled issue is stored unapproved, with no title or body.
// Sync also closes the issue of a ticket whose task merged, and labels a
// ticket needs-human once more than Respawns of its tasks ended closed. A nil
// forge is no tickets. Errors on single issues are returned after the rest
// is written; the next Sync tries again.
func Sync(ctx context.Context, f forge.Forge, s *store.Store, label string) error {
	if f == nil {
		return nil
	}
	issues, err := f.Issues(ctx, label)
	if err != nil {
		return fmt.Errorf("list the issues labelled %s: %w", label, err)
	}
	old, next, tasks := map[string]store.Ticket{}, map[string]store.Ticket{}, map[string][]store.Task{}
	if err := s.Tx(ctx, func(tx *store.Tx) error {
		rows, err := tx.Tickets()
		for _, t := range rows {
			if old[t.ForgeID] = t; t.State == Done {
				next[t.ForgeID] = t
			}
		}
		all, err2 := tx.TicketTasks()
		for _, k := range all {
			tasks[k.Ticket] = append(tasks[k.Ticket], k)
		}
		return errors.Join(err, err2)
	}); err != nil {
		return err
	}
	var errs []error
	for _, is := range issues {
		id := strconv.FormatInt(is.Number, 10)
		t, err := ticket(ctx, f, label, is, old[id], tasks[id])
		next[id], errs = t, append(errs, err)
	}
	// A ticket that left the list is done if its issue closed, else forgotten:
	// it lost the label. An After issue with no ticket or task counts once closed.
	check := slices.Collect(maps.Keys(old))
	for _, t := range next {
		for _, n := range t.After {
			if dep := strconv.FormatInt(n, 10); t.State == Open && len(tasks[dep]) == 0 {
				check = append(check, dep)
			}
		}
	}
	slices.Sort(check)
	for _, id := range slices.Compact(check) {
		t, had := old[id]
		if _, known := next[id]; known {
			continue
		}
		n, _ := strconv.ParseInt(id, 10, 64)
		is, err := f.Issue(ctx, n)
		if errs = append(errs, err); err == nil && !is.Open {
			t.ForgeID, t.State, t.Reason = id, Done, ""
			next[id] = t
		} else if err != nil && had {
			next[id] = t
		}
	}
	return errors.Join(append(errs, s.Tx(ctx, func(tx *store.Tx) error {
		var errs []error
		for _, id := range slices.Sorted(maps.Keys(next)) {
			if t := next[id]; !same(t, old[id]) {
				errs = append(errs, tx.PutTicket(t), tx.AddEvent(0, "ticket", "#"+id+" "+t.State+" "+t.Reason))
			}
		}
		for id := range old {
			if _, kept := next[id]; !kept {
				errs = append(errs, tx.DeleteTicket(id))
			}
		}
		return errors.Join(errs...)
	}))...)
}

// ticket is the row for one labelled issue, given the row and tasks it has.
func ticket(ctx context.Context, f forge.Forge, label string, is forge.Issue, old store.Ticket, tasks []store.Task) (store.Ticket, error) {
	t := old
	t.ForgeID = strconv.FormatInt(is.Number, 10)
	if slices.ContainsFunc(tasks, func(k store.Task) bool { return k.State == string(core.Merged) }) {
		t.State, t.Reason = Done, ""
		return t, f.CloseIssue(ctx, is.Number)
	}
	if slices.Contains(is.Labels, NeedsHuman) {
		t.State, t.Reason = NeedsHuman, gaveUp
		return t, nil
	}
	canWrite := func(user string) (bool, error) { // a failed lookup is an error, never a yes
		p, err := f.Permission(ctx, user)
		return err == nil && p.CanWrite(), err
	}
	unapproved := func(reason string, err error) (store.Ticket, error) {
		if err != nil && old.State == Open {
			return old, err // keep what was approved until the forge answers
		}
		return store.Ticket{ForgeID: t.ForgeID, State: Unapproved, Reason: reason}, err
	}
	events, err := f.IssueTimeline(ctx, is.Number)
	if err != nil {
		return unapproved(noCheck, err)
	}
	var last forge.LabelEvent
	var since int64 // when needs-human was last removed: closed tasks count from then
	for _, e := range events {
		if e.Label == label {
			last = e
		} else if e.Label == NeedsHuman && !e.Added {
			since = e.At.UnixMilli()
		}
	}
	if !last.Added {
		return unapproved(noRecord, nil)
	}
	if old.State != Open || old.ApprovedBy != last.Actor {
		if ok, err := canWrite(last.Actor); err != nil {
			return unapproved(noCheck, err)
		} else if !ok {
			return unapproved(noWrite, nil)
		}
	}
	// The text: what is on the issue when nobody edited it or its last editor
	// has write access, else the text approved before.
	t.State, t.Reason, t.ApprovedBy, t.Bug = Open, "", last.Actor, slices.Contains(is.Labels, "bug")
	if old.State != Open || is.Body != old.Body {
		ok, err := is.Editor == "", error(nil)
		if !ok {
			ok, err = canWrite(is.Editor)
		}
		switch {
		case err != nil:
			return unapproved(noCheck, err)
		case !ok && old.State != Open:
			return unapproved(editNoWrite, nil)
		case !ok:
			t.Reason = staleBody
		default:
			p := Parse(is.Body)
			t.Title, t.Body, t.Difficulty, t.Touches, t.After, t.Needs = is.Title, is.Body, p.Difficulty, p.Touches, p.After, p.Needs
		}
	}
	closed := 0
	for _, k := range tasks {
		if k.State == string(core.Closed) && k.Since > since {
			closed++
		}
	}
	if closed <= Respawns {
		return t, nil
	}
	t.State, t.Reason = NeedsHuman, gaveUp
	if err := f.AddIssueLabel(ctx, is.Number, NeedsHuman); err != nil {
		return t, err
	}
	return t, f.CommentIssue(ctx, is.Number, fmt.Sprintf("saddle made %d tasks for this ticket and each ended closed. "+
		"Remove the `%s` label to let it try again.", closed, NeedsHuman))
}

func same(a, b store.Ticket) bool {
	return a.Title == b.Title && a.Body == b.Body && a.ApprovedBy == b.ApprovedBy && a.Difficulty == b.Difficulty &&
		a.State == b.State && a.Bug == b.Bug && a.Reason == b.Reason && slices.Equal(a.Touches, b.Touches) &&
		slices.Equal(a.After, b.After) && slices.Equal(a.Needs, b.Needs)
}

// Ready lists, in the order given, the open tickets that may be made a task
// at now. A ticket is left out while it has a task that is not closed, until
// backoff has passed since one ended closed, and while an After issue has no
// task and is not done. The caller puts the new task after an After ticket's task.
func Ready(tickets []store.Ticket, tasks []store.Task, now time.Time, backoff time.Duration) []store.Ticket {
	busy, met := map[string]bool{}, map[string]bool{}
	for _, k := range tasks {
		met[k.Ticket] = true
		busy[k.Ticket] = busy[k.Ticket] || k.State != string(core.Closed) || k.Since+backoff.Milliseconds() > now.UnixMilli()
	}
	for _, t := range tickets {
		met[t.ForgeID] = met[t.ForgeID] || t.State == Done
	}
	var out []store.Ticket
	for _, t := range tickets {
		ok := t.State == Open && !busy[t.ForgeID]
		for _, n := range t.After {
			ok = ok && met[strconv.FormatInt(n, 10)]
		}
		if ok {
			out = append(out, t)
		}
	}
	return out
}
