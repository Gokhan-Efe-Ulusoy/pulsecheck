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
}

// Empty reports whether no assertion is configured.
func (c Checks) Empty() bool {
	return len(c.ExpectedStatus) == 0 && c.BodyContains == "" && len(c.Headers) == 0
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

// CheckWith performs one probe and evaluates the optional application-level
// assertions. Evaluation order is transport, HTTP status, headers, body, so
// the first failed assertion is returned with a deterministic diagnostic.
func (p *Probe) CheckWith(ctx context.Context, url string, retries int, checks Checks) *Result {
	if retries < 0 {
		retries = 0
	}

	startTotal := time.Now()
	var lastResult *Result

	for attempt := 1; attempt <= retries+1; attempt++ {
		select {
		case <-ctx.Done():
			return &Result{
				URL:             url,
				Status:          StatusUnreachable,
				LatencyMS:       0,
				TotalDurationMS: millis(time.Since(startTotal)),
				Attempts:        attempt - 1,
				CheckedAt:       time.Now(),
				Error:           ctx.Err().Error(),
			}
		default:
		}

		result := p.doCheck(ctx, url, attempt, checks)
		lastResult = result

		if result.Status == StatusUp {
			result.TotalDurationMS = millis(time.Since(startTotal))
			result.Attempts = attempt
			return result
		}

		if !shouldRetry(result) || attempt >= retries+1 {
			result.TotalDurationMS = millis(time.Since(startTotal))
			result.Attempts = attempt
			return result
		}

		backoff := time.Duration(attempt) * 200 * time.Millisecond
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			result.TotalDurationMS = millis(time.Since(startTotal))
			result.Attempts = attempt
			result.Error = ctx.Err().Error()
			return result
		case <-timer.C:
		}
	}

	lastResult.TotalDurationMS = millis(time.Since(startTotal))
	return lastResult
}

func (p *Probe) doCheck(ctx context.Context, url string, attempt int, checks Checks) *Result {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return &Result{
			URL:       url,
			Status:    StatusUnreachable,
			LatencyMS: 0,
			Attempts:  attempt,
			CheckedAt: time.Now(),
			Error:     transportErrorText(url, err),
		}
	}

	req.Header.Set("User-Agent", "PulseCheck/0.1.0")

	start := time.Now()
	resp, err := p.client.Do(req)
	latency := time.Since(start)

	if err != nil {
		return classifyError(url, err, latency, attempt)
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

	// 3. Body assertion. The inspected prefix is bounded and the raw body is
	// never retained or included in a diagnostic.
	if checks.BodyContains != "" {
		bodyInspected = true
		found, truncated, readErr := bodyContains(resp.Body, checks.BodyContains)
		if readErr != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return finish(StatusUnreachable, ctxErr.Error())
			}
			return finish(StatusUnreachable, "reading response body: "+readErr.Error())
		}
		if !found {
			if truncated {
				return finish(StatusCheckFailed, fmt.Sprintf(
					"expected body text was not found within the first %d bytes; response body was truncated for inspection",
					maxBodyInspection))
			}
			return finish(StatusCheckFailed,
				"response body did not contain the configured expected text")
		}
	}

	return finish(StatusUp, "")
}

func classifyError(url string, err error, latency time.Duration, attempt int) *Result {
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
			Error:     "connection error: " + transportErrorText(url, err),
		}
	}

	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return &Result{
			URL:       url,
			Status:    StatusUnreachable,
			LatencyMS: millis(latency),
			Attempts:  attempt,
			CheckedAt: time.Now(),
			Error:     transportErrorText(url, err),
		}
	}

	return &Result{
		URL:       url,
		Status:    StatusUnreachable,
		LatencyMS: millis(latency),
		Attempts:  attempt,
		CheckedAt: time.Now(),
		Error:     transportErrorText(url, err),
	}
}

// transportErrorText renders a transport error without echoing the target URL.
// net/http wraps request failures in a *url.Error whose message includes the
// full URL, including any query string. Persisted diagnostics keep the
// underlying cause (category and hostname) but not the URL or its query values.
func transportErrorText(target string, err error) string {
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
	return text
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
	data, err := io.ReadAll(io.LimitReader(body, maxBodyInspection+1))
	if err != nil {
		return false, false, err
	}
	if len(data) > maxBodyInspection {
		truncated = true
		data = data[:maxBodyInspection]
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
