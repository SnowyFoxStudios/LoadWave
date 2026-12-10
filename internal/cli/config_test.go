// Copyright the LoadWave Authors.
// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"maps"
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

func TestParseThreshold(t *testing.T) {
	t.Parallel()

	cases := []struct {
		spec string
		want scenario.Threshold
	}{
		{
			spec: "http_req_duration:p95<500",
			want: scenario.Threshold{Metric: "http_req_duration", Stat: "p95", Op: "<", Value: 500},
		},
		{
			spec: "http_req_failed:rate<=0.01",
			want: scenario.Threshold{Metric: "http_req_failed", Stat: "rate", Op: "<=", Value: 0.01},
		},
		{
			// Braces inside the request name must not end the selector.
			spec: "http_req_duration{name:PATCH /docs/{id}}:p95<300",
			want: scenario.Threshold{
				Metric: "http_req_duration", Stat: "p95", Op: "<", Value: 300,
				Tags: map[string]string{"name": "PATCH /docs/{id}"},
			},
		},
		{
			spec: "http_req_duration{name:GET /a/{x}/b/{y}, status:200}:p99 >= 1.5",
			want: scenario.Threshold{
				Metric: "http_req_duration", Stat: "p99", Op: ">=", Value: 1.5,
				Tags: map[string]string{"name": "GET /a/{x}/b/{y}", "status": "200"},
			},
		},
		{
			// A colon inside a tag value belongs to the value.
			spec: "http_reqs{name:GET https://api/x}:count>10",
			want: scenario.Threshold{
				Metric: "http_reqs", Stat: "count", Op: ">", Value: 10,
				Tags: map[string]string{"name": "GET https://api/x"},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.spec, func(t *testing.T) {
			t.Parallel()
			got, err := parseThreshold(tc.spec)
			if err != nil {
				t.Fatalf("parseThreshold: %v", err)
			}
			if got.Metric != tc.want.Metric || got.Stat != tc.want.Stat || got.Op != tc.want.Op ||
				got.Value != tc.want.Value || !maps.Equal(got.Tags, tc.want.Tags) {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestParseThresholdRejectsMalformedSelectors(t *testing.T) {
	t.Parallel()

	for _, spec := range []string{
		"http_req_duration",                        // no stat at all
		"http_req_duration{name:GET /:p95<300",     // unclosed selector
		"http_req_duration{name:GET /}p95<300",     // no colon after the selector
		"http_req_duration{}:p95<300",              // empty selector
		"http_req_duration{name}:p95<300",          // tag without a value
		"http_req_duration{name:}:p95<300",         // empty value
		"http_req_duration{:GET /}:p95<300",        // empty name
		"http_req_duration{name:a,name:b}:p95<300", // duplicate tag
		"{name:GET /}:p95<300",                     // no metric
		"http_req_duration{name:GET /}:p95~300",    // no operator
		"http_req_duration{name:GET /}:p95<fast",   // not a number
	} {
		t.Run(spec, func(t *testing.T) {
			t.Parallel()
			if got, err := parseThreshold(spec); err == nil {
				t.Fatalf("accepted as %+v", got)
			}
		})
	}
}

// One --threshold flag may still carry several thresholds separated by
// commas, but a comma inside a selector belongs to the selector.
func TestApplyThresholdsSplitsOnlyOutsideSelectors(t *testing.T) {
	t.Parallel()

	f := &planFlags{thresholds: []string{
		"http_req_duration{name:GET /,status:200}:p95<300,http_req_failed:rate<0.01",
		"http_reqs:count>1",
	}}
	cfg := &scenario.Config{}
	if err := f.applyThresholds(cfg); err != nil {
		t.Fatalf("applyThresholds: %v", err)
	}
	if len(cfg.Thresholds) != 3 {
		t.Fatalf("got %d thresholds: %+v", len(cfg.Thresholds), cfg.Thresholds)
	}
	if want := map[string]string{"name": "GET /", "status": "200"}; !maps.Equal(cfg.Thresholds[0].Tags, want) {
		t.Errorf("selector = %v, want %v", cfg.Thresholds[0].Tags, want)
	}
	if cfg.Thresholds[1].Metric != "http_req_failed" || cfg.Thresholds[2].Metric != "http_reqs" {
		t.Errorf("thresholds = %+v", cfg.Thresholds)
	}
}

func TestStopOnThresholdFailureFlag(t *testing.T) {
	t.Parallel()

	cfg := &scenario.Config{}
	if err := parsePlanFlags(t).apply(cfg); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if cfg.StopOnThresholdFailure {
		t.Fatal("stopping on threshold failure is on without the flag")
	}

	if err := parsePlanFlags(t, "--stop-on-threshold-failure").apply(cfg); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if !cfg.StopOnThresholdFailure {
		t.Fatal("--stop-on-threshold-failure did not turn it on")
	}

	// The flag only ever turns it on: a file asking for it keeps it.
	fromFile := &scenario.Config{StopOnThresholdFailure: true}
	if err := parsePlanFlags(t).apply(fromFile); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if !fromFile.StopOnThresholdFailure {
		t.Error("the file's stopOnThresholdFailure was dropped")
	}
}
