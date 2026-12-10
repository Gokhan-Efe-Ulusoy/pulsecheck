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
- Status classification (`UP`, `HTTP_ERROR`, `UNREACHABLE`)
- Retry logic with **linear** backoff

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
| UP | 2xx, 3xx | — | No |
| HTTP_ERROR | 4xx, 5xx | — | 5xx only |
| UNREACHABLE | — | DNS, timeout, connection, TLS | Yes |

Reachability and application health are kept distinct: a reachable `404` is `HTTP_ERROR`, not `UP`.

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
- URL validation restricts targets to `http` and `https` schemes and requires a host. This is a scheme/format restriction, **not** a complete SSRF defence (internal addresses are not blocked).
- Redirects are limited to 10 to prevent infinite loops.
- Response bodies are read through a 1 KiB `io.LimitReader` to avoid unbounded downloads.

### 1 KiB response-body limit

Only the status code and header latency are required, so at most 1 KiB of each
response body is drained and the payload is discarded.

- **Connection reuse.** `net/http` recycles a connection only after the body has
  been read to EOF and closed. Responses whose body is ≤ 1 KiB are fully
  consumed and their connections return to the idle pool. A larger body stops
  at 1 KiB, so `Close` tears that connection down rather than reusing it.
- **Latency measurement.** `LatencyMS` is sampled when `Do` returns — after the
  response headers, before the body read — so the cap never inflates one
  measurement. Its effect is indirect: small-body targets reuse connections and
  avoid repeat TCP/TLS handshakes, while large-body targets re-dial and pay the
  handshake on their next probe.
- **Trade-off.** The cap avoids downloading large payloads and keeps probe cost
  bounded, at the cost of connection reuse for large-body endpoints.

- No authentication credentials are handled.

## Performance Characteristics

| Metric | Value |
|--------|-------|
| Max concurrent connections | `-workers` (default 10) |
| Idle connection pool | 100 connections |
| Connection keep-alive | 90 seconds |
| Response body read | ≤ 1 KiB per response |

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

### v0.2 — Periodic monitoring
- Scheduler component
- In-memory or SQLite storage
- Delta reporting

### v0.3 — Distributed
- Coordinator/worker separation
- Centralized result aggregation

### v1.0 — Stability
- Stable public APIs
- Comprehensive integration tests
- Performance benchmarks