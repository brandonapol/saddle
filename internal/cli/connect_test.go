package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/brandonapol/saddle/internal/core"
	"github.com/brandonapol/saddle/internal/store"
)

// `connect <cli>` writes that CLI's MCP entry for `saddle mcp` as the
// orchestrator and the brief as a skill into the repo, makes the
// orchestrator's task, and records what it created; `connect --remove`
// leaves the repo as it was. The home directory is never touched.
func TestConnectWritesEachCLIsFilesInTheRepoAndRemoveTakesThemOut(t *testing.T) {
	if c := commands["connect"]; c.Run == nil {
		t.Fatal("connect is not registered: the placeholder is standing in")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
	for cli, files := range map[string][2]string{
		"antigravity": {".agents/mcp_config.json", ".agents/skills/saddle/SKILL.md"},
		"claude":      {".mcp.json", ".claude/skills/saddle/SKILL.md"},
		"codex":       {".codex/config.toml", ".agents/skills/saddle/SKILL.md"},
		"grok":        {".grok/config.toml", ".grok/skills/saddle/SKILL.md"},
	} {
		repo := t.TempDir()
		dir := filepath.Join(repo, store.StateDir)
		s := open(t, dir)
		out := ok(t, "connect", cli, "--state", dir)
		if !strings.Contains(out, cli+" is connected in "+repo) || !strings.Contains(out, "saddle connect --remove "+cli) {
			t.Errorf("connect %s said %q", cli, out)
		}
		config, err := os.ReadFile(filepath.Join(repo, files[0]))
		self, _ := os.Executable()
		for _, want := range []string{self, `"mcp"`, "SADDLE_ROLE", `"orchestrator"`, "SADDLE_STATE", dir} {
			if err != nil || !strings.Contains(string(config), want) {
				t.Errorf("%s: %s does not hold %s (%v):\n%s", cli, files[0], want, err, config)
			}
		}
		if skill, err := os.ReadFile(filepath.Join(repo, files[1])); err != nil || !strings.HasSuffix(string(skill), core.Brief()) {
			t.Errorf("%s: %s is not the brief (%v)", cli, files[1], err)
		}
		if got := task(t, s, 1); got.Role != core.Orchestrator {
			t.Errorf("%s: connect made no orchestrator task: t1 is %+v", cli, got)
		}
		ok(t, "connect", cli, "--state", dir) // again: nothing more to write
		if out := ok(t, "connect", "--remove", cli, "--state", dir); !strings.Contains(out, cli+" is no longer connected") {
			t.Errorf("connect --remove %s said %q", cli, out)
		}
		if left, _ := os.ReadDir(repo); len(left) != 1 || left[0].Name() != store.StateDir {
			t.Errorf("%s: after --remove the repo holds %v; want only %s", cli, left, store.StateDir)
		}
	}
	if left, _ := os.ReadDir(home); len(left) != 0 {
		t.Errorf("connect wrote in the home directory: %v", left)
	}
	dir := filepath.Join(t.TempDir(), store.StateDir)
	open(t, dir)
	for args, says := range map[string]string{"connect": "usage: saddle connect [--remove] antigravity|claude|codex|grok", "connect vim": `"vim" is not a CLI saddle connects`} {
		if errs := fails(t, 2, append(strings.Fields(args), "--state", dir)...); !strings.Contains(errs, says) {
			t.Errorf("saddle %s said %q; want %q", args, errs, says)
		}
	}
}

// The owner's first message to "orchestrator" makes its task: that is the
// chat, and the row is what wakes it.
func TestAMessageToTheOrchestratorMakesItsTaskOnFirstUse(t *testing.T) {
	dir := filepath.Join(t.TempDir(), store.StateDir)
	s := open(t, dir)
	if out := ok(t, "message", "orchestrator", "work", "on", "these", "two", "--state", dir); !strings.Contains(out, "message queued for t1 (ready: wake)") {
		t.Errorf("message said %q", out)
	}
	ok(t, "message", "orchestrator", "and a third", "--state", dir)
	err := s.Tx(context.Background(), func(x *store.Tx) error {
		msgs, err := x.Pending(1)
		if len(msgs) != 2 || msgs[0].Body != "work on these two" || msgs[0].Sender != "owner" {
			t.Errorf("the orchestrator's inbox is %+v; want the owner's two messages", msgs)
		}
		if _, err := x.Task(2); err == nil {
			t.Error("a second message made a second task")
		}
		return err
	})
	if err != nil || task(t, s, 1).Role != core.Orchestrator {
		t.Errorf("t1 is %+v (%v); want the orchestrator", task(t, s, 1), err)
	}
}
