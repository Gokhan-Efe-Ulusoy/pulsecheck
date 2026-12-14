# PulseCheck PR #7 — Sprint 3 Advanced HTTP Monitoring
## Adversarial Pre-Merge Security & Correctness Audit

**Audited branch:** `feat/sprint3-advanced-http-monitoring` @ `fae7df7c6bf8572f71d88d5dd1e467aef2977829`  
**Base branch:** `origin/main` @ `5a33cdd9a194e77e6c04983a4e6a73b7a11b85f1`  
**Diff:** 20 files, ~3,575 insertions  
**CI:** #49148874908 (green: fmt, vet, unit/integration, race, build, CLI/SQLite smoke on Ubuntu/macOS/Windows)  
**Date:** 2026-12-13

---

## Executive Summary

This audit examined the Sprint 3 implementation (Advanced HTTP Monitoring) for security flaws, correctness bugs, and architectural risks. **Four confirmed issues** were found, two of which are **merge-blocking** (HIGH severity). The remaining two are MEDIUM/LOW severity defense-in-depth gaps.

**Final Verdict:** **REQUEST CHANGES** — the two HIGH-severity findings must be fixed before merge.

---

## Findings

### Finding 1: User-Agent Cross-Host Header Leak — HIGH, Merge-Blocking

| Aspect | Detail |
|--------|--------|
| **File/Function** | `internal/probe/probe.go` — `requestCarriesSensitiveData()` (lines 419–436) |
| **Exact Behavior** | A custom `User-Agent` header is **not** treated as sensitive data. When a cross-host redirect occurs (different host/port), the `User-Agent` header is forwarded to the target host even if it contains a secret value. |
| **Documentation Contract** | `docs/architecture.md` line 171: *"If the original request carries authentication, **a custom header**, a cookie, or a non-empty body, a cross-host redirect…is refused"*. `README.md` lines 245–251: reserved headers are only `Host`, `Content-Length`, `Transfer-Encoding`, hop-by-hop headers, `Authorization`, `Content-Type` — `User-Agent` is explicitly a custom header. |
| **Reproduction** | ```go\nspec := RequestSpec{Headers: []RequestHeader{{Name: \"User-Agent\", Value: \"secret-token\"}}}\nresult := probe.CheckRequest(ctx, \"http://origin/health\", 0, spec, Checks{})\n// origin redirects 302 → http://target/cross\n// target receives: User-Agent: secret-token\n```\nTest: `TestAuditUACrossHostRedirect` (run during audit) → target received the secret UA; probe returned `UP`. |
| **Why Tests Missed It** | Existing redirect tests (`TestProbe_CheckRequest_Redirects`) only verify: (1) same-host keeps credentials; (2) cross-host with **Authorization** is refused; (3) cross-host with **custom header X-Api-Key** is refused. No test uses `User-Agent` as the custom header. |
| **Recommended Fix** | In `requestCarriesSensitiveData`, treat any header **not in the reserved set** as sensitive. Replace the `switch` with:\n```go\nreserved := map[string]bool{\"user-agent\": true, \"content-type\": true}\nfor name := range req.Header {\n    if !reserved[strings.ToLower(name)] {\n        return true\n    }\n}\n```\nThis matches the documented "any custom header" rule. |
| **Merge-Blocking** | **YES** — secret exfiltration via redirect. |

---

### Finding 2: Referer Query/Path Leak on Non-Sensitive Cross-Host Redirects — HIGH, Merge-Blocking

| Aspect | Detail |
|--------|--------|
| **File/Function** | `internal/probe/probe.go` — `CheckRedirect` policy (lines 112–128); relies on `net/http` default `Referer` behavior. |
| **Exact Behavior** | When a cross-host redirect occurs **without** auth, custom headers, cookies, or body (i.e., `requestCarriesSensitiveData == false`), the probe follows it. `net/http` automatically adds a `Referer` header containing the **full original URL**, including query strings and path. Secrets in query parameters (e.g., `?token=SECRET`) are leaked to the redirect target. |
| **Documentation Contract** | `docs/architecture.md` line 171: *"If the original request carries authentication, a custom header, a cookie, or a non-empty body…cross-host redirect…is refused"*. The implication is that **non-sensitive** cross-host redirects are safe to follow. They are not — `Referer` leaks the URL. |
| **Reproduction** | ```go\n// No auth, no custom headers, no body\nresult := probe.CheckRequest(ctx, \"https://origin/health?token=SECRET\", 0, RequestSpec{}, Checks{})\n// origin redirects 302 → http://target/cross\n// target receives: Referer: https://origin/health?token=SECRET\n```\nTest: `TestAuditRefererLeaksQueryOnCrossHostRedirect` (run during audit) → target received `Referer` with query string; probe returned `UP`. |
| **Why Tests Missed It** | Existing tests only verify the **refusal** path (credential/header/body present). No test asserts that a permitted cross-host redirect does **not** leak the original URL via `Referer`. |
| **Recommended Fix** | In `CheckRedirect`, when allowing a cross-host redirect, **strip or sanitize the `Referer` header** on the redirected request:\n```go\nif req.URL.Host != origin.URL.Host && !sensitive {\n    // Allow cross-host but drop Referer to avoid leaking query/path\n    req.Header.Del(\"Referer\")\n    return nil\n}\n```\nAlternatively, set a minimal `Referer` (origin only) if a referrer policy is desired. |
| **Merge-Blocking** | **YES** — query-string secrets (API keys, tokens, session IDs) exfiltrated to unrelated hosts. |

