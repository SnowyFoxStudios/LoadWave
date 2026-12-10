// Copyright the LoadWave Authors.
// SPDX-License-Identifier: AGPL-3.0-or-later

package loadwave_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/SnowyFoxStudios/LoadWave/pkg/loadwave"
)

// failureRecorder is captureRecorder that also takes failure samples, as the
// real recorder does, so a test can see what would reach the failures panel.
type failureRecorder struct {
	captureRecorder
	failures []loadwave.Failure
}

func (f *failureRecorder) ReportFailure(failure loadwave.Failure) {
	f.failures = append(f.failures, failure)
}

// stoppableVU is a VU running under a context the test cancels, standing in
// for the engine stopping it.
func stoppableVU(t *testing.T, baseURL string, opts loadwave.HTTPOptions) (*loadwave.VU, *failureRecorder, context.Context, context.CancelFunc) {
	t.Helper()

	runCtx, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)

	factory := newSessionFactory(t, baseURL, opts)
	recorder := &failureRecorder{}
	vu := loadwave.NewVU(loadwave.VUConfig{
		ID:       1,
		Scenario: "test",
		Recorder: recorder,
		HTTP:     factory.New(),
		Context:  runCtx,
	})
	t.Cleanup(func() { _ = vu.Close() })
	return vu, recorder, runCtx, stop
}

// stallingServer never answers: every request blocks until the client gives
// up. onRequest runs once the request has arrived, so a test can stop the VU
// while the request is known to be in flight.
func stallingServer(t *testing.T, onRequest func()) *httptest.Server {
	t.Helper()

	released := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		onRequest()
		select {
		case <-r.Context().Done():
		case <-released:
		}
	}))
	t.Cleanup(func() {
		close(released)
		server.Close()
	})
	return server
}

// assertNothingRecorded fails if any measurement other than
// http_reqs_cancelled reached the recorder.
func assertNothingRecorded(t *testing.T, recorder *failureRecorder) {
	t.Helper()
	for _, o := range recorder.observations {
		if o.metric != loadwave.MetricHTTPReqsCancelled {
			t.Errorf("recorded %s %+v; a request cut off by the stop must be discarded", o.metric, o)
		}
	}
	if len(recorder.failures) > 0 {
		t.Errorf("failures = %+v, want none", recorder.failures)
	}
	if n, sum := recorder.count(loadwave.MetricHTTPReqsCancelled); n != 1 || sum != 1 {
		t.Errorf("http_reqs_cancelled observations = %d (sum %v), want one of 1", n, sum)
	}
}

func TestRequestCutOffByTheStopIsDiscarded(t *testing.T) {
	t.Parallel()

	vu, recorder, runCtx, stop := stoppableVU(t, "", loadwave.HTTPOptions{})
	server := stallingServer(t, stop)

	vu.BeginIteration(0)
	start := time.Now()
	resp, err := vu.HTTP().Get(runCtx, server.URL+"/docs/7")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Get error = %v, want context.Canceled", err)
	}
	// The scenario still sees the error, as it always did; only the
	// accounting changes. The iteration error deliberately drops the cause:
	// it is discarded because a request in it was cut off, not because the
	// scenario happened to wrap the error with %w.
	vu.Fail(err)
	vu.EndIteration(time.Since(start), fmt.Errorf("load doc: status %d", resp.StatusCode))

	assertNothingRecorded(t, recorder)
	if obs, ok := recorder.find(loadwave.MetricHTTPReqsCancelled); ok {
		if name, _ := obs.labels.Get(loadwave.LabelName); name != "GET /docs/*" {
			t.Errorf("http_reqs_cancelled name = %q, want GET /docs/*", name)
		}
	}
}

func TestRequestTimeoutIsStillAFailure(t *testing.T) {
	t.Parallel()

	server := stallingServer(t, func() {})
	vu, recorder, runCtx, _ := stoppableVU(t, server.URL, loadwave.HTTPOptions{})

	vu.BeginIteration(0)
	_, err := vu.HTTP().Do(runCtx, loadwave.Request{URL: "/slow", Timeout: 50 * time.Millisecond})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Do error = %v, want context.DeadlineExceeded", err)
	}
	vu.EndIteration(time.Second, err)

	assertFailedRequestAndIteration(t, recorder)
}

