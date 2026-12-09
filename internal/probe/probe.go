package probe

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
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
)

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

func (p *Probe) Check(ctx context.Context, url string, retries int) *Result {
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

		result := p.doCheck(ctx, url, attempt)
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

func (p *Probe) doCheck(ctx context.Context, url string, attempt int) *Result {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return &Result{
			URL:       url,
			Status:    StatusUnreachable,
			LatencyMS: 0,
			Attempts:  attempt,
			CheckedAt: time.Now(),
			Error:     err.Error(),
		}
	}

	req.Header.Set("User-Agent", "PulseCheck/0.1.0")

	start := time.Now()
	resp, err := p.client.Do(req)
	latency := time.Since(start)

	if err != nil {
		return classifyError(url, err, latency, attempt)
	}

	// Drain at most 1 KiB of the response body, then close it.
	//
	// Only the status code and header latency matter for a probe, so payloads
	// are not retained. The cap bounds work and memory per request.
	//
	// Connection reuse: net/http returns a connection to the idle pool only
	// when the body has been read to EOF and closed. Bodies up to 1 KiB are
	// fully consumed, so their connections are reused. A larger body is cut
	// off at 1 KiB, and Close then tears the connection down instead of
	// reusing it. This is deliberate: it avoids downloading large payloads at
	// the cost of a new connection for large-body targets.
	//
	// Latency: LatencyMS is captured when Do returns, i.e. after response
	// headers arrive and before this body read. The 1 KiB cap therefore never
	// inflates a single measurement. Its only latency effect is indirect:
	// connection reuse for small bodies avoids repeat TCP/TLS handshakes,
	// while large bodies re-dial and pay that handshake on their next probe.
	body := io.LimitReader(resp.Body, 1024)
	_, _ = io.Copy(io.Discard, body)
	resp.Body.Close()

	return &Result{
		URL:        url,
		Status:     classifyStatusCode(resp.StatusCode),
		StatusCode: resp.StatusCode,
		LatencyMS:  millis(latency),
		Attempts:   attempt,
		CheckedAt:  time.Now(),
	}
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
			Error:     "connection error: " + err.Error(),
		}
	}

	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return &Result{
			URL:       url,
			Status:    StatusUnreachable,
			LatencyMS: millis(latency),
			Attempts:  attempt,
			CheckedAt: time.Now(),
			Error:     err.Error(),
		}
	}

	return &Result{
		URL:       url,
		Status:    StatusUnreachable,
		LatencyMS: millis(latency),
		Attempts:  attempt,
		CheckedAt: time.Now(),
		Error:     err.Error(),
	}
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
		return false
	}
}
