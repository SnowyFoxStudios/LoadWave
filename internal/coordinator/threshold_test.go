// Copyright the LoadWave Authors.
// SPDX-License-Identifier: AGPL-3.0-or-later

package coordinator

import (
	"testing"
	"time"

	loadwavev1 "github.com/SnowyFoxStudios/LoadWave/gen/loadwave/v1"
	"github.com/SnowyFoxStudios/LoadWave/internal/metrics"
	"github.com/SnowyFoxStudios/LoadWave/pkg/loadwave"
)

// storeWith builds a store holding one bucket of the given latencies, half of
// which are marked failed when `failures` says so.
func storeWith(t *testing.T, latencies []float64, failures int) *metrics.Store {
	t.Helper()

	rec := metrics.NewRecorder(metrics.RecorderConfig{})
	labels := loadwave.NewLabels(loadwave.LabelName, "GET /x")

	for i, latency := range latencies {
		rec.Count(loadwave.MetricHTTPReqs, labels, 1)
		rec.Trend(loadwave.MetricHTTPReqDuration, labels, latency)
		rec.Rate(loadwave.MetricHTTPReqFailed, labels, i < failures)
	}

	store := metrics.NewStore(metrics.StoreConfig{Resolution: time.Second})
	if err := store.Ingest(rec.Flush("run", "node", time.Now(), time.Second, 1)); err != nil {
		t.Fatalf("Ingest: %v", err)
	}
	return store
}

func threshold(metric string, stat loadwavev1.ThresholdStat, op loadwavev1.ThresholdOp, value float64) *loadwavev1.Threshold {
	return &loadwavev1.Threshold{Metric: metric, Stat: stat, Op: op, Value: value}
}

func TestEvaluateThresholds(t *testing.T) {
	t.Parallel()

	// 100 requests: ten at 500ms, ninety at 10ms. Ten are failures.
	latencies := make([]float64, 0, 100)
	for range 10 {
		latencies = append(latencies, 500)
	}
	for range 90 {
		latencies = append(latencies, 10)
	}
	store := storeWith(t, latencies, 10)

	results := EvaluateThresholds(store, []*loadwavev1.Threshold{
		threshold(loadwave.MetricHTTPReqDuration, loadwavev1.ThresholdStat_THRESHOLD_STAT_P95,
			loadwavev1.ThresholdOp_THRESHOLD_OP_LT, 600),
		threshold(loadwave.MetricHTTPReqDuration, loadwavev1.ThresholdStat_THRESHOLD_STAT_P95,
			loadwavev1.ThresholdOp_THRESHOLD_OP_LT, 100),
		threshold(loadwave.MetricHTTPReqFailed, loadwavev1.ThresholdStat_THRESHOLD_STAT_RATE,
			loadwavev1.ThresholdOp_THRESHOLD_OP_LT, 0.2),
		threshold(loadwave.MetricHTTPReqs, loadwavev1.ThresholdStat_THRESHOLD_STAT_COUNT,
			loadwavev1.ThresholdOp_THRESHOLD_OP_GTE, 100),
	})

	if len(results) != 4 {
		t.Fatalf("got %d results", len(results))
	}

	// p95 of that distribution is 500ms, so under 600 passes and under 100
	// fails. Getting this from the merged histogram is the point.
	if !results[0].Evaluated || !results[0].Passed {
		t.Errorf("p95 < 600 should pass, got %+v", results[0])
	}
	if !results[1].Evaluated || results[1].Passed {
		t.Errorf("p95 < 100 should fail, got %+v", results[1])
	}
	if !results[2].Passed {
		t.Errorf("failure rate 0.10 < 0.20 should pass, got %+v", results[2])
	}
	if !results[3].Passed {
		t.Errorf("count >= 100 should pass, got %+v", results[3])
	}

	if !AnyBreached(results) {
		t.Error("AnyBreached should be true")
	}
	if results[0].Description != "http_req_duration p95 < 600" {
		t.Errorf("description = %q", results[0].Description)
	}
}

func TestThresholdOnMissingMetricIsUnevaluated(t *testing.T) {
	t.Parallel()

	store := storeWith(t, []float64{10}, 0)

	// "We never measured it" and "it was fine" are very different answers to
	// give a CI pipeline, so an absent metric must not silently pass.
	results := EvaluateThresholds(store, []*loadwavev1.Threshold{
		threshold("never_emitted", loadwavev1.ThresholdStat_THRESHOLD_STAT_P95,
			loadwavev1.ThresholdOp_THRESHOLD_OP_LT, 1),
	})

	if results[0].Evaluated {
		t.Fatalf("a metric that was never produced was evaluated: %+v", results[0])
	}
	if results[0].Passed {
		t.Fatal("an unevaluated threshold must not report a pass")
	}
	if AnyBreached(results) {
		t.Fatal("an unevaluated threshold must not report a breach either")
	}
}

