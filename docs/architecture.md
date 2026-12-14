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
- Shared request specification: method, custom headers, literal body, content
  type, and Basic/Bearer authentication
- Request execution with context
- Latency measurement (fractional milliseconds)
- Status classification (`UP`, `HTTP_ERROR`, `UNREACHABLE`, `CHECK_FAILED`)
- Application-level assertions: exact status codes and classes, response headers,
  case-sensitive body text, and deterministic JSON assertions
- Secret redaction for diagnostics
- Retry logic with **linear** backoff

The assertion model lives in `probe` so the package remains a leaf:
`Checks` holds `ExpectedStatus []StatusExpectation`, `BodyContains string`,
`Headers []HeaderExpectation`, and `JSON []JSONAssertion`.
`RequestSpec` holds the method, headers, body, content type, and `Auth`.
`Check` keeps its original signature and delegates with zero assertions and a
zero request (GET); `CheckWith` accepts `Checks`; `CheckRequest` accepts both a
`RequestSpec` and `Checks`. Evaluation order is transport → status → headers →
body text → JSON, and the first failure is returned.

`Auth` and `RequestHeader` implement `String`/`GoString` so accidental
formatting redacts credential and header values. `RequestSpec.Validate` and
`Checks` validation are also invoked from configuration loading, so a
programmatic caller cannot bypass the rules.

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
  the optional request specification, authentication, `checks` assertions
  (integer codes and status classes, quoted or unquoted), and JSON assertions
- `store`: SQLite persistence, embedded migrations, configuration sync,
  outcome transactions, and retention pruning
- `state`: pure UP/DOWN/UNKNOWN state machine that returns the next snapshot
  and any incident event
- `exec`: shared job and result types, including the effective `probe.RequestSpec`,
  `probe.Checks`, and the persisted status values
- `check`: probe adapter that caches one HTTP client per timeout, carries the
  job's request specification and checks into `probe.CheckRequest`, and
  separates run cancellation from real probe failures
- `executor`: bounded worker pool with per-monitor overlap rejection
- `scheduler`: one priority-queue loop that schedules every monitor
- `app`: opens the database, syncs configuration, starts pruning, and wires
  the scheduler, executor, probe adapter, and state machine together

## Request Specification and Secrets

Continuous monitoring uses one shared request specification rather than a
second probe stack:

```text
YAML monitor ──▶ config.Monitor{Request, Checks}
              ──▶ scheduler.exec.Job{Request, Checks}
              ──▶ check.Checker
              ──▶ probe.CheckRequest(ctx, url, retries, RequestSpec, Checks)
```

The zero `probe.RequestSpec` is a GET with no custom headers, body, or
authentication. Batch mode (`pulsecheck -input`) continues to use
`probe.Check`, which delegates to `CheckWith` and a zero request, so its
behavior is unchanged.

**Methods.** `GET`, `POST`, `PUT`, `PATCH`, `DELETE`, and `HEAD` are supported.
Configuration accepts method names case-insensitively and normalises them to
canonical upper case; there is no silent conversion between methods. A body is
rejected for `GET` and `HEAD`, and response-body assertions are rejected for
`HEAD` because HTTP forbids a response body there.

**Headers and body.** Configuration applies the default `User-Agent` first, then
custom headers, then the explicit `Content-Type`. `Host`, `Content-Length`,
`Transfer-Encoding`, hop-by-hop headers, `Authorization`, and `Content-Type` are
reserved and rejected as custom headers; `Authorization` and `Content-Type` have
dedicated fields. Header names are validated and duplicate names that differ
only by case are rejected. Values are validated for control characters and
surrounding whitespace instead of being silently trimmed. Request bodies are
literal byte strings capped at 64 KiB; empty bodies are explicit. JSON is never
marshalled or re-encoded, and the content type is never inferred beyond the
documented text default. A fresh `bytes.Reader` is created for every attempt, so
retries replay exactly the configured bytes. Retries still follow the existing
transient-failure policy; non-idempotent methods should use `retries: 0`.

**Authentication and redaction.** Basic and Bearer authentication are mutually
exclusive and validated at load time. URL userinfo remains rejected, so
credentials cannot be placed in the URL. `auth.password`, `auth.token`,
`auth.username`, and custom header values may use `env:NAME`; resolution happens
once during configuration loading, and an unset variable is reported by name
without a value. Secrets live only in memory and are never written to SQLite,
which stores only the URL, status, timing, and a redacted diagnostic. Probe
errors are passed through a longest-first secret-redaction step, and `Auth` and
`RequestHeader` format themselves with `[REDACTED]`. Incident causes and
application logs use the already-redacted probe error. The current environment
mechanism is intentionally narrow; a future secret provider can resolve the
same fields at load time without changing `exec.Job` or `probe.RequestSpec`.

