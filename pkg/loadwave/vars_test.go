// Copyright the LoadWave Authors.
// SPDX-License-Identifier: AGPL-3.0-or-later

package loadwave_test

import (
	"context"
	"testing"

	"github.com/SnowyFoxStudios/LoadWave/pkg/loadwave"
)

func TestVUExposesTheRunsVars(t *testing.T) {
	t.Parallel()

	vars := loadwave.Vars{"tenant": "acme", "empty": ""}
	vu := loadwave.NewVU(loadwave.VUConfig{ID: 1, Vars: vars})

	if got := vu.Var("tenant"); got != "acme" {
		t.Errorf("Var(tenant) = %q, want acme", got)
	}
	if got := vu.Var("missing"); got != "" {
		t.Errorf("Var(missing) = %q, want empty", got)
	}

	// An empty value and an absent one are different answers, and a
	// scenario choosing a default needs to tell them apart.
	if value, ok := vu.LookupVar("empty"); !ok || value != "" {
		t.Errorf("LookupVar(empty) = %q, %v; want \"\", true", value, ok)
	}
	if _, ok := vu.LookupVar("missing"); ok {
		t.Error("LookupVar(missing) reported a setting that was never made")
	}

	// The map is shared by every VU on the process; a scenario scribbling on
	// what Vars returns must not change what the others see.
	copied := vu.Vars()
	copied["tenant"] = "changed"
	if got := vu.Var("tenant"); got != "acme" {
		t.Errorf("mutating Vars() leaked into the VU: Var(tenant) = %q", got)
	}
}

func TestVUWithoutVarsIsSafe(t *testing.T) {
	t.Parallel()

	vu := loadwave.NewVU(loadwave.VUConfig{ID: 1})
	if got := vu.Var("anything"); got != "" {
		t.Errorf("Var on a VU without vars = %q", got)
	}
	if got := vu.Vars(); got == nil || len(got) != 0 {
		t.Errorf("Vars() on a VU without vars = %#v, want an empty, non-nil map", got)
	}
}

func TestVarsTravelOnTheContext(t *testing.T) {
	t.Parallel()

	// Setup has no VU, so the context is its only way to the settings.
	ctx := loadwave.WithVars(context.Background(), loadwave.Vars{"seed": "42"})
	vars := loadwave.VarsFrom(ctx)
	if got := vars.Get("seed"); got != "42" {
		t.Errorf("Get(seed) = %q, want 42", got)
	}
	if _, ok := vars.Lookup("other"); ok {
		t.Error("Lookup(other) found a setting that was never made")
	}

	// A context that never had any still yields something to look up in.
	bare := loadwave.VarsFrom(context.Background())
	if bare == nil || bare.Get("seed") != "" {
		t.Errorf("VarsFrom(background) = %#v, want an empty, non-nil Vars", bare)
	}
}