func TestPercentileThresholdOnACounterIsUnevaluated(t *testing.T) {
	t.Parallel()

	store := storeWith(t, []float64{10, 20}, 0)

	// Asking for the p95 of a counter is a configuration mistake. Reporting
	// it as unevaluated surfaces that, where comparing against zero would
	// quietly pass forever.
	results := EvaluateThresholds(store, []*loadwavev1.Threshold{
		threshold(loadwave.MetricHTTPReqs, loadwavev1.ThresholdStat_THRESHOLD_STAT_P99,
			loadwavev1.ThresholdOp_THRESHOLD_OP_LT, 1),
	})

	if results[0].Evaluated {
		t.Fatalf("a percentile of a counter was evaluated: %+v", results[0])
	}
}

func TestAbortRequested(t *testing.T) {
	t.Parallel()

	store := storeWith(t, []float64{1000, 1000}, 2)

	failing := threshold(loadwave.MetricHTTPReqFailed, loadwavev1.ThresholdStat_THRESHOLD_STAT_RATE,
		loadwavev1.ThresholdOp_THRESHOLD_OP_LT, 0.01)
	failing.AbortOnFail = true

	results := EvaluateThresholds(store, []*loadwavev1.Threshold{failing})
	breach, abort := AbortRequested(results)
	if !abort {
		t.Fatal("a failing abort-on-fail threshold should request an abort")
	}
	if breach.Metric != loadwave.MetricHTTPReqFailed {
		t.Fatalf("wrong breach reported: %+v", breach)
	}

	// Without the flag, a breach fails the run at the end but does not cut
	// it short.
	plain := threshold(loadwave.MetricHTTPReqFailed, loadwavev1.ThresholdStat_THRESHOLD_STAT_RATE,
		loadwavev1.ThresholdOp_THRESHOLD_OP_LT, 0.01)
	if _, abort := AbortRequested(EvaluateThresholds(store, []*loadwavev1.Threshold{plain})); abort {
		t.Fatal("a plain threshold should not request an abort")
	}
}

func TestThresholdOperators(t *testing.T) {
	t.Parallel()

	store := storeWith(t, []float64{10, 10, 10, 10}, 0)
	const count = 4

	cases := []struct {
		op    loadwavev1.ThresholdOp
		value float64
		want  bool
	}{
		{loadwavev1.ThresholdOp_THRESHOLD_OP_LT, count + 1, true},
		{loadwavev1.ThresholdOp_THRESHOLD_OP_LT, count, false},
		{loadwavev1.ThresholdOp_THRESHOLD_OP_LTE, count, true},
		{loadwavev1.ThresholdOp_THRESHOLD_OP_GT, count - 1, true},
		{loadwavev1.ThresholdOp_THRESHOLD_OP_GT, count, false},
		{loadwavev1.ThresholdOp_THRESHOLD_OP_GTE, count, true},
	}

	for _, tc := range cases {
		results := EvaluateThresholds(store, []*loadwavev1.Threshold{
			threshold(loadwave.MetricHTTPReqs, loadwavev1.ThresholdStat_THRESHOLD_STAT_COUNT, tc.op, tc.value),
		})
		if results[0].Passed != tc.want {
			t.Errorf("count %s %v = %v, want %v",
				opLabels[tc.op], tc.value, results[0].Passed, tc.want)
		}
	}
}

func TestRunBreachLatches(t *testing.T) {
	t.Parallel()

	run := newRun("r", "test", &loadwavev1.TestPlan{}, metrics.NewStore(metrics.StoreConfig{}), 1, "")

	run.setThresholds([]ThresholdResult{{Evaluated: true, Passed: false}})
	if !run.Breached() {
		t.Fatal("a failing threshold should mark the run breached")
	}

	// A p95 that recovers by the end of the run still breached. A CI gate
	// looking only at the final instant would let a real regression through.
	run.setThresholds([]ThresholdResult{{Evaluated: true, Passed: true}})
	if !run.Breached() {
		t.Fatal("a breach must latch for the life of the run")
	}
}

func TestRunPhaseIsTerminalOnce(t *testing.T) {
	t.Parallel()

	run := newRun("r", "test", &loadwavev1.TestPlan{}, metrics.NewStore(metrics.StoreConfig{}), 1, "")

	if !run.setPhase(loadwavev1.RunPhase_RUN_PHASE_RUNNING, "") {
		t.Fatal("running should be accepted")
	}
	if !run.setPhase(loadwavev1.RunPhase_RUN_PHASE_ABORTED, "operator") {
		t.Fatal("aborted should be accepted")
	}

	// A straggler agent reporting "completed" after an abort must not be
	// able to rewrite history, and the exit code with it.
	if run.setPhase(loadwavev1.RunPhase_RUN_PHASE_COMPLETED, "late") {
		t.Fatal("a terminal phase was overwritten")
	}
	if run.Phase() != loadwavev1.RunPhase_RUN_PHASE_ABORTED {
		t.Fatalf("phase = %s, want aborted", run.Phase())
	}
}