**Redirects.** The client follows at most 10 redirects. If the original request
carries authentication, a custom header (including a custom `User-Agent`), a
cookie, or a non-empty body, a cross-host (including port) redirect or an
HTTPS-to-HTTP downgrade is refused with `UNREACHABLE` rather than forwarding the
secret. A cross-host redirect that is allowed (no sensitive data) has its
automatically generated `Referer` header removed, so the original URL, path, and
query parameters are never disclosed to the new host. Same-origin redirects keep
the standard `net/http` semantics, including the 301/302/303 method change and
the 307/308 replayed method and body.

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
- Every job carries the monitor's validated `probe.RequestSpec` and
  `probe.Checks`; neither is looked up or reconstructed in the executor.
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
- In continuous monitoring, the same retry policy applies to the configured
  method. A fresh request body reader is created for each attempt, so every
  retry sends identical bytes. Because `POST` and `PATCH` are not necessarily
  idempotent, operators should disable retries when repetition is unsafe.
- Assertion failures (`CHECK_FAILED`) are never retried.

## JSON Assertions and JSONPath Decision

### Model

`probe.Checks.JSON` is a list of `probe.JSONAssertion` values. Each assertion
compiles its path once when built through `NewJSONAssertion` and stores the
unexported step list alongside the public configuration. A directly constructed
assertion is compiled lazily during evaluation. The supported operations are:

| Operation | Field | Semantics |
|-----------|-------|-----------|
| `exists` | `exists: true/false` | Presence; explicit `null` counts as present |
| `equals` | `equals: <scalar>` | Scalar equality with matching JSON type |
| `not_equals` | `not_equals: <scalar>` | Scalar inequality; path must be present |
| `type` | `type: <type>` | Type assertion for scalars, objects, arrays, or null |

The path grammar is deliberately small: dot-separated object keys and
zero-based array indexes, with a root-level index allowed. The parser rejects
empty segments, trailing dots, malformed brackets, leading-zero indexes, more
than 32 segments, paths longer than 512 characters, and indexes above
1,000,000. Evaluation is a single walk over the decoded value and cannot
execute code, allocate per-step temporaries, or fan out over wildcards.

`encoding/json` with `UseNumber` parses at most 1 MiB of the response. Numbers
compare with `math/big.Rat`, so `2`, `2.0`, and `2e0` are equal and compare
exactly rather than through binary floating point. No type coercion is
performed. Empty bodies, malformed JSON, and trailing data fail the assertion;
raw response values and configured expected values never appear in diagnostics.
Failures remain `CHECK_FAILED` and are not retried.

### JSONPath dependency decision

No JSONPath module is added. The evaluated alternatives were:

| Candidate | Findings | Decision |
|-----------|----------|----------|
| `github.com/PaesslerAG/jsonpath` | General parser/evaluator; supports filters and scripts; small maintenance surface; full dialect brings unbounded filter evaluation and cardinality | Reject |
| `github.com/oliveagle/jsonpath` | Older JSONPath implementation; limited recent maintenance; non-deterministic multi-match behavior is not needed for health checks | Reject |
| `k8s.io/client-go/util/jsonpath` | Pulls a large Kubernetes dependency tree and a templating-oriented dialect; far more surface than a single-value assertion needs | Reject |
| `github.com/ohler55/ojg` | Fast parser with a JSONPath implementation; adds a sizeable dependency for a feature that needs only key/index traversal | Reject |
| Standard library traversal (implemented) | No new module, exact control over determinism and limits, trivial audit surface, already tested for malformed expressions | Adopt |

The requirement was a single deterministic value at a known path. Filters,
wildcards, recursive descent, and computed expressions introduce multiple-match
semantics (which match wins?), dialect differences, and evaluation-cost bounds
that are disproportionate to health checks. The maintained alternative is the
small parser in `internal/probe/json.go`, whose grammar is documented and
covered by unit tests. If multi-match queries become a real requirement, the
extension point is a new, explicitly bounded assertion operation rather than
silently widening this grammar.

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
- Request specification: every supported method, GET default, custom-header
  precedence and validation, literal body replay across retries, Basic and
  Bearer authentication, `env:` resolution, same-origin redirects, refusal of
  cross-host and HTTPS-to-HTTP redirects with credentials, and secret
  redaction in errors and formatted values
- JSON assertions: path parsing, existence versus explicit `null`, nested
  objects and arrays, string/number/boolean/null equality, numeric equivalence,
  type mismatches, malformed/trailing/empty bodies, the 1 MiB read limit, the
  64-assertion limit, and absence of response/expected values in diagnostics
- Config validation: strict YAML errors, empty lists/strings, duplicates,
  status classes, header names/values, request method/body/content-type
  combinations, authentication validation, JSON assertion shapes, and
  backward-compatible legacy files
