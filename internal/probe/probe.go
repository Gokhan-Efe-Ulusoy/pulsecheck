package probe

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type Result struct {
	URL             string    `json:"url"`
	Status          string    `json:"status"`
	StatusCode      int       `json:"status_code,omitempty"`
	LatencyMS       float64   `json:"latency_ms"`
	TotalDurationMS float64   `json:"total_duration_ms"`
	Attempts        int       `json:"attempts"`
	CheckedAt       time.Time `json:"checked_at"`
	Error           string    `json:"error,omitempty"`
}

const (
	StatusUp          = "UP"
	StatusHTTPError   = "HTTP_ERROR"
	StatusUnreachable = "UNREACHABLE"
	StatusCheckFailed = "CHECK_FAILED"
)

// maxBodyInspection bounds how much of a response body is inspected when a
// body assertion is configured. One extra byte is read to detect truncation,
// but only the first maxBodyInspection bytes are searched.
const maxBodyInspection = 64 * 1024

// StatusExpectation matches either one exact HTTP status code or one status
// class. Exactly one of Code and Class is set: Code for an exact match
// (100-599) and Class for a class match (1-5, meaning "1xx".."5xx").
type StatusExpectation struct {
	Code  int
	Class int
}

// Matches reports whether code satisfies the expectation.
func (e StatusExpectation) Matches(code int) bool {
	if e.Class > 0 {
		return code >= 100 && code <= 599 && code/100 == e.Class
	}
	return e.Code > 0 && code == e.Code
}

// String renders the expectation as "200" or "2xx".
func (e StatusExpectation) String() string {
	if e.Class > 0 {
		return fmt.Sprintf("%dxx", e.Class)
	}
	return strconv.Itoa(e.Code)
}

// HeaderExpectation requires a response header value to match exactly. Header
// names are matched case-insensitively by net/http.
type HeaderExpectation struct {
	Name  string
	Value string
}

// Checks is the optional application-level assertion set for one monitor. The
// zero value performs no assertions and preserves the original probe behavior.
type Checks struct {
	ExpectedStatus []StatusExpectation
	BodyContains   string
	Headers        []HeaderExpectation
	JSON           []JSONAssertion
}

// Empty reports whether no assertion is configured.
func (c Checks) Empty() bool {
	return len(c.ExpectedStatus) == 0 && c.BodyContains == "" &&
		len(c.Headers) == 0 && len(c.JSON) == 0
}

type Probe struct {
	client *http.Client
}

// CloseIdleConnections closes keep-alive connections held by the probe's
// HTTP transport. Call it after all checks have finished to release transport
// resources promptly instead of waiting for IdleConnTimeout.
func (p *Probe) CloseIdleConnections() {
	p.client.CloseIdleConnections()
}

func NewProbe(timeout time.Duration) *Probe {
	return &Probe{
		client: &http.Client{
			Timeout: timeout,
			Transport: &http.Transport{
				DialContext: (&net.Dialer{
					Timeout:   timeout,
					KeepAlive: 30 * time.Second,
				}).DialContext,
				TLSHandshakeTimeout:   timeout,
				ResponseHeaderTimeout: timeout,
				ExpectContinueTimeout: 1 * time.Second,
				MaxIdleConns:          100,
				IdleConnTimeout:       90 * time.Second,
			},
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= 10 {
					return fmt.Errorf("stopped after 10 redirects")
				}
				if len(via) == 0 {
					return nil
				}
				origin := via[0]
				sensitive := requestCarriesSensitiveData(origin)
				if origin.URL.Scheme == "https" && req.URL.Scheme == "http" && sensitive {
					return fmt.Errorf("refusing to follow HTTPS-to-HTTP redirect to %s while request credentials or custom headers are configured", req.URL.Host)
				}
				if req.URL.Host != origin.URL.Host && sensitive {
					return fmt.Errorf("refusing to follow cross-host redirect to %s while request credentials or custom headers are configured", req.URL.Host)
				}
				if req.URL.Host != origin.URL.Host {
					// Cross-host redirect without sensitive data: strip Referer to
					// avoid leaking the original URL (including query parameters)
					// to the target host.
					req.Header.Del("Referer")
				}
				return nil
			},
		},
	}
}

