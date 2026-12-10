// Copyright the LoadWave Authors.
// SPDX-License-Identifier: AGPL-3.0-or-later

package engine

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/durationpb"

	loadwavev1 "github.com/SnowyFoxStudios/LoadWave/gen/loadwave/v1"
	"github.com/SnowyFoxStudios/LoadWave/internal/metrics"
	"github.com/SnowyFoxStudios/LoadWave/pkg/loadwave"
)

// A run that ends while a request is in flight cancels that request. The
// cancellation is LoadWave's own doing, so neither the request nor the
// iteration it ends may be recorded as a failure of the system under test.
func TestStoppingARunDiscardsRequestsInFlight(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		graceful bool
	}{
		// The end of a run: the iteration gets the grace period, then the
		// request outliving it is cancelled.
		{"graceful stop past the grace period", true},
		{"hard stop", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			arrived := make(chan struct{}, 1)
			released := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				select {
				case arrived <- struct{}{}:
				default:
				}
				select {
				case <-r.Context().Done():
				case <-released:
				}
			}))
			t.Cleanup(func() {
				close(released)
				server.Close()
			})

			registry := loadwave.NewRegistry()
			registry.MustRegister(loadwave.Scenario{
				Name: "slow",
				Run: func(ctx context.Context, vu *loadwave.VU) error {
					resp, err := vu.HTTP().Get(ctx, "/docs/7")
					if err != nil {
						return fmt.Errorf("load doc: status %d: %w", resp.StatusCode, err)
					}
					return nil
				},
			})

			factory, err := loadwave.NewHTTPClientFactory(loadwave.HTTPOptions{
				BaseURL:           server.URL,
				NoBetweenRequests: true,
			})
			if err != nil {
				t.Fatalf("NewHTTPClientFactory: %v", err)
			}
			t.Cleanup(factory.Close)

			recorder := metrics.NewRecorder(metrics.RecorderConfig{})
			engine, err := New(Config{
				Plan: &loadwavev1.TestPlan{Load: &loadwavev1.LoadProfile{
					Executor:     loadwavev1.ExecutorType_EXECUTOR_TYPE_CONSTANT_VUS,
					Vus:          1,
					Duration:     durationpb.New(time.Minute),
					GracefulStop: durationpb.New(50 * time.Millisecond),
				}},
				Registry: registry,
				Recorder: recorder,
				HTTP:     factory,
				VUQuota:  1,
				StartAt:  time.Now(),
			})
			if err != nil {
				t.Fatalf("New: %v", err)
			}

			done := make(chan error, 1)
			go func() { done <- engine.Run(context.Background()) }()

			select {
			case <-arrived:
			case <-time.After(10 * time.Second):
				t.Fatal("the request never reached the server")
			}
			engine.Stop(tc.graceful, "test")
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("Run: %v", err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("the run did not stop")
			}

			batch := recorder.Flush("run", "node", time.Now(), time.Second, 0)
			if len(batch.GetFailures()) > 0 {
				t.Errorf("failures = %v, want none", batch.GetFailures())
			}
			var cancelled uint64
			for _, s := range batch.GetSeries() {
				switch s.GetMetric() {
				case loadwave.MetricHTTPReqsCancelled:
					cancelled += s.GetCount()
				case loadwave.MetricHTTPReqs, loadwave.MetricHTTPReqFailed, loadwave.MetricHTTPReqDuration,
					loadwave.MetricIterations, loadwave.MetricIterationFailed, loadwave.MetricErrors:
					t.Errorf("recorded %s %v; the cancelled request and its iteration must be discarded",
						s.GetMetric(), s.GetTags())
				}
			}
			if cancelled != 1 {
				t.Errorf("http_reqs_cancelled = %d, want 1", cancelled)
			}
		})
	}
}
