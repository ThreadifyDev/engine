package config

import "testing"

func TestRulesEngineDefaultsToCodeRulebooks(t *testing.T) {
	cfg, err := runtimeConfig(t, "runtime_mode: combined\n")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Rules.Engine != RulesEngineCode {
		t.Fatalf("loaded configs should use code rulebooks, got %q", cfg.Rules.Engine)
	}
}

func TestRulesEngineRejectsLegacyAndUnknownValues(t *testing.T) {
	for _, value := range []string{"gherkin", "lua", "unknown"} {
		if _, err := runtimeConfig(t, "rules:\n  engine: "+value+"\n"); err == nil {
			t.Fatalf("accepted rules.engine: %s", value)
		}
	}
}
