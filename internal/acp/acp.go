// Package acp is the bridge between one turn and an agent CLI that speaks
// the Agent Client Protocol: JSON-RPC on the agent's stdin and stdout. A
// driver's command is an argv with a fixed stdin, and ACP is a dialogue, so
// `saddle acp` holds it: it opens or resumes a session, sends the one prompt,
// answers the agent's permission requests from rules, and prints every line
// either side said. The agent ends its turn when it is refused, so the bridge
// prompts it again, saying what was refused. It lives for one turn and writes
// no file.
package acp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"time"
)

// Options is one turn.
type Options struct {
	Agent   []string // the ACP server's command: agy acp
	Cwd     string   // the session's working directory; required
	Session string   // the session to resume; "" starts one
	Model   string   // "" leaves the agent's default
	Mode    string   // the session mode to set; "" leaves the agent's
	MCP     []string // each one MCP server, as ACP's JSON object
	// Allow and Deny are the rules a permission request is answered from. A
	// turn cannot ask, so what no rule allows is refused.
	Allow, Deny []string
	Prompt      string
}

// Flags are the flags of `saddle acp`. What follows them, after --, is Agent.
func (o *Options) Flags(fs *flag.FlagSet) {
	fs.StringVar(&o.Cwd, "cwd", "", "the session's working `dir`ectory")
	fs.StringVar(&o.Session, "session", "", "the session `id` to resume (default: a new session)")
	fs.StringVar(&o.Model, "model", "", "the model `id` (default: the agent's)")
	fs.StringVar(&o.Mode, "mode", "", "the session mode `id` to set (default: the agent's)")
	for name, list := range map[string]*[]string{"mcp": &o.MCP, "allow": &o.Allow, "deny": &o.Deny} {
		fs.Func(name, "one "+name+" of the turn: an MCP server as ACP's JSON object, or a rule (repeatable)", func(v string) error {
			*list = append(*list, v)
			return nil
		})
	}
}

// Main is `saddle acp <args>` for a caller that is not the saddle command: a
// test binary standing in for it. The prompt is stdin.
func Main(ctx context.Context, args []string, stdin io.Reader, out, stderr io.Writer) int {
	o, fs := Options{}, flag.NewFlagSet("acp", flag.ContinueOnError)
	fs.SetOutput(stderr)
	o.Flags(fs)
	prompt, err := io.ReadAll(stdin)
	if fs.Parse(args) != nil || err != nil {
		return 2
	}
	o.Agent, o.Prompt = fs.Args(), string(prompt)
	return Run(ctx, o, out, stderr)
}

// exitWait is how long the agent has to exit once its stdin is closed.
const exitWait = 5 * time.Second

