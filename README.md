# PulseCheck

A lightweight concurrent HTTP endpoint monitoring tool built with Go. Measure availability, response times, HTTP status codes and latency statistics.

PulseCheck is a local-first developer tool: you give it a list of URLs, it probes them concurrently, and it reports whether they are reachable, what HTTP status they returned, and how their latency is distributed.

## Features

- **Concurrent checking** — probe multiple URLs simultaneously with a bounded worker pool
- **Continuous monitoring** — YAML-defined intervals, SQLite history, and automatic incident tracking
- **Advanced HTTP requests** — GET/POST/PUT/PATCH/DELETE/HEAD, custom headers, literal bodies, and Basic/Bearer authentication with secret redaction
- **Application-aware checks** — exact status codes and status classes, response-body text, response headers, and deterministic JSON assertions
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
first Ctrl+C stops gracefully; a second one force-quits. Incident notifications
are optional: add a `notifications` section to deliver opened/resolved incidents
to webhook, Discord, and Telegram channels.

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
| `monitors[].method` | `GET` | `GET`, `POST`, `PUT`, `PATCH`, `DELETE`, or `HEAD`; accepted case-insensitively |
| `monitors[].request_headers` | *(none)* | Mapping of custom request header names to values; values may use `env:NAME` |
| `monitors[].body` | *(none)* | Literal request body string, at most 64 KiB; only valid with `POST`, `PUT`, `PATCH`, or `DELETE` |
| `monitors[].content_type` | `text/plain; charset=utf-8` when a body is set | Explicit request `Content-Type`; requires a body |
| `monitors[].auth` | *(none)* | Request authentication; exactly one of `basic` or `bearer` |
| `monitors[].auth.type` | *(required inside `auth`)* | `basic` or `bearer` |
| `monitors[].auth.username` | *(required for basic)* | Basic-auth username |
| `monitors[].auth.password` | *(required for basic)* | Basic-auth password; supports `env:NAME` |
| `monitors[].auth.token` | *(required for bearer)* | Bearer token; supports `env:NAME` |
| `monitors[].checks` | *(none)* | Optional application-level assertions; see below |
| `monitors[].checks.expected_status` | *(none)* | Non-empty list of exact codes (100–599) and status classes (`1xx`–`5xx`, quoted or unquoted); omitted keeps HTTP 200–399 |
| `monitors[].checks.body_contains` | *(none)* | Literal, case-sensitive response-body text; the first 64 KiB is inspected |
| `monitors[].checks.headers` | *(none)* | Response header names to exact values; names are case-insensitive |
| `monitors[].checks.json` | *(none)* | List of JSON assertions; see [JSON assertions](#json-assertions) |

#### Request configuration

Monitors send `GET` by default. `method` accepts `GET`, `POST`, `PUT`, `PATCH`,
`DELETE`, and `HEAD`, case-insensitively. The value is normalised to upper case;
an unsupported method is a configuration error and is never silently converted
to another method. Existing configurations that omit `method` keep sending
`GET`.

```yaml
monitors:
  - id: order-api
    url: https://api.example.com/orders
    interval: 1m
    timeout: 10s
    method: POST
    request_headers:
      X-Client: pulsecheck
      X-Api-Key: env:PULSECHECK_API_KEY
    content_type: application/json
    body: |
      {"probe":true}
    auth:
      type: bearer
      token: env:PULSECHECK_API_TOKEN
```

**Custom request headers.** `request_headers` is a mapping of header names to
string values, with at most 64 headers. Names are matched case-insensitively and
duplicates that differ only by case are rejected. Names must use the regular
HTTP field-name characters; values must be non-empty, must not contain CR, LF,
or other control characters, and must not have leading or trailing whitespace.
`Host`, `Content-Length`, `Transfer-Encoding`, and hop-by-hop headers cannot be
set directly. `Authorization` is reserved for `auth`, and `Content-Type` is
reserved for `content_type`, so the two mechanisms cannot disagree. The default
`User-Agent` is applied first and a custom header may override it; other custom
headers are applied after the defaults. Every request header value is treated
as sensitive and is redacted from diagnostics and formatted output.

**Request bodies.** `body` is a literal string, recommended as a YAML block
scalar (`|`). It is sent byte-for-byte: JSON is never marshalled, re-encoded, or
pretty-printed, and no fields are inferred. The limit is 65,536 bytes
(64 KiB); an explicit `body: ""` sends an empty body. Bodies are supported with
`POST`, `PUT`, `PATCH`, and `DELETE`, and are rejected for `GET` and `HEAD`.
`content_type` is sent only when a body is present and must be a valid media
type; when omitted it defaults to `text/plain; charset=utf-8`. A body reader is
created for every attempt, so retries replay the exact configured bytes.
Retries still follow the existing transient-failure rules; because `POST` and
`PATCH` are not necessarily idempotent, use `retries: 0` when repeating the
request could create duplicate state.

**Authentication.** `auth.type: basic` sends HTTP Basic authentication from
`username` and `password`; `auth.type: bearer` sends
`Authorization: Bearer <token>`. Exactly one mechanism may be configured, and
fields from the other mechanism are rejected. Credentials must not be placed in
the URL: URL userinfo is rejected by URL validation.

Secret values may reference an environment variable with `env:NAME` in
`auth.password`, `auth.token`, a header value, or `auth.username`. A reference to
an unset or empty variable is a configuration error that names the variable but
never prints a secret. Literal values are accepted, but they are stored in the
YAML file; prefer environment references. Secrets are held only in memory, are
never written to SQLite, and are redacted from probe errors, incident causes,
application logs, and `-validate` output. Environment variables are a convenient
local mechanism, not a complete secret-management solution; the configuration
model is designed so a future secret provider can resolve the same fields
without changing monitors.

**Redirects.** At most 10 redirects are followed. When authentication, a custom
header (including a custom `User-Agent`), a cookie, or a non-empty body is
present, a redirect to a different host:port or an HTTPS-to-HTTP downgrade is
refused and reported as `UNREACHABLE`; the secret is not forwarded. When a
cross-host redirect is followed without sensitive data, the automatically
generated `Referer` header is removed so the original URL, path, and query
parameters are not disclosed to the new host. Same-origin redirects follow
normal `net/http` rules: `301`, `302`, and `303` may change a non-`HEAD` request
to `GET` and drop the body, while `307` and `308` replay the method and body.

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
| `request` changes (`method`, headers, body, content type, auth) | Preserve status, counters, timestamps, and history; the new request applies on the next check |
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

#### Incident notifications

An optional `notifications` section delivers incident transitions to
webhook, Discord, and Telegram channels. Deleting the section disables
notifications completely; the dispatcher is not started, no notification rows
are written, and no notification tables are pruned. See
[`pulsecheck.example.yaml`](pulsecheck.example.yaml) for a complete annotated
example.

```yaml
notifications:
  dispatch:                     # every field is optional; defaults shown
    batch_size: 20
    concurrency: 4
    poll_interval: 5s
    request_timeout: 10s
    shutdown_timeout: 15s
    max_attempts: 8
    base_retry_delay: 30s
    max_retry_delay: 1h
    jitter: 0.2
  channels:
    - id: ops-webhook
      type: webhook
      url: env:PULSECHECK_WEBHOOK_URL
      headers:
        Authorization: env:PULSECHECK_WEBHOOK_AUTH
    - id: ops-discord
      type: discord
      webhook_url: env:PULSECHECK_DISCORD_WEBHOOK
      embeds: false
    - id: ops-telegram
      type: telegram
      token: env:PULSECHECK_TELEGRAM_TOKEN
      chat_id: env:PULSECHECK_TELEGRAM_CHAT_ID
```

| Field | Default | Description |
|-------|---------|-------------|
| `notifications.channels` | *(required when the section is present)* | 1–32 delivery channels; IDs are unique, at most 128 characters, and match `[A-Za-z0-9][A-Za-z0-9._-]*` |
| `channels[].id` | *(required)* | Stable channel identity stored with queued deliveries |
| `channels[].type` | *(required)* | `webhook`, `discord`, or `telegram` |
| `channels[].enabled` | `true` | Set to `false` to pause new delivery while preserving queued deliveries |
| `channels[].timeout` | dispatcher request timeout | Optional per-request timeout (not negative) |
| `channels[].allow_private_networks` | `false` | Permit loopback, private, link-local, and other internal addresses for trusted self-hosted endpoints |
| `channels[].allow_plaintext` | `false` | Permit `http://` endpoints; never affects TLS certificate verification |
| `channels[].insecure_skip_verify` | `false` | Skip TLS certificate verification for `https://` endpoints; never permits plaintext HTTP and keeps TLS 1.2 as the minimum |
| `channels[].url` | *(required for webhook)* | Generic webhook endpoint; receives a `POST` with the JSON event payload |
| `channels[].headers` | *(none)* | At most 32 generic-webhook request headers; values are sensitive and may use `env:NAME` |
| `channels[].webhook_url` | *(required for discord)* | Discord incoming webhook URL |
| `channels[].embeds` | `false` | Send Discord embeds instead of plain text; mentions are always suppressed |
| `channels[].token` | *(required for telegram)* | Telegram bot token; may use `env:NAME` |
| `channels[].chat_id` | *(required for telegram)* | Telegram numeric ID, negative group/channel ID, or `@channel` username; may use `env:NAME` |
| `channels[].api_base` | `https://api.telegram.org` | Optional Telegram Bot API base URL |
| `notifications.dispatch.batch_size` | `20` | Maximum deliveries claimed per poll |
| `notifications.dispatch.concurrency` | `4` | Maximum concurrent sends |
| `notifications.dispatch.poll_interval` | `5s` | Delay between outbox polls |
| `notifications.dispatch.request_timeout` | `10s` | Per-attempt send timeout |
| `notifications.dispatch.shutdown_timeout` | `15s` | Maximum time to wait for in-flight sends after cancellation |
| `notifications.dispatch.max_attempts` | `8` | Attempts before a transient failure becomes `FAILED` |
| `notifications.dispatch.base_retry_delay` | `30s` | Base exponential retry delay |
| `notifications.dispatch.max_retry_delay` | `1h` | Cap on both exponential and `Retry-After` delays |
| `notifications.dispatch.jitter` | `0.2` | Fraction in `[0, 1]` applied symmetrically around each backoff delay; `0` is deterministic |

**Delivery semantics.** When the section is present, an incident opened or
resolved event is written to a transactional outbox in the same SQLite
transaction as the check result and incident update, then delivered to every
enabled channel. The dispatcher starts before the scheduler and stays available
while the scheduler drains during shutdown. Delivery is **at-least-once**: a
retry or restart can resend a message, so consumers should deduplicate using
the event ID in the payload. There is no exactly-once guarantee. Only enabled
channels receive new deliveries. A configured `enabled: false` channel receives
no new rows and keeps its queued deliveries pending; a channel removed from the
configuration has its queued deliveries marked `FAILED` with a safe reason.
This reconciliation runs at startup after the monitor configuration is synced
and before the scheduler starts. The global `retention_days` also prunes
notification events whose deliveries are all terminal; events with any pending
delivery are kept, and incidents themselves are never pruned. Restart the
process to apply configuration changes; there is no hot reload.

**Payloads.** Generic webhooks receive `POST` requests with a versioned JSON
payload containing the event ID, event type (`incident.opened` or
`incident.resolved`), occurrence time, monitor ID and name, incident ID,
previous and current status, and a summary. The opened summary carries the
failure cause; the resolved summary is empty. Discord receives an embed or
plain-text message, and Telegram sends plain text. Telegram treats a `2xx`
response as success only when its bounded JSON envelope reports `ok: true`;
malformed, trailing, or oversized envelopes are retried, and explicit API
errors are classified from the structured error code and `retry_after` without
exposing the description, bot token, or chat ID.

**Transport hardening.** Notification endpoints are dialed through a hardened
HTTP sender that ignores proxy environment variables, refuses redirects,
enforces TLS 1.2 or newer, rejects URL userinfo, and refuses private,
loopback, link-local, and other internal addresses at dial time unless
`allow_private_networks` is set. `allow_plaintext` and `insecure_skip_verify`
are independent opt-ins: neither implies the other. Because channel validation
is offline, `-validate` rejects invalid URLs, unsupported schemes, malformed
headers, invalid Telegram tokens, and inconsistent settings without opening a
network connection or creating the state file.

**Secrets.** Channel URLs, webhook URLs, headers, bot tokens, and chat IDs are
treated as secrets. They may use `env:NAME` and are redacted from logs, error
messages, delivery failure reasons, and `-validate` output.

#### Application-aware checks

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
then status, then headers, then body text, then JSON, and returns the first
failure:

| Failure | Status | Retry |
|---------|--------|-------|
| DNS, connection, TLS, or timeout | `UNREACHABLE` | Yes, as before |
| Status does not match `expected_status` | `HTTP_ERROR` | HTTP 5xx only, as before |
| Header, body, or JSON assertion fails | `CHECK_FAILED` | No |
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
json assertion for path "status" did not equal the expected value
json assertion for path "data.id" was missing
json assertion for path "count" had type string, expected number
```

#### JSON assertions

The optional `checks.json` list asserts on a parsed JSON response. Each entry
has one `path` and exactly one operation:

```yaml
checks:
  expected_status: [200]
  json:
    - path: status
      equals: healthy
    - path: data.items[0].id
      exists: true
    - path: data.count
      not_equals: 0
    - path: data.enabled
      type: boolean
```

| Field | Meaning |
|-------|---------|
| `path` | Dot-separated object keys with optional zero-based array indexes, for example `data.items[0].id` |
| `exists` | `true` requires the path to be present; `false` requires it to be absent |
| `equals` | Scalar equality with a string, number, boolean, or `null` |
| `not_equals` | Scalar inequality; the path must still be present |
| `type` | JSON type: `string`, `number`, `boolean`, `object`, `array`, or `null` |

Rules:

- Exactly one of `exists`, `equals`, `not_equals`, or `type` is required.
- An explicit `null` is present: `exists: true` succeeds, and `exists: false`
  fails. A missing field is absent, which is distinct from `null`.
- `equals` and `not_equals` require matching JSON types; there is no coercion,
  so the string `"1"` does not equal the number `1`. Numbers compare
  mathematically, so `2`, `2.0`, and `2e0` are equal. To keep exact comparison
  bounded, number tokens longer than 128 bytes or with an exponent beyond
  ±10,000 are treated as unequal.
- `type` can assert on objects, arrays, and `null`, not only scalars.
- Missing paths fail `equals`, `not_equals`, and `type`; they succeed only with
  `exists: false`.
- An empty body, malformed JSON, or trailing data after the JSON value fails the
  assertion. Root-level arrays are supported, for example `[0].id`.
- At most 64 assertions and 32 path segments are allowed; a path is limited to
  512 characters. Wildcards, filters, recursive descent, and script expressions
  are not supported.
- At most 1 MiB of the response is buffered for JSON. Larger responses fail
  `CHECK_FAILED` with an explicit limit diagnostic; the body is not partially
  parsed.
- Raw response values, configured expected values, and response bodies are
  never persisted or included in diagnostics. Diagnostics name the path,
  operation, and actual/expected JSON type only.
- JSON assertions are not evaluated for `HEAD`, and configuration rejects
  `body_contains` or `json` assertions on a `HEAD` monitor because HTTP forbids
  a response body for `HEAD`.

**Why no JSONPath dependency?** The supported path subset — object keys and
array indexes — covers deterministic health checks such as "the first item's
status is healthy" without filters, predicates, or computed expressions. Full
JSONPath introduces competing dialects, wildcard cardinality, and evaluation
cost that are difficult to bound. The dependency decision and the evaluated
alternatives are recorded in
[`docs/architecture.md`](docs/architecture.md#jsonpath-dependency-decision).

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

PulseCheck retries only on transient failures:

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

Batch mode only sends `GET` requests. Continuous monitors apply the same retry
rules to their configured method and replay the exact configured request body;
because `POST` and `PATCH` are not necessarily idempotent, set `retries: 0`
when a repeated request could create duplicate state.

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

- **Batch mode is GET-only** — the one-shot `pulsecheck -input` command only
  sends `GET`. Continuous monitors can use `GET`, `POST`, `PUT`, `PATCH`,
  `DELETE`, or `HEAD`.
- **No external secret provider yet** — credentials are configured in YAML or
  resolved from environment variables with `env:NAME`. URL userinfo is rejected.
  Secrets are never persisted, logged, or printed in diagnostics.
- **Single instance per state file** — the monitor assumes it owns its SQLite database; run one process per state file on local disk
- **Notification delivery is at-least-once** — webhook, Discord, and Telegram channels are supported through the optional `notifications` section, but retries and restarts can resend a message, so consumers must deduplicate on the event ID. There is no exactly-once delivery, per-monitor routing, or hot reload; notification configuration changes require a restart
- **Redirect limit** — at most 10 redirects are followed. Cross-host redirects and HTTPS-to-HTTP downgrades are refused while credentials, custom headers (including a custom `User-Agent`), cookies, or a request body are present. Allowed cross-host redirects drop the `Referer` header so the original URL and query string are not disclosed
- **Bounded body read** — at most 1 KiB of each response body is drained when no body assertion is configured, 64 KiB is inspected for `body_contains`, and at most 1 MiB is buffered for JSON assertions. One extra byte detects truncation; matches beyond the text prefix are not found and the diagnostic says so. Latency is sampled before the body read, so the caps never inflate a single measurement
- **Request limits** — request bodies are limited to 64 KiB and custom request
  headers to 64 per monitor
- **Restricted JSON path subset** — object keys and zero-based array indexes
  only; wildcards, filters, recursive descent, and script expressions are not
  supported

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
- [x] Custom HTTP methods, request headers, bodies, and Basic/Bearer authentication
- [x] Deterministic JSON assertions with a bounded JSON path subset
- [x] Webhook/Telegram/Discord notifications
- [ ] Per-endpoint latency trend graphs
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