// Copyright the LoadWave Authors.
// SPDX-License-Identifier: AGPL-3.0-or-later

package report_test

import (
	"strings"
	"testing"
	"time"

	"github.com/SnowyFoxStudios/LoadWave/internal/coordinator"
	"github.com/SnowyFoxStudios/LoadWave/internal/metrics"
	"github.com/SnowyFoxStudios/LoadWave/internal/report"
)

// sampleSnapshot builds a snapshot resembling a finished run.
func sampleSnapshot(breached bool) coordinator.Snapshot {
	start := time.Date(2026, 8, 17, 12, 0, 0, 0, time.UTC)

	ticks := make([]coordinator.TickDTO, 0, 30)
	for i := range 30 {
		ticks = append(ticks, coordinator.TickDTO{
			T:      start.Add(time.Duration(i) * time.Second).UnixMilli(),
			VUs:    uint32(i),
			RPS:    float64(i * 3),
			Status: map[string]uint64{"2xx": uint64(i * 3), "5xx": uint64(i / 10)},
			Endpoints: map[string]coordinator.EndpointTick{
				"list products": {Avg: 12 + float64(i), Requests: uint64(i * 2)},
				"create order":  {Avg: 80 + float64(i*2), Requests: uint64(i), ErrorRate: 0.05},
			},
		})
	}

	return coordinator.Snapshot{
		Run: &coordinator.Summary{
			ID:         "run-20260817-120000-abc123",
			Name:       "storefront",
			Phase:      coordinator.PhaseCompleted,
			CreatedAt:  start,
			ElapsedSec: 30,
			PeakVUs:    50,
			Profile:    "30s to 50 VUs",
			BaseURL:    "https://staging.example.com",
			Breached:   breached,
			Thresholds: []coordinator.ThresholdResult{
				{
					Description: "http_req_duration p95 < 500",
					Evaluated:   true,
					Passed:      !breached,
					Actual:      46.3,
				},
				{Description: "never_seen p95 < 1", Evaluated: false},
			},
			Stats: metrics.Stats{Series: 12},
		},
		Ticks: ticks,
		Totals: map[string]metrics.SeriesSummary{
			"http_reqs":         {Count: 1800},
			"iterations":        {Count: 900},
			"http_req_duration": {Count: 1800, Avg: 31, Percentiles: map[string]float64{"p95": 46.3, "p99": 91}},
			"http_req_failed":   {Count: 1800, Rate: 0.015},
			"checks":            {Count: 1800, Rate: 0.985},
		},
		Endpoints: []metrics.EndpointSummary{
			{Name: "create order", Requests: 600, Avg: 80, ErrorRate: 0.05,
				Percentiles: map[string]float64{"p95": 120, "p99": 300}},
			{Name: "list products", Requests: 1200, Avg: 13,
				Percentiles: map[string]float64{"p95": 20, "p99": 24}},
		},
		Failures: []metrics.FailureSummary{
			{Name: "create order", Method: "POST", Status: 502, Message: "payment declined", Count: 27},
			{Name: "list products", Method: "GET", ErrorClass: "connection_refused", Count: 3},
		},
	}
}

func render(t *testing.T, snapshot coordinator.Snapshot) string {
	t.Helper()

	data, err := report.Build(snapshot, time.Now())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}

	var out strings.Builder
	if err := report.Render(&out, data); err != nil {
		t.Fatalf("Render: %v", err)
	}
	return out.String()
}

// The report's whole value is being openable years later, offline, from an
// email attachment. Anything fetched over the network defeats that.
func TestReportIsSelfContained(t *testing.T) {
	t.Parallel()

	html := render(t, sampleSnapshot(false))

	for _, forbidden := range []string{"<script", "src=\"http", "href=\"http", "@import", "url(http"} {
		if strings.Contains(html, forbidden) {
			t.Errorf("report contains %q; it must have no external dependency", forbidden)
		}
	}
	if !strings.Contains(html, "<svg class=\"chart\"") {
		t.Error("no inline chart was rendered")
	}
}

func TestReportContainsTheResults(t *testing.T) {
	t.Parallel()

	html := render(t, sampleSnapshot(false))

	for _, want := range []string{
		"storefront",
		"run-20260817-120000-abc123",
		"Virtual users",
		"Response time",
		"Responses by status",
		"create order",
		"list products",
		// The failure detail is the half the metrics cannot express.
		"payment declined",
		"connection refused",
		"502",
		// A threshold that never ran must not be reported as a pass.
		"not measured",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("report is missing %q", want)
		}
	}
}

func TestReportVerdict(t *testing.T) {
	t.Parallel()

	passing := render(t, sampleSnapshot(false))
	if !strings.Contains(passing, "Passed") {
		t.Error("a clean run should be reported as passed")
	}

	breaching := render(t, sampleSnapshot(true))
	if !strings.Contains(breaching, "Thresholds breached") {
		t.Error("a breaching run should say so in the banner")
	}
	// The verdict must be readable without colour, for print and for
	// colour-vision deficiency.
	if !strings.Contains(breaching, "did not hold") {
		t.Error("the breach should be explained in words, not only by colour")
	}
}