func TestClientTimeoutIsStillAFailure(t *testing.T) {
	t.Parallel()

	server := stallingServer(t, func() {})
	vu, recorder, runCtx, _ := stoppableVU(t, server.URL, loadwave.HTTPOptions{Timeout: 50 * time.Millisecond})

	vu.BeginIteration(0)
	_, err := vu.HTTP().Get(runCtx, "/slow")
	if err == nil {
		t.Fatal("a request past the client timeout succeeded")
	}
	vu.EndIteration(time.Second, err)

	assertFailedRequestAndIteration(t, recorder)
}

// A scenario cancelling a context of its own is the scenario's doing, not
// LoadWave's, and is reported like any other failure.
func TestScenarioCancellationIsStillAFailure(t *testing.T) {
	t.Parallel()

	vu, recorder, runCtx, _ := stoppableVU(t, "", loadwave.HTTPOptions{})
	ctx, cancelOwn := context.WithCancel(runCtx)
	server := stallingServer(t, cancelOwn)

	vu.BeginIteration(0)
	_, err := vu.HTTP().Get(ctx, server.URL+"/slow")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Get error = %v, want context.Canceled", err)
	}
	vu.EndIteration(time.Second, err)

	assertFailedRequestAndIteration(t, recorder)
}

func assertFailedRequestAndIteration(t *testing.T, recorder *failureRecorder) {
	t.Helper()
	if failed, ok := recorder.find(loadwave.MetricHTTPReqFailed); !ok || !failed.truthy {
		t.Errorf("http_req_failed = %+v, want a failure", failed)
	}
	if len(recorder.failures) != 1 {
		t.Errorf("failures = %+v, want one", recorder.failures)
	}
	if failed, ok := recorder.find(loadwave.MetricIterationFailed); !ok || !failed.truthy {
		t.Errorf("iteration_failed = %+v, want a failure", failed)
	}
	if n, _ := recorder.count(loadwave.MetricHTTPReqsCancelled); n != 0 {
		t.Errorf("http_reqs_cancelled observations = %d, want 0", n)
	}
}

func TestWSDialCutOffByTheStopIsDiscarded(t *testing.T) {
	t.Parallel()

	vu, recorder, runCtx, stop := stoppableVU(t, "", loadwave.HTTPOptions{})
	server := stallingServer(t, stop)

	vu.BeginIteration(0)
	_, err := vu.WS().Dial(runCtx, server.URL+"/ws", loadwave.WSDialOptions{})
	if err == nil {
		t.Fatal("a dial to a server that never answers succeeded")
	}
	vu.EndIteration(time.Second, err)

	assertNothingRecorded(t, recorder)
	if obs, ok := recorder.find(loadwave.MetricHTTPReqsCancelled); ok {
		if method, _ := obs.labels.Get(loadwave.LabelMethod); method != "WS" {
			t.Errorf("http_reqs_cancelled method = %q, want WS", method)
		}
	}
}

func TestWSReadCutOffByTheStopIsDiscarded(t *testing.T) {
	t.Parallel()

	// A socket the server holds open without ever sending: the read can only
	// end because the VU stops.
	released := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		select {
		case <-r.Context().Done():
		case <-released:
		}
	}))
	t.Cleanup(func() {
		close(released)
		server.Close()
	})
	vu, recorder, runCtx, stop := stoppableVU(t, server.URL, loadwave.HTTPOptions{})

	vu.BeginIteration(0)
	conn, err := vu.WS().Dial(runCtx, "/ws", loadwave.WSDialOptions{})
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer func() { _ = conn.Close() }()

	time.AfterFunc(50*time.Millisecond, stop)
	_, err = conn.Read(runCtx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Read error = %v, want context.Canceled", err)
	}
	vu.EndIteration(time.Second, fmt.Errorf("wait for update: %w", err))

	for _, o := range recorder.observations {
		switch o.metric {
		case loadwave.MetricIterations, loadwave.MetricIterationFailed, loadwave.MetricErrors:
			t.Errorf("recorded %s %+v; an iteration cut off by the stop must be discarded", o.metric, o)
		}
	}
}