// Check performs one probe without application-level assertions. It preserves
// the original behavior for callers that only need HTTP availability.
func (p *Probe) Check(ctx context.Context, url string, retries int) *Result {
	return p.CheckWith(ctx, url, retries, Checks{})
}

// CheckWith performs one GET probe with the optional application-level
// assertions. It preserves the original signature for callers that do not need
// a custom request specification.
func (p *Probe) CheckWith(ctx context.Context, url string, retries int, checks Checks) *Result {
	return p.CheckRequest(ctx, url, retries, RequestSpec{}, checks)
}

// CheckRequest performs one probe with a shared request specification and
// evaluates the optional application-level assertions. Evaluation order is
// transport, HTTP status, headers, body text, then JSON, so the first failed
// assertion is returned with a deterministic diagnostic.
func (p *Probe) CheckRequest(ctx context.Context, url string, retries int, spec RequestSpec, checks Checks) *Result {
	finish := func(result *Result) *Result {
		if result != nil {
			result.Error = redactSecrets(result.Error, spec.Secrets())
		}
		return result
	}

	if len(checks.JSON) > MaxJSONAssertions {
		return finish(&Result{
			URL:       url,
			Status:    StatusUnreachable,
			Attempts:  0,
			CheckedAt: time.Now(),
			Error:     fmt.Sprintf("too many JSON assertions: %d > %d", len(checks.JSON), MaxJSONAssertions),
		})
	}

	if err := spec.Validate(); err != nil {
		return finish(&Result{
			URL:       url,
			Status:    StatusUnreachable,
			Attempts:  0,
			CheckedAt: time.Now(),
			Error:     "invalid request configuration: " + err.Error(),
		})
	}
	if retries < 0 {
		retries = 0
	}

	startTotal := time.Now()
	var lastResult *Result

	for attempt := 1; attempt <= retries+1; attempt++ {
		select {
		case <-ctx.Done():
			return finish(&Result{
				URL:             url,
				Status:          StatusUnreachable,
				LatencyMS:       0,
				TotalDurationMS: millis(time.Since(startTotal)),
				Attempts:        attempt - 1,
				CheckedAt:       time.Now(),
				Error:           ctx.Err().Error(),
			})
		default:
		}

		result := p.doCheck(ctx, url, attempt, spec, checks)
		lastResult = result

		if result.Status == StatusUp {
			result.TotalDurationMS = millis(time.Since(startTotal))
			result.Attempts = attempt
			return finish(result)
		}

		if !shouldRetry(result) || attempt >= retries+1 {
			result.TotalDurationMS = millis(time.Since(startTotal))
			result.Attempts = attempt
			return finish(result)
		}

		backoff := time.Duration(attempt) * 200 * time.Millisecond
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			result.TotalDurationMS = millis(time.Since(startTotal))
			result.Attempts = attempt
			result.Error = ctx.Err().Error()
			return finish(result)
		case <-timer.C:
		}
	}

	lastResult.TotalDurationMS = millis(time.Since(startTotal))
	return finish(lastResult)
}