- Store: `CHECK_FAILED` persistence, migration from the prior schema with rows,
  indexes, foreign keys, and the AUTOINCREMENT high-water mark preserved,
  empty-database and repeated migration, rollback after a failed migration, and
  checks-only configuration changes preserving monitor state
- Security: a sentinel configured as `body_contains`, a request header, or an
  authentication secret never appears in probe diagnostics, persisted check
  results, incident causes, or application logs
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
- Redirects are limited to 10 to prevent infinite loops. Cross-host redirects and HTTPS-to-HTTP downgrades are refused while authentication, custom headers (including a custom `User-Agent`), cookies, or a request body are present, so credentials are never forwarded to an unrelated host. An allowed cross-host redirect drops the `Referer` header so the original URL and query string are not disclosed.
- Request bodies are limited to 64 KiB and custom request headers to 64 per monitor. Header values are rejected if they contain control characters or surrounding whitespace; reserved names (`Host`, `Content-Length`, `Transfer-Encoding`, hop-by-hop headers such as `Connection`, `Keep-Alive`, `Proxy-Connection`, `TE`, `Trailer`, `Upgrade`, `Proxy-Authenticate`, `Authorization`, `Content-Type`) cannot be supplied as raw custom headers.
- JSON assertions are capped at 64 at both the configuration layer and the probe boundary, so a programmatic caller cannot bypass the limit; an oversized assertion set fails deterministically before any network request.
- Basic and Bearer authentication are mutually exclusive. URL userinfo is rejected. Credentials may be literal YAML values or resolved from the environment with `env:NAME`; resolution errors name the variable, never its value.
- Secrets are held only in memory. They are not written to SQLite and are redacted from probe errors, incident causes, application logs, and `-validate` output. `Auth` and `RequestHeader` provide redacting `String`/`GoString` methods.
- Response bodies are read through a bounded `io.LimitReader`: 1 KiB when no
  body assertion is configured, 64 KiB when `body_contains` is set, and 1 MiB
  when JSON assertions are configured.
- Raw response bodies, response header values, configured assertion values, and
  configured expected JSON values are never persisted or copied into
  diagnostics.
- Assertion diagnostics identify the failing assertion without echoing the
  configured `body_contains` literal, expected header value, response value, or
  configured JSON expected value. JSON diagnostics report the path, operation,
  and type names only.
- JSON parsing is capped at 1 MiB, assertions at 64, and path evaluation at 32
  segments. Parsing and evaluation therefore have explicit memory and CPU
  bounds; the decoded tree is discarded after the check. Exact numeric
  comparison additionally rejects number tokens longer than 128 bytes or with
  an exponent beyond ±10,000 before expanding through `big.Rat`.

### Response-body limits

Only the status code and headers are required without a body assertion, so at
most 1 KiB of each response body is drained and the payload is discarded. When
`body_contains` is configured, at most 64 KiB (65,536 bytes) is inspected; one
extra byte is read to detect truncation, and only the first 64 KiB is searched.
When JSON assertions are configured, at most 1 MiB is buffered for parsing; a
larger response fails with an explicit limit diagnostic instead of being
partially parsed. When body text and JSON assertions are combined, one read
covers both and the JSON limit governs the buffered data.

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
  truncated and names the 65,536-byte limit. A JSON response over 1 MiB fails
  with the JSON inspection limit instead of being partially parsed.
- **Trade-off.** The limit avoids downloading large payloads and keeps probe cost
  bounded, at the cost of connection reuse for large-body endpoints.

## Performance Characteristics

| Metric | Value |
|--------|-------|
| Max concurrent connections | `-workers` (default 10) |
| Idle connection pool | 100 connections |
| Connection keep-alive | 90 seconds |
| Response body read | ≤ 1 KiB normally; ≤ 64 KiB with `body_contains`; ≤ 1 MiB with JSON assertions |
| Request body | ≤ 64 KiB per monitor |
| Custom request headers | ≤ 64 per monitor |
| JSON assertions | ≤ 64 per monitor; ≤ 32 path segments |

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

### Delivered — Advanced HTTP monitoring
- Configurable methods, custom request headers, literal bodies, and content types
- Basic/Bearer authentication with environment references and redaction
- Deterministic JSON assertions with a bounded path subset
- Redirect credential controls and request/response size limits

### Next — Notifications and trends
- Webhook/Telegram/Discord delivery
- Per-endpoint latency trend queries
- HTML dashboard

### Next — Secret providers
- Resolve `env:`-style references from an external provider at load time
- Keep `probe.RequestSpec` and monitors unchanged
- Never persist or log resolved values

### v0.3 — Distributed
- Coordinator/worker separation
- Centralized result aggregation

### v1.0 — Stability
- Stable public APIs
- Comprehensive integration tests
- Performance benchmarks