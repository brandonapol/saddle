package acp

import (
	"encoding/json"
	"slices"
	"strings"
)

// part is one thing a tool call would do: an action and its target. A shell
// command line is one part per command in it.
type part struct {
	action, target string
	// opaque is a command whose words do not say what it runs or writes: a
	// substitution or a redirect. Only a rule for every target matches it.
	opaque bool
}

// Permitted decides a permission request from its tool call, as ACP gives
// it. Rules are spelled as the Antigravity CLI spells its own:
// command(<prefix>), mcp(<server>/<tool>), mcp(<server>/*), read_file(*),
// write_file(*), and * for everything. A deny rule that matches any part
// refuses; otherwise every part needs an allow rule.
func Permitted(allow, deny []string, toolCall json.RawMessage) bool {
	parts := parts(toolCall)
	matches := func(rules []string, p part) bool {
		return slices.ContainsFunc(rules, func(rule string) bool { return match(rule, p) })
	}
	if slices.ContainsFunc(parts, func(p part) bool { return matches(deny, p) }) {
		return false
	}
	return !slices.ContainsFunc(parts, func(p part) bool { return !matches(allow, p) })
}

func parts(toolCall json.RawMessage) []part {
	var call struct {
		Name string `json:"name"`
		Kind string `json:"kind"`
		Args struct {
			CommandLine string `json:"CommandLine"`
			ServerName  string `json:"ServerName"`
			ToolName    string `json:"ToolName"`
		} `json:"args"`
	}
	_ = json.Unmarshal(toolCall, &call)
	switch a := call.Args; {
	case a.CommandLine != "":
		var out []part
		if strings.ContainsAny(a.CommandLine, "`<>") || strings.Contains(a.CommandLine, "$(") {
			out = append(out, part{action: "command", opaque: true})
		}
		for _, c := range strings.FieldsFunc(a.CommandLine, func(r rune) bool { return strings.ContainsRune(";|&\n", r) }) {
			if c = strings.TrimSpace(c); c != "" {
				out = append(out, part{action: "command", target: c})
			}
		}
		return out
	case a.ServerName != "" || call.Name == "call_mcp_tool":
		return []part{{action: "mcp", target: a.ServerName + "/" + a.ToolName}}
	}
	switch call.Kind {
	case "read", "search":
		return []part{{action: "read_file"}}
	case "edit", "delete", "move":
		return []part{{action: "write_file"}}
	case "execute": // a command the call does not spell
		return []part{{action: "command", opaque: true}}
	}
	return []part{{action: call.Name}}
}

// said is a tool call in a few words, for the agent that was refused it.
func said(toolCall json.RawMessage) string {
	var call struct {
		Name  string `json:"name"`
		Title string `json:"title"`
		Args  struct {
			CommandLine string `json:"CommandLine"`
		} `json:"args"`
	}
	_ = json.Unmarshal(toolCall, &call)
	for _, s := range []string{call.Args.CommandLine, call.Title, call.Name} {
		if s = strings.Join(strings.Fields(strings.ReplaceAll(s, "`", "'")), " "); s != "" {
			return s[:min(len(s), 200)]
		}
	}
	return "a tool call"
}

func match(rule string, p part) bool {
	if rule == "*" {
		return true
	}
	action, target, ok := strings.Cut(strings.TrimSuffix(rule, ")"), "(")
	switch {
	case !ok || !strings.HasSuffix(rule, ")") || action != p.action:
		return false
	case target == "*":
		return true
	case p.opaque:
		return false
	case action == "command":
		words, want := strings.Fields(p.target), strings.Fields(target)
		return len(want) > 0 && len(words) >= len(want) && slices.Equal(words[:len(want)], want)
	case action == "mcp":
		if server, all := strings.CutSuffix(target, "/*"); all {
			return strings.HasPrefix(p.target, server+"/")
		}
	}
	return target == p.target
}
