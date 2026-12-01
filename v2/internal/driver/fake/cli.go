package fake

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/brandonapol/saddle/v2/internal/driver"
)

// Main is the fake CLI: saddle-fake <script file> [--resume <session>]. It
// plays the script to stdout and returns the exit code. Arguments it does
// not know are ignored, as are its stdin and the prompt.
func Main(args []string, stdout io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: saddle-fake <script file> [--resume <session>]")
		return 64
	}
	if args[0] == "--attach" { // interactive: see Driver.Attach
		cwd, _ := os.Getwd()
		fmt.Fprintln(stdout, "attached to", args[1:], "in", cwd)
		_, _ = io.Copy(io.Discard, os.Stdin)
		return 0
	}
	data, err := os.ReadFile(args[0])
	var p plan
	if err == nil {
		err = json.Unmarshal(data, &p)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "saddle-fake:", err)
		return 64
	}
	session := ""
	for i, a := range args[:len(args)-1] {
		if a == "--resume" {
			session = args[i+1]
		}
	}
	emit := func(e driver.Event) {
		line, _ := json.Marshal(e)
		fmt.Fprintln(stdout, string(line))
	}
	var server *mcpClient
	defer func() { server.close() }()
	for _, s := range p.Steps {
		switch {
		case s.Emit != nil:
			e := *s.Emit
			if e.Kind == driver.Session && session != "" {
				e.Session = session
			}
			emit(e)
		case s.Raw != "":
			fmt.Fprintln(stdout, s.Raw)
		case s.Call != "":
			var err error
			if server == nil {
				server, err = startMCP(p.MCP)
			}
			result := ""
			if err == nil {
				result, err = server.callTool(s.Call, s.Args)
			}
			if err != nil {
				emit(driver.Event{Kind: driver.Error, Err: driver.ErrOther, Text: s.Call + ": " + err.Error()})
				continue
			}
			emit(driver.Event{Kind: driver.Tool, Tool: s.Call, Text: result})
		case s.Run != "":
			out, err := exec.Command("sh", "-c", s.Run).CombinedOutput()
			emit(driver.Event{Kind: driver.Text, Text: fmt.Sprintf("%s\n%s(%v)", s.Run, out, err)})
		case s.Sleep > 0:
			sleep(os.Getenv(clockEnv), s.Sleep)
		case s.Background:
			child := exec.Command("sleep", "3600")
			child.Stdout = os.Stdout
			if err := child.Start(); err != nil {
				emit(driver.Event{Kind: driver.Error, Err: driver.ErrOther, Text: "background: " + err.Error()})
				continue
			}
			emit(driver.Event{Kind: driver.Text, Text: fmt.Sprintf("background %d", child.Process.Pid)})
		case s.Exit != nil:
			return *s.Exit
		case s.Hang:
			for {
				time.Sleep(time.Hour)
			}
		}
	}
	return 0
}

// sleep waits until the clock file has moved on by d. With no clock file it
// waits for real.
func sleep(clock string, d time.Duration) {
	if clock == "" {
		time.Sleep(d)
		return
	}
	now := func() int64 {
		data, _ := os.ReadFile(clock)
		ms, _ := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
		return ms
	}
	for until := now() + d.Milliseconds(); now() < until; {
		time.Sleep(2 * time.Millisecond)
	}
}

// mcpClient speaks just enough MCP over stdio to call a tool.
type mcpClient struct {
	cmd *exec.Cmd
	in  io.WriteCloser
	out *bufio.Reader
	id  int
}

func startMCP(m driver.MCP) (*mcpClient, error) {
	if len(m.Command) == 0 {
		return nil, errors.New("the turn was given no MCP server")
	}
	cmd := exec.Command(m.Command[0], m.Command[1:]...)
	cmd.Env = os.Environ()
	for k, v := range m.Env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	c := &mcpClient{cmd: cmd, in: in, out: bufio.NewReader(out)}
	_, err = c.request("initialize", map[string]any{
		"protocolVersion": "2025-06-18",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "saddle-fake", "version": "0"},
	})
	if err != nil {
		return c, err
	}
	return c, c.send(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})
}

func (c *mcpClient) send(msg any) error {
	line, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	_, err = c.in.Write(append(line, '\n'))
	return err
}

// request sends one request and reads lines until its response.
func (c *mcpClient) request(method string, params any) (json.RawMessage, error) {
	c.id++
	if err := c.send(map[string]any{"jsonrpc": "2.0", "id": c.id, "method": method, "params": params}); err != nil {
		return nil, err
	}
	for {
		line, err := c.out.ReadBytes('\n')
		if err != nil {
			return nil, fmt.Errorf("the MCP server stopped: %w", err)
		}
		var resp struct {
			ID     *int            `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(line, &resp) != nil || resp.ID == nil || *resp.ID != c.id {
			continue
		}
		if resp.Error != nil {
			return nil, errors.New(resp.Error.Message)
		}
		return resp.Result, nil
	}
}

// callTool returns the text of the tool's result.
func (c *mcpClient) callTool(name string, args json.RawMessage) (string, error) {
	if len(args) == 0 {
		args = json.RawMessage("{}")
	}
	raw, err := c.request("tools/call", map[string]any{"name": name, "arguments": args})
	if err != nil {
		return "", err
	}
	var result struct {
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return "", err
	}
	text := ""
	if len(result.Content) > 0 {
		text = result.Content[0].Text
	}
	if result.IsError {
		return "", errors.New(text)
	}
	return text, nil
}

// close ends the server by closing its stdin, as an MCP client does.
func (c *mcpClient) close() {
	if c == nil {
		return
	}
	_ = c.in.Close()
	_ = c.cmd.Wait()
}
