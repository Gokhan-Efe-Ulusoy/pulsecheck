# PulseCheck Architecture

## Overview

PulseCheck is a concurrent HTTP endpoint monitoring tool designed with clean separation of concerns, testability, and maintainability in mind. It uses the Go standard library plus a small set of pure-Go modules (such as SQLite); no CGO is required.

## System Components

```text
┌─────────────────────────────────────────────────────────────────┐
│                        cmd/pulsecheck/main.go                   │
│                  (Entry point + signal handling)                │
└──────────────────────────┬──────────────────────────────────────┘
                           │  context (cancelled on Ctrl+C)
                           ▼
┌─────────────────────────────────────────────────────────────────┐
│                      internal/app/app.go                        │
│                     (Application orchestrator)                  │
└──────────┬──────────────┬──────────────┬──────────────┬─────────┘
           │              │              │              │
           ▼              ▼              ▼              ▼
    ┌─────────────┐ ┌───────────┐ ┌─────────────┐ ┌────────────┐
    │  config     │ │  target   │ │   probe     │ │  runner    │
    │  (CLI)      │ │  (URLs)   │ │  (HTTP)     │ │ (Workers)  │
    └─────────────┘ └───────────┘ └─────────────┘ └────────────┘
                                                      │
                                                      ▼
                                               ┌────────────┐
                                               │  stats     │
                                               │(Percentiles)│
                                               └────────────┘
                                                      │
                                                      ▼
                                               ┌────────────┐
                                               │  report    │
                                               │(table/JSON/CSV)│
                                               └────────────┘
```

## Package Responsibilities

### `internal/config`
- Command-line flag parsing
- Configuration validation
- Default values

### `internal/target`
- Reading URLs from a file
- Skipping comments and blank lines
- URL validation (scheme, host, format)

### `internal/probe`
- HTTP client configuration and connection reuse
- Request execution with context
- Latency measurement (fractional milliseconds)
- Status classification (`UP`, `HTTP_ERROR`, `UNREACHABLE`, `CHECK_FAILED`)
- Application-level assertions: exact status codes and classes, response headers,
  and case-sensitive body text
- Retry logic with **linear** backoff

The assertion model lives in `probe` so the package remains a leaf:
`Checks` holds `ExpectedStatus []StatusExpectation`, `BodyContains string`, and
`Headers []HeaderExpectation`. `Check` keeps its original signature and delegates
with zero assertions; `CheckWith` accepts a `Checks` value. Evaluation order is
transport → status → headers → body, and the first failure is returned.

### `internal/runner`
- Bounded worker pool
- Job and result channels
- Deterministic result ordering
- Graceful shutdown and hard cancellation

### `internal/stats`
- Latency statistics (average, min, max, P50/P75/P90/P95)
- Percentile calculation (R-7 linear interpolation)
- Result aggregation

### `internal/report`
- Table output formatting
- JSON serialization
- CSV export

### `internal/version`
- Build-time version metadata (`Version`, `Commit`, `Date`, `GoVersion`)
- Development defaults (`dev` / `unknown`)
- Formatting for the `pulsecheck version` command

The values are injected with `-ldflags -X` at release time; no network or file
access is involved.

### `internal/monitor/*`
- `config`: strict YAML decoding, defaults, and aggregated validation, including
  the optional `checks` assertions (integer codes and status classes, quoted or
  unquoted)
- `store`: SQLite persistence, embedded migrations, configuration sync,
  outcome transactions, and retention pruning
- `state`: pure UP/DOWN/UNKNOWN state machine that returns the next snapshot
  and any incident event
- `exec`: shared job and result types, including the effective `probe.Checks`
  and the persisted status values
- `check`: probe adapter that caches one HTTP client per timeout, carries the
  job's checks into `probe.CheckWith`, and separates run cancellation from real
  probe failures
- `executor`: bounded worker pool with per-monitor overlap rejection
- `scheduler`: one priority-queue loop that schedules every monitor
- `app`: opens the database, syncs configuration, starts pruning, and wires
  the scheduler, executor, probe adapter, and state machine together

## Data Flow

