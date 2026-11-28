package config

import "testing"

func TestRulesEngineDefaultsToCodeRulebooks(t *testing.T) {
	cfg, err := runtimeConfig(t, "runtime_mode: combined\n")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Rules.Engine != RulesEngineCode || !cfg.Rules.CodeRulebooks() {
		t.Fatalf("loaded configs should use code rulebooks, got %q", cfg.Rules.Engine)
	}
	if !(RulesConfig{}).CodeRulebooks() {
		t.Fatal("empty RulesConfig should use code rulebooks")
	}
}

func TestRulesEngineRejectsLegacyAndUnknownValues(t *testing.T) {
	for _, value := range []string{"gherkin", "lua", "unknown"} {
		if _, err := runtimeConfig(t, "rules:\n  engine: "+value+"\n"); err == nil {
			t.Fatalf("accepted rules.engine: %s", value)
		}
	}
}
