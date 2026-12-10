# Changelog

All notable changes to LoadWave are recorded here.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [0.2.0] - 2026-12-10

### Added

- A cookie jar per virtual user, on by default, so applications with
  cookie-based sessions can be tested on their signed-in path from both the Go
  SDK and YAML. Jars are never shared between VUs, even on a shared connection
  pool, and cookies set during a followed redirect are kept. The SDK adds
  `HTTPClient.Cookies`, `SetCookies` and `ClearCookies` for logout and
  re-login flows; `http.disableCookies` (`HTTPOptions.DisableCookies`) turns
  the jar off.
- A minimal WebSocket helper in the SDK: `vu.WS().Dial` opens a connection
  through the VU's HTTP client, carrying its cookies and headers, and records
  `ws_sessions`, `ws_connecting`, `ws_connect_failed`, `ws_msgs_sent`,
  `ws_msgs_received` and `ws_session_duration`.
- WebSocket sessions get their own section in the HTML report, the dashboard
  and the terminal summary: sessions, connect p95, connect failure rate,
  messages sent and received, and session duration p95, per connection name.
  The snapshot JSON carries them as `webSockets`; they are kept out of the
  HTTP request table, where they could only show as empty rows.
- Settings for Go scenarios: a top-level `vars:` map in the configuration,
  overridable with `--var name=value`, shipped to every worker with the plan
  (`TestPlan.vars`). Scenarios read them with `VU.Var`, `VU.LookupVar` and
  `VU.Vars`, and from `Setup`/`Teardown` with `loadwave.VarsFrom(ctx)`;
  declarative steps see them as `${name}` placeholders, under the scenario's
  own `vars`.
- Thresholds scoped to one request or tag: `tags: { name: "PATCH /docs/{id}" }`
  in YAML, or `--threshold 'http_req_duration{name:PATCH /docs/{id}}:p95<300'`
  on the command line. Only series carrying every selector tag are merged,
  percentiles from their combined histograms; the selector is shown in the
  threshold's name, and one that matches nothing is reported as not measured.
  The dashboard builder gains a "For request" field for it. `--threshold` no
  longer splits on commas inside a selector.

### Changed

- Thresholds no longer stop a run by default, even when marked `abortOnFail`.
  A breach is still evaluated live, shown in the dashboard and the report, and
  fails the run with exit code 2, but the run finishes its profile. To have a
  breached `abortOnFail` threshold stop the run, set
  `stopOnThresholdFailure: true` in the configuration, pass
  `--stop-on-threshold-failure`, or switch on "Stop the run when an abort
  threshold fails" in the dashboard builder. Thresholds without `abortOnFail`
  never stop a run. The setting travels in the plan
  (`TestPlan.stop_on_threshold_failure`), the dashboard and `loadwave
  validate` say which policy a run has, and a breach that is let through is
  announced once in the event log.

### Fixed

- A stopping run logged "stopping: threshold breached" every second until it
  ended. The stop, and the breach behind it, are now recorded once.
- A virtual user whose `OnVUStart` failed was silently abandoned: its slot
  stayed occupied, the `vus` gauge kept counting it and the run quietly
  generated less load than asked for. Failed starts are now counted in a new
  `vu_start_failed` metric, reported as a dashboard event (rate-limited, one
  per scenario every few seconds), and retried on a fresh VU with exponential
  backoff until the target VU count is reached. `vus` now only counts users
  that have started.
- On Windows every run ended with a 30-second stall: the agent stopped its
  workers with an interrupt signal Windows cannot deliver, logged "could not
  interrupt worker", waited out the stop timeout and then killed them. Agents
  now hold each worker's stdin and close it to ask for a graceful stop (the
  worker is started with `--stop-on-stdin-eof`), which works on every
  platform; Unix still receives SIGINT as well. A worker whose agent dies now
  exits too, instead of lingering as an orphan.
- Requests and WebSocket dials cut off because the run ended or a ramp-down
  stopped their virtual user are no longer recorded as failed requests with
  status 0, and the iteration they interrupted no longer counts towards
  `iteration_failed`. They are discarded, and counted in the new
  `http_reqs_cancelled` metric instead. A request that exceeds its own or the
  client's timeout is still a failure.

## [0.1.0] - 2026-08-18

### Added

- Distributed execution: a coordinator, agents that dial out to it, and worker
  processes supervised per host. Agents joining mid-run are put to work
  immediately; when one dies, the survivors absorb its share.
- Load profiles: `constant-vus` and `ramping-vus`, with linear interpolation
  between stages and an optional cap on iterations started per second.
- Two ways to write a test: a typed Go SDK (`pkg/loadwave`) compiled into your
  own binary, and a declarative YAML format with templating, JSON capture and
  think times.
- Metric aggregation built on mergeable HDR histograms, so percentiles stay
  correct when a run is spread over many machines.
- Thresholds evaluated against whole-run aggregates, with `abortOnFail` to cut
  a run short, and exit codes that distinguish a tool failure from a breached
  threshold.
- A live dashboard, embedded in the binary: charts for virtual users,
  throughput, response-time percentiles and responses by status class, plus a
  per-endpoint table, agent health and an event log.
- REST and WebSocket APIs covering everything the dashboard can do.
- `loadwave validate`, for checking a configuration in a pre-commit hook.
- Cardinality limits on every tier, with dropped samples surfaced in the report
  rather than silently understating the results.

[Unreleased]: https://github.com/SnowyFoxStudios/LoadWave/compare/v0.2.0...HEAD
[0.2.0]: https://github.com/SnowyFoxStudios/LoadWave/compare/v0.1.0...v0.2.0
[0.1.0]: https://github.com/SnowyFoxStudios/LoadWave/releases/tag/v0.1.0
