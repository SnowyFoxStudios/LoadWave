// Copyright the LoadWave Authors.
// SPDX-License-Identifier: AGPL-3.0-or-later

package engine

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/durationpb"

	loadwavev1 "github.com/SnowyFoxStudios/LoadWave/gen/loadwave/v1"
	"github.com/SnowyFoxStudios/LoadWave/internal/metrics"
	"github.com/SnowyFoxStudios/LoadWave/pkg/loadwave"
)

// engineHarness runs an engine over one scenario and collects what it emits.
type engineHarness struct {
	engine   *Engine
	recorder *metrics.Recorder
	done     chan error

	mu     sync.Mutex
	events []string
}

func startEngine(t *testing.T, vus int, sc loadwave.Scenario, tune func(*Engine)) *engineHarness {
	t.Helper()

	registry := loadwave.NewRegistry()
	registry.MustRegister(sc)

	httpFactory, err := loadwave.NewHTTPClientFactory(loadwave.HTTPOptions{})
	if err != nil {
		t.Fatalf("NewHTTPClientFactory: %v", err)
	}
	t.Cleanup(httpFactory.Close)

	h := &engineHarness{
		recorder: metrics.NewRecorder(metrics.RecorderConfig{Histogram: metrics.DefaultHistogramConfig()}),
		done:     make(chan error, 1),
	}

	eng, err := New(Config{
		RunID:  "run",
		NodeID: "node",
		Plan: &loadwavev1.TestPlan{
			Load: &loadwavev1.LoadProfile{
				Executor:     loadwavev1.ExecutorType_EXECUTOR_TYPE_CONSTANT_VUS,
				Vus:          uint32(vus),
				Duration:     durationpb.New(time.Hour),
				GracefulStop: durationpb.New(5 * time.Second),
			},
		},
		Registry: registry,
		Recorder: h.recorder,
		HTTP:     httpFactory,
		Logger:   slog.New(slog.DiscardHandler),
		StartAt:  time.Now(),
		VUQuota:  vus,
		Events: func(_ slog.Level, message string, _ map[string]string) {
			h.mu.Lock()
			h.events = append(h.events, message)
			h.mu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if tune != nil {
		tune(eng)
	}
	h.engine = eng

	go func() { h.done <- eng.Run(context.Background()) }()
	t.Cleanup(func() { eng.Stop(false, "test over"); <-h.done })
	return h
}

// stop ends the run and fails the test if the engine does not exit promptly.
func (h *engineHarness) stop(t *testing.T, graceful bool) {
	t.Helper()
	h.engine.Stop(graceful, "test")
	select {
	case err := <-h.done:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		h.done <- nil // let the cleanup's receive succeed
	case <-time.After(3 * time.Second):
		t.Fatal("engine did not stop within 3s")
	}
}

// totals flushes the recorder and returns each series' value by metric:
// the sum for counters, the last value for gauges.
func (h *engineHarness) totals() map[string]float64 {
	batch := h.recorder.Flush("run", "node", time.Now(), time.Second, 0)
	out := make(map[string]float64)
	for _, s := range batch.GetSeries() {
		out[s.GetMetric()] += s.GetSum()
	}
	return out
}

func waitUntil(t *testing.T, limit time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(limit)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out after %s waiting for %s", limit, what)
}

func fastRetries(e *Engine) {
	e.retryBase = 5 * time.Millisecond
	e.retryMax = 20 * time.Millisecond
}

func idle(ctx context.Context, _ *loadwave.VU) error {
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Millisecond):
	}
	return nil
}

func TestFailedVUStartIsRetriedUntilTheTargetIsReached(t *testing.T) {
	t.Parallel()

	// Every VU fails its first two logins, as it would against a login
	// endpoint that is briefly overloaded during ramp-up. Before the fix the
	// slot was abandoned after the first failure, leaving the run at zero VUs
	// while the pool believed it was at target.
	var attempts sync.Map
	var fresh atomic.Int64
	sc := loadwave.Scenario{
		Name: "login",
		OnVUStart: func(_ context.Context, vu *loadwave.VU) error {
			// Each attempt must get a brand-new VU, so state from a failed
			// login cannot leak into the retry.
			if _, seen := vu.State("seen"); seen {
				return errors.New("VU reused across start attempts")
			}
			vu.SetState("seen", true)
			fresh.Add(1)

			n, _ := attempts.LoadOrStore(vu.ID(), new(atomic.Int32))
			if n.(*atomic.Int32).Add(1) <= 2 {
				return errors.New("503 from /login")
			}
			return nil
		},
		Run: idle,
	}

	h := startEngine(t, 3, sc, fastRetries)

	waitUntil(t, 3*time.Second, "all three VUs to start", func() bool {
		return h.engine.ActiveVUs() == 3
	})
	h.stop(t, true)

	totals := h.totals()
	if got := totals[loadwave.MetricVUStartFailed]; got != 6 {
		t.Errorf("vu_start_failed = %v, want 6 (two per VU)", got)
	}
	if got := fresh.Load(); got != 9 {
		t.Errorf("OnVUStart saw %d fresh VUs, want 9 (three attempts each)", got)
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.events) == 0 {
		t.Fatal("no event reported the start failures")
	}
}

func TestPermanentlyFailingVUStartIsNotCountedAsRunning(t *testing.T) {
	t.Parallel()

	var runs, starts atomic.Int64
	sc := loadwave.Scenario{
		Name: "broken",
		OnVUStart: func(context.Context, *loadwave.VU) error {
			starts.Add(1)
			return errors.New("invalid credentials")
		},
		Run: func(ctx context.Context, vu *loadwave.VU) error {
			runs.Add(1)
			return idle(ctx, vu)
		},
	}

	h := startEngine(t, 2, sc, fastRetries)

	// Retries keep coming, rather than the slot going quiet after one try.
	waitUntil(t, 3*time.Second, "repeated start attempts", func() bool {
		return starts.Load() >= 6
	})
	// Long enough for the control loop to have published the gauge.
	time.Sleep(3 * tickInterval)

	if got := h.engine.ActiveVUs(); got != 0 {
		t.Errorf("ActiveVUs = %d, want 0: no VU got through OnVUStart", got)
	}
	totals := h.totals()
	if got := totals[loadwave.MetricVUs]; got != 0 {
		t.Errorf("vus gauge = %v, want 0", got)
	}
	if got := totals[loadwave.MetricVUStartFailed]; got < 6 {
		t.Errorf("vu_start_failed = %v, want at least 6", got)
	}
	if runs.Load() != 0 {
		t.Error("Run was called for a VU whose start failed")
	}

	h.stop(t, true)

	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.events) == 0 {
		t.Error("no event reported the start failures")
	}
}

