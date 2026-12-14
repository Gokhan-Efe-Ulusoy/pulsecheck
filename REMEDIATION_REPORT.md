# PulseCheck PR #7 — Sprint 3 Audit Remediation Report

**Branch:** `feat/sprint3-advanced-http-monitoring`
**PR:** https://github.com/Gokhan-Efe-Ulusoy/pulsecheck/pull/7 (merged on 2026-12-14 via Squash and merge; merge commit: efe16a6)
**Pre-remediation HEAD:** `fae7df7c6bf8572f71d88d5dd1e467aef2977829`
**Remediated HEAD:** `500e5e520c36dae0228054fc267dec6b6101077c`
**CI (remediated):** https://github.com/Gokhan-Efe-Ulusoy/pulsecheck/actions/runs/49376619131 — **success**
**Date:** 2026-12-14

## Final Verdict: REMEDIATION COMPLETE

All four audit findings are fixed, each has regression test coverage, and CI
(including the race detector) is green on the remediated commit.

---

## Original Findings and Remediation Status

| # | Severity | Original Finding | Status |
|---|----------|------------------|--------|
| 1 | HIGH (merge-blocking) | Custom `User-Agent` was not treated as sensitive, so a cross-host redirect forwarded a secret UA. | **REMEDIATED** |
| 2 | HIGH (merge-blocking) | Allowed cross-host redirects let `net/http` forward `Referer`, leaking the original path and query string (e.g. `?token=...`). | **REMEDIATED** |
| 3 | MEDIUM | Hop-by-hop headers (`TE`, `Keep-Alive`, `Proxy-Connection`, `Proxy-Authenticate`) passed validation and were sent on the wire. | **REMEDIATED** |
| 4 | LOW | JSON assertion cap (64) was enforced only in config; a programmatic `probe.CheckRequest` caller could exceed it. | **REMEDIATED** |

---

## Exact Code Changes

### Finding 1 — Custom `User-Agent` is sensitive
`internal/probe/probe.go` — `requestCarriesSensitiveData()` (line 441):
- Replaced the old switch (which exempted `user-agent` and `content-type`) with
  a reserved-header allowlist (`host`, `content-length`, `transfer-encoding`,
  hop-by-hop set, `expect`, `authorization`, `proxy-authorization`,
  `content-type`).
- Any header not in the reserved set is treated as sensitive.
- The probe's own default `User-Agent` (`PulseCheck/0.1.0`) is exempted so
  plain cross-host redirects (no user config) remain followable; any
  user-overridden `User-Agent` blocks the redirect with `UNREACHABLE`.
- `Authorization` and `Cookie` remain explicitly checked before the loop.
- Shared constant `defaultUserAgent` added in `internal/probe/request.go`
  (line 26) and used by `newRequest` (line 369), avoiding drift.

### Finding 2 — Strip `Referer` on allowed cross-host redirects
`internal/probe/probe.go` — `CheckRedirect` (line 131):
- When a cross-host redirect is allowed (no sensitive data), calls
  `req.Header.Del("Referer")`. `net/http` sets `Referer` before invoking
  `CheckRedirect`, so the delete prevents disclosure of the original URL, path,
  and query parameters to the new host. Same-origin redirects keep normal
  `net/http` semantics.

### Finding 3 — Reject all hop-by-hop headers
`internal/probe/request.go` — `reservedRequestHeaders` (lines 259–271):
- Added `keep-alive`, `proxy-connection`, `te`, `proxy-authenticate` with reason
  `"hop-by-hop headers are not configurable"`.
- Existing entries retained: `connection`, `trailer`, `upgrade`, `expect`,
  `proxy-authorization`, `transfer-encoding`, `host`, `content-length`,
  `authorization`, `content-type`. Matching remains case-insensitive via
  `strings.ToLower` in `ValidateRequestHeader` (line 282).

### Finding 4 — Probe-boundary JSON assertion limit
`internal/probe/probe.go` — `CheckRequest()` (lines 164–172):
- Before any network work (before `spec.Validate()`/request execution), rejects
  `len(checks.JSON) > MaxJSONAssertions` with `StatusUnreachable`, `Attempts: 0`,
  and `Error: "too many JSON assertions: N > 64"`.

### Documentation
- `README.md`: redirect section and known-limits bullet document custom
  `User-Agent` refusal, `Referer` stripping, and the full hop-by-hop set.
- `docs/architecture.md`: redirects, security considerations (full hop-by-hop
  header list and probe-boundary JSON assertion cap).

---

## Regression Tests Added

`internal/probe/request_test.go`:
- `TestProbe_CheckRequest_Redirects/custom user-agent on cross-host redirect is refused`
  — custom `User-Agent` blocks the redirect (`UNREACHABLE`), target receives 0
  hits and never sees the secret UA.
- `TestProbe_CheckRequest_Redirects/referer is stripped on cross-host redirect without credentials`
  — cross-host redirect with `?token=SECRET_QUERY` is followed (`UP`), target is
  hit once, and receives an empty `Referer` (no query leak).
