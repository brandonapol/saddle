package soak

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/brandonapol/saddle/internal/core"
	"github.com/brandonapol/saddle/internal/forge"
)

// bound is how long a task may sit in a state that is not terminal with
// nothing that explains it: no retry, no open question, and a reason that
// is no longer true.
const bound = 20 * time.Minute

// row is a task as the database has it.
type row struct {
	id, ticket          int64
	role, state, reason string
	since               int64
	branch, worktree    string
	pr                  int64
	held                bool
	fix                 int
	after               []int64
}

func (r row) name() string { return fmt.Sprintf("t%d", r.id) }
func (r row) at() string   { return strings.TrimSuffix(r.state+": "+r.reason, ": ") }
func (r row) live() bool   { return r.state != "merged" && r.state != "closed" }

type querier interface {
	Query(query string, args ...any) (*sql.Rows, error)
}

// query reads rows of strings and numbers.
func query(q querier, stmt string, n int) (out [][]string, err error) {
	rows, err := q.Query(stmt)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		vals, ptrs := make([]sql.NullString, n), make([]any, n)
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		line := make([]string, n)
		for i, v := range vals {
			line[i] = v.String
		}
		out = append(out, line)
	}
	return out, rows.Err()
}

func num(s string) int64 {
	n, _ := strconv.ParseInt(s, 10, 64)
	return n
}

