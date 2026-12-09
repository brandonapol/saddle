package mcp

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/brandonapol/saddle/internal/core"
	"github.com/brandonapol/saddle/internal/store"
)

const worker, orch = "worker", core.Orchestrator

type tool struct {
	name, role string // role "" is for both roles
	params     string // argument names; "!" marks a required one
	desc       string
	fn         func(*store.Tx, *call) (Result, error) // nil for wait, which is not one transaction
}

var tools = []tool{
	{"finish", worker, "status! summary pr_title pr_body question options", "End your work on this task, after committing it. status is done (saddle checks the branch, pushes it and opens the PR with pr_title and pr_body, both required), no_change (nothing needed changing: say why in summary; on a task with a PR it means nothing more to push, the PR stands) or blocked (you cannot go on without the answer to question, with options to choose from if there are obvious ones). Then end your turn.", finish},
	{"ask", worker, "question! options", "Ask the orchestrator something you cannot decide yourself; options are answers to choose from. Then end your turn: the answer arrives as your next prompt.", ask},
	{"status", "", "", "Worker: your task, the tasks it is after, and whether base moved under it. Orchestrator: every live task with its state and reason, open questions and modes. Call it before deciding anything.", status},
	{"tickets", orch, "", "List the approved open tickets and the task each has, if any. Call it before spawn.", tickets},
	{"spawn", orch, "prompt ticket title touches after difficulty provider model", "Create a task for a worker from an approved ticket's id, or from a prompt the owner asked for with a title: one of the two. touches are the path globs it will change, after the tasks (t3) that must merge first, difficulty hard, standard or mechanical. It starts when a slot is free. saddle picks the provider and model unless the owner named them.", spawn},
	{"message", orch, "task! body! interrupt", "Send the worker of a task (t14) a message. It is delivered when its current turn ends; set interrupt only when it must stop what it is doing now.", message},
	{"answer", orch, "question! answer!", "Answer an open question by its id, from status. If only the owner can decide, call ask_owner instead.", answer},
	{"kill", orch, "task!", "Stop a task (t14) for good and close its PR. Use when its work is no longer wanted.", command(core.Kill)},
	{"retry", orch, "task!", "Send a blocked or closed task (t14) back to work.", command(core.Retry)},
	{"hold", orch, "task!", "Keep a task (t14) from starting, or its PR from merging, until release.", command(core.Hold)},
	{"release", orch, "task!", "Undo hold on a task (t14).", command(core.Release)},
	{"mode", orch, "name! value!", "Change a mode when the owner asks: name is automerge, autopilot, infinite or pause, value on or off. A budget is a mode too: budget.until (a time such as 2027-01-01T18:00:00Z), budget.tasks (a count) or budget.share (0 to 1), or off.", mode},
	{"loop", orch, "prompt every to until max stop", "Put prompt in an agent's inbox every interval (30m), now and then each time its last one was delivered: to is orchestrator (the default) or a task (t14). It ends after max runs or when until is true: merged:<task|#issue>, closed:#issue, main-green, idle or time:<RFC 3339>. Or end a loop: stop is its id. With no arguments it lists the active loops.", loop},
	{"ask_owner", orch, "question! options", "Ask the owner a question only they can decide; options are answers to choose from. The answer arrives as a message.", ask},
	{"wait", orch, "timeout", "Block until a message needs you (a question, a task that ended or is blocked, the owner) or timeout seconds pass (600 if not given, and at most), and return the messages. An interactive session calls it in a loop instead of polling status.", nil},
}

// kinds are the schemas of the arguments that are not strings.
const array = `{"type":"array","items":{"type":"string"}}`

var kinds = map[string]string{"options": array, "touches": array, "after": array, "interrupt": `{"type":"boolean"}`, "timeout": `{"type":"integer"}`, "max": `{"type":"integer"}`}

// list is the tools/list result for a role: only the tools it may call.
func list(role string) []map[string]any {
	out := []map[string]any{}
	for _, t := range tools {
		if t.role != "" && t.role != role {
			continue
		}
		props, required := map[string]any{}, []string{}
		for _, p := range strings.Fields(t.params) {
			k, must := strings.CutSuffix(p, "!")
			props[k] = json.RawMessage(cmp.Or(kinds[k], `{"type":"string"}`))
			if must {
				required = append(required, k)
			}
		}
		out = append(out, map[string]any{"name": t.name, "description": t.desc,
			"inputSchema": map[string]any{"type": "object", "properties": props, "required": required}})
	}
	return out
}