```text
URLs File ──▶ Target Loader ──▶ Valid URLs ──▶ Job Channel (unbuffered)
                                                        │
                              ┌─────────────────────────┘
                              ▼
                    ┌─────────────────┐
                    │  Worker Pool    │
                    │  (N workers)    │
                    └────────┬────────┘
                             │
                    ┌────────┴────────┐
                    ▼                 ▼
             HTTP Probe          HTTP Probe
                    │                 │
                    ▼                 ▼
             Result Channel (unbuffered)
                    │
                    ▼
           Collector goroutine
                    │
                    ▼
           Statistics Engine
                    │
                    ▼
           Report Generator
```

## Continuous Monitoring

`pulsecheck monitor -config pulsecheck.yaml` runs the same probes continuously
and persists measurements, state, and incidents in SQLite.

```text
pulsecheck.yaml ──▶ monitor/config ──▶ validated monitors
                                              │
                                              ▼
                                       monitor/store (SQLite)
                                     config sync + migrations
                                              │
                                              ▼
                                  monitor/scheduler (one loop)
                                  priority queue of due checks
                                              │
                          Submit(job)         ▼
                              ┌────────────────────────┐
                              │  monitor/executor      │
                              │  bounded queue         │
                              │  N fixed workers       │
                              │  per-monitor overlap   │
                              └───────────┬────────────┘
                                          │
                                          ▼
                                  monitor/check
                                  probe adapter (per-timeout cache)
                                          │
                                          ▼
                                  monitor/state
                                  pure state machine
                                          │
                                          ▼
                                  store.ApplyOutcome
                                  result + state + incident
                                  in one transaction
```

### Scheduling and execution

- A single scheduler loop owns a `container/heap` of due times. There is no
  goroutine or ticker per monitor, so scheduling cost scales with the number of
  due checks rather than the number of configured monitors.
- Every monitor runs immediately at startup. The next due time is
  `CompletedAt + interval` (fixed delay), so a slow endpoint cannot overlap
  with itself.
- The executor has a fixed number of workers and a bounded queue. Submitting a
  check for a monitor that is already queued or running is rejected with
  `ErrOverlap`; a full queue is rejected with `ErrQueueFull`. The scheduler
  retries queue-full jobs after a short delay instead of blocking the loop.
- Each check runs under `context.WithTimeout`. A deadline exceeded is a real
  probe failure, not a cancellation.

### State and incidents

`monitor/state.Apply` is pure and deterministic. It takes the current snapshot,
the check outcome, and the configured thresholds, then returns the next
snapshot plus an optional event:

- A monitor starts as `UNKNOWN`.
- Consecutive failures at `failure_threshold` move it to `DOWN` and open an
  incident.
- Consecutive successes at `success_threshold` move it to `UP` and resolve the
  open incident. Only `UP` statuses count as success (default: 2xx/3xx).
- `CHECK_FAILED` is an ordinary failure for the state machine: `Status.OK()` is
  false, it increments failure counters and thresholds, and it participates in
  incident open/resolve with no second state machine.
- A URL change resets the monitor to `UNKNOWN`, clears its counters and
  timestamps, and resolves any open incident with a configuration-change
  reason. Name, interval, timeout, retry, enabled, and checks changes preserve
  runtime state.
- Monitors removed from the YAML file are disabled, never deleted, so their
  history survives. `enabled: false` likewise pauses a monitor without
  resetting it.

### Persistence

- Timestamps are stored as INTEGER Unix milliseconds. Text timestamps are not
  used because RFC3339Nano trimming makes lexical ordering unreliable.
- SQLite runs in WAL mode with foreign keys, a 5000 ms busy timeout,
  `synchronous=NORMAL`, and `MaxOpenConns(1)`. A single connection serialises
  writes from all workers.
- Migrations are embedded and versioned. Schema constraints include one open
  incident per monitor and `ON DELETE RESTRICT` for history. Migration `0002`
  rebuilds `check_results` in one transaction to permit `CHECK_FAILED`, copying
  every row and recreating both indexes; foreign keys and existing history are
  preserved, and no destructive reset occurs.
