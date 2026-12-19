package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/brandonapol/saddle/internal/config"
)

func TestConfigSetsAKeyAndKeepsTheComments(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(path, []byte(config.Template()), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := ok(t, "config", "--state", dir, "orchestrator.provider"); got != "\n" {
		t.Errorf("an unset key printed %q", got)
	}
	ok(t, "config", "--state", dir, "orchestrator.provider", "codex")
	ok(t, "config", "--state", dir, "route.hard", "claude:opus, codex:sol")
	text, _ := os.ReadFile(path)
	want := strings.Replace(config.Template(), `#provider = "claude"`, `provider = "codex"`, 1)
	want = strings.Replace(want, `#hard = ["claude:opus", "codex:sol"]`, `hard = ["claude:opus", "codex:sol"]`, 1)
	if string(text) != want {
		t.Errorf("the file is not the template with two lines turned on:\n%s", text)
	}
	c, err := config.Load(dir)
	if err != nil || c.Orchestrator.Provider != "codex" || len(c.Route.Hard) != 2 {
		t.Errorf("it loads as %+v, %v", c.Orchestrator, err)
	}
	if got := ok(t, "config", "--state", dir, "orchestrator.provider"); got != "codex\n" {
		t.Errorf("printed %q", got)
	}
	if list := ok(t, "config", "--state", dir); !strings.Contains(list, "orchestrator.provider = \"codex\"\n") || !strings.Contains(list, "limits.workers = 4\n") {
		t.Errorf("the listing:\n%s", list)
	}
	ok(t, "config", "--state", dir, "--unset", "route.hard")
	if text, _ := os.ReadFile(path); strings.Contains(string(text), "\nhard =") {
		t.Errorf("--unset left the key set")
	}
}

func TestConfigRefusesABadValueAndLeavesTheFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(path, []byte(config.Template()), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range [][]string{{"turn.grace", "soon"}, {"orchestrator.provider", "nobody"}, {"turn.nap", "1m"}, {"turn.nap"}} {
		msg := fails(t, 1, append([]string{"config", "--state", dir}, c...)...)
		if !strings.Contains(msg, c[0]) {
			t.Errorf("config %v: stderr %q does not name the key", c, msg)
		}
	}
	if text, _ := os.ReadFile(path); string(text) != config.Template() {
		t.Error("a refused value changed the file")
	}
}