// Do runs one tool for a caller. The MCP server and the command line both
// call it. A tool that is not for the caller's role is refused.
func Do(ctx context.Context, s *store.Store, c Caller, name string, a Args) (r Result, err error) {
	i := slices.IndexFunc(tools, func(t tool) bool { return t.name == name })
	if i < 0 || (tools[i].role != "" && (tools[i].role == worker) != (c.Role == worker)) {
		return r, fmt.Errorf("%s is not a tool the %s has. A worker has finish, ask and status, and cannot spawn or steer tasks: it asks the orchestrator with ask. The orchestrator has the rest, and asks the owner with ask_owner", name, c.Role)
	}
	for _, p := range strings.Fields(tools[i].params) {
		if k, must := strings.CutSuffix(p, "!"); must && a.str(k) == "" {
			return r, fmt.Errorf("%s needs %s", name, k)
		}
	}
	q := &call{a: a}
	chat := a.str("task") == orch
	if a["task"] != nil && !chat { // a task named by its ref, whoever calls
		q.task, err = taskID(a.str("task"))
	}
	if err == nil && (chat || c.Connected) { // the orchestrator's task is made on first use
		err = s.Tx(ctx, func(x *store.Tx) error {
			t, err := x.Orchestrator()
			if chat {
				q.task = t.ID
			}
			if c.Connected {
				c.Task = t.ID
				err = errors.Join(err, active(x, ActiveFor+map[bool]time.Duration{true: maxWait}[name == "wait"]))
			}
			return err
		})
	}
	if q.c = c; err != nil {
		return r, err
	}
	if c.Task == 0 && (name == "wait" || name == "ask_owner") {
		return r, fmt.Errorf("%s needs the orchestrator's task: start saddle mcp with SADDLE_TASK", name)
	}
	if tools[i].fn == nil {
		r, err = wait(ctx, s, q)
		if c.Connected { // a wait that ended, or whose session went, keeps the inbox no longer than any other call
			err = errors.Join(err, s.Tx(context.WithoutCancel(ctx), func(x *store.Tx) error { return active(x, ActiveFor) }))
		}
		return r, err
	}
	if q.snap, err = s.Snapshot(ctx, 0); err != nil {
		return r, err
	}
	err = s.Tx(ctx, func(x *store.Tx) (err error) {
		r, err = tools[i].fn(x, q)
		return err
	})
	return r, err
}

// ActiveFor is how long after its last tool call the owner's own session
// counts as active: no orchestrator turn is started meanwhile.
const ActiveFor = 5 * time.Minute

// active records that the owner's own session called a tool, and is taken to
// be there for d: a wait, for as long as the wait may last as well.
func active(x *store.Tx, d time.Duration) error {
	return x.Set(store.Connected, strconv.FormatInt(x.Now()+d.Milliseconds(), 10), orch)
}

// Serve is the MCP server: JSON-RPC, one message per line, until in ends.
// Tool calls run side by side, so a wait does not hold up a ping, and a call
// the client cancels stops.
func Serve(ctx context.Context, s *store.Store, c Caller, build string, in io.Reader, out io.Writer) error {
	ctx, stop := context.WithCancel(ctx)
	var mu sync.Mutex // one line at a time on out
	var calls sync.WaitGroup
	var cancels sync.Map // request id to the context.CancelFunc of its call
	reply := func(id json.RawMessage, key string, v any) {
		line, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, key: v})
		mu.Lock()
		defer mu.Unlock()
		_, _ = out.Write(append(line, '\n'))
	}
	sc := bufio.NewScanner(in)
	sc.Buffer(nil, 16<<20)
	for sc.Scan() {
		var req struct {
			ID     json.RawMessage
			Method string
			Params struct {
				ProtocolVersion, Name string
				RequestID             json.RawMessage
				Arguments             Args
			}
		}
		_ = json.Unmarshal(sc.Bytes(), &req) // a line that is no request has no id, and is skipped
		id := string(req.ID)
		switch {
		case req.Method == "notifications/cancelled":
			if cancel, ok := cancels.Load(string(req.Params.RequestID)); ok {
				cancel.(context.CancelFunc)()
			}
		case id == "": // any other notification
		case req.Method == "initialize":
			v := req.Params.ProtocolVersion
			if !slices.Contains([]string{"2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05"}, v) {
				v = "2025-06-18"
			}
			reply(req.ID, "result", map[string]any{"protocolVersion": v, "capabilities": map[string]any{"tools": map[string]any{}},
				"serverInfo": map[string]any{"name": "saddle", "version": build}})
		case req.Method == "ping":
			reply(req.ID, "result", map[string]any{})
		case req.Method == "tools/list":
			reply(req.ID, "result", map[string]any{"tools": list(c.Role)})
		case req.Method == "tools/call":
			callCtx, cancel := context.WithCancel(ctx)
			cancels.Store(id, cancel)
			calls.Go(func() {
				defer cancel()
				r, err := Do(callCtx, s, c, req.Params.Name, req.Params.Arguments)
				text, _ := json.Marshal(r)
				if err != nil {
					text = []byte(err.Error())
				}
				reply(req.ID, "result", map[string]any{"content": []map[string]any{{"type": "text", "text": string(text)}}, "isError": err != nil})
			})
		default:
			reply(req.ID, "error", map[string]any{"code": -32601, "message": "method not found: " + req.Method})
		}
	}
	stop()
	calls.Wait()
	return sc.Err()
}

// Main is `saddle mcp`: the server on in and out, for the role, task and
// state directory the environment names.
func Main(ctx context.Context, getenv func(string) string, build string, in io.Reader, out, stderr io.Writer) int {
	c := Caller{Role: getenv("SADDLE_ROLE")}
	c.Task, _ = strconv.ParseInt(getenv("SADDLE_TASK"), 10, 64)
	c.Connected = c.Role == orch && c.Task == 0
	s, err := store.Open(cmp.Or(getenv("SADDLE_STATE"), store.StateDir))
	if err == nil {
		defer s.Close()
		if c.Role != orch && (c.Role != worker || c.Task == 0) {
			err = fmt.Errorf("SADDLE_ROLE is %q and SADDLE_TASK %q: want orchestrator, or worker and its task's id", c.Role, getenv("SADDLE_TASK"))
		} else {
			err = Serve(ctx, s, c, build, in, out)
		}
	}
	if err != nil {
		fmt.Fprintln(stderr, "saddle mcp:", err)
		return 1
	}
	return 0
}