- Retention deletes only `check_results` older than `retention_days` (default
  30). Monitor rows and incident history are never pruned.
- The database is intended for a single monitor process on a local disk.
  Network shares and OneDrive-synchronised folders can have unreliable locking.

### Shutdown and cancellation

The first interrupt cancels the run context; a second one force-exits. On
cancellation the scheduler stops accepting new checks, the executor drops
queued jobs, and in-flight checks finish. Completed non-canceled results are
persisted before the process exits. A check is marked canceled only when the
run context was canceled and the probe error matches the context error; a
probe timeout or network error is always recorded as a failure, and a
completed successful check is never downgraded.

## Concurrency Design

### Worker pool and lifecycle

```go
// NewPool derives a cancellable context from the application context, so
// Ctrl+C (signal.NotifyContext) cancels in-flight probes.
pool := runner.NewPool(ctx, workers, timeout)
pool.Start()

// Submit blocks until a worker accepts the job. It returns ErrPoolClosed
// (or the context error) instead of panicking once shutdown begins.
if err := pool.Submit(url, retries); err != nil {
    // stop submitting
}

// Shutdown stops accepting jobs, lets in-flight jobs finish, waits for all
// workers and the collector, and returns results in submission order.
results := pool.Shutdown()
```

### Key properties

1. **Bounded concurrency** — exactly `N` workers run simultaneously.
2. **Collector decoupling** — a collector goroutine always drains the results channel, so workers never block on result delivery while the caller is still submitting.
3. **No `close(jobs)`** — the job channel is never closed. Workers stop via a `closing` signal (graceful) or context cancellation (hard). This removes the send-on-closed-channel panic for `Submit` after `Shutdown`.
4. **Idempotent lifecycle** — `Start` starts goroutines only on its first call; `Shutdown` is wrapped in `sync.Once` and repeated or concurrent calls return the same result set.
5. **No lost jobs** — every job accepted by `Submit` produces exactly one result. Cancellation interrupts the probe but still delivers an `UNREACHABLE` result for that job.
6. **Deterministic ordering** — each job carries a submission index; results are sorted by that index before being returned.
7. **Context propagation** — the application context flows from `main` → `app.Run` → `Pool` → `runWorker` → `Probe` → `http.Request`.

### Lifecycle contract

- `Start` may be called multiple times; only the first call starts workers and the collector. Calling it after `Shutdown` is a no-op.
- `Start` must be called before `Submit`. `Submit` before `Start` returns `ErrPoolNotStarted` rather than blocking forever.
- `Submit` may be called concurrently; it returns `ErrPoolClosed` after shutdown begins.
- `Shutdown` may be called before `Start`, concurrently, and repeatedly; it is idempotent. A `Cancel` (or cancelled parent) followed by `Shutdown` always stops the workers, closes the results channel, and terminates the collector goroutine.
- Concurrent `Submit`/`Shutdown` is safe: accepted jobs complete and later `Submit` calls fail cleanly.
- Cancellation is a separate, explicit policy: accepted jobs still produce results, but their probes are reported as `UNREACHABLE` instead of completed measurements.

### Channel design

```text
Job channel:    unbuffered  chan Job
Result channel: unbuffered  chan indexedResult
```

- The job channel is unbuffered: `Submit` provides natural backpressure and only returns once a worker has accepted the job.
- The result channel is unbuffered but always drained by the collector goroutine.
- The result channel is closed exactly once, after all workers have stopped.

## Error Handling

### Classification

| Category | HTTP Codes | Network Errors | Retry |
|----------|------------|----------------|-------|
| UP | 2xx, 3xx (or any configured match) | — | No |
| HTTP_ERROR | 4xx, 5xx (or unexpected status) | — | 5xx only |
| CHECK_FAILED | Assertion failure with a passing status | — | No |
| UNREACHABLE | — | DNS, timeout, connection, TLS | Yes |

Reachability and application health are kept distinct: a reachable `404` is `HTTP_ERROR`, not `UP`. Status expectations override the default 2xx/3xx range; an assertion failure after a passing status is `CHECK_FAILED`, and transport failures stay `UNREACHABLE`.