type message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  any             `json:"params,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// incoming is a line the agent wrote.
type incoming struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  *rpcError       `json:"error"`
}

type bridge struct {
	o     Options
	out   io.Writer
	in    io.Writer // the agent's stdin
	lines chan []byte
	next  int
	// refused is what the rules refused in the prompt being answered.
	refused []string
}

// Run plays the turn and returns the exit code: 0 when the agent answered
// the prompt, 1 when it did not. Every line of the dialogue goes to out, the
// agent's lines as they came. Cancelling ctx kills the agent.
func Run(ctx context.Context, o Options, out, stderr io.Writer) int {
	b := &bridge{o: o, out: out, lines: make(chan []byte)}
	err := b.run(ctx, stderr)
	if err == nil {
		return 0
	}
	var said *rpcError // the agent's own error is in the stream already
	if !errors.As(err, &said) {
		b.print(message{Error: &rpcError{Code: -32000, Message: "saddle acp: " + err.Error()}})
	}
	return 1
}

func (e *rpcError) Error() string { return e.Message }

func (b *bridge) run(ctx context.Context, stderr io.Writer) error {
	if len(b.o.Agent) == 0 || b.o.Cwd == "" {
		return errors.New("no agent command or no working directory")
	}
	for _, s := range b.o.MCP {
		if !json.Valid([]byte(s)) {
			return fmt.Errorf("the MCP server %q is not JSON", s)
		}
	}
	cmd := exec.CommandContext(ctx, b.o.Agent[0], b.o.Agent[1:]...)
	cmd.Stderr, cmd.WaitDelay = stderr, exitWait
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	b.in = stdin
	go func() {
		defer close(b.lines)
		r := bufio.NewReader(stdout)
		for {
			line, err := r.ReadBytes('\n')
			if line = []byte(strings.TrimRight(string(line), "\r\n")); len(line) > 0 {
				b.lines <- line
			}
			if err != nil {
				return
			}
		}
	}()
	err = b.talk()
	_ = stdin.Close()
	for range b.lines { // what it says on its way out is still the turn's
	}
	if werr := cmd.Wait(); err == nil && ctx.Err() != nil {
		err = fmt.Errorf("stopped: %w", werr)
	}
	return err
}

// talk is the dialogue of one turn.
func (b *bridge) talk() error {
	if _, err := b.call("initialize", map[string]any{
		"protocolVersion":    1,
		"clientCapabilities": map[string]any{"fs": map[string]bool{"readTextFile": false, "writeTextFile": false}, "terminal": false},
		"clientInfo":         map[string]string{"name": "saddle", "version": "1"},
	}); err != nil {
		return err
	}
	session, method := map[string]any{"cwd": b.o.Cwd, "mcpServers": servers(b.o.MCP)}, "session/new"
	if b.o.Session != "" {
		session["sessionId"], method = b.o.Session, "session/resume"
	}
	result, err := b.call(method, session)
	if err != nil {
		return err
	}
	id := b.o.Session
	if id == "" {
		var opened struct {
			SessionID string `json:"sessionId"`
		}
		if _ = json.Unmarshal(result, &opened); opened.SessionID == "" {
			return errors.New("the agent opened a session and gave no id")
		}
		id = opened.SessionID
	}
	for _, set := range [][3]string{{"session/set_mode", "modeId", b.o.Mode}, {"session/set_model", "modelId", b.o.Model}} {
		if set[2] == "" {
			continue
		}
		if _, err := b.call(set[0], map[string]string{"sessionId": id, set[1]: set[2]}); err != nil {
			return err
		}
	}
	// The agent ends its turn at a refusal, whatever is left to do. So a
	// prompt in which something was refused is followed by one that says so,
	// in the same session, until one runs clean or the agent has had enough.
	for prompt, left := b.o.Prompt, Refusals; ; left-- {
		b.refused = nil
		if _, err = b.call("session/prompt", map[string]any{"sessionId": id,
			"prompt": []map[string]string{{"type": "text", "text": prompt}}}); err != nil || len(b.refused) == 0 || left == 0 {
			return err
		}
		prompt = "saddle refused `" + strings.Join(b.refused, "`, `") + "`: this session may not do that, and asking again will be " +
			"refused again. Do not retry it or work around it. Carry on with the rest of what you were asked, and if it cannot " +
			"be done without what was refused, say so."
	}
}

// Refusals is how many prompts of one turn may follow a refusal.
const Refusals = 5

func servers(list []string) []json.RawMessage {
	out := make([]json.RawMessage, 0, len(list))
	for _, s := range list {
		out = append(out, json.RawMessage(s))
	}
	return out
}

// call sends a request and reads to its response, answering what the agent
// asks meanwhile.
func (b *bridge) call(method string, params any) (json.RawMessage, error) {
	b.next++
	id, _ := json.Marshal(b.next)
	if err := b.send(message{ID: id, Method: method, Params: params}); err != nil {
		return nil, err
	}
	for line := range b.lines {
		_, _ = b.out.Write(append(line, '\n'))
		var m incoming
		if json.Unmarshal(line, &m) != nil {
			continue
		}
		switch {
		case m.Method != "" && m.ID != nil:
			if err := b.send(b.answer(m)); err != nil {
				return nil, err
			}
		case m.Method == "" && string(m.ID) == string(id):
			if m.Error != nil {
				return nil, m.Error
			}
			return m.Result, nil
		}
	}
	return nil, fmt.Errorf("the agent exited before it answered %s", method)
}

func (b *bridge) send(m message) error {
	data := b.print(m)
	_, err := b.in.Write(data)
	return err
}

func (b *bridge) print(m message) []byte {
	m.JSONRPC = "2.0"
	data, _ := json.Marshal(m)
	data = append(data, '\n')
	_, _ = b.out.Write(data)
	return data
}

// answer is the reply to a request of the agent's. Only a permission request
// is known: the rules decide it.
func (b *bridge) answer(m incoming) message {
	if m.Method != "session/request_permission" {
		return message{ID: m.ID, Error: &rpcError{Code: -32601, Message: "saddle acp does not do " + m.Method}}
	}
	var req struct {
		ToolCall json.RawMessage `json:"toolCall"`
		Options  []struct {
			ID   string `json:"optionId"`
			Kind string `json:"kind"`
		} `json:"options"`
	}
	_ = json.Unmarshal(m.Params, &req)
	want := "allow_once"
	if !Permitted(b.o.Allow, b.o.Deny, req.ToolCall) {
		want, b.refused = "reject_once", append(b.refused, said(req.ToolCall))
	}
	for _, opt := range req.Options {
		if opt.Kind == want {
			return message{ID: m.ID, Result: map[string]any{"outcome": map[string]string{"outcome": "selected", "optionId": opt.ID}}}
		}
	}
	return message{ID: m.ID, Result: map[string]any{"outcome": map[string]string{"outcome": "cancelled"}}}
}
