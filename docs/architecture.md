# PulseCheck Architecture

## Overview

PulseCheck is a concurrent HTTP endpoint monitoring tool designed with clean separation of concerns, testability, and maintainability in mind. The architecture follows Go best practices with a modular package structure.

## System Components

```
┌─────────────────────────────────────────────────────────────────┐
│                        cmd/pulsecheck/main.go                   │
│                         (Entry Point)                           │
└──────────────────────────┬──────────────────────────────────────┘
                           │
                           ▼
┌─────────────────────────────────────────────────────────────────┐
│                      internal/app/app.go                        │
│                     (Application Orchestrator)                  │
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
                                               │ (Percentiles)│
                                               └────────────┘
                                                      │
                                                      ▼
                                               ┌────────────┐
                                               │  report    │
                                               │ (table/JSON/CSV)│
                                               └────────────┘
```

## Package Responsibilities

### `internal/config`
- Command-line flag parsing
- Configuration validation
- Default values

### `internal/target`
- Reading URLs from file
- Skipping comments and empty lines
- URL validation (scheme, host, format)

### `internal/probe`
- HTTP client configuration
- Request execution with context
- Latency measurement
- Status classification (UP, HTTP_ERROR, UNREACHABLE)
- Retry logic with exponential backoff

### `internal/runner`
- Worker pool implementation
- Job/result channels
- Bounded concurrency control
- Graceful shutdown coordination

### `internal/stats`
- Latency statistics computation
- Percentile calculation (P50, P95)
- Result aggregation

### `internal/report`
- Table output formatting
- JSON serialization
- CSV export

## Data Flow

```
URLs File ──▶ Target Loader ──▶ Valid URLs ──▶ Job Channel
                                                         │
                              ┌────────────────────────┘
                              ▼
                    ┌─────────────────┐
                    │  Worker Pool    │
                    │  (N workers)    │
                    └────────┬────────┘
                             │
                    ┌────────┴────────┐
                    ▼                 ▼
             HTTP Probe          HTTP Probe
             (attempt 1)         (attempt 1)
                    │                 │
                    ▼                 ▼
             ┌───────────┐     ┌───────────┐
             │  Retry?   │     │  Retry?   │
             └─────┬─────┘     └─────┬─────┘
                   │                 │
                   ▼                 ▼
             Result Channel ◀──── Result Channel
                    │
                    ▼
           Result Collector
                    │
                    ▼
           Statistics Engine
                    │
                    ▼
           Report Generator
```

## Concurrency Design

### Worker Pool Pattern

```go
// Pool starts a collector goroutine plus N workers. The collector
// continuously drains the results channel so that workers are never
// blocked on an unbuffered send while the caller is still submitting.
pool.Start()

// Jobs are submitted to the job channel.
pool.Submit(url, retries)

// Shutdown closes the job channel, waits for workers, closes the results
// channel, waits for the collector, and returns all collected results.
results := pool.Shutdown()
```

### Key Properties

1. **Bounded Concurrency** - Exactly `N` workers run simultaneously
2. **Backpressure** - Job channel blocks when full
3. **No Goroutine Leaks** - Workers exit when job channel closes
4. **Context Cancellation** - All workers respect context cancellation
5. **Race-Free** - Channels provide safe communication

### Channel Design

```
Job Channel (buffered):    chan Job
Result Channel (unbuffered): chan *Result
```

- Job channel buffered to allow producer to get ahead slightly
- Result channel unbuffered for synchronous handoff
- Both closed exactly once by pool

## Error Handling

### Classification

| Category | HTTP Codes | Network Errors | Retry |
|----------|------------|----------------|-------|
| UP | 2xx, 3xx | - | No |
| HTTP_ERROR | 4xx, 5xx | - | 5xx only |
| UNREACHABLE | - | DNS, Timeout, Connection | Yes |

### Retry Strategy

```
Attempt 1 ──▶ Failure ──▶ Wait 200ms ──▶ Attempt 2 ──▶ Failure ──▶ Wait 400ms ──▶ Attempt 3
```

- Linear backoff: `attempt * 200ms`
- Max retries configurable via `-retries` flag
- Context checked between retries

## Testing Strategy

### Unit Tests
- Each package tested in isolation
- Mock-free where possible (pure functions)
- Table-driven tests for validation logic

### Integration Tests
- `httptest.Server` for real HTTP interactions
- Test retry behavior, timeouts, redirects
- Concurrency verification with atomic counters

### Race Detection
- All tests run with `-race` flag
- CI enforces race-free execution

## Security Considerations

- No user input executed as code
- URL validation prevents SSRF to non-HTTP schemes
- Redirect limit (10) prevents infinite loops
- Response body limited to 1KB to prevent memory exhaustion
- No authentication credentials handled

## Performance Characteristics

| Metric | Value |
|--------|-------|
| Memory per worker | ~2KB (stack) + HTTP client shared |
| Max concurrent connections | `-workers` (default 10) |
| Idle connection pool | 100 connections |
| Connection keep-alive | 90 seconds |

## Extensibility Points

1. **Probe Interface** - Can swap HTTP engine for gRPC, WebSocket, etc.
2. **Report Interface** - Add new output formats (Prometheus, InfluxDB, etc.)
3. **Retry Policy** - Pluggable retry strategies
4. **Target Source** - Support for stdin, HTTP APIs, databases

## Future Architecture Changes

### v0.2 - Periodic Monitoring
- Scheduler component
- In-memory or SQLite storage
- Delta reporting

### v0.3 - Distributed
- Coordinator/worker separation
- gRPC communication
- Centralized result aggregation

### v1.0 - Stability
- Stable APIs
- Comprehensive integration tests
- Performance benchmarks