### Retry strategy

```text
Attempt 1 ──▶ Failure ──▶ Wait 200ms ──▶ Attempt 2 ──▶ Failure ──▶ Wait 400ms ──▶ Attempt 3
```

- **Linear** backoff: `attempt * 200ms`.
- Maximum retries configured via `-retries` (in addition to the first attempt).
- The context is checked before each attempt and during the backoff wait.

## Statistics Methodology

Latency statistics are computed over successful (`UP`) results only. Percentiles use **linear interpolation between the two closest ranks** (R-7 / Excel `PERCENTILE.INC` / NumPy `linear`):

```text
rank  = (p / 100) * (n - 1)
value = sorted[floor(rank)] + (rank - floor(rank)) * (sorted[floor(rank)+1] - sorted[floor(rank)])
```

The same convention is used for P50, P75, P90, and P95.

## Testing Strategy

### Unit tests
- Each package tested in isolation
- Table-driven tests for validation and percentile math
- Boundary values: empty, single element, even size, duplicates, large datasets

### Integration tests
- `httptest.Server` for real HTTP interactions
- Retry, timeout, redirect, and bounded-body behavior
- Application checks: exact codes and classes, body present/missing/case
  sensitivity, headers (case-insensitive names, exact values, multiple values,
  missing), the 64 KiB inspection limit and truncation diagnostic, body closure
  on every path, cancellation during body inspection, and no retry on
  `CHECK_FAILED`
- Config validation: strict YAML errors, empty lists/strings, duplicates,
  status classes, header names/values, and backward-compatible legacy files
- Store: `CHECK_FAILED` persistence, migration from the prior schema with rows,
  indexes, foreign keys, and the AUTOINCREMENT high-water mark preserved,
  empty-database and repeated migration, rollback after a failed migration, and
  checks-only configuration changes preserving monitor state
- Security: a sentinel configured as `body_contains` never appears in probe
  diagnostics, persisted check results, incident causes, or application logs
- Concurrency verification with atomic counters
- Start idempotency, shutdown-before-start, draining, duplicate/concurrent shutdown, cancellation-with-results, submit-after-shutdown, submit-before-start, cancel-then-shutdown collector termination, zero-worker clamping, and goroutine lifecycle
- `cmd/pulsecheck` signal watcher: first signal cancels, second force-exits with 130, and `done` stops the watcher without exiting
- `app.Run` end-to-end: temporary targets file → real probe → JSON/table/CSV report → counts, status codes, latency, error handling and cancellation
- Failing writers verify reporting errors are propagated

### Fuzz tests
- `FuzzValidator_Validate` and `FuzzLoader_LoadFromFile` ensure parsing never panics on arbitrary input.

### Race detection
- CI runs `go test -race -count=1 -timeout 2m ./...`.

## Security Considerations

- No user input is executed as code.
- URL validation restricts targets to `http` and `https` schemes, requires a host, and rejects userinfo. This is a scheme/format restriction, **not** a complete SSRF defence (internal addresses are not blocked).
- Query strings are supported for monitoring, but transport diagnostics never persist the target URL or its query values; the error category and hostname are retained.
- Redirects are limited to 10 to prevent infinite loops.
- Response bodies are read through a bounded `io.LimitReader`: 1 KiB when no
  body assertion is configured, and 64 KiB when `body_contains` is set.
- Raw response bodies, response header values, and configured assertion values
  are never persisted or copied into diagnostics, so assertions cannot leak
  response payloads or secrets.
- Assertion diagnostics identify the failing assertion without echoing the
  configured `body_contains` literal or expected header value.

### Response-body limits

Only the status code and headers are required without a body assertion, so at
most 1 KiB of each response body is drained and the payload is discarded. When
`body_contains` is configured, at most 64 KiB (65,536 bytes) is inspected; one
extra byte is read to detect truncation, and only the first 64 KiB is searched.

- **Connection reuse.** `net/http` recycles a connection only after the body has
  been read to EOF and closed. Responses within the limit are fully consumed and
  their connections return to the idle pool. A larger body stops at the limit,
  so `Close` tears that connection down rather than reusing it.
