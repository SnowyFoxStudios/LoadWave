// Copyright the LoadWave Authors.
// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"testing"

	"github.com/spf13/pflag"

	"github.com/SnowyFoxStudios/LoadWave/internal/scenario"
)

// parsePlanFlags registers the plan flags on a fresh set and parses args.
func parsePlanFlags(t *testing.T, args ...string) *planFlags {
	t.Helper()

	var f planFlags
	flags := pflag.NewFlagSet("test", pflag.ContinueOnError)
	f.register(flags)
	if err := flags.Parse(args); err != nil {
		t.Fatalf("parse %v: %v", args, err)
	}
	return &f
}

func TestVarFlagOverridesTheFile(t *testing.T) {
	t.Parallel()

	cfg := &scenario.Config{
		Vars: map[string]string{"tenant": "from-file", "kept": "yes"},
		Scenarios: []scenario.ScenarioConfig{
			{Name: "browse", Vars: map[string]string{"tenant": "scenario-own"}},
		},
	}

	f := parsePlanFlags(t,
		"--var", "tenant=from-flag",
		// A comma must survive: a slice flag would split this in two.
		"--var", "ids=1,2,3",
		// So must an equals sign in the value, and its surrounding spaces.
		"--var", "query= a=b ",
	)
	if err := f.apply(cfg); err != nil {
		t.Fatalf("apply: %v", err)
	}

	want := map[string]string{
		"tenant": "from-flag",
		"kept":   "yes",
		"ids":    "1,2,3",
		"query":  " a=b ",
	}
	for name, value := range want {
		if got := cfg.Vars[name]; got != value {
			t.Errorf("vars[%s] = %q, want %q", name, got, value)
		}
	}

	// Otherwise the scenario's own declaration would shadow the flag for
	// that scenario, and the operator's override would silently not apply.
	if got := cfg.Scenarios[0].Vars["tenant"]; got != "from-flag" {
		t.Errorf("scenario vars[tenant] = %q, want from-flag", got)
	}
}

func TestVarFlagRejectsMalformedSettings(t *testing.T) {
	t.Parallel()

	for _, raw := range []string{"noequals", "=value", " =value", "two words=x"} {
		f := parsePlanFlags(t, "--var", raw)
		if err := f.apply(&scenario.Config{}); err == nil {
			t.Errorf("--var %q was accepted", raw)
		}
	}
}