- `TestProbe_CheckRequest_RejectsHopByHopHeaders` — subtests for all 8 headers
  (`TE`, `Keep-Alive`, `Proxy-Connection`, `Proxy-Authenticate`, `Connection`,
  `Transfer-Encoding`, `Trailer`, `Upgrade`): `RequestSpec.Validate()` returns an
  error for each.
- `TestProbe_CheckRequest_JSONAssertionLimit` — 64 assertions are accepted
  (status UP or CHECK_FAILED); 65 assertions return `UNREACHABLE` with
  `"too many JSON assertions"` and the server records **0 hits**, proving no
  network call. Counter is `atomic` for race-detector safety.

`internal/monitor/config/request_test.go` — `TestLoadRequestHeaderErrors`:
- Added YAML config rejection cases: `reserved te`, `reserved keep-alive`,
  `reserved proxy-connection`, `reserved proxy-authenticate`,
  `reserved connection`, `reserved transfer-encoding`, `reserved trailer`,
  `reserved upgrade`. (Transfer-Encoding asserts its dedicated
  `"Transfer-Encoding header is set automatically"` message.)

---

## Verification Results

### Local static checks (Windows, Go toolchain local)
- `gofmt -l .` — clean (no output)
- `go vet ./...` — clean
- `go build ./...` — clean
- `go mod verify` — `all modules verified`

### Local tests
Environment limitation: native Windows test binaries are blocked by Application
Control, and local `-race` is unavailable (no cgo/gcc). Tests were compiled for
`GOOS=linux GOARCH=amd64 CGO_ENABLED=0` and executed under
`wsl -d docker-desktop`:
- `internal/probe` — PASS (including all new redirect, hop-by-hop, and
  JSON-limit tests)
- `internal/monitor/config` — PASS
- `internal/monitor/check`, `app`, `executor`, `scheduler`, `store`, `state` —
  PASS
- `internal/target`, `internal/version`, `cmd/pulsecheck` — PASS

### CI (authoritative, includes race detector)
Run **49376619131** on `500e5e520c36dae0228054fc267dec6b6101077c` —
**completed / success**:
- Quality checks — success:
  - Check formatting — success
  - Run go vet — success
  - Run unit and integration tests — success
  - Run race detector — success
  - Build all packages — success
- Build CLI — success
- SQLite smoke (ubuntu-latest) — success
- SQLite smoke (windows-latest) — success
- SQLite smoke (macos-latest) — success

Baseline pre-remediation run 49148874908 (`fae7df7`) was also green; the new
run covers the remediation.

---

## New Commit SHAs

| Commit | Subject |
|--------|---------|
| `0056a15baf15a10d660eda0ef456090f397fe302` | `fix(probe): close Sprint 3 audit findings` |
| `500e5e520c36dae0228054fc267dec6b6101077c` | `docs: document redirect hardening and probe-boundary limits` |

Pushed as a fast-forward to `feat/sprint3-advanced-http-monitoring` (no force,
no history rewrite, no merge, no new PR). PR #7 head is `500e5e5`,
`mergeable_state = clean`, state `open`.

---

## Remaining Risks

1. **Allowed cross-host redirects remain followable.** This is by design when no
   auth, custom headers, cookies, or body are configured, but it means a target
   can redirect the probe to an arbitrary host/URL. This is a limited SSRF
   surface inherent to monitoring arbitrary URLs (internal addresses are not
   blocked; URL validation is scheme/format only). Not introduced by this
   remediation.
2. **Custom `User-Agent` equal to `PulseCheck/0.1.0`** is treated as the default
   (non-sensitive). That exact literal value carries no secret, so the residual
   risk is negligible.
3. **`Proxy-Authenticate` is a response header**, not normally sent in requests;
   it is now rejected as reserved for defense-in-depth/consistency with the
   RFC 7230 hop-by-hop list.
4. Local `-race` could not be executed on this machine; race coverage relies on
   the green CI `Run race detector` step. Local test execution used Linux/amd64
   cross-compiled binaries under WSL due to native binary application control.
5. `AUDIT_REPORT.md` and `REMEDIATION_REPORT.md` are local untracked documents;
   they are not part of the PR diff.

---

## Remediation Status per Finding

- Finding 1 (User-Agent cross-host leak) — **FIXED**, regression test passes.
- Finding 2 (Referer query/path leak) — **FIXED**, regression test passes.
- Finding 3 (hop-by-hop headers) — **FIXED**, probe + config regression tests pass.
- Finding 4 (probe JSON assertion limit) — **FIXED**, boundary test proves
  64 accepted / 65 rejected with zero network calls.

**Verdict: REMEDIATION COMPLETE**


## Post-Remediation Merge Outcome

PR #7 was successfully merged into `main` on 2026-12-14 using
GitHub's Squash and merge strategy.

- Merge commit: `efe16a6`
- Final status: MERGED
- Sprint 3 implementation is now part of `main`.