// A scoped threshold folds only the series its selector matches, and does so
// from the merged histograms of those series — not from the whole metric, and
// not by averaging each series' own percentile.
func TestEvaluateThresholdsScopedToTags(t *testing.T) {
	t.Parallel()

	rec := metrics.NewRecorder(metrics.RecorderConfig{})
	fastGet := loadwave.NewLabels(loadwave.LabelName, "GET /docs", loadwave.LabelStatus, "200")
	// The slow request is split over two status codes, so its distribution
	// lives in two series that must be merged before taking a percentile.
	slowOK := loadwave.NewLabels(loadwave.LabelName, "PATCH /docs/{id}", loadwave.LabelStatus, "200")
	slowErr := loadwave.NewLabels(loadwave.LabelName, "PATCH /docs/{id}", loadwave.LabelStatus, "500")

	for range 900 {
		rec.Trend(loadwave.MetricHTTPReqDuration, fastGet, 10)
	}
	// 100 PATCHes: 90 at 100ms (status 200) and 10 at 400ms (status 500).
	// The merged p95 is 400ms. Averaging the two series' p95s would give
	// 250ms; taking the whole metric would give 100ms.
	for range 90 {
		rec.Trend(loadwave.MetricHTTPReqDuration, slowOK, 100)
	}
	for range 10 {
		rec.Trend(loadwave.MetricHTTPReqDuration, slowErr, 400)
	}

	store := metrics.NewStore(metrics.StoreConfig{Resolution: time.Second})
	if err := store.Ingest(rec.Flush("run", "node", time.Now(), time.Second, 1)); err != nil {
		t.Fatalf("Ingest: %v", err)
	}

	scoped := threshold(loadwave.MetricHTTPReqDuration, loadwavev1.ThresholdStat_THRESHOLD_STAT_P95,
		loadwavev1.ThresholdOp_THRESHOLD_OP_LT, 300)
	scoped.Tags = map[string]string{loadwave.LabelName: "PATCH /docs/{id}"}

	unscoped := threshold(loadwave.MetricHTTPReqDuration, loadwavev1.ThresholdStat_THRESHOLD_STAT_P95,
		loadwavev1.ThresholdOp_THRESHOLD_OP_LT, 300)

	twoTags := threshold(loadwave.MetricHTTPReqDuration, loadwavev1.ThresholdStat_THRESHOLD_STAT_COUNT,
		loadwavev1.ThresholdOp_THRESHOLD_OP_GTE, 0)
	twoTags.Tags = map[string]string{loadwave.LabelName: "PATCH /docs/{id}", loadwave.LabelStatus: "500"}

	noMatch := threshold(loadwave.MetricHTTPReqDuration, loadwavev1.ThresholdStat_THRESHOLD_STAT_P95,
		loadwavev1.ThresholdOp_THRESHOLD_OP_LT, 300)
	noMatch.Tags = map[string]string{loadwave.LabelName: "DELETE /docs/{id}"}

	results := EvaluateThresholds(store, []*loadwavev1.Threshold{scoped, unscoped, twoTags, noMatch})

	got := results[0]
	if !got.Evaluated || got.Passed {
		t.Errorf("scoped p95 < 300 should fail, got %+v", got)
	}
	if got.Actual < 390 || got.Actual > 410 {
		t.Errorf("scoped p95 = %g, want about 400 (merged from both PATCH series)", got.Actual)
	}
	if want := "http_req_duration{name:PATCH /docs/{id}} p95 < 300"; got.Description != want {
		t.Errorf("description = %q, want %q", got.Description, want)
	}
	if got.Tags[loadwave.LabelName] != "PATCH /docs/{id}" {
		t.Errorf("result tags = %v, want the selector", got.Tags)
	}

	if !results[1].Evaluated || !results[1].Passed {
		t.Errorf("unscoped p95 < 300 should pass (the GETs dominate), got %+v", results[1])
	}

	// Every selector tag must match, not any of them.
	if !results[2].Evaluated || results[2].Actual != 10 {
		t.Errorf("count of PATCH with status 500 = %+v, want 10", results[2])
	}
	if want := "http_req_duration{name:PATCH /docs/{id},status:500} count >= 0"; results[2].Description != want {
		t.Errorf("description = %q, want %q (tags sorted)", results[2].Description, want)
	}

	// A selector that matches nothing is "never measured", like a metric
	// that never appeared, and is not counted as a breach.
	if results[3].Evaluated || results[3].Passed {
		t.Errorf("selector matching no series should be unevaluated, got %+v", results[3])
	}
	if AnyBreached(results[3:]) {
		t.Error("an unevaluated scoped threshold must not count as breached")
	}
}
