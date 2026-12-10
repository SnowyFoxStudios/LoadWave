// Copyright the LoadWave Authors.
// SPDX-License-Identifier: AGPL-3.0-or-later

package engine

import (
	"context"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/durationpb"

	loadwavev1 "github.com/SnowyFoxStudios/LoadWave/gen/loadwave/v1"
	"github.com/SnowyFoxStudios/LoadWave/internal/metrics"
	"github.com/SnowyFoxStudios/LoadWave/pkg/loadwave"
)

func TestEngineHandsVarsToEveryHook(t *testing.T) {
	t.Parallel()

	var (
		mu                     sync.Mutex
		fromSetup, fromRun     string
		fromRunCtx, fromVUStop string
	)

	registry := loadwave.NewRegistry()
	registry.MustRegister(loadwave.Scenario{
		Name: "vars",
		Setup: func(ctx context.Context) error {
			mu.Lock()
			defer mu.Unlock()
			fromSetup = loadwave.VarsFrom(ctx).Get("tenant")
			return nil
		},
		Run: func(ctx context.Context, vu *loadwave.VU) error {
			mu.Lock()
			defer mu.Unlock()
			fromRun = vu.Var("tenant")
			fromRunCtx = loadwave.VarsFrom(ctx).Get("tenant")
			return nil
		},
		OnVUStop: func(ctx context.Context, _ *loadwave.VU) error {
			mu.Lock()
			defer mu.Unlock()
			fromVUStop = loadwave.VarsFrom(ctx).Get("tenant")
			return nil
		},
	})

	factory, err := loadwave.NewHTTPClientFactory(loadwave.HTTPOptions{NoBetweenRequests: true})
	if err != nil {
		t.Fatalf("NewHTTPClientFactory: %v", err)
	}
	t.Cleanup(factory.Close)

	eng, err := New(Config{
		RunID:  "run",
		NodeID: "node",
		Plan: &loadwavev1.TestPlan{Load: &loadwavev1.LoadProfile{
			Executor: loadwavev1.ExecutorType_EXECUTOR_TYPE_CONSTANT_VUS,
			Vus:      1,
			Duration: durationpb.New(5 * time.Second),
		}},
		Registry:       registry,
		Recorder:       metrics.NewRecorder(metrics.RecorderConfig{Histogram: metrics.DefaultHistogramConfig()}),
		HTTP:           factory,
		IterationQuota: 1,
		VUQuota:        1,
		StartAt:        time.Now(),
		Vars:           loadwave.Vars{"tenant": "acme"},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := eng.Run(ctx); err != nil {
		t.Fatalf("Run: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	for hook, got := range map[string]string{
		"Setup": fromSetup, "VU.Var in Run": fromRun, "Run ctx": fromRunCtx, "OnVUStop ctx": fromVUStop,
	} {
		if got != "acme" {
			t.Errorf("%s saw tenant = %q, want acme", hook, got)
		}
	}
}
