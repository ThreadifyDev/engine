package config

import (
	"testing"

	"github.com/spf13/viper"
)

func TestRulesProfileDecisionsModeConfig(t *testing.T) {
	t.Setenv("RULES_PROFILE_DECISIONS", "")
	cfg, err := runtimeConfig(t, "runtime_mode: combined\n")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Rules.ProfileDecisions != ProfileDecisionsModeObserve {
		t.Fatalf("expected default %q, got %q", ProfileDecisionsModeObserve, cfg.Rules.ProfileDecisions)
	}

	cfg, err = runtimeConfig(t, "rules:\n  profile_decisions: ENFORCE\n")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Rules.ProfileDecisions != ProfileDecisionsModeEnforce {
		t.Fatalf("expected yaml %q, got %q", ProfileDecisionsModeEnforce, cfg.Rules.ProfileDecisions)
	}

	t.Setenv("RULES_PROFILE_DECISIONS", " enforce ")
	cfg, err = LoadFromViper(viper.New())
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Rules.ProfileDecisions != ProfileDecisionsModeEnforce {
		t.Fatalf("expected env %q, got %q", ProfileDecisionsModeEnforce, cfg.Rules.ProfileDecisions)
	}

	for _, bad := range []string{"shadow", "dry-run", "off"} {
		t.Setenv("RULES_PROFILE_DECISIONS", "")
		if _, err := runtimeConfig(t, "rules:\n  profile_decisions: "+bad+"\n"); err == nil {
			t.Fatalf("accepted invalid rules.profile_decisions: %s", bad)
		}
	}
}