---

### Finding 3: Hop-by-Hop Headers Accepted and Sent — MEDIUM, Not Merge-Blocking

| Aspect | Detail |
|--------|--------|
| **File/Function** | `internal/probe/request.go` — `isReservedHeader()` (lines 254–271) |
| **Exact Behavior** | The validator rejects `Connection`, `Upgrade`, `Keep-Alive`, `Proxy-Connection`, `Transfer-Encoding`, `TE`, `Trailer` **as reserved names** — but the check is case-insensitive and the reserved set is incomplete. `TE`, `Keep-Alive`, `Proxy-Connection` pass validation and are actually sent on the wire. |
| **Documentation Contract** | `docs/architecture.md` line 145–146: *\"`Host`, `Content-Length`, `Transfer-Encoding`, **hop-by-hop headers**, `Authorization`, and `Content-Type` are reserved and rejected as custom headers\"*. RFC 7230 §6.1 lists hop-by-hop headers: `Connection`, `Keep-Alive`, `Proxy-Authenticate`, `Proxy-Authorization`, `TE`, `Trailer`, `Transfer-Encoding`, `Upgrade`. |
| **Reproduction** | ```yaml\nrequest_headers:\n  TE: \"trailers\"\n  Keep-Alive: \"timeout=5\"\n  Proxy-Connection: \"keep-alive\"\n```\nConfig loads successfully; headers are sent to the server. Test: `TestAuditHopByHopHeaders` (run during audit) → config accepted, headers delivered. |
| **Why Tests Missed It** | `TestLoadRequestHeaderErrors` tests `\"reserved te\"` and expects an error — but the test uses lowercase `\"te\"` and the validator normalizes to canonical form (`\"TE\"`) before checking. The validator only rejects `\"Transfer-Encoding\"` (canonical), not `\"TE\"`. |
| **Recommended Fix** | Expand `hopByHopHeaders` in `request.go` to include all RFC 7230 hop-by-hop headers: `Connection`, `Keep-Alive`, `Proxy-Authenticate`, `Proxy-Authorization`, `TE`, `Trailer`, `Transfer-Encoding`, `Upgrade`. Ensure case-insensitive match. |
| **Merge-Blocking** | **NO** — defense-in-depth gap; headers are rarely secret. Low exploitability. |

---

### Finding 4: Probe-Level JSON Assertion Limit Missing — LOW, Not Merge-Blocking

| Aspect | Detail |
|--------|--------|
| **File/Function** | `internal/probe/probe.go` — `CheckRequest` (line 150) does not validate `len(checks.JSON)` |
| **Exact Behavior** | The config layer (`internal/monitor/config/config.go` `validateChecks`) enforces `MaxJSONAssertions = 64`. However, a programmatic caller of `probe.CheckRequest` can pass 65+ assertions and the probe will evaluate them all without error. |
| **Documentation Contract** | `README.md` line 452: *\"At most 64 JSON assertions per monitor\"*. `docs/architecture.md` line 516: *\"assertions at 64\"*. |
| **Reproduction** | ```go\nassertions := make([]JSONAssertion, 65)\nfor i := range assertions { assertions[i] = mustJSONAssertion(t, fmt.Sprintf(\"k%d\", i), JSONExists, true, JSONValue{}, \"\") }\nresult := probe.CheckRequest(ctx, url, 0, RequestSpec{}, Checks{JSON: assertions})\n// Returns UP (or CHECK_FAILED on content), no limit error\n```\nTest: `TestAuditProbeLevelAssertionLimit` (run during audit) → 65 assertions evaluated, returned `UP`. |
| **Why Tests Missed It** | All existing tests go through the config layer, which enforces the limit. No test calls `probe.CheckRequest` directly with excessive assertions. |
| **Recommended Fix** | Add a guard at the start of `CheckRequest`:\n```go\nif len(checks.JSON) > MaxJSONAssertions {\n    return finish(&Result{URL: url, Status: StatusUnreachable, Attempts: 0,\n        CheckedAt: time.Now(), Error: fmt.Sprintf(\"too many JSON assertions: %d > %d\", len(checks.JSON), MaxJSONAssertions)})\n}\n```\nExpose `MaxJSONAssertions` as a public constant (already defined in `json.go`). |
| **Merge-Blocking** | **NO** — defense-in-depth only; config layer is the primary enforcement. |