func TestStopInterruptsStartBackoff(t *testing.T) {
	t.Parallel()

	var failures atomic.Int64
	sc := loadwave.Scenario{
		Name: "down",
		OnVUStart: func(context.Context, *loadwave.VU) error {
			failures.Add(1)
			return errors.New("connection refused")
		},
		Run: idle,
	}

	// A backoff far longer than the test: stopping must not wait it out.
	h := startEngine(t, 1, sc, func(e *Engine) {
		e.retryBase = time.Hour
		e.retryMax = time.Hour
	})

	waitUntil(t, 3*time.Second, "the first failed start", func() bool {
		return failures.Load() == 1
	})
	h.stop(t, true)
}

func TestStartBackoffGrowsAndIsCapped(t *testing.T) {
	t.Parallel()

	e := &Engine{retryBase: 100 * time.Millisecond, retryMax: 2 * time.Second}
	cases := []struct {
		attempt int
		ceiling time.Duration
	}{
		{0, 100 * time.Millisecond},
		{1, 200 * time.Millisecond},
		{3, 800 * time.Millisecond},
		{10, 2 * time.Second},
		{200, 2 * time.Second}, // no overflow from the shift
	}
	for _, tc := range cases {
		for range 50 {
			got := e.startBackoff(tc.attempt)
			if got < tc.ceiling/2 || got > tc.ceiling {
				t.Fatalf("startBackoff(%d) = %s, want within [%s, %s]",
					tc.attempt, got, tc.ceiling/2, tc.ceiling)
			}
		}
	}
}
