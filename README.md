# PulseCheck

A lightweight concurrent HTTP endpoint monitoring tool built with Go. Measure availability, response times, HTTP status codes and latency statistics.

PulseCheck is a local-first developer tool: you give it a list of URLs, it probes them concurrently, and it reports whether they are reachable, what HTTP status they returned, and how their latency is distributed.

## Features

- **Concurrent checking** — probe multiple URLs simultaneously with a bounded worker pool
- **Continuous monitoring** — YAML-defined intervals, SQLite history, and automatic incident tracking
- **Application-aware checks** — exact status codes and status classes, response-body text, and exact response-header assertions
- **Latency statistics** — average, minimum, maximum, and P50 / P75 / P90 / P95 percentiles
- **Smart retry logic** — automatic retry on transient failures (timeouts, connection errors, HTTP 5xx)
- **Multiple output formats** — terminal table, JSON, and CSV
- **Graceful shutdown** — the first Ctrl+C cancels in-flight requests through context propagation; a second Ctrl+C force-quits
- **Deterministic results** — results are reported in the order URLs were submitted
- **CGO-free** — pure-Go dependencies; no C compiler is needed to build or run
- **Cross-platform** — works on Windows, Linux, and macOS (amd64 and arm64)

## Installation

### Pre-built Binaries (Recommended)