func (p *Probe) doCheck(ctx context.Context, url string, attempt int, spec RequestSpec, checks Checks) *Result {
	req, err := p.newRequest(ctx, url, spec)
	if err != nil {
		return &Result{
			URL:       url,
			Status:    StatusUnreachable,
			LatencyMS: 0,
			Attempts:  attempt,
			CheckedAt: time.Now(),
			Error:     transportErrorText(url, err, spec.Secrets()),
		}
	}

	start := time.Now()
	resp, err := p.client.Do(req)
	latency := time.Since(start)

	if err != nil {
		return classifyError(url, err, latency, attempt, spec.Secrets())
	}
	defer resp.Body.Close()

	result := &Result{
		URL:        url,
		StatusCode: resp.StatusCode,
		LatencyMS:  millis(latency),
		Attempts:   attempt,
	}

	// finish drains a small amount of an uninspected body so responses up to
	// 1 KiB can reuse the connection, then records the completion time.
	bodyInspected := false
	finish := func(status, diagnostic string) *Result {
		if !bodyInspected {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
		}
		result.Status = status
		result.Error = diagnostic
		result.CheckedAt = time.Now()
		return result
	}

	// 1. HTTP status expectation. Without expected_status, preserve the
	// original 2xx/3xx success classification.
	if len(checks.ExpectedStatus) > 0 {
		if !matchesStatus(checks.ExpectedStatus, resp.StatusCode) {
			return finish(StatusHTTPError, fmt.Sprintf(
				"expected HTTP status %s, received %d",
				expectedStatusText(checks.ExpectedStatus), resp.StatusCode))
		}
	} else if status := classifyStatusCode(resp.StatusCode); status != StatusUp {
		return finish(status, "")
	}

	// 2. Header assertions.
	for _, header := range checks.Headers {
		values := resp.Header.Values(header.Name)
		if len(values) == 0 {
			return finish(StatusCheckFailed, fmt.Sprintf("response header %q was missing", header.Name))
		}
		matched := false
		for _, value := range values {
			if value == header.Value {
				matched = true
				break
			}
		}
		if !matched {
			return finish(StatusCheckFailed, fmt.Sprintf("response header %q did not match expected value", header.Name))
		}
	}

	// 3. Response-body assertions. The inspected prefix is bounded and the raw
	// body is never retained or included in a diagnostic. Body text and JSON
	// share one read so a response is consumed at most once.
	if checks.BodyContains != "" || len(checks.JSON) > 0 {
		bodyInspected = true
		limit := maxBodyInspection
		if len(checks.JSON) > 0 {
			limit = MaxJSONBodyBytes
		}
		data, truncated, readErr := readPrefix(resp.Body, limit)
		if readErr != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return finish(StatusUnreachable, ctxErr.Error())
			}
			return finish(StatusUnreachable, "reading response body: "+readErr.Error())
		}

		if checks.BodyContains != "" {
			prefix := data
			bodyTruncated := truncated
			if len(prefix) > maxBodyInspection {
				prefix = prefix[:maxBodyInspection]
				bodyTruncated = true
			}
			if !bytes.Contains(prefix, []byte(checks.BodyContains)) {
				if bodyTruncated {
					return finish(StatusCheckFailed, fmt.Sprintf(
						"expected body text was not found within the first %d bytes; response body was truncated for inspection",
						maxBodyInspection))
				}
				return finish(StatusCheckFailed,
					"response body did not contain the configured expected text")
			}
		}

		if len(checks.JSON) > 0 {
			if truncated {
				return finish(StatusCheckFailed, fmt.Sprintf(
					"response body exceeded the %d-byte JSON inspection limit",
					MaxJSONBodyBytes))
			}
			if ok, diagnostic := evaluateJSON(data, checks.JSON); !ok {
				return finish(StatusCheckFailed, diagnostic)
			}
		}
	}

	return finish(StatusUp, "")
}

func classifyError(url string, err error, latency time.Duration, attempt int, secrets []string) *Result {
	var netErr net.Error
	if errors.As(err, &netErr) {
		if netErr.Timeout() {
			return &Result{
				URL:       url,
				Status:    StatusUnreachable,
				LatencyMS: millis(latency),
				Attempts:  attempt,
				CheckedAt: time.Now(),
				Error:     "timeout",
			}
		}
		return &Result{
			URL:       url,
			Status:    StatusUnreachable,
			LatencyMS: millis(latency),
			Attempts:  attempt,
			CheckedAt: time.Now(),
			Error:     "connection error: " + transportErrorText(url, err, secrets),
		}
	}

	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return &Result{
			URL:       url,
			Status:    StatusUnreachable,
			LatencyMS: millis(latency),
			Attempts:  attempt,
			CheckedAt: time.Now(),
			Error:     transportErrorText(url, err, secrets),
		}
	}

	return &Result{
		URL:       url,
		Status:    StatusUnreachable,
		LatencyMS: millis(latency),
		Attempts:  attempt,
		CheckedAt: time.Now(),
		Error:     transportErrorText(url, err, secrets),
	}
}