- **Latency measurement.** `LatencyMS` is sampled when `Do` returns — after the
  response headers, before the body read — so the limit never inflates one
  measurement. Its effect is indirect: small-body targets reuse connections and
  avoid repeat TCP/TLS handshakes, while large-body targets re-dial and pay the
  handshake on their next probe.
- **Truncation.** If the expected text is absent and more data existed beyond
  the inspected prefix, the diagnostic explicitly states that the body was
  truncated and names the 65,536-byte limit.
- **Trade-off.** The limit avoids downloading large payloads and keeps probe cost
  bounded, at the cost of connection reuse for large-body endpoints.

- No request authentication is supported: URL userinfo is rejected, and no custom request headers or tokens are sent.

## Performance Characteristics

| Metric | Value |
|--------|-------|
| Max concurrent connections | `-workers` (default 10) |
| Idle connection pool | 100 connections |
| Connection keep-alive | 90 seconds |
| Response body read | ≤ 1 KiB normally; ≤ 64 KiB with `body_contains` |

## Extensibility Points

1. **Probe engine** — could be extended for gRPC or WebSocket targets.
2. **Report generator** — new output formats (e.g. Prometheus, InfluxDB).
3. **Retry policy** — pluggable retry strategies.
4. **Target source** — stdin, HTTP APIs, or databases.

## Build and Release Architecture

### Version injection

`internal/version` exposes four string variables with development defaults. The
release pipeline sets them at link time:

```bash
go build -trimpath -buildvcs=false \
  -ldflags="-s -w -buildid= \
    -X .../internal/version.Version=v1.0.0 \
    -X .../internal/version.Commit=<sha> \
    -X .../internal/version.Date=<rfc3339> \
    -X .../internal/version.GoVersion=<go version>" \
  ./cmd/pulsecheck
```

`-trimpath` removes local filesystem paths; `-buildvcs=false` keeps VCS state
out of the binary because the commit is injected explicitly. Builds are static
(`CGO_ENABLED=0`) and depend only on pure-Go modules and the Go standard library.

### Release workflow

`.github/workflows/release.yml` runs on `v*` tags:

1. `ci` — calls the reusable `ci.yml` workflow, so the release cannot publish
   unless formatting, vet, tests, the race detector, and the build all pass.
2. `build` — a `fail-fast: false` matrix across six targets:
   linux/amd64, linux/arm64, darwin/amd64, darwin/arm64, windows/amd64,
   windows/arm64. Each job builds, inspects the binary with `go version -m`,
   executes `version` when the target matches the runner, archives, computes a
   SHA-256, and emits a per-target metadata file.
3. `release` — downloads every artifact, concatenates checksums, verifies them,
   merges per-target metadata into `manifest.json`, generates release notes from
   git history, and publishes the GitHub Release.

Artifact naming is `pulsecheck_<version>_<os>_<arch>` (`.zip` on Windows,
`.tar.gz` elsewhere). Every release ships the archives, `checksums.txt`, and
`manifest.json`.

### Security and supply chain

- Workflow permissions are `contents: read` by default; only the release job
  opts into `contents: write` (plus `actions: read` for artifact downloads).
- Third-party actions are pinned to commit SHAs.
- No secrets are exposed beyond the automatic `GITHUB_TOKEN`.
- Release artifacts are verified against `checksums.txt` before publishing.
- `fail_on_unmatched_files` prevents publishing a release with missing assets.
- On targets that can run on their own runner, the binary's reported version
  and commit are asserted against the tag before packaging.

## Future Architecture Changes

### Delivered — Periodic monitoring
- Single-loop scheduler with fixed-delay intervals
- SQLite storage, configuration sync, and retention
- State machine and incident history
- YAML configuration and `pulsecheck monitor`

### Next — Notifications and trends
- Webhook/Telegram/Discord delivery
- Per-endpoint latency trend queries
- HTML dashboard

### v0.3 — Distributed
- Coordinator/worker separation
- Centralized result aggregation

### v1.0 — Stability
- Stable public APIs
- Comprehensive integration tests
- Performance benchmarks