func TestReportRejectsSnapshotWithNoRun(t *testing.T) {
	t.Parallel()

	if _, err := report.Build(coordinator.Snapshot{}, time.Now()); err == nil {
		t.Fatal("a snapshot with no run was accepted")
	}
}

// A run that produced nothing must still render rather than crash: an
// operator whose test failed immediately still wants the report that says so.
func TestReportSurvivesAnEmptyRun(t *testing.T) {
	t.Parallel()

	html := render(t, coordinator.Snapshot{
		Run: &coordinator.Summary{
			ID:    "run-empty",
			Name:  "empty",
			Phase: coordinator.PhaseFailed,
			Stats: metrics.Stats{},
		},
	})

	if !strings.Contains(html, "Run failed") {
		t.Error("a failed run should be reported as such")
	}
	if !strings.Contains(html, "No requests were recorded") {
		t.Error("an empty run should say so rather than showing an empty table")
	}
}

// The response-time chart offers four aggregations, and switching between
// them must not cost the report its one hard promise: no script.
func TestReportChartViewsAreScriptFree(t *testing.T) {
	t.Parallel()

	snapshot := sampleSnapshot(false)
	// Give the requests a scenario, which is where the step and scenario
	// views get their grouping from.
	snapshot.Series = []metrics.SeriesSummary{
		{Metric: "http_req_duration", Tags: map[string]string{"name": "list products", "scenario": "browse"}},
		{Metric: "http_req_duration", Tags: map[string]string{"name": "create order", "scenario": "checkout"}},
		{Metric: "http_reqs", Tags: map[string]string{"name": "list products", "scenario": "browse"}},
	}
	snapshot.Ticks[10].Scenarios = map[string]coordinator.ScenarioTick{
		"browse":   {Requests: 20},
		"checkout": {Requests: 5},
	}

	html := render(t, snapshot)

	for _, want := range []string{
		// The four views, and the grouped labels only the step view has.
		`>Total<`, `>Individual<`, `>Step<`, `>Scenario<`,
		"browse · list products",
		"checkout · create order",
		// The switch itself: radio inputs and the selector that acts on them.
		`type="radio"`,
		".card:has(.v1:checked)",
		// Highlighting hangs off the palette slot the SVG tags each line with.
		`class="line s1"`,
		".view:has(.p1:checked)",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("report is missing %q", want)
		}
	}

	if strings.Contains(html, "<script") {
		t.Error("the view switch introduced a script; it must be CSS alone")
	}
}

// A run whose metrics carry no scenario still gets the views that do not need
// one, rather than an empty switcher or a crash.
func TestReportViewsSurviveMissingScenarios(t *testing.T) {
	t.Parallel()

	html := render(t, sampleSnapshot(false))

	if !strings.Contains(html, `>Individual<`) || !strings.Contains(html, `>Total<`) {
		t.Error("the scenario-free views should still be offered")
	}
	for _, unwanted := range []string{`>Step<`, `>Scenario<`} {
		// Both views group by scenario. With no scenario to group by, Step
		// would be a copy of Individual and Scenario would be empty.
		if strings.Contains(html, unwanted) {
			t.Errorf("%s was offered for a run with no scenario labels", unwanted)
		}
	}
}

func TestReportShowsWebSocketsInTheirOwnSection(t *testing.T) {
	t.Parallel()

	snapshot := sampleSnapshot(false)
	snapshot.WebSockets = []metrics.WebSocketSummary{
		{
			Name: "WS /live", Sessions: 1234, Attempts: 1250, ConnectFailures: 16,
			ConnectFailureRate: 16.0 / 1250,
			Connecting:         map[string]float64{"p95": 42},
			Duration:           map[string]float64{"p95": 61000},
			MsgsSent:           5000, MsgsReceived: 7000,
		},
		// Every dial refused: no handshake time and no session duration,
		// which must render as a dash rather than a fabricated "0ms".
		{Name: "WS /refused", Attempts: 3, ConnectFailures: 3, ConnectFailureRate: 1},
	}

	html := render(t, snapshot)

	start := strings.Index(html, "<h2>WebSocket sessions</h2>")
	if start < 0 {
		t.Fatal("no WebSocket section in the report")
	}
	section := html[start:]
	section = section[:strings.Index(section, "</table>")]
	for _, want := range []string{"WS /live", "1,234", "42", "1.28%", "5,000", "7,000", "WS /refused", "—"} {
		if !strings.Contains(section, want) {
			t.Errorf("WebSocket section lacks %q", want)
		}
	}

	requests := html[strings.Index(html, "<h2>Requests by endpoint</h2>"):start]
	if strings.Contains(requests, "WS /") {
		t.Error("a WebSocket name leaked into the request table")
	}
	if strings.Contains(html, "<script") {
		t.Error("the WebSocket section introduced a script")
	}
}

func TestReportOmitsWebSocketSectionWithoutSessions(t *testing.T) {
	t.Parallel()

	if html := render(t, sampleSnapshot(false)); strings.Contains(html, "WebSocket sessions") {
		t.Error("a run with no WebSocket traffic rendered an empty WebSocket section")
	}
}