// transportErrorText renders a transport error without echoing the target URL.
// net/http wraps request failures in a *url.Error whose message includes the
// full URL, including any query string. Persisted diagnostics keep the
// underlying cause (category and hostname) but not the URL or its query values.
// Configured secrets are also redacted as a defence in depth.
func transportErrorText(target string, err error, secrets []string) string {
	if err == nil {
		return ""
	}

	for {
		var urlErr *url.Error
		if !errors.As(err, &urlErr) {
			break
		}
		if urlErr.Err == nil {
			return "network error"
		}
		err = urlErr.Err
	}

	text := err.Error()
	if parsed, parseErr := url.Parse(target); parseErr == nil && parsed.RawQuery != "" {
		text = strings.ReplaceAll(text, "?"+parsed.RawQuery, "?redacted")
	}
	return redactSecrets(text, secrets)
}

// requestCarriesSensitiveData reports whether a redirect must not forward the
// original request to another host. Any authentication header, custom header,
// cookie, or non-empty body is treated as sensitive because custom headers and
// bodies can carry application secrets.
//
// Headers that are automatically managed by net/http (Host, Content-Length,
// Transfer-Encoding, hop-by-hop headers, Authorization, Proxy-Authorization,
// Content-Type) are not considered sensitive because they cannot carry
// user-configured secrets. The default User-Agent set by the probe is also
// not considered sensitive; only a user-overridden User-Agent is.
func requestCarriesSensitiveData(req *http.Request) bool {
	if req == nil {
		return false
	}
	if req.Header.Get("Authorization") != "" ||
		req.Header.Get("Proxy-Authorization") != "" ||
		req.Header.Get("Cookie") != "" {
		return true
	}
	// Headers that are not user-configurable (reserved by net/http or the
	// request spec) are not considered sensitive. Everything else is.
	reserved := map[string]bool{
		"host":                true,
		"content-length":      true,
		"transfer-encoding":   true,
		"connection":          true,
		"trailer":             true,
		"upgrade":             true,
		"expect":              true,
		"authorization":       true,
		"proxy-authorization": true,
		"content-type":        true,
	}
	for name := range req.Header {
		lower := strings.ToLower(name)
		if !reserved[lower] {
			if lower == "user-agent" && req.Header.Get(name) == defaultUserAgent {
				continue // default UA is not sensitive
			}
			return true
		}
	}
	return req.ContentLength > 0
}

// readPrefix reads at most limit bytes, plus one extra byte to detect whether
// more data existed. It never buffers more than limit+1 bytes.
func readPrefix(body io.Reader, limit int) ([]byte, bool, error) {
	data, err := io.ReadAll(io.LimitReader(body, int64(limit)+1))
	if err != nil {
		return nil, false, err
	}
	if len(data) > limit {
		return data[:limit], true, nil
	}
	return data, false, nil
}

// millis converts a duration to milliseconds as a float64, preserving
// sub-millisecond precision instead of truncating to whole milliseconds.
func millis(d time.Duration) float64 {
	return float64(d) / float64(time.Millisecond)
}

func classifyStatusCode(code int) string {
	switch {
	case code >= 200 && code < 400:
		return StatusUp
	case code >= 400 && code < 600:
		return StatusHTTPError
	default:
		return StatusUnreachable
	}
}

func shouldRetry(result *Result) bool {
	switch result.Status {
	case StatusUnreachable:
		return true
	case StatusHTTPError:
		return result.StatusCode >= 500 && result.StatusCode < 600
	default:
		// CHECK_FAILED assertion failures are not retried in this sprint.
		return false
	}
}

// bodyContains inspects at most maxBodyInspection bytes of body. It reports
// whether the expected literal text was found and whether more data existed
// beyond the inspected prefix.
func bodyContains(body io.Reader, expected string) (found, truncated bool, err error) {
	data, truncated, err := readPrefix(body, maxBodyInspection)
	if err != nil {
		return false, false, err
	}
	return bytes.Contains(data, []byte(expected)), truncated, nil
}

func matchesStatus(expectations []StatusExpectation, code int) bool {
	for _, expectation := range expectations {
		if expectation.Matches(code) {
			return true
		}
	}
	return false
}

func expectedStatusText(expectations []StatusExpectation) string {
	switch len(expectations) {
	case 0:
		return ""
	case 1:
		return expectations[0].String()
	case 2:
		return expectations[0].String() + " or " + expectations[1].String()
	default:
		parts := make([]string, len(expectations))
		for i, expectation := range expectations {
			parts[i] = expectation.String()
		}
		return strings.Join(parts[:len(parts)-1], ", ") + ", or " + parts[len(parts)-1]
	}
}
