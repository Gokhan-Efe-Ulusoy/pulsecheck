# PulseCheck

A lightweight concurrent HTTP endpoint monitoring tool built with Go. Measure availability, response times, HTTP status codes and latency statistics.

## Features

- **Concurrent checking** - Check multiple URLs simultaneously with configurable worker pool
- **Latency statistics** - Average, minimum, maximum, P50, and P95 latency percentiles
- **Smart retry logic** - Automatic retry on transient failures (timeouts, connection errors, 5xx)
- **Multiple output formats** - Terminal table, JSON, and CSV
- **Graceful shutdown** - Handles Ctrl+C cleanly, cancels in-flight requests
- **Zero dependencies** - Uses only Go standard library
- **Cross-platform** - Works on Windows, Linux, and macOS

## Installation

### From Source

```bash
git clone https://github.com/gokhan/pulsecheck
cd pulsecheck
go build -o pulsecheck ./cmd/pulsecheck
```

### Download Binary

Check the [Releases](https://github.com/gokhan/pulsecheck/releases) page for pre-built binaries.

## Quick Start

Create a file with URLs to check:

```bash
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

## Configuration

| Flag | Default | Description |
|------|---------|-------------|
| `-input` | *(required)* | Path to file containing URLs to check |
| `-workers` | `10` | Number of concurrent workers |
| `-timeout` | `5s` | HTTP request timeout per attempt |
| `-retries` | `1` | Number of retry attempts on failure |
| `-format` | `table` | Output format: `table`, `json`, `csv` |
| `-output` | `stdout` | Output file path (use `stdout` for terminal) |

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

```
╔══════════════════════════════════════════════════════════════╗
║                      PULSECHECK REPORT                       ║
╠══════════════════════════════════════════════════════════════╣
║ Total Targets:          6                                    ║
║ Healthy:                4                                    ║
║ HTTP Errors:            1                                    ║
║ Unreachable:            1                                    ║
║                                                            ║
║ Average Latency:        142.50 ms                            ║
║ Minimum Latency:        31.20 ms                             ║
║ Maximum Latency:        850.40 ms                            ║
║ P50 Latency:            98.30 ms                             ║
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
      "checked_at": "2024-01-15T10:30:45Z",
      "error": ""
    }
  ]
}
```

## Architecture

PulseCheck follows a clean, modular architecture:

```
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

- **CLI Layer** - Parses command-line arguments
- **Config Loader** - Validates and holds configuration
- **Target Loader** - Reads and validates URLs from file
- **Worker Pool** - Manages bounded concurrency via goroutines and channels
- **HTTP Probe Engine** - Executes HTTP requests with timeout, retry, and latency measurement
- **Statistics Engine** - Computes latency percentiles (P50, P95) and aggregates results
- **Report Generator** - Outputs formatted results (table, JSON, CSV)

## Concurrency Model

PulseCheck uses a **bounded worker pool** pattern:

1. A fixed number of worker goroutines are started (configurable via `-workers`)
2. URLs are sent to a buffered job channel
3. Workers pull jobs from the channel, execute HTTP probes, and send results to a result channel
4. The main goroutine collects results until all jobs complete
5. Channels are closed properly to prevent leaks

This ensures:
- Maximum concurrent requests never exceeds `-workers`
- No unbounded goroutine creation
- Backpressure naturally applied when job channel fills
- Efficient resource utilization

## Performance Metrics

| Metric | Description |
|--------|-------------|
| **Latency** | Time from request start to response headers received (per attempt) |
| **Total Duration** | Wall-clock time from first attempt to final result (includes retries) |
| **Average Latency** | Mean of successful request latencies |
| **P50 (Median)** | 50th percentile - half of requests faster, half slower |
| **P95** | 95th percentile - 95% of requests faster than this value |

Percentiles use linear interpolation on sorted latency values (nearest-rank method).

## Retry Policy

PulseCheck retries on transient failures:

| Condition | Retry |
|-----------|-------|
| DNS error | ✅ |
| Connection refused | ✅ |
| Timeout | ✅ |
| HTTP 500-599 | ✅ |
| HTTP 429 (Rate Limited) | ❌ (v0.1) |
| HTTP 400-499 | ❌ |
| HTTP 200-399 | ❌ |

Backoff: 200ms × attempt number (200ms, 400ms, 600ms...)

## Testing

```bash
# Run all tests
go test ./...

# Run with race detector
go test -race ./...

# Run specific package tests
go test ./internal/probe/...
go test ./internal/runner/...
go test ./internal/stats/...
go test ./internal/report/...
```

## Limitations

- **GET requests only** - Only supports HTTP GET method
- **No authentication** - Cannot send custom headers or auth tokens
- **No periodic monitoring** - Single-run tool, not a daemon
- **No persistence** - Results not stored between runs
- **Redirect limit** - Maximum 10 redirects followed

See [Roadmap](#roadmap) for planned features.

## Roadmap

- [ ] Periodic monitoring with configurable intervals
- [ ] SQLite storage for historical measurements
- [ ] Per-endpoint latency trend graphs
- [ ] YAML configuration file
- [ ] Webhook/Telegram/Discord notifications
- [ ] Custom HTTP headers support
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
- All tests pass (`go test ./...`)
- Race detector passes (`go test -race ./...`)
- Code is formatted (`gofmt -w .`)
- No vet warnings (`go vet ./...`)

## License

MIT License - see [LICENSE](LICENSE) for details.