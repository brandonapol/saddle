package connect

import (
	"encoding/json"
	"flag"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
	"github.com/brandonapol/saddle/internal/core"
)

var update = flag.Bool("update", false, "rewrite ../../plugin/skills/saddle/SKILL.md from the brief")

var server = Server{Command: "/opt/saddle 2/saddle", Args: []string{"mcp"},
	Env: map[string]string{"SADDLE_ROLE": "orchestrator", "SADDLE_STATE": `/repo/with "quotes"/.saddle`}}

// tree is every file and directory under root, with each file's content.
func tree(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || path == root {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		if out[rel] = "<dir>"; !d.IsDir() {
			data, err := os.ReadFile(path)
			out[rel] = string(data)
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func put(t *testing.T, root, rel, content string) {
	t.Helper()
	path := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// entry reads the saddle server back out of a CLI's config, as that CLI's
// own format has it.
func entry(t *testing.T, cli, config string) (got Server) {
	t.Helper()
	var servers map[string]Server
	if cli == "claude" || cli == "antigravity" {
		var file struct {
			Servers map[string]Server `json:"mcpServers"`
		}
		if err := json.Unmarshal([]byte(config), &file); err != nil {
			t.Fatalf("%s's config is not JSON: %v\n%s", cli, err, config)
		}
		servers = file.Servers
	} else {
		var file struct {
			Servers map[string]struct {
				Command string
				Args    []string
				Env     map[string]string
			} `toml:"mcp_servers"`
			Rest map[string]any `toml:"model_providers"`
		}
		if _, err := toml.Decode(config, &file); err != nil {
			t.Fatalf("%s's config is not TOML: %v\n%s", cli, err, config)
		}
		servers = map[string]Server{}
		for k, v := range file.Servers {
			servers[k] = Server(v)
		}
	}
	return servers["saddle"]
}

// In an empty repo, connect writes each CLI's MCP entry and the skill where
// that CLI reads them, and --remove leaves the repo as it was: no file and
// no directory of connect's is left. Nothing outside the repo is touched.
func TestConnectWritesAndRemovesEachCLIsConfigInAnEmptyRepo(t *testing.T) {
	files := map[string][2]string{
		"antigravity": {".agents/mcp_config.json", ".agents/skills/saddle/SKILL.md"},
		"claude":      {".mcp.json", ".claude/skills/saddle/SKILL.md"},
		"codex":       {".codex/config.toml", ".agents/skills/saddle/SKILL.md"},
		"grok":        {".grok/config.toml", ".grok/skills/saddle/SKILL.md"},
	}
	if got := CLIs(); len(got) != len(files) {
		t.Fatalf("CLIs() = %v; the test knows %d", got, len(files))
	}
	for _, cli := range CLIs() {
		home, repo := t.TempDir(), t.TempDir()
		t.Setenv("HOME", home)
		skill := Skill(core.Brief())
		if err := Install(repo, cli, server, skill); err != nil {
			t.Fatal(err)
		}
		got := tree(t, repo)
		if got[files[cli][1]] != skill || !strings.HasPrefix(skill, "---\nname: saddle\ndescription: ") {
			t.Errorf("%s: the skill at %s is not the brief with a skill's front matter", cli, files[cli][1])
		}
		if srv := entry(t, cli, got[files[cli][0]]); srv.Command != server.Command || !slices.Equal(srv.Args, server.Args) ||
			srv.Env["SADDLE_ROLE"] != "orchestrator" || srv.Env["SADDLE_STATE"] != server.Env["SADDLE_STATE"] || len(srv.Env) != 2 {
			t.Errorf("%s: the MCP entry in %s reads back as %+v; want %+v\n%s", cli, files[cli][0], srv, server, got[files[cli][0]])
		}
		if err := Install(repo, cli, server, skill); err != nil || len(tree(t, repo)) != len(got) || tree(t, repo)[files[cli][0]] != got[files[cli][0]] {
			t.Errorf("%s: a second Install failed (%v) or changed the repo", cli, err)
		}
		if err := Remove(repo, cli); err != nil {
			t.Fatal(err)
		}
		if left := tree(t, repo); len(left) != 0 {
			t.Errorf("%s: after Remove the repo still holds %v", cli, left)
		}
		if err := Remove(repo, cli); err != nil {
			t.Errorf("%s: a second Remove failed: %v", cli, err)
		}
		if out := tree(t, home); len(out) != 0 {
			t.Errorf("%s: connect wrote outside the repo, in the home directory: %v", cli, out)
		}
	}
}

// In a repo that already has the CLI's config, other servers and skills,
// connect adds its own and --remove takes out exactly that: every other
// file is byte for byte what it was, and the config holds what it held.
func TestConnectKeepsAndRestoresWhatTheRepoAlreadyHad(t *testing.T) {
	const otherTOML = "model = \"x\"\n\n[mcp_servers.other]\ncommand = \"other\"\n\n[model_providers.p]\nname = \"p\""
	const otherJSON = `{"mcpServers":{"other":{"command":"other","args":["a"]}},"note":"kept"}`
	isJSON := func(cli string) bool { return cli == "claude" || cli == "antigravity" }
	for cli, c := range map[string]struct{ config, had, skills string }{
		"antigravity": {".agents/mcp_config.json", otherJSON, ".agents/skills/mine/SKILL.md"},
		"claude":      {".mcp.json", otherJSON, ".claude/skills/mine/SKILL.md"},
		"codex":       {".codex/config.toml", otherTOML, ".agents/skills/mine/SKILL.md"},
		"grok":        {".grok/config.toml", otherTOML + "\n", ".grok/skills/mine/SKILL.md"},
	} {
		repo := t.TempDir()
		put(t, repo, c.config, c.had)
		put(t, repo, c.skills, "mine")
		before := tree(t, repo)
		if err := Install(repo, cli, server, "the skill"); err != nil {
			t.Fatal(err)
		}
		with := tree(t, repo)[c.config]
		if srv := entry(t, cli, with); srv.Command != server.Command {
			t.Errorf("%s: the entry reads back as %+v\n%s", cli, srv, with)
		}
		if !strings.Contains(with, "other") || !strings.Contains(with, map[bool]string{true: `"note"`, false: "[model_providers.p]"}[isJSON(cli)]) {
			t.Errorf("%s: what the config held is gone:\n%s", cli, with)
		}
		if err := Remove(repo, cli); err != nil {
			t.Fatal(err)
		}
		after := tree(t, repo)
		if isJSON(cli) { // JSON is written again: the same value, not the same bytes
			var was, is any
			_ = json.Unmarshal([]byte(before[c.config]), &was)
			if err := json.Unmarshal([]byte(after[c.config]), &is); err != nil || !slices.Equal(marshal(was), marshal(is)) {
				t.Errorf("%s: %s was %s and is %s (%v)", cli, c.config, before[c.config], after[c.config], err)
			}
			after[c.config] = before[c.config]
		}
		if len(after) != len(before) {
			t.Errorf("%s: the repo had %d entries and has %d", cli, len(before), len(after))
		}
		for path, was := range before {
			if after[path] != was {
				t.Errorf("%s: %s was %q and is %q", cli, path, was, after[path])
			}
		}
	}
}

func marshal(v any) []byte {
	data, _ := json.Marshal(v)
	return data
}

// A [mcp_servers.saddle] the owner wrote is not connect's to replace or to
// remove, a config that does not parse is left alone, and Remove in a repo
// that was never connected changes nothing.
func TestConnectLeavesAloneWhatItDidNotWrite(t *testing.T) {
	repo := t.TempDir()
	put(t, repo, ".codex/config.toml", "[mcp_servers.saddle]\ncommand = \"mine\"\n")
	put(t, repo, ".mcp.json", "{not json")
	put(t, repo, ".grok/config.toml", "")
	before := tree(t, repo)
	if err := Install(repo, "codex", server, "s"); err == nil || !strings.Contains(err.Error(), "connect did not write") {
		t.Errorf("Install over the owner's own entry: %v", err)
	}
	if err := Install(repo, "claude", server, "s"); err == nil {
		t.Error("Install into a .mcp.json that is not JSON did not fail")
	}
	if err := Remove(repo, "claude"); err == nil {
		t.Error("Remove from a .mcp.json that is not JSON did not fail")
	}
	for _, cli := range []string{"codex", "grok"} { // the owner's own entry, and an empty config that was there
		if err := Remove(repo, cli); err != nil {
			t.Errorf("Remove %s, which was never connected: %v", cli, err)
		}
	}
	if after := tree(t, repo); len(after) != len(before) || after[".codex/config.toml"] != before[".codex/config.toml"] || after[".mcp.json"] != "{not json" {
		t.Errorf("the repo was %v and is %v; want it unchanged", before, after)
	}
	repo = t.TempDir()
	put(t, repo, ".mcp.json", `{"mcpServers":{"other":{"command":"x"}}}`)
	for _, cli := range CLIs() {
		if err := Remove(repo, cli); err != nil {
			t.Errorf("Remove %s in a repo that was never connected: %v", cli, err)
		}
	}
	if left := tree(t, repo); len(left) != 1 || left[".mcp.json"] != `{"mcpServers":{"other":{"command":"x"}}}` {
		t.Errorf("Remove in a repo that was never connected left %v; want its .mcp.json as it was", left)
	}
}

// The Claude Code plugin is the same thing packaged: its skill is the brief
// as connect installs it, and its MCP entry is the orchestrator's. Run with
// -update after the brief changes.
func TestThePluginHoldsTheSameSkillAndTheOrchestratorsServer(t *testing.T) {
	plugin := filepath.Join("..", "..", "plugin")
	skill := filepath.Join(plugin, "skills", "saddle", "SKILL.md")
	want := Skill(core.Brief())
	if *update {
		if err := os.WriteFile(skill, []byte(want), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := os.ReadFile(skill); err != nil || string(got) != want {
		t.Errorf("%s is not the brief as a skill (%v): run go test ./internal/connect -update", skill, err)
	}
	data, err := os.ReadFile(filepath.Join(plugin, ".mcp.json"))
	if err != nil {
		t.Fatal(err)
	}
	if srv := entry(t, "claude", string(data)); srv.Command != "saddle" || !slices.Equal(srv.Args, []string{"mcp"}) || srv.Env["SADDLE_ROLE"] != core.Orchestrator || len(srv.Env) != 1 {
		t.Errorf("the plugin's MCP entry is %+v; want saddle mcp as the orchestrator, and no task or state named", srv)
	}
	var manifest struct{ Name, Description, Version string }
	data, err = os.ReadFile(filepath.Join(plugin, ".claude-plugin", "plugin.json"))
	if err == nil {
		err = json.Unmarshal(data, &manifest)
	}
	if err != nil || manifest.Name == "" || manifest.Description == "" || manifest.Version == "" {
		t.Errorf("the plugin's manifest is %+v (%v); want a name, a description and a version", manifest, err)
	}
}

// codex and antigravity read their skills from the same directory, so the
// two share one skill file: taking one CLI out leaves the file for the
// other, and taking out the last removes it.
func TestRemoveKeepsASkillAnotherConnectedCLIReads(t *testing.T) {
	const skill = ".agents/skills/saddle/SKILL.md"
	for _, order := range [][2]string{{"codex", "antigravity"}, {"antigravity", "codex"}} {
		repo := t.TempDir()
		for _, cli := range order {
			if err := Install(repo, cli, server, "the skill"); err != nil {
				t.Fatal(err)
			}
		}
		if err := Remove(repo, order[0]); err != nil {
			t.Fatal(err)
		}
		left := tree(t, repo)
		if _, gone := left[targets[order[0]].config]; left[skill] != "the skill" || left[targets[order[1]].config] == "" || gone {
			t.Errorf("after removing %s, with %s still connected, the repo holds %v; want %s's config and the skill", order[0], order[1], left, order[1])
		}
		if err := Remove(repo, order[1]); err != nil {
			t.Fatal(err)
		}
		if left := tree(t, repo); len(left) != 0 {
			t.Errorf("after removing both the repo still holds %v", left)
		}
	}
}
