package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/brandonapol/saddle/internal/config"
	"github.com/brandonapol/saddle/internal/core"
	"github.com/brandonapol/saddle/internal/store"
)

func init() {
	register(Command{Name: "status", Args: "[--json]", Help: "print modes, the engine's heartbeat, live tasks, open questions and failing actions", Example: "saddle status", Run: func(e *Env) error {
		asJSON := e.Flags.Bool("json", false, "print JSON")
		if _, err := e.Parse(0, 0); err != nil {
			return err
		}
		s, dir, err := e.Open()
		if err != nil {
			return err
		}
		defer s.Close()
		cfg, err := config.Load(dir)
		if err != nil {
			return err
		}
		// One snapshot is all status reads: every query in it that grows
		// with the repo has a LIMIT, and none goes to the forge or git.
		snap, err := s.Snapshot(context.Background(), 0)
		if err != nil {
			return err
		}
		if *asJSON {
			return json.NewEncoder(e.Stdout).Encode(statusJSON(snap, cfg.Budget))
		}
		return printStatus(e.Stdout, snap, cfg.Budget)
	}})
}

// statusJSON is what status shows, for --json. Times are Unix milliseconds.
func statusJSON(snap store.Snapshot, b config.Budget) map[string]any {
	tasks, questions, retries := []any{}, []any{}, []any{}
	for _, t := range snap.Live {
		tasks = append(tasks, map[string]any{"task": t.Name(), "state": t.State, "reason": t.Reason, "no_turn": snap.NoTurn(t), "since": t.Since, "held": t.Held, "pr": t.PR, "title": t.Title})
	}
	for _, q := range snap.Questions {
		questions = append(questions, map[string]any{"id": q.ID, "task": fmt.Sprintf("t%d", q.Task), "asked": q.Asked, "body": q.Body, "options": q.Options})
	}
	for _, r := range snap.Retries {
		retries = append(retries, map[string]any{"key": r.Key, "attempts": r.Attempts, "next_at": r.NextAt, "since": r.Since, "last_error": r.LastError})
	}
	modes := map[string]string{}
	for _, m := range modeRows(snap, b) {
		modes[m[0]] = m[1]
	}
	out := map[string]any{"at": snap.At, "modes": modes, "engine": nil, "tasks": tasks, "questions": questions, "retries": retries}
	out["doctor"] = core.FailingChecks(snap.Settings[core.DoctorKey].Value)
	if hb, ok := snap.Heartbeat(); ok {
		out["engine"] = hb
	}
	return out
}

// span is a length of time in milliseconds, to the second: 40s, 12m5s.
func span(ms int64) string {
	return (time.Duration(ms) * time.Millisecond).Abs().Round(time.Second).String()
}

func printStatus(out io.Writer, snap store.Snapshot, b config.Budget) error {
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	switch hb, ok := snap.Heartbeat(); {
	case !ok:
		fmt.Fprintln(w, "engine: never started; a command that changes something starts it")
	case snap.At-hb.At > time.Minute.Milliseconds():
		fmt.Fprintf(w, "engine: not ticking, last tick %s ago; `saddle engine` starts it\n", span(snap.At-hb.At))
	default:
		fmt.Fprintf(w, "engine: last tick %s ago, took %dms (build %s, pid %d)\n", span(snap.At-hb.At), hb.TookMS, hb.Build, hb.PID)
	}
	fmt.Fprintln(w, "MODE\tVALUE\tSET BY\tWAITING FOR")
	for _, m := range modeRows(snap, b) {
		fmt.Fprintln(w, strings.Join(m[:], "\t"))
	}
	for _, l := range snap.Loops {
		fmt.Fprintln(w, l.Line())
	}
	_ = w.Flush() // the tasks are a table of their own
	if len(snap.Live) == 0 {
		fmt.Fprint(w, "no live tasks; `saddle spawn` creates one")
	} else {
		fmt.Fprint(w, "TASK\tSTATE\tREASON\tFOR\tPR\tTITLE")
	}
	for _, t := range snap.Live {
		pr := ""
		if t.PR != 0 {
			pr = fmt.Sprintf("#%d", t.PR)
		}
		reason := t.Reason
		if n := snap.NoTurn(t); n != "" {
			reason += ", " + n
		}
		fmt.Fprintf(w, "\n%s\t%s\t%s\t%s\t%s\t%s", t.Name(), t.State, reason, span(snap.At-t.Since), pr, t.Title)
	}
	if len(snap.Live) == store.MaxLive {
		fmt.Fprintf(w, "\n(the oldest %d live tasks; there may be more)", store.MaxLive)
	}
	if len(snap.Questions) > 0 {
		fmt.Fprint(w, "\n\nopen questions (`saddle answer <id> <answer>`):\nID\tFROM\tAGO\tQUESTION\tOPTIONS")
	}
	for _, q := range snap.Questions {
		fmt.Fprintf(w, "\n%d\tt%d\t%s\t%s\t%s", q.ID, q.Task, span(snap.At-q.Asked), q.Body, strings.Join(q.Options, " | "))
	}
	if len(snap.Retries) > 0 {
		fmt.Fprint(w, "\n\nfailing actions, retried with backoff:\nACTION\tTRIES\tNEXT IN\tLAST ERROR")
	}
	for _, r := range snap.Retries {
		fmt.Fprintf(w, "\n%s\t%d\t%s\t%s", r.Key, r.Attempts, span(r.NextAt-snap.At), r.LastError)
	}
	for _, c := range core.FailingChecks(snap.Settings[core.DoctorKey].Value) {
		fmt.Fprintf(w, "\ndoctor: %s: %s: %s Fix: %s", c.Status, c.Name, c.Detail, c.Fix)
	}
	fmt.Fprintln(w)
	return w.Flush()
}