Download the latest release for your platform from [GitHub Releases](https://github.com/Gokhan-Efe-Ulusoy/pulsecheck/releases).

| OS | Arch | Artifact |
|----|------|----------|
| Linux | amd64 | `pulsecheck_vX.Y.Z_linux_amd64.tar.gz` |
| Linux | arm64 | `pulsecheck_vX.Y.Z_linux_arm64.tar.gz` |
| macOS | amd64 | `pulsecheck_vX.Y.Z_darwin_amd64.tar.gz` |
| macOS | arm64 | `pulsecheck_vX.Y.Z_darwin_arm64.tar.gz` |
| Windows | amd64 | `pulsecheck_vX.Y.Z_windows_amd64.zip` |
| Windows | arm64 | `pulsecheck_vX.Y.Z_windows_arm64.zip` |

**Linux/macOS:**
```bash
# Example for Linux amd64
curl -L -o pulsecheck.tar.gz https://github.com/Gokhan-Efe-Ulusoy/pulsecheck/releases/download/vX.Y.Z/pulsecheck_vX.Y.Z_linux_amd64.tar.gz
tar -xzf pulsecheck.tar.gz
sudo mv pulsecheck /usr/local/bin/
```

**Windows (PowerShell):**
```powershell
# Example for Windows amd64
Invoke-WebRequest -Uri "https://github.com/Gokhan-Efe-Ulusoy/pulsecheck/releases/download/vX.Y.Z/pulsecheck_vX.Y.Z_windows_amd64.zip" -OutFile "pulsecheck.zip"
Expand-Archive -Path "pulsecheck.zip" -DestinationPath "."
Move-Item -Path "pulsecheck.exe" -Destination "C:\path\in\PATH\pulsecheck.exe"
```

### Verify Checksums

Each release publishes `checksums.txt` alongside the archives. Verify the
archive you downloaded **before** extracting it.

**Linux/macOS:**
```bash
# Verify just the archive you downloaded (recommended). Use shasum on macOS,
# which does not ship sha256sum.
grep -F "pulsecheck_vX.Y.Z_linux_amd64.tar.gz" checksums.txt | sha256sum -c -
grep -F "pulsecheck_vX.Y.Z_darwin_arm64.tar.gz" checksums.txt | shasum -a 256 -c -

# Or verify every archive present in the current directory at once
# (GNU coreutils only; not available on macOS by default).
sha256sum --ignore-missing -c checksums.txt
```

**Windows (PowerShell):**
```powershell
# Compare the downloaded archive against the published checksum.
$archive  = "pulsecheck_vX.Y.Z_windows_amd64.zip"
$expected = (Select-String -Path checksums.txt -Pattern ([regex]::Escape($archive))).Line.Split()[0]
$actual   = (Get-FileHash -Algorithm SHA256 $archive).Hash.ToLower()
if ($actual -eq $expected) { "OK" } else { "CHECKSUM MISMATCH" }
```

### From Source

Requires Go 1.26 or later.

```bash
git clone https://github.com/Gokhan-Efe-Ulusoy/pulsecheck.git
cd pulsecheck
go build -o pulsecheck ./cmd/pulsecheck
```

### Version Information

```bash
pulsecheck version
```

Output:
```
pulsecheck v1.0.0
  commit: abc1234
  date:   2024-01-15T10:30:00Z
  go:     go1.26.0
```

Local builds (without `-ldflags`) show `dev` / `unknown` values. The release
pipeline injects the metadata at compile time:

```bash
go build -trimpath -buildvcs=false \
  -ldflags="-s -w -buildid= \
    -X github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/version.Version=v1.0.0 \
    -X github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/version.Commit=$(git rev-parse --short HEAD) \
    -X github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/version.Date=$(date -u +%Y-%m-%dT%H:%M:%SZ) \
    -X github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/version.GoVersion=$(go env GOVERSION)" \
  -o pulsecheck ./cmd/pulsecheck
```

## Quick Start

Create a file with URLs to check:

```text
# targets.txt
https://example.com
https://google.com
https://github.com
https://api.github.com
```

Run PulseCheck:

```bash
./pulsecheck -input targets.txt
```

### Continuous Monitoring

For long-running checks, copy `pulsecheck.example.yaml`, adjust the monitors,
and start the daemon:

```bash
cp pulsecheck.example.yaml pulsecheck.yaml
./pulsecheck monitor -config pulsecheck.yaml
```

`monitor` validates the file, reconciles it with `state_file` (SQLite), checks
every endpoint immediately, and then repeats each check at its interval. The
first Ctrl+C stops gracefully; a second one force-quits.

## Configuration

| Flag | Default | Description |
|------|---------|-------------|
| `-input` | *(required)* | Path to file containing URLs to check |
| `-workers` | `10` | Number of concurrent workers |
| `-timeout` | `5s` | HTTP request timeout per attempt |
| `-retries` | `1` | Number of retry attempts on failure (in addition to the first attempt) |
| `-format` | `table` | Output format: `table`, `json`, `csv` |
| `-output` | `stdout` | Output file path (use `stdout` for terminal) |

The input file is read line by line. Blank lines and lines beginning with `#` are ignored. Every other line must be a valid `http` or `https` URL; the first invalid line aborts the run with a descriptive error.

### Monitor configuration (YAML)

`pulsecheck monitor` uses a separate YAML file. Decoding is strict: unknown
fields, duplicate keys, duplicate monitor IDs, multiple documents, and bare
numbers where durations are expected are rejected.

```yaml
workers: 10
queue_size: 100          # default: number of monitors
state_file: pulsecheck.db
failure_threshold: 2
success_threshold: 2
retention_days: 30

monitors:
  - id: api-health
    name: API Health
    url: https://api.example.com/health
    interval: 30s
    timeout: 5s
    retries: 2
    enabled: true
    checks:
      expected_status: [200, "2xx"]
      body_contains: "healthy"
      headers:
        Content-Type: "application/json"
```

| Field | Default | Description |
|-------|---------|-------------|
| `workers` | `10` | Concurrent checks across all monitors |
| `queue_size` | number of monitors | Bounded executor queue |
| `state_file` | `pulsecheck.db` | SQLite path, resolved relative to the config file |
| `failure_threshold` | `2` | Consecutive failures before a monitor becomes DOWN |
| `success_threshold` | `2` | Consecutive successes before a monitor becomes UP |
| `retention_days` | `30` | Prune check results older than this; incidents are never pruned |
| `monitors[].id` | *(required)* | Stable identity; letters, digits, `.`, `_`, `-` |
| `monitors[].name` | monitor ID | Display name |
| `monitors[].url` | *(required)* | `http` or `https` endpoint; URL userinfo is rejected |
| `monitors[].interval` | *(required)* | Delay after a check completes before the next one starts |
| `monitors[].timeout` | *(required)* | Per-attempt HTTP timeout |
| `monitors[].retries` | `1` | Additional attempts after the first failure |
| `monitors[].enabled` | `true` | Set to `false` to pause a monitor without deleting its history |
| `monitors[].checks` | *(none)* | Optional application-level assertions; see below |
| `monitors[].checks.expected_status` | *(none)* | Non-empty list of exact codes (100–599) and status classes (`1xx`–`5xx`, quoted or unquoted); omitted keeps HTTP 200–399 |
| `monitors[].checks.body_contains` | *(none)* | Literal, case-sensitive response-body text; the first 64 KiB is inspected |
| `monitors[].checks.headers` | *(none)* | Header names to exact values; names are case-insensitive |

#### Configuration synchronization

The YAML file is reconciled with the database at every start. Existing monitor
rows are updated in place, so only a change that alters the monitored target
invalidates operational state.

| Configuration change | Operational state |
|----------------------|-------------------|
| `url` changes | Reset status to `UNKNOWN`, clear counters and last-check timestamps, and resolve any open incident with the resolution `configuration changed` |
| `name` changes | Preserve status, counters, timestamps, and history |
| `interval` changes | Preserve status, counters, timestamps, and history |
| `timeout` changes | Preserve status, counters, timestamps, and history |
| `retries` changes | Preserve status, counters, timestamps, and history |
| `enabled` changes | Preserve state; `false` pauses checks without deleting history, and re-enabling resumes from the stored state |
| `checks` changes | Preserve status, counters, timestamps, and history; the new assertions apply on the next check |
| Monitor removed from the file | Disable it; rows and history are retained, never deleted |

A URL change is the only configuration change that changes what is being
monitored, so it is the only one that resets operational state. Incident
history is kept even when an open incident is resolved as a configuration
change.

Scheduling uses a fixed delay measured from completion, so a slow endpoint
never overlaps with itself. Only `UP` (2xx/3xx) counts as success. An incident
opens when a monitor transitions to DOWN and resolves on DOWN to UP.

Keep `state_file` on a local disk, and run only one monitor process per state
file. Check results can be pruned; monitor rows and incident history are kept.

### Application-aware checks

The optional `checks` block asserts application-level behavior after a
successful transport:

```yaml
monitors:
  - id: api-health
    url: https://api.example.com/health
    interval: 30s
    timeout: 5s
    checks:
      expected_status: [200, 2xx, "3xx"]
      body_contains: "\"status\":\"healthy\""
      headers:
        Content-Type: "application/json"
        Cache-Control: "no-cache"
```

| Assertion | Syntax | Matching |
|-----------|--------|----------|
| `expected_status` | Non-empty list of exact codes (`100`–`599`) and status classes (`1xx`–`5xx`, quoted or unquoted) | The response status must match **any** entry. Unquoted `200` is an exact code. A class may be written unquoted (`2xx`) or quoted (`"2xx"`); both forms are equivalent. |
| `body_contains` | Non-empty string | Literal, **case-sensitive** substring search in the first 64 KiB (65,536 bytes) of the response body. |
| `headers` | Mapping of header name to exact value | Header names are **case-insensitive**; values must match **exactly**. When a header has multiple values, any one match succeeds. |

Rules:

- `expected_status` must contain at least one entry. If omitted, the original
  HTTP 200–399 success range is used.
- Empty or whitespace-only `body_contains` and `headers` values are rejected.
- Duplicate status entries and duplicate header names (including names that
  differ only by case) are rejected.
- Regular HTTP header-name characters are required; an empty or invalid name is
  rejected.

**Evaluation order and failure statuses.** Each attempt evaluates transport,
then status, then headers, then body, and returns the first failure:

| Failure | Status | Retry |
|---------|--------|-------|
| DNS, connection, TLS, or timeout | `UNREACHABLE` | Yes, as before |
| Status does not match `expected_status` | `HTTP_ERROR` | HTTP 5xx only, as before |
| Header or body assertion fails | `CHECK_FAILED` | No |
| Everything matches | `UP` | No |

`CHECK_FAILED` is a first-class failure: `.OK()` is false, it increments failure
counters, contributes to thresholds, and opens/resolves incidents exactly like
`HTTP_ERROR`. Assertion failures are not retried, because a missing header or
body text rarely changes between immediate attempts.

**Body inspection.** Without `body_contains`, at most 1 KiB is drained so small
responses can reuse the connection. With `body_contains`, at most 64 KiB is
inspected; one extra byte detects truncation. If the expected text is not found
and the response was larger than the inspected prefix, the diagnostic says the
body was truncated and names the 65,536-byte limit. Raw bodies, configured
assertion values, and response header values are never persisted or included in
diagnostics. Transport diagnostics also omit the target URL, so query-string
values are never persisted in error messages; the error category and hostname
are retained.

**Diagnostics** are actionable and do not leak payloads or configured secrets,
for example:

```text
expected HTTP status 200 or 2xx, received 503
response header "Content-Type" did not match expected value
response header "X-Request-Id" was missing
response body did not contain the configured expected text
expected body text was not found within the first 65536 bytes; response body was truncated for inspection
```

**Backward compatibility.** Existing configuration files parse unchanged.
Without `checks`, behavior is identical to earlier releases: 200–399 is `UP`,
and only the bounded 1 KiB body drain occurs. Changing `checks` in YAML updates
the assertions without resetting monitor state or history; the next check uses
the new rules.

## Usage

```bash
# Basic usage with defaults
pulsecheck -input targets.txt

# High concurrency for many endpoints
pulsecheck -input targets.txt -workers 50

# Longer timeout for slow endpoints
pulsecheck -input targets.txt -timeout 30s

# More retries for unreliable endpoints
pulsecheck -input targets.txt -retries 3

# JSON output for programmatic processing
pulsecheck -input targets.txt -format json

# CSV output for spreadsheet analysis
pulsecheck -input targets.txt -format csv -output results.csv

# Save table output to file
pulsecheck -input targets.txt -output report.txt
```

## Example Output

### Table Format (Default)

The values below are illustrative, not a real measurement.

```text
╔══════════════════════════════════════════════════════════════╗
║                      PULSECHECK REPORT                       ║
╠══════════════════════════════════════════════════════════════╣
║ Total Targets:          6                                    ║
║ Healthy:                4                                    ║
║ HTTP Errors:            1                                    ║
║ Unreachable:            1                                    ║
║                                                              ║
║ Average Latency:        142.50 ms                            ║
║ Minimum Latency:        31.20 ms                             ║
║ Maximum Latency:        850.40 ms                            ║
║ P50 Latency:            98.30 ms                             ║
║ P75 Latency:            130.00 ms                            ║
║ P90 Latency:            200.00 ms                            ║
║ P95 Latency:            850.40 ms                            ║
╚══════════════════════════════════════════════════════════════╝

TARGET                 STATUS       LATENCY
--------------------------------------------------
example.com            UP           120.40 ms
google.com             UP           85.20 ms
github.com             UP           160.30 ms
api.github.com         UP           31.20 ms
httpbin.org/503        HTTP_ERROR   110.40 ms
invalid.example        UNREACHABLE  N/A
```

### JSON Format

```json
{
  "summary": {
    "total": 6,
    "healthy": 4,
    "http_errors": 1,
    "unreachable": 1,
    "average_latency_ms": 142.5,
    "min_latency_ms": 31.2,
    "max_latency_ms": 850.4,
    "p50_latency_ms": 98.3,
    "p75_latency_ms": 130,
    "p90_latency_ms": 200,
    "p95_latency_ms": 850.4
  },
  "results": [
    {
      "url": "https://example.com",
      "status": "UP",
      "status_code": 200,
      "latency_ms": 120.4,
      "total_duration_ms": 120.4,
      "attempts": 1,
      "checked_at": "2024-01-15T10:30:45Z"
    }
  ]
}
```

### CSV Format

One row per target with the columns `url,status,status_code,latency_ms,total_duration_ms,attempts,checked_at,error`. `status_code` is empty when no HTTP response was received (UNREACHABLE). Numeric fields use three decimal places.

## Architecture

PulseCheck follows a clean, modular architecture:

```text
┌─────────────┐
│   CLI Args  │
└──────┬──────┘
       │
       ▼
┌─────────────┐     ┌─────────────┐     ┌─────────────┐
│  Config     │────▶│  Target     │────▶│  URL        │
│  Loader     │     │  Loader     │     │  Validator  │
└─────────────┘     └─────────────┘     └─────────────┘
                                                │
                                                ▼
┌─────────────┐     ┌─────────────┐     ┌─────────────┐
│  Report     │◀────│  Statistics │◀────│  Result     │
│  Generator  │     │  Engine     │     │  Collector  │
└─────────────┘     └─────────────┘     └─────────────┘
                           ▲
                           │
                    ┌──────┴──────┐
                    │             │
                    ▼             ▼
              ┌─────────┐   ┌─────────┐
              │ Worker  │   │ Worker  │
              │   1     │   │   2     │
              └────┬────┘   └────┬────┘
                   │             │
                   ▼             ▼
              ┌─────────┐   ┌─────────┐
              │  HTTP   │   │  HTTP   │
              │ Probe   │   │ Probe   │
              └─────────┘   └─────────┘
```

### Components

- **CLI Layer** — parses command-line arguments
- **Config Loader** — validates and holds configuration
- **Target Loader** — reads and validates URLs from a file
- **Worker Pool** — bounded concurrency via goroutines and channels
- **HTTP Probe Engine** — executes requests with timeout, retry, and latency measurement
- **Statistics Engine** — computes latency percentiles (P50/P75/P90/P95) and aggregates results
- **Report Generator** — outputs formatted results (table, JSON, CSV)

## Concurrency Model

PulseCheck uses a **bounded worker pool** pattern:

1. A fixed number of worker goroutines are started (configurable via `-workers`).
2. A single collector goroutine continuously drains the results channel.
3. `Submit` sends a job to an **unbuffered** job channel; it blocks until a worker accepts the job.
4. Workers probe URLs and send results to the collector.
5. `Shutdown` stops accepting jobs, lets in-flight jobs finish, waits for all workers and the collector, then returns the collected results **in submission order**.

This ensures:

- The number of concurrent requests never exceeds `-workers`.
- No unbounded goroutine creation.
- Workers never block indefinitely on result delivery (the collector always drains).
- `Submit` before `Start` returns `runner.ErrPoolNotStarted` instead of blocking.
- `Submit` after `Shutdown` returns `runner.ErrPoolClosed` instead of panicking.
- `Shutdown` is idempotent and safe to call concurrently, with or without a prior `Start`.
- `Start` is idempotent; only the first call starts goroutines.
- Every job accepted by `Submit` produces exactly one result — even if the run is cancelled. Interrupted probes are reported as `UNREACHABLE`, so accepted jobs are never silently lost.

### Shutdown and cancellation

`main` installs a buffered signal channel rather than relying only on `signal.NotifyContext`:

- The **first** Ctrl+C / SIGTERM cancels the application context. Cancellation propagates through the pool into every HTTP request and retry backoff wait, the partial report is still written, and `app.Run` returns the context error (the process exits with code 130).
- A **second** Ctrl+C / SIGTERM force-exits immediately with code 130, so a stuck shutdown can always be interrupted without compromising normal graceful shutdown.

Jobs that were already accepted still yield a result (reported as `UNREACHABLE`) when cancellation interrupts them.

## Performance Metrics

| Metric | Description |
|--------|-------------|
| **Latency** | Time from request start to response headers received (per attempt), in milliseconds with sub-millisecond precision |
| **Total Duration** | Wall-clock time from the first attempt to the final result, including retry backoff |
| **Average Latency** | Mean of successful (UP) request latencies |
| **P50 (Median)** | 50th percentile |
| **P75 / P90** | 75th and 90th percentiles |
| **P95** | 95th percentile |

All latency statistics are computed over **successful (UP) results only**; failed and unreachable probes have no meaningful response time.

### Percentile method

Percentiles use **linear interpolation between the two closest ranks** (the R-7 method, also known as Excel `PERCENTILE.INC` and NumPy's default `linear` interpolation). For `n` sorted values and percentile `p`:

```text
rank  = (p / 100) * (n - 1)
lower = floor(rank)
value = sorted[lower] + (rank - lower) * (sorted[lower+1] - sorted[lower])
```

The same convention is used for every percentile; nearest-rank and interpolation are never mixed.

## Retry Policy

PulseCheck retries only idempotent GET requests, and only on transient failures:

| Condition | Retry |
|-----------|-------|
| DNS error | Yes |
| Connection refused | Yes |
| Timeout | Yes |
| HTTP 500–599 | Yes |
| HTTP 429 (Rate Limited) | No |
| HTTP 400–499 (other) | No |
| HTTP 200–399 | No |
| Assertion failure (`CHECK_FAILED`) | No |

Backoff is linear: `attempt * 200ms` (200ms before the 2nd attempt, 400ms before the 3rd, and so on). The context is checked before each attempt and during the backoff wait, so cancellation stops retries promptly.

## Status Classification

| Status | Meaning |
|--------|---------|
| `UP` | The response matched the configured assertions (default: HTTP 2xx or 3xx) |
| `HTTP_ERROR` | The server was reached but the status did not match the expectation (default: HTTP 4xx or 5xx) |
| `CHECK_FAILED` | The status passed but a configured header or body assertion failed |
| `UNREACHABLE` | DNS, connection, TLS, or timeout failure (the server could not be reached) |

A reachable server that returns `404` is reported as `HTTP_ERROR`, not `UP`:
reachability and application health are deliberately kept distinct. In monitor
mode, `CHECK_FAILED` counts as a failure for thresholds and incidents.

## Testing

```bash
# Formatting, vet, build
gofmt -l .
go vet ./...
go build ./...

# Unit and integration tests
go test -count=1 ./...

# Race detector (requires cgo and a C compiler)
go test -race -count=1 -timeout 2m ./...

# Fuzz URL parsing (runs for the given duration)
go test -run=^$ -fuzz=FuzzValidator_Validate -fuzztime=30s ./internal/target
```

## Development Setup

**Prerequisites**

- Go 1.26 or later (the version required by `go.mod`).
- Optional: a C compiler for `go test -race` (the race detector requires cgo).

Dependencies are pinned in `go.mod` and `go.sum`; the first build downloads
them. All module dependencies are pure Go.

```bash
git clone https://github.com/Gokhan-Efe-Ulusoy/pulsecheck.git
cd pulsecheck

go build ./...                      # compile every package
go build -o pulsecheck ./cmd/pulsecheck
go test -count=1 ./...              # unit + integration tests
go test -race -count=1 ./...        # race detector (needs cgo)
```

**Project layout**

```text
cmd/pulsecheck/        CLI entry point (flags, signals, version command)
internal/app/          run orchestration
internal/config/       flag parsing and validation
internal/target/       URL loading and validation
internal/probe/        HTTP probing, retry, latency measurement
internal/runner/       bounded worker pool
internal/stats/        percentile and aggregate calculations
internal/report/       table, JSON and CSV output
internal/version/      build-time version metadata
internal/monitor/
  config/              strict YAML loading, defaults, validation
  store/               SQLite persistence, migrations, retention
  state/               pure UP/DOWN/UNKNOWN state machine
  exec/                shared check job and result types
  check/               probe adapter and cancellation classification
  executor/            bounded worker pool and queue
  scheduler/           single-loop priority-queue scheduler
  app/                 monitor process wiring
```

Documentation lives in `docs/` (see `docs/architecture.md`).

## Limitations

- **GET requests only** — only the HTTP GET method is supported
- **No request authentication** — custom request headers, auth tokens, and URL userinfo are not supported; URLs containing credentials are rejected. Response headers can be asserted. Query strings are supported for monitoring and are not included in persisted diagnostics
- **Single instance per state file** — the monitor assumes it owns its SQLite database; run one process per state file on local disk
- **No notifications yet** — incidents are persisted and logged, but no webhook, Telegram, or Discord alerts are sent
- **Redirect limit** — at most 10 redirects are followed
- **Bounded body read** — at most 1 KiB of each response body is drained when no body assertion is configured. With `body_contains`, at most 64 KiB is inspected (one extra byte detects truncation); matches beyond that prefix are not found and the diagnostic says so. Latency is sampled before the body read, so neither cap inflates a single measurement

See [Roadmap](#roadmap) for planned work.

## Supported Platform Matrix

| OS | Architecture | Supported | Notes |
|----|--------------|-----------|-------|
| Linux | amd64 | ✅ | Primary CI target |
| Linux | arm64 | ✅ | Cross-compiled in CI |
| macOS | amd64 | ✅ | Cross-compiled in CI |
| macOS | arm64 (Apple Silicon) | ✅ | Cross-compiled in CI |
| Windows | amd64 | ✅ | Cross-compiled in CI |
| Windows | arm64 | ✅ | Cross-compiled in CI |

All builds use `CGO_ENABLED=0` for static binaries; all module dependencies are
pure Go.

## Release Process

Releases are automated via GitHub Actions:

1. **Tag a version**: `git tag v1.0.0 && git push origin v1.0.0`
2. **Workflow triggers**: The `release.yml` workflow runs on `v*` tags
3. **Quality gates**: All CI checks (fmt, vet, test, race, build) must pass
4. **Cross-platform build**: 6 targets built in parallel with version metadata injected
5. **Artifacts created**: Archives (`.tar.gz` / `.zip`), SHA-256 checksums, manifest
6. **GitHub Release**: Published automatically with all artifacts attached

Release artifacts include:
- Platform-specific executables
- `checksums.txt` — SHA-256 for every archive
- `manifest.json` — Machine-readable release metadata (version, commit, date, Go version, artifact list with checksums)

Pre-release tags (e.g., `v1.0.0-rc.1`) create pre-release GitHub Releases.

## Roadmap

- [x] Periodic monitoring with configurable intervals
- [x] SQLite storage for historical measurements
- [x] YAML configuration file
- [x] Application-aware status, header, and body checks
- [ ] Per-endpoint latency trend graphs
- [ ] Webhook/Telegram/Discord notifications
- [ ] Custom request HTTP headers support
- [ ] TLS certificate expiration checking
- [ ] HTML dashboard
- [ ] WebSocket endpoint support

## Contributing

1. Fork the repository
2. Create a feature branch (`git checkout -b feature/amazing-feature`)
3. Commit your changes (`git commit -m 'feat: add amazing feature'`)
4. Push to the branch (`git push origin feature/amazing-feature`)
5. Open a Pull Request

Please ensure:

- Code is formatted (`gofmt -w .`)
- `go vet ./...` is clean
- `go test -count=1 ./...` passes
- `go test -race -count=1 -timeout 2m ./...` passes (where cgo is available)

## License

MIT License — see [LICENSE](LICENSE) for details.