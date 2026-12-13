// Package connect writes, and takes out again, what makes the owner's own
// agent CLI session this repo's orchestrator: the CLI's MCP entry for
// `saddle mcp` and the brief as a skill. It writes only inside the repo.
package connect

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// target is where one CLI reads its per-repo MCP servers (JSON with an
// mcpServers object, or TOML with [mcp_servers.<name>]) and its skills, as
// its own `mcp add --scope project` writes them, and what the owner does next.
type target struct{ config, skill, next string }

var targets = map[string]target{
	"claude":      {".mcp.json", ".claude/skills/saddle/SKILL.md", "Start claude in this repo, approve the saddle MCP server when it asks, and say: orchestrate with saddle."},
	"codex":       {".codex/config.toml", ".agents/skills/saddle/SKILL.md", "Start codex in this repo, trust the project when it asks (it reads a project's config only then), and say: orchestrate with saddle."},
	"antigravity": {".agents/mcp_config.json", ".agents/skills/saddle/SKILL.md", "Start agy in this repo, trust the folder when it asks, and say: orchestrate with saddle."},
	"grok":        {".grok/config.toml", ".grok/skills/saddle/SKILL.md", "Start grok in this repo, trust the folder when it asks (it starts a project's servers only then), and say: orchestrate with saddle."},
}

// CLIs are the agent CLIs connect knows.
func CLIs() []string { return slices.Sorted(maps.Keys(targets)) }

// Next is what the owner does after connecting cli.
func Next(cli string) string { return targets[cli].next }

// Server is the MCP entry: the command of `saddle mcp` and its environment.
type Server struct {
	Command string            `json:"command"`
	Args    []string          `json:"args"`
	Env     map[string]string `json:"env"`
}

const name, begin, end = "saddle", "# saddle connect: begin (`saddle connect --remove` takes this block out)\n", "# saddle connect: end\n"

// Skill is the brief as a skill file.
func Skill(brief string) string {
	return "---\nname: " + name + "\ndescription: Orchestrate this repo's saddle workers from this session. Use when the owner asks to work on tickets or tasks in parallel, to spawn, steer or check saddle tasks, to answer a worker's question, or to orchestrate with saddle.\n---\n\n" + brief
}

// entry is config with the saddle server set to srv, or taken out when srv
// is nil, and whether what is left holds nothing.
func (t target) entry(config []byte, srv *Server) (out []byte, empty bool, err error) {
	if !strings.HasSuffix(t.config, ".json") { // a marked block at the end: the line break before it is connect's too
		rest := config
		if i, j := bytes.Index(config, []byte(begin)), bytes.Index(config, []byte(end)); i >= 0 && j > i {
			rest = slices.Concat(bytes.TrimSuffix(config[:i], []byte("\n")), config[j+len(end):])
		} else if srv == nil {
			return config, false, nil // nothing of connect's is in it
		}
		if bytes.Contains(rest, []byte("[mcp_servers."+name+"]")) {
			return nil, false, fmt.Errorf("%s already has a [mcp_servers.%s] that connect did not write: remove it first", t.config, name)
		}
		if srv == nil {
			return rest, len(rest) == 0, nil
		}
		b := bytes.NewBuffer(slices.Clone(rest))
		if len(rest) > 0 {
			b.WriteString("\n")
		}
		args, _ := json.Marshal(srv.Args) // a JSON list of strings is a TOML one
		fmt.Fprintf(b, "%s[mcp_servers.%s]\ncommand = %s\nargs = %s\n\n[mcp_servers.%s.env]\n", begin, name, strconv.Quote(srv.Command), args, name)
		for _, k := range slices.Sorted(maps.Keys(srv.Env)) {
			fmt.Fprintf(b, "%s = %s\n", k, strconv.Quote(srv.Env[k]))
		}
		return append(b.Bytes(), end...), false, nil
	}
	top, servers := map[string]json.RawMessage{}, map[string]json.RawMessage{}
	if len(bytes.TrimSpace(config)) > 0 {
		if err = json.Unmarshal(config, &top); err == nil && top["mcpServers"] != nil {
			err = json.Unmarshal(top["mcpServers"], &servers)
		}
		if err != nil {
			return nil, false, fmt.Errorf("%s: %w", t.config, err)
		}
	}
	if _, ours := servers[name]; !ours && srv == nil {
		return config, false, nil // nothing of connect's is in it
	}
	if delete(servers, name); srv != nil {
		servers[name], _ = json.Marshal(srv)
	}
	top["mcpServers"], _ = json.Marshal(servers)
	out, err = json.MarshalIndent(top, "", "  ")
	return append(out, '\n'), len(top) == 1 && len(servers) == 0, err
}

// Install writes cli's MCP entry and the skill into repo, keeping whatever
// else the CLI's config holds. Installing twice changes nothing more.
func Install(repo, cli string, srv Server, skill string) error {
	t := targets[cli]
	path := filepath.Join(repo, t.config)
	old, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	config, _, err := t.entry(old, &srv)
	for _, f := range []struct{ path, data string }{{path, string(config)}, {filepath.Join(repo, t.skill), skill}} {
		if err == nil {
			err = os.MkdirAll(filepath.Dir(f.path), 0o755)
		}
		if err == nil {
			err = os.WriteFile(f.path, []byte(f.data), 0o644)
		}
	}
	return err
}

// shared reports whether another CLI that reads cli's skill file still has
// connect's entry in its config: codex and antigravity both read .agents/skills.
func shared(repo, cli string) bool {
	for other, t := range targets {
		config, err := os.ReadFile(filepath.Join(repo, t.config))
		if other == cli || t.skill != targets[cli].skill || err != nil {
			continue
		}
		if rest, _, err := t.entry(config, nil); err == nil && !bytes.Equal(rest, config) {
			return true
		}
	}
	return false
}

// Remove undoes Install: it takes the saddle entry out of cli's config and
// removes the skill, unless another connected CLI reads the same file, then
// a config that holds nothing else and the
// directories above the two that are left empty. Whatever else the repo
// held stays as it was.
func Remove(repo, cli string) error {
	t := targets[cli]
	path, skill := filepath.Join(repo, t.config), filepath.Join(repo, t.skill)
	old, err := os.ReadFile(path)
	if err == nil {
		var rest []byte
		var empty bool
		if rest, empty, err = t.entry(old, nil); err == nil && empty {
			err = os.Remove(path)
		} else if err == nil && !bytes.Equal(rest, old) {
			err = os.WriteFile(path, rest, 0o644)
		}
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if shared(repo, cli) {
		skill = "" // another connected CLI reads the same file
	} else if err := os.Remove(skill); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, p := range []string{skill, path} {
		for d := filepath.Dir(p); p != "" && d != repo && os.Remove(d) == nil; d = filepath.Dir(d) { // one that holds anything stays
		}
	}
	return nil
}