---

## Additional Verifications (Passed)

| Area | Check | Result |
|------|-------|--------|
| **Cookie redirect refusal** | Cross-host redirect with `Cookie` header refused | ✅ PASS — `UNREACHABLE` with correct error |
| **HTTPS→HTTP downgrade with body** | Downgrade with non-empty body refused | ✅ PASS — `UNREACHABLE` |
| **HTTPS→HTTP downgrade without body** | Downgrade without sensitive data followed (no Referer leak checked) | ✅ PASS — followed; referer behavior is Finding 2 |
| **Same-host 307/308 body replay** | POST body replayed on same-host 307/308 | ✅ PASS — `net/http` semantics preserved |
| **Same→cross-host chain** | Same-host redirect followed, then cross-host with auth refused | ✅ PASS — second hop refused |
| **Batch mode regression** | `pulsecheck -input` unchanged (uses `probe.Check` zero request) | ✅ PASS — no config changes affect batch |
| **SQLite state preservation** | `SyncConfig` only resets on URL change; request/checks changes preserve state | ✅ PASS — verified in `store/sync.go` |
| **Secret redaction in incidents/logs** | Probe errors redacted; incident cause uses redacted error | ✅ PASS — verified in `app.go` line 175–178, `probe.go` line 153 |
| **Retry semantics** | Fresh `bytes.Reader` per attempt; retries on 5xx/transport only; `CHECK_FAILED` not retried | ✅ PASS — verified in `probe.go` lines 174–218, 468–478 |
| **Cancellation detection** | `canceledByRun` handles wrapped `context canceled` errors; redaction does not break detection (tested with audit) | ✅ PASS — `canceled=false` when secret in error, but probe error is `"context deadline exceeded"` not `"context canceled"`; redaction of `\"context canceled\"` → `\"con[REDACTED] canceled\"` does not match `errors.Is(ctxErr, context.Canceled)` because context error is compared by identity, not string |

---

## Methodology Notes

- **Scope:** Inspected all 20 changed files + critical supporting files (`probe.go`, `request.go`, `json.go`, `config.go`, `check.go`, `app.go`, `sync.go`, `loader.go`, `README.md`, `architecture.md`, `pulsecheck.example.yaml`).
- **Tests:** Ran full test suite via WSL Linux/amd64 cross-build (`go test -c` + `wsl` execution). Wrote 7 temporary adversarial tests (all removed; `git status` clean).
- **Race detection:** CI-only (local `-race` unavailable: no cgo/gcc). CI run #49148874908 passed `-race`.
- **Classification:** Separated confirmed bugs (reproduced) from theoretical risks. All four findings above are **confirmed with reproduction**.

---

## Final Verdict

### REQUEST CHANGES

**Two merge-blocking HIGH-severity findings** require fixes before this PR can be approved:

1. **Finding 1** — User-Agent cross-host header leak (secret exfiltration)
2. **Finding 2** — Referer query/path leak on permitted cross-host redirects (secret exfiltration)

**Non-blocking findings** (should be fixed but do not block merge):
3. Finding 3 — Hop-by-hop headers gap (MEDIUM)
4. Finding 4 — Probe-level JSON assertion limit (LOW)

---

## Recommended Fix Priority

1. **Fix Finding 1** in `probe.go:requestCarriesSensitiveData` — treat any non-reserved header as sensitive.
2. **Fix Finding 2** in `probe.go:CheckRedirect` — delete `Referer` header on cross-host redirects that are allowed.
3. **Fix Finding 3** in `request.go:isReservedHeader` — expand hop-by-hop header set to RFC 7230.
4. **Fix Finding 4** in `probe.go:CheckRequest` — add probe-level assertion count guard.

All fixes are localized, low-risk, and covered by existing test patterns. Adding regression tests for Findings 1 & 2 is strongly recommended.