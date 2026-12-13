package config

import (
	"strings"
	"testing"
)

func TestTheOrchestratorsProviderAndModel(t *testing.T) {
	c, err := load(t, "[orchestrator]\nprovider = \"codex\"\nmodel = \"luna\"\n")
	if err != nil || c.Orchestrator.Provider != "codex" || c.Orchestrator.Model != "luna" {
		t.Errorf("[orchestrator] = %+v, %v; want codex and luna", c.Orchestrator, err)
	}
	if c, err = load(t, "[orchestrator]\nprovider = \"local\"\n[providers.local]\nverified = true\n"); err != nil || c.Orchestrator.Provider != "local" {
		t.Errorf("a provider with its own table: %+v, %v", c.Orchestrator, err)
	}
	if c, err = load(t, ""); err != nil || c.Orchestrator.Provider != "" || c.Orchestrator.Model != "" {
		t.Errorf("unset, [orchestrator] = %+v, %v; want nothing: it is routed like a standard task", c.Orchestrator, err)
	}
	_, err = load(t, "[orchestrator]\nprovider = \"gemini\"\n")
	for _, want := range []string{`orchestrator.provider = "gemini"`, "antigravity, claude, codex, grok", "config.toml"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("a provider saddle does not know: error %v does not contain %q", err, want)
		}
	}
}