func (h *harness) tasks(q querier) (out []row, err error) {
	lines, err := query(q, "SELECT id, ticket, role, state, reason, since, branch, worktree, pr, held, fix_attempts, after FROM tasks ORDER BY id", 12)
	for _, l := range lines {
		r := row{id: num(l[0]), ticket: num(l[1]), role: l[2], state: l[3], reason: l[4], since: num(l[5]), branch: l[6], worktree: l[7],
			pr: num(l[8]), held: l[9] == "1", fix: int(num(l[10]))}
		if err := json.Unmarshal([]byte(l[11]), &r.after); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, err
}

// check is the invariants, looked at each time the world has come to rest.
// The rows are read in one transaction, with SQL of the test's own.
func (h *harness) check() error {
	tx, err := h.db.BeginTx(bg, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	tasks, err := h.tasks(tx)
	if err != nil {
		return err
	}
	var bad []string
	fail := func(format string, args ...any) { bad = append(bad, fmt.Sprintf(format, args...)) }
	byID, byBranch := map[int64]row{}, map[string]row{}
	for _, t := range tasks {
		byID[t.id] = t
		if t.branch != "" {
			byBranch[t.branch] = t
		}
	}

	// Every task is in exactly one state, and it is one the table allows
	// from its last: the audit log, replayed through core.Transition, is
	// legal at every step and ends where the row is.
	events, err := query(tx, fmt.Sprintf("SELECT id, task, kind, data FROM events WHERE id > %d ORDER BY id", h.cursor), 4)
	if err != nil {
		return err
	}
	for _, e := range events {
		h.cursor = num(e[0])
		task, kind, arg := num(e[1]), core.Kind(e[2]), e[3]
		switch {
		case task == 0:
		case kind == core.ActionFailed && arg != "": // the record of a failing action (#1052), not the transition, which takes no argument
		case kind == "created":
			h.replay[task] = core.New(byID[task].role)
		case slices.Contains(core.Kinds, kind):
			h.stats.events[strings.TrimSuffix(e[2]+"("+arg+")", "()")]++
			prev := h.replay[task]
			next, _, err := core.Transition(prev, core.Event{Kind: kind, Arg: arg, FixCap: h.cfg.Merge.FixAttempts})
			if err != nil {
				fail("event %s of t%d is not a transition the table allows: %v", e[0], task, err)
				continue
			}
			h.replay[task] = next
			// Every turn takes a slot but one a message or an answer starts
			// (#1055): at no event are more working than [limits] workers.
			switch {
			case next.State != core.Working:
				delete(h.unslotted, task)
			case prev.State != core.Working:
				h.unslotted[task] = kind == core.Message || kind == core.Answered
			}
			if n := h.slotted(); n > h.sc.Workers {
				fail("event %s (%s of t%d) leaves %d turns that took a slot working, with %d workers", e[0], kind, task, n, h.sc.Workers)
			}
		}
	}
	live := map[int64]int{} // live tasks, by ticket
	for _, t := range tasks {
		if !core.ValidReason(core.State(t.state), t.reason) {
			fail("%s is %q: %q, which is no state and reason", t.name(), t.state, t.reason)
		}
		if r := h.replay[t.id]; string(r.State) != t.state || r.Reason != t.reason || r.Held != t.held || r.FixAttempts != t.fix {
			fail("%s is %s (held %t, %d fixes) but its events give %s: %s (held %t, %d fixes)", t.name(), t.at(), t.held, t.fix, r.State, r.Reason, r.Held, r.FixAttempts)
		}
		if t.live() && t.ticket != 0 {
			live[t.ticket]++
		}
	}
	for ticket, n := range live {
		if n > 1 {
			fail("ticket %d has %d live tasks", ticket, n)
		}
	}

	// A task has at most one running attempt and at most one PR.
	twice, err := query(tx, "SELECT task, COUNT(*) FROM attempts WHERE ended = 0 GROUP BY task HAVING COUNT(*) > 1", 2)
	if err != nil {
		return err
	}
	for _, l := range twice {
		fail("t%s has %s running attempts", l[0], l[1])
	}
	h.mu.Lock()
	var pulls []*pull
	for _, p := range h.pulls {
		pulls = append(pulls, p)
	}
	h.mu.Unlock()
	sort.Slice(pulls, func(i, j int) bool { return pulls[i].n < pulls[j].n })
	opened := map[string][]int64{}
	for _, p := range pulls {
		opened[p.branch] = append(opened[p.branch], p.n)
	}
	for branch, ns := range opened {
		if len(ns) > 1 {
			fail("the branch %s has %d PRs: %v", branch, len(ns), ns)
		}
	}
	owner := map[int64]row{}
	for _, t := range tasks {
		if t.pr == 0 {
			continue
		}
		if other, dup := owner[t.pr]; dup {
			fail("%s and %s both have PR #%d", other.name(), t.name(), t.pr)
		}
		owner[t.pr] = t
		if !slices.Contains(opened[t.branch], t.pr) {
			fail("%s has PR #%d, which the forge did not open for its branch %s", t.name(), t.pr, t.branch)
		}
	}

	// A PR contains only its own task's commits. (That it targets main is
	// checked as it is opened.)
	for _, p := range pulls {
		head := h.head(p.branch)
		if head == "" || head == p.logged {
			continue
		}
		p.logged = head
		t, ok := byBranch[p.branch]
		if !ok {
			fail("PR #%d is on the branch %s, which is no task's", p.n, p.branch)
			continue
		}
		subjects, err := run(h.origin, "git", "log", "--format=%s", "main.."+head)
		if err != nil {
			return fmt.Errorf("%s: %w", subjects, err)
		}
		for _, s := range strings.Split(subjects, "\n") {
			if s != "" && !strings.HasPrefix(s, fmt.Sprintf("ticket %d:", t.ticket)) {
				fail("PR #%d of %s (ticket %d) carries the commit %q, which is not its own", p.n, t.name(), t.ticket, s)
			}
		}
	}

	// No merged task has a worktree; no worktree lacks a live task.
	dirs, err := os.ReadDir(filepath.Join(h.state, "worktrees"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	waits, err := query(tx, "SELECT key, last_error FROM retries", 2)
	if err != nil {
		return err
	}
	for _, d := range dirs {
		name, _, _ := strings.Cut(strings.TrimPrefix(d.Name(), "t"), "-")
		t, ok := byID[num(name)]
		// A cleanup that failed and is due again explains one: the turn was stopping, or the forge is down.
		cleaning := slices.ContainsFunc(waits, func(l []string) bool { return l[0] == "clean_up:"+t.name() })
		if !ok || (!t.live() && !cleaning) {
			fail("the worktree %s is of a task that is not live: %s", d.Name(), t.at())
		}
	}
	// A turn does not wait for the forge: the rules it starts with are cached.
	for _, l := range waits {
		if strings.HasPrefix(l[0], "start_turn:") && strings.Contains(l[1], "timed out") {
			fail("%s waits for the forge, which is down: %s", l[0], l[1])
		}
	}
	for _, t := range tasks {
		if _, err := os.Stat(t.worktree); t.state == "merged" && t.worktree != "" && err == nil {
			fail("%s is merged and still has its worktree %s", t.name(), t.worktree)
		}
	}

	// Nothing sits in a state that is not terminal longer than the bound
	// without a retry, a question or a stored reason that explains it.
	stuck, err := h.stuck(tx, tasks, byID)
	if err != nil {
		return err
	}
	if bad = append(bad, stuck...); len(bad) > 0 {
		return errors.New(strings.Join(bad, "\n"))
	}
	return nil
}

// slotted is how many workers are working on a turn that took a slot, as
// the audit log has it.
func (h *harness) slotted() (n int) {
	for id, t := range h.replay {
		if t.State == core.Working && t.Role != core.Orchestrator && !h.unslotted[id] {
			n++
		}
	}
	return n
}

// stuck lists the live tasks that have been where they are for longer than
// the bound with nothing to explain it. A stored reason explains a wait
// only while what it names is still so.
func (h *harness) stuck(q querier, tasks []row, byID map[int64]row) (out []string, err error) {
	now := h.clock.Now().UnixMilli()
	retries, err := query(q, "SELECT key FROM retries", 1)
	if err != nil {
		return nil, err
	}
	asked, err := query(q, "SELECT task FROM questions WHERE answer IS NULL", 1)
	if err != nil {
		return nil, err
	}
	away, err := query(q, fmt.Sprintf("SELECT name FROM providers WHERE available = 0 AND out_until > %d", now), 1)
	if err != nil {
		return nil, err
	}
	has := func(lines [][]string, want string) bool {
		return slices.ContainsFunc(lines, func(l []string) bool { return l[0] == want })
	}
	working, oldest, merged := 0, int64(0), int64(0) // the oldest PR still open, and when a PR last merged
	for _, t := range tasks {
		if t.state == "working" {
			working++
		}
		if t.state == "merged" {
			merged = max(merged, t.since)
		}
		if t.state == "pr_open" && (oldest == 0 || t.pr < oldest) {
			oldest = t.pr
		}
	}
	for _, t := range tasks {
		if !t.live() || now-t.since <= bound.Milliseconds() {
			continue
		}
		retried := slices.ContainsFunc(retries, func(l []string) bool { return strings.HasSuffix(l[0], ":"+t.name()) })
		ok, name := false, t.reason[strings.IndexByte(t.reason, ':')+1:]
		switch dep := byID[num(strings.TrimPrefix(name, "t"))]; {
		case retried:
			ok = true
		case t.state == "ready" && strings.HasPrefix(t.reason, "after:"):
			ok = dep.id != 0 && dep.live()
		case t.state == "ready" && strings.HasPrefix(t.reason, "overlap:"):
			ok = dep.state == "working" || dep.state == "pr_open"
		case t.state == "ready" && t.reason == "slot":
			ok = working >= h.sc.Workers
		case t.state == "ready" && t.reason == "no_provider":
			ok = len(away) > 0
		case t.reason == "held":
			ok = t.held
		case t.state == "blocked" && t.reason == "question":
			ok = has(asked, fmt.Sprint(t.id))
		case t.state == "blocked":
			ok = true // gave_up and turn_failed wait for the owner, and say so
		case t.state == "pr_open":
			if ok = h.down || has(retries, "observe_forge"); ok {
				break
			}
			pr, err := h.f.PR(bg, t.pr)
			if err != nil {
				return nil, err
			}
			pending := pr.State == forge.Open && slices.ContainsFunc(pr.Checks, func(c forge.Check) bool { return c.State == forge.Pending })
			switch t.reason {
			case "conflict", "ci": // its fix waits for a slot
				ok = working >= h.sc.Workers
			case "checks":
				ok = pending
			case "review":
				ok = pr.Review == forge.ReviewRequired || pr.Review == forge.ChangesRequested || pr.Draft
			case "queue": // for its turn, while the queue moves, or for main to be green again
				ok = t.pr != oldest || now-merged <= bound.Milliseconds() || slices.ContainsFunc(h.sc.BaseRed, func(w window) bool { return w.open(h.round) || w.open(h.round-1) })
			}
		}
		if !ok {
			out = append(out, fmt.Sprintf("stuck: %s (ticket %d) has been %s for %s with no retry, no open question and nothing that makes its reason true",
				t.name(), t.ticket, t.at(), time.Duration(now-t.since)*time.Millisecond))
		}
	}
	return out, nil
}

// finals is where each ticket has ended, "" for one that has not: its
// newest task is merged, or blocked with the owner's patience spent, or
// waits behind a task that ended so; or the ticket itself was given up on
// after its tasks ended closed.
func (h *harness) finals(tasks []row, ticketState map[string]string) map[int64]string {
	newest, byID := map[int64]row{}, map[int64]row{}
	for _, t := range tasks {
		newest[t.ticket], byID[t.id] = t, t
	}
	out := map[int64]string{}
	for _, tk := range h.sc.Tickets { // a ticket comes after earlier ones only
		t, ok := newest[tk.N]
		dep := byID[num(strings.TrimPrefix(t.reason, "after:t"))]
		switch {
		case !ok:
		case t.state == "merged":
			out[tk.N] = "merged"
		case t.state == "closed" && ticketState[fmt.Sprint(tk.N)] == "needs-human":
			out[tk.N] = t.at() + ", and the ticket needs a human"
		case t.state == "blocked" && t.reason != "question" && h.retried[tk.N] >= h.sc.Patience:
			out[tk.N] = t.at()
		case t.state == "ready" && strings.HasPrefix(t.reason, "after:") && out[dep.ticket] != "" && out[dep.ticket] != "merged":
			out[tk.N] = "ready: behind a task that is " + out[dep.ticket]
		}
	}
	return out
}

func (h *harness) ended() (map[int64]string, error) {
	tasks, err := h.tasks(h.db)
	if err != nil {
		return nil, err
	}
	states, err := query(h.db, "SELECT forge_id, state FROM tickets", 2)
	if err != nil {
		return nil, err
	}
	ticketState := map[string]string{}
	for _, l := range states {
		ticketState[l[0]] = l[1]
	}
	return h.finals(tasks, ticketState), nil
}

// finished reports whether every ticket has ended and no turn is running.
func (h *harness) finished() (bool, error) {
	turns, err := h.running()
	if err != nil || len(turns) > 0 {
		return false, err
	}
	finals, err := h.ended()
	return len(finals) == len(h.sc.Tickets), err
}

// end is the end condition: every ticket is merged, or ended some other way
// that a person who knew its faults would agree with. Only a ticket whose
// faults outlast the owner's patience may end blocked, and then for that
// reason; a ticket that comes after such a one may wait behind it. That the
// event log explains each is the replay in check, which just passed.
func (h *harness) end() error {
	finals, err := h.ended()
	if err != nil {
		return err
	}
	var bad []string
	for _, tk := range h.sc.Tickets {
		final := finals[tk.N]
		h.stats.final[final]++
		want := map[string]string{"auth": "blocked: turn_failed", "twobad": "blocked: turn_failed", "redx3": "blocked: gave_up"}[tk.Fault]
		switch {
		case final == "merged":
		case strings.HasPrefix(final, "ready: behind"): // its own end is the other ticket's, which is judged itself
		case final == want && h.sc.Patience == 0:
		default:
			bad = append(bad, fmt.Sprintf("ticket %d (fault %s, the owner retries %d times) ended %q", tk.N, tk.Fault, h.sc.Patience, final))
		}
	}
	turns, err := query(h.db, "SELECT COUNT(*) FROM attempts", 1)
	if err != nil {
		return err
	}
	h.stats.turns = int(num(turns[0][0]))
	h.stats.calls = map[string]int{}
	for _, c := range h.f.Calls() {
		method, _, _ := strings.Cut(c, "[")
		h.stats.calls[method]++
	}
	for _, tk := range h.sc.Tickets {
		if finals[tk.N] == "merged" && os.Getenv("SOAK_TRAILS") == "" {
			continue
		}
		trail, err := query(h.db, fmt.Sprintf("SELECT e.task, e.kind, e.data FROM events e JOIN tasks t ON t.id = e.task WHERE t.ticket = '%d' ORDER BY e.id", tk.N), 3)
		if err != nil {
			return err
		}
		h.stats.trails += fmt.Sprintf("\nticket %d (%s) ended %s:", tk.N, tk.Fault, finals[tk.N])
		for _, e := range trail {
			h.stats.trails += " t" + e[0] + " " + strings.TrimSuffix(e[1]+"("+e[2]+")", "()")
		}
	}
	if len(bad) > 0 {
		return errors.New(strings.Join(bad, "\n"))
	}
	return nil
}
