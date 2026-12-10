// Copyright the LoadWave Authors.
// SPDX-License-Identifier: AGPL-3.0-or-later

package loadwave

import (
	"context"
	"maps"
)

// Vars are the run's settings for Go scenarios: the configuration's `vars`
// block, with any `--var name=value` given on the command line applied over
// it.
//
// They exist so that one compiled binary can be pointed at different tenants,
// fixtures or feature switches without a rebuild, and so that those settings
// reach every worker on every host. Environment variables do neither: they are
// read on whichever machine the worker happens to run, not the one the
// operator started the test from.
//
// Vars are fixed for the length of a run and shared by every virtual user, so
// a Vars value must be treated as read-only.
type Vars map[string]string

// Get returns the named setting, or "" when it is not set.
func (v Vars) Get(name string) string { return v[name] }

// Lookup returns the named setting and whether it was set at all, for the
// scenarios where an empty value and a missing one mean different things.
func (v Vars) Lookup(name string) (string, bool) {
	value, ok := v[name]
	return value, ok
}

// varsKey is the context key Vars travel under.
type varsKey struct{}

// WithVars returns a context carrying vars. The engine attaches the run's
// settings to the context every scenario hook receives; this is exported so
// that a scenario's own unit test can do the same.
func WithVars(ctx context.Context, vars Vars) context.Context {
	return context.WithValue(ctx, varsKey{}, vars)
}

// VarsFrom returns the run's settings carried by ctx.
//
// It is the way to reach them from Setup and Teardown, which run once per
// worker process and have no VU. Inside OnVUStart, Run and OnVUStop, VU.Var
// says the same thing more briefly. Never nil: a context without settings
// yields an empty Vars, so a lookup needs no guard.
func VarsFrom(ctx context.Context) Vars {
	if vars, ok := ctx.Value(varsKey{}).(Vars); ok && vars != nil {
		return vars
	}
	return Vars{}
}

// Var returns the run setting called name, or "" when it is not set.
func (vu *VU) Var(name string) string { return vu.vars[name] }

// LookupVar returns the run setting called name and whether it was set.
func (vu *VU) LookupVar(name string) (string, bool) {
	value, ok := vu.vars[name]
	return value, ok
}

// Vars returns a copy of every run setting this VU can see. A copy, because
// the underlying map is shared by every VU on the process.
func (vu *VU) Vars() Vars {
	if vu.vars == nil {
		return Vars{}
	}
	return maps.Clone(vu.vars)
}
