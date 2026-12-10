// Copyright the LoadWave Authors.
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package loadwave is the public API for writing LoadWave load tests in Go.
//
// A test is a normal Go program. It registers one or more scenarios and hands
// control to the runner, which turns the binary into a complete LoadWave node:
// it can run a test standalone, act as a coordinator serving the dashboard, or
// join an existing cluster as an agent.
//
//	package main
//
//	import (
//	    "context"
//	    "net/http"
//	    "time"
//
//	    "github.com/SnowyFoxStudios/LoadWave/pkg/loadwave"
//	    "github.com/SnowyFoxStudios/LoadWave/pkg/loadwave/run"
//	)
//
//	func main() {
//	    loadwave.Register(loadwave.Scenario{
//	        Name:   "browse",
//	        Weight: 3,
//	        Run:    browse,
//	    })
//	    run.Main()
//	}
//
//	func browse(ctx context.Context, vu *loadwave.VU) error {
//	    resp, err := vu.HTTP().Get(ctx, "/api/products")
//	    if err != nil {
//	        return err
//	    }
//	    vu.Check("products ok", resp.StatusCode == http.StatusOK)
//	    vu.ThinkBetween(ctx, time.Second, 3*time.Second)
//	    return nil
//	}
//
// # Concurrency
//
// Each virtual user runs on its own goroutine and owns its VU exclusively, so
// scenario code needs no locking for anything reached through the VU. Anything
// a scenario shares between users — a package-level map, a fixture slice being
// mutated — is the scenario's own problem to synchronise.
//
// # Sessions
//
// Every VU's HTTP client has its own cookie jar, so cookie-based sessions work
// without any code: a Set-Cookie from a login goes back on that VU's later
// requests, and no other VU ever sees it, whether or not connection pools are
// shared. HTTPClient.Cookies, SetCookies and ClearCookies inspect, seed and
// reset the jar; HTTPOptions.DisableCookies turns it off.
//
// # Starting and stopping
//
// A scenario's OnVUStart runs once per virtual user. If it fails, the slot is
// retried on a fresh VU, with a fresh cookie jar, after an exponential
// backoff, until it succeeds or the run ends; each failure is counted in
// vu_start_failed. Requests in flight when the engine cancels a VU's context,
// because the run ended or a ramp-down retired it, are discarded rather than
// recorded as failures, and counted in http_reqs_cancelled instead. A request
// that runs out of its own time is still a failure.
//
// # Settings
//
// The configuration's vars block, with any --var flags applied over it, reaches
// every worker with the plan. VU.Var and VU.LookupVar read a setting inside a
// scenario; VarsFrom reads them from the context handed to Setup and Teardown,
// which have no VU.
//
// # WebSockets
//
// VU.WS dials WebSocket connections through the VU's HTTP client, so the
// handshake carries the same cookies, headers and TLS settings. Connect time,
// failed dials, messages and session length are recorded as ws_* metrics.
// A WSConn, unlike the VU, may be read on one goroutine while another writes.
//
// # Metrics
//
// The HTTP client records the standard metric set automatically. Scenarios can
// add their own through VU.Metrics, and should attach tags through VU.Tag
// rather than encoding values into metric names. Tag values must come from a
// small fixed set: every distinct combination becomes a time series held in
// memory on the coordinator for the length of the run.
//
// # Testing scenarios
//
// NewVU is exported so a scenario can be exercised from an ordinary Go test
// against an httptest.Server, with no coordinator, agent or worker involved.
package loadwave
