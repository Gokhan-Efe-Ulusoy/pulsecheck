package probe

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type trackingReadCloser struct {
	io.Reader
	closed bool
}

func (b *trackingReadCloser) Close() error {
	b.closed = true
	return nil
}

type errorReadCloser struct {
	closed bool
}

func (e *errorReadCloser) Read([]byte) (int, error) { return 0, errors.New("read boom") }
func (e *errorReadCloser) Close() error {
	e.closed = true
	return nil
}

func TestProbe_Check_Success(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("OK"))
	}))
	defer server.Close()

	probe := NewProbe(5 * time.Second)
	ctx := context.Background()

	result := probe.Check(ctx, server.URL, 0)

	if result.Status != StatusUp {
		t.Errorf("Expected status UP, got %s", result.Status)
	}
	if result.StatusCode != http.StatusOK {
		t.Errorf("Expected status code 200, got %d", result.StatusCode)
	}
	if result.LatencyMS <= 0 {
		t.Errorf("Expected positive latency, got %f", result.LatencyMS)
	}
	if result.Attempts != 1 {
		t.Errorf("Expected 1 attempt, got %d", result.Attempts)
	}
	if result.Error != "" {
		t.Errorf("Expected no error, got %s", result.Error)
	}
}

func TestProbe_Check_HTTPError_404(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	probe := NewProbe(5 * time.Second)
	ctx := context.Background()

	result := probe.Check(ctx, server.URL, 0)

	if result.Status != StatusHTTPError {
		t.Errorf("Expected status HTTP_ERROR, got %s", result.Status)
	}
	if result.StatusCode != http.StatusNotFound {
		t.Errorf("Expected status code 404, got %d", result.StatusCode)
	}
}

func TestProbe_Check_HTTPError_500_Retries(t *testing.T) {
	attempts := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	probe := NewProbe(5 * time.Second)
	ctx := context.Background()

	result := probe.Check(ctx, server.URL, 2)

	if result.Status != StatusHTTPError {
		t.Errorf("Expected status HTTP_ERROR, got %s", result.Status)
	}
	if attempts != 3 {
		t.Errorf("Expected 3 attempts (1 initial + 2 retries), got %d", attempts)
	}
	if result.Attempts != 3 {
		t.Errorf("Expected 3 attempts in result, got %d", result.Attempts)
	}
}

func TestProbe_Check_Timeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(200 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	probe := NewProbe(50 * time.Millisecond)
	ctx := context.Background()

	result := probe.Check(ctx, server.URL, 1)

	if result.Status != StatusUnreachable {
		t.Errorf("Expected status UNREACHABLE, got %s", result.Status)
	}
	if result.Error == "" {
		t.Errorf("Expected timeout error")
	}
}

func TestProbe_Check_CancelledContext(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(100 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	probe := NewProbe(5 * time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	result := probe.Check(ctx, server.URL, 0)

	if result.Status != StatusUnreachable {
		t.Errorf("Expected status UNREACHABLE, got %s", result.Status)
	}
	if result.Error == "" {
		t.Errorf("Expected cancellation error")
	}
}

func TestProbe_Check_Redirect(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			http.Redirect(w, r, "/final", http.StatusMovedPermanently)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	probe := NewProbe(5 * time.Second)
	ctx := context.Background()

	result := probe.Check(ctx, server.URL+"/", 0)

	if result.Status != StatusUp {
		t.Errorf("Expected status UP after redirect, got %s", result.Status)
	}
	if result.StatusCode != http.StatusOK {
		t.Errorf("Expected final status code 200, got %d", result.StatusCode)
	}
}

func TestProbe_Check_RetryThenSuccess(t *testing.T) {
	var attempts int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&attempts, 1) == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	probe := NewProbe(5 * time.Second)
	result := probe.Check(context.Background(), server.URL, 1)

	if result.Status != StatusUp {
		t.Errorf("Expected UP after retry, got %s", result.Status)
	}
	if result.Attempts != 2 {
		t.Errorf("Expected 2 attempts, got %d", result.Attempts)
	}
	if got := atomic.LoadInt32(&attempts); got != 2 {
		t.Errorf("Expected server to see 2 requests, got %d", got)
	}
}

func TestProbe_Check_NoRetryOn404(t *testing.T) {
	var attempts int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&attempts, 1)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	probe := NewProbe(5 * time.Second)
	result := probe.Check(context.Background(), server.URL, 3)

	if result.Status != StatusHTTPError {
		t.Errorf("Expected HTTP_ERROR, got %s", result.Status)
	}
	if result.Attempts != 1 {
		t.Errorf("Expected exactly 1 attempt for 404, got %d", result.Attempts)
	}
	if got := atomic.LoadInt32(&attempts); got != 1 {
		t.Errorf("Expected server to see 1 request, got %d", got)
	}
}

func TestProbe_Check_ContextTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(300 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	// Client timeout is generous; the context deadline must be the binding
	// constraint and must abort the request (and its retries) promptly.
	probe := NewProbe(5 * time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	start := time.Now()
	result := probe.Check(ctx, server.URL, 3)
	elapsed := time.Since(start)

	if result.Status != StatusUnreachable {
		t.Errorf("Expected UNREACHABLE on context timeout, got %s", result.Status)
	}
	if result.Error == "" {
		t.Error("Expected a non-empty error on context timeout")
	}
	if elapsed > time.Second {
		t.Errorf("Context timeout did not abort promptly: %s", elapsed)
	}
}

func TestProbe_Check_BoundedBody(t *testing.T) {
	payload := make([]byte, 256*1024)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(payload)
	}))
	defer server.Close()

	probe := NewProbe(5 * time.Second)
	start := time.Now()
	result := probe.Check(context.Background(), server.URL, 0)
	elapsed := time.Since(start)

	if result.Status != StatusUp {
		t.Errorf("Expected UP, got %s", result.Status)
	}
	if elapsed > 2*time.Second {
		t.Errorf("Probe did not return promptly for a large body: %s", elapsed)
	}
}

func TestClassifyStatusCode(t *testing.T) {
	tests := []struct {
		code     int
		expected string
	}{
		{200, StatusUp},
		{201, StatusUp},
		{299, StatusUp},
		{300, StatusUp},
		{301, StatusUp},
		{302, StatusUp},
		{399, StatusUp},
		{400, StatusHTTPError},
		{404, StatusHTTPError},
		{429, StatusHTTPError},
		{500, StatusHTTPError},
		{503, StatusHTTPError},
		{599, StatusHTTPError},
	}

	for _, tt := range tests {
		t.Run("", func(t *testing.T) {
			result := classifyStatusCode(tt.code)
			if result != tt.expected {
				t.Errorf("classifyStatusCode(%d) = %s, want %s", tt.code, result, tt.expected)
			}
		})
	}
}

func TestShouldRetry(t *testing.T) {
	tests := []struct {
		name     string
		result   *Result
		expected bool
	}{
		{"unreachable - retry", &Result{Status: StatusUnreachable}, true},
		{"http error 500 - retry", &Result{Status: StatusHTTPError, StatusCode: 500}, true},
		{"http error 503 - retry", &Result{Status: StatusHTTPError, StatusCode: 503}, true},
		{"http error 404 - no retry", &Result{Status: StatusHTTPError, StatusCode: 404}, false},
		{"http error 429 - no retry", &Result{Status: StatusHTTPError, StatusCode: 429}, false},
		{"up - no retry", &Result{Status: StatusUp}, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := shouldRetry(tt.result)
			if result != tt.expected {
				t.Errorf("shouldRetry() = %v, want %v", result, tt.expected)
			}
		})
	}
}

func TestProbe_Check_NegativeRetries(t *testing.T) {
	var attempts int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&attempts, 1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	probe := NewProbe(5 * time.Second)
	result := probe.Check(context.Background(), server.URL, -1)

	if result.Status != StatusHTTPError {
		t.Errorf("Expected HTTP_ERROR, got %s", result.Status)
	}
	if result.Attempts != 1 {
		t.Errorf("Expected exactly 1 attempt for negative retries, got %d", result.Attempts)
	}
	if got := atomic.LoadInt32(&attempts); got != 1 {
		t.Errorf("Expected server to see exactly 1 request, got %d", got)
	}
}

func TestProbe_Check_NegativeRetriesSuccess(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	probe := NewProbe(5 * time.Second)
	result := probe.Check(context.Background(), server.URL, -5)

	if result.Status != StatusUp {
		t.Errorf("Expected UP, got %s", result.Status)
	}
	if result.Attempts != 1 {
		t.Errorf("Expected exactly 1 attempt for negative retries, got %d", result.Attempts)
	}
	if result.LatencyMS <= 0 {
		t.Errorf("Expected positive latency, got %f", result.LatencyMS)
	}
}

func TestStatusExpectationMatches(t *testing.T) {
	tests := []struct {
		name string
		exp  StatusExpectation
		code int
		want bool
		text string
	}{
		{"exact match", StatusExpectation{Code: 200}, 200, true, "200"},
		{"exact mismatch", StatusExpectation{Code: 200}, 201, false, "200"},
		{"class 2xx match", StatusExpectation{Class: 2}, 204, true, "2xx"},
		{"class 3xx match", StatusExpectation{Class: 3}, 304, true, "3xx"},
		{"class mismatch", StatusExpectation{Class: 2}, 503, false, "2xx"},
		{"class excludes 600", StatusExpectation{Class: 6}, 600, false, "6xx"},
		{"zero matches nothing", StatusExpectation{}, 200, false, "0"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.exp.Matches(tt.code); got != tt.want {
				t.Errorf("Matches(%d) = %v, want %v", tt.code, got, tt.want)
			}
			if got := tt.exp.String(); got != tt.text {
				t.Errorf("String() = %q, want %q", got, tt.text)
			}
		})
	}
}

func TestProbe_CheckWith_ExpectedStatus(t *testing.T) {
	tests := []struct {
		name   string
		code   int
		expect []StatusExpectation
		want   string
		diag   string
		wantUp bool
	}{
		{"exact 200", 200, []StatusExpectation{{Code: 200}}, StatusUp, "", true},
		{"exact 201", 201, []StatusExpectation{{Code: 201}}, StatusUp, "", true},
		{"2xx class", 204, []StatusExpectation{{Class: 2}}, StatusUp, "", true},
		{"3xx class", 304, []StatusExpectation{{Class: 3}}, StatusUp, "", true},
		{"mixed exact and class", 304, []StatusExpectation{{Code: 200}, {Class: 3}}, StatusUp, "", true},
		{"expected 404 overrides default", 404, []StatusExpectation{{Code: 404}}, StatusUp, "", true},
		{"unexpected status", 503, []StatusExpectation{{Code: 200}}, StatusHTTPError, "expected HTTP status 200, received 503", false},
		{"unexpected with multiple", 500, []StatusExpectation{{Code: 200}, {Code: 201}, {Class: 3}}, StatusHTTPError, "expected HTTP status 200, 201, or 3xx, received 500", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.code)
			}))
			defer server.Close()

			result := NewProbe(5*time.Second).CheckWith(context.Background(), server.URL, 0,
				Checks{ExpectedStatus: tt.expect})
			if result.Status != tt.want {
				t.Fatalf("Status = %q, want %q (%+v)", result.Status, tt.want, result)
			}
			if tt.want == StatusHTTPError && !strings.Contains(result.Error, tt.diag) {
				t.Errorf("Error = %q, want substring %q", result.Error, tt.diag)
			}
			if (result.Status == StatusUp) != tt.wantUp {
				t.Errorf("healthy = %v, want %v", result.Status == StatusUp, tt.wantUp)
			}
		})
	}
}

func TestProbe_CheckWith_BodyAssertion(t *testing.T) {
	tests := []struct {
		name   string
		body   string
		expect string
		status string
		diag   string
	}{
		{"text present", "service is healthy", "healthy", StatusUp, ""},
		{"text missing", "starting up", "healthy", StatusCheckFailed, "response body did not contain the configured expected text"},
		{"case sensitive", "Healthy", "healthy", StatusCheckFailed, "response body did not contain the configured expected text"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(tt.body))
			}))
			defer server.Close()

			result := NewProbe(5*time.Second).CheckWith(context.Background(), server.URL, 0,
				Checks{BodyContains: tt.expect})
			if result.Status != tt.status {
				t.Fatalf("Status = %q, want %q (%+v)", result.Status, tt.status, result)
			}
			if tt.diag != "" && !strings.Contains(result.Error, tt.diag) {
				t.Errorf("Error = %q, want substring %q", result.Error, tt.diag)
			}
		})
	}
}

func TestProbe_CheckWith_DoesNotLeakConfiguredAssertions(t *testing.T) {
	const sentinel = "PULSECHECK_SECRET_SENTINEL_9F21"

	t.Run("body literal", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("starting up"))
		}))
		defer server.Close()

		result := NewProbe(5*time.Second).CheckWith(context.Background(), server.URL, 0,
			Checks{BodyContains: sentinel})
		if result.Status != StatusCheckFailed {
			t.Fatalf("Status = %q, want CHECK_FAILED (%+v)", result.Status, result)
		}
		if strings.Contains(result.Error, sentinel) {
			t.Errorf("diagnostic leaked the configured body literal: %q", result.Error)
		}
		if !strings.Contains(result.Error, "configured expected text") {
			t.Errorf("Error = %q, want an understandable safe diagnostic", result.Error)
		}
	})

	t.Run("header value", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Api-Key", "different")
			w.WriteHeader(http.StatusOK)
		}))
		defer server.Close()

		result := NewProbe(5*time.Second).CheckWith(context.Background(), server.URL, 0,
			Checks{Headers: []HeaderExpectation{{Name: "X-Api-Key", Value: sentinel}}})
		if result.Status != StatusCheckFailed {
			t.Fatalf("Status = %q, want CHECK_FAILED (%+v)", result.Status, result)
		}
		if strings.Contains(result.Error, sentinel) {
			t.Errorf("diagnostic leaked the configured header value: %q", result.Error)
		}
		if !strings.Contains(result.Error, "did not match expected value") {
			t.Errorf("Error = %q, want an understandable safe diagnostic", result.Error)
		}
	})
}

func TestProbe_CheckWith_DoesNotLeakResponseData(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Set-Cookie", "session=SECRET")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("SECRET starting up"))
	}))
	defer server.Close()

	result := NewProbe(5*time.Second).CheckWith(context.Background(), server.URL, 0, Checks{
		Headers:      []HeaderExpectation{{Name: "Set-Cookie", Value: "other"}},
		BodyContains: "healthy",
	})
	if result.Status != StatusCheckFailed {
		t.Fatalf("Status = %q, want CHECK_FAILED", result.Status)
	}
	if strings.Contains(result.Error, "SECRET") {
		t.Errorf("diagnostic leaked response data: %q", result.Error)
	}
}

func TestProbe_CheckWith_BodyInspectionLimit(t *testing.T) {
	t.Run("found inside inspected prefix", func(t *testing.T) {
		payload := append([]byte("healthy"), bytes.Repeat([]byte("x"), maxBodyInspection)...)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write(payload)
		}))
		defer server.Close()

		result := NewProbe(5*time.Second).CheckWith(context.Background(), server.URL, 0,
			Checks{BodyContains: "healthy"})
		if result.Status != StatusUp {
			t.Fatalf("Status = %q, want UP (%+v)", result.Status, result)
		}
	})

	t.Run("expected text beyond limit", func(t *testing.T) {
		payload := append(bytes.Repeat([]byte("a"), maxBodyInspection), []byte("healthy")...)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write(payload)
		}))
		defer server.Close()

		result := NewProbe(5*time.Second).CheckWith(context.Background(), server.URL, 0,
			Checks{BodyContains: "healthy"})
		if result.Status != StatusCheckFailed {
			t.Fatalf("Status = %q, want CHECK_FAILED (%+v)", result.Status, result)
		}
		if !strings.Contains(result.Error, "truncated") {
			t.Errorf("Error = %q, want a truncation diagnostic", result.Error)
		}
		if !strings.Contains(result.Error, "65536") {
			t.Errorf("Error = %q, want the inspected byte limit", result.Error)
		}
	})

	t.Run("expected text straddles the limit", func(t *testing.T) {
		prefix := bytes.Repeat([]byte("a"), maxBodyInspection-2)
		payload := append(prefix, []byte("healthy")...)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write(payload)
		}))
		defer server.Close()

		result := NewProbe(5*time.Second).CheckWith(context.Background(), server.URL, 0,
			Checks{BodyContains: "healthy"})
		if result.Status != StatusCheckFailed || !strings.Contains(result.Error, "truncated") {
			t.Fatalf("result = %+v, want CHECK_FAILED with truncation", result)
		}
	})

	t.Run("small body is not reported as truncated", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("starting up"))
		}))
		defer server.Close()

		result := NewProbe(5*time.Second).CheckWith(context.Background(), server.URL, 0,
			Checks{BodyContains: "healthy"})
		if result.Status != StatusCheckFailed {
			t.Fatalf("Status = %q, want CHECK_FAILED", result.Status)
		}
		if strings.Contains(result.Error, "truncated") {
			t.Errorf("Error = %q, want no truncation for a small body", result.Error)
		}
	})
}

func TestProbe_CheckWith_HeaderAssertions(t *testing.T) {
	tests := []struct {
		name   string
		setup  func(http.Header)
		expect HeaderExpectation
		status string
		diag   string
	}{
		{
			name:   "case-insensitive name, exact value",
			setup:  func(h http.Header) { h.Set("Content-Type", "application/json") },
			expect: HeaderExpectation{Name: "content-type", Value: "application/json"},
			status: StatusUp,
		},
		{
			name:   "value must match exactly",
			setup:  func(h http.Header) { h.Set("Content-Type", "application/json; charset=utf-8") },
			expect: HeaderExpectation{Name: "Content-Type", Value: "application/json"},
			status: StatusCheckFailed,
			diag:   `response header "Content-Type" did not match expected value`,
		},
		{
			name: "any of multiple values may match",
			setup: func(h http.Header) {
				h.Add("X-Multi", "first")
				h.Add("X-Multi", "second")
			},
			expect: HeaderExpectation{Name: "x-multi", Value: "second"},
			status: StatusUp,
		},
		{
			name:   "missing header",
			setup:  func(http.Header) {},
			expect: HeaderExpectation{Name: "X-Missing", Value: "value"},
			status: StatusCheckFailed,
			diag:   `response header "X-Missing" was missing`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				tt.setup(w.Header())
				w.WriteHeader(http.StatusOK)
			}))
			defer server.Close()

			result := NewProbe(5*time.Second).CheckWith(context.Background(), server.URL, 0,
				Checks{Headers: []HeaderExpectation{tt.expect}})
			if result.Status != tt.status {
				t.Fatalf("Status = %q, want %q (%+v)", result.Status, tt.status, result)
			}
			if tt.diag != "" && !strings.Contains(result.Error, tt.diag) {
				t.Errorf("Error = %q, want substring %q", result.Error, tt.diag)
			}
		})
	}
}

func TestProbe_CheckWith_EvaluationOrder(t *testing.T) {
	t.Run("status before headers and body", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte("healthy"))
		}))
		defer server.Close()

		result := NewProbe(5*time.Second).CheckWith(context.Background(), server.URL, 0, Checks{
			ExpectedStatus: []StatusExpectation{{Code: 200}},
			Headers:        []HeaderExpectation{{Name: "Content-Type", Value: "application/json"}},
			BodyContains:   "healthy",
		})
		if result.Status != StatusHTTPError {
			t.Fatalf("Status = %q, want HTTP_ERROR", result.Status)
		}
		if !strings.Contains(result.Error, "received 503") {
			t.Errorf("Error = %q, want the status diagnostic", result.Error)
		}
	})

	t.Run("headers before body", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("starting up"))
		}))
		defer server.Close()

		result := NewProbe(5*time.Second).CheckWith(context.Background(), server.URL, 0, Checks{
			Headers:      []HeaderExpectation{{Name: "X-Missing", Value: "value"}},
			BodyContains: "healthy",
		})
		if result.Status != StatusCheckFailed {
			t.Fatalf("Status = %q, want CHECK_FAILED", result.Status)
		}
		if !strings.Contains(result.Error, "X-Missing") {
			t.Errorf("Error = %q, want the header diagnostic", result.Error)
		}
	})
}

func TestProbe_CheckWith_NoRetryOnCheckFailed(t *testing.T) {
	var hits int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("starting up"))
	}))
	defer server.Close()

	result := NewProbe(5*time.Second).CheckWith(context.Background(), server.URL, 3,
		Checks{BodyContains: "healthy"})
	if result.Status != StatusCheckFailed {
		t.Fatalf("Status = %q, want CHECK_FAILED", result.Status)
	}
	if result.Attempts != 1 {
		t.Errorf("Attempts = %d, want 1", result.Attempts)
	}
	if got := atomic.LoadInt32(&hits); got != 1 {
		t.Errorf("server hits = %d, want 1", got)
	}
}

func TestProbe_CheckWith_Retries5xxThenPassesAssertions(t *testing.T) {
	var hits int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if atomic.AddInt32(&hits, 1) == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("healthy"))
	}))
	defer server.Close()

	result := NewProbe(5*time.Second).CheckWith(context.Background(), server.URL, 1, Checks{
		ExpectedStatus: []StatusExpectation{{Code: 200}},
		BodyContains:   "healthy",
	})
	if result.Status != StatusUp {
		t.Fatalf("Status = %q, want UP (%+v)", result.Status, result)
	}
	if result.Attempts != 2 {
		t.Errorf("Attempts = %d, want 2", result.Attempts)
	}
}

func TestProbe_CheckWith_ClosesBodyOnEveryPath(t *testing.T) {
	tests := []struct {
		name   string
		status int
		header http.Header
		body   string
		checks Checks
	}{
		{"success", 200, http.Header{}, "healthy", Checks{BodyContains: "healthy"}},
		{"status failure", 500, http.Header{}, "x", Checks{ExpectedStatus: []StatusExpectation{{Code: 200}}}},
		{"header failure", 200, http.Header{}, "x", Checks{Headers: []HeaderExpectation{{Name: "X-Test", Value: "y"}}}},
		{"body failure", 200, http.Header{}, "x", Checks{BodyContains: "healthy"}},
		{"no assertions", 200, http.Header{}, "x", Checks{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := &trackingReadCloser{Reader: strings.NewReader(tt.body)}
			p := NewProbe(5 * time.Second)
			p.client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: tt.status,
					Header:     tt.header,
					Body:       body,
				}, nil
			})

			p.CheckWith(context.Background(), "https://example.com/", 0, tt.checks)
			if !body.closed {
				t.Error("response body was not closed")
			}
		})
	}
}

func TestProbe_CheckWith_ReadBodyErrorIsUnreachable(t *testing.T) {
	body := &errorReadCloser{}
	p := NewProbe(5 * time.Second)
	p.client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{},
			Body:       body,
		}, nil
	})

	result := p.CheckWith(context.Background(), "https://example.com/", 0,
		Checks{BodyContains: "healthy"})
	if result.Status != StatusUnreachable {
		t.Fatalf("Status = %q, want UNREACHABLE", result.Status)
	}
	if !strings.Contains(result.Error, "reading response body") {
		t.Errorf("Error = %q, want a body read diagnostic", result.Error)
	}
	if !body.closed {
		t.Error("response body was not closed after a read error")
	}
}

func TestBodyContains(t *testing.T) {
	t.Run("exact limit is not truncated", func(t *testing.T) {
		data := bytes.Repeat([]byte("a"), maxBodyInspection)
		found, truncated, err := bodyContains(bytes.NewReader(data), "a")
		if err != nil || !found || truncated {
			t.Fatalf("found=%v truncated=%v err=%v, want found and not truncated", found, truncated, err)
		}
	})

	t.Run("over limit is truncated", func(t *testing.T) {
		data := append(bytes.Repeat([]byte("a"), maxBodyInspection), 'b')
		found, truncated, err := bodyContains(bytes.NewReader(data), "b")
		if err != nil || found || !truncated {
			t.Fatalf("found=%v truncated=%v err=%v, want missing and truncated", found, truncated, err)
		}
	})
}

type blockingBody struct {
	ctx     context.Context
	started chan struct{}
	closed  bool
}

func (b *blockingBody) Read([]byte) (int, error) {
	select {
	case <-b.started:
	default:
		close(b.started)
	}
	<-b.ctx.Done()
	return 0, b.ctx.Err()
}

func (b *blockingBody) Close() error {
	b.closed = true
	return nil
}

func TestProbe_CheckWith_ContextCancellationDuringBodyInspection(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	body := &blockingBody{ctx: ctx, started: make(chan struct{})}
	p := NewProbe(5 * time.Second)
	p.client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{},
			Body:       body,
		}, nil
	})

	done := make(chan *Result, 1)
	go func() {
		done <- p.CheckWith(ctx, "https://example.com/", 0, Checks{BodyContains: "healthy"})
	}()

	select {
	case <-body.started:
	case <-time.After(2 * time.Second):
		t.Fatal("probe did not start reading the body")
	}
	cancel()

	select {
	case result := <-done:
		if result.Status != StatusUnreachable {
			t.Fatalf("Status = %q, want UNREACHABLE", result.Status)
		}
		if !strings.Contains(result.Error, context.Canceled.Error()) {
			t.Errorf("Error = %q, want cancellation", result.Error)
		}
		if !body.closed {
			t.Error("response body was not closed after cancellation")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("probe did not return after cancellation")
	}
}

func TestProbe_Check_NetworkErrorOmitsTargetURL(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	target := server.URL + "/health?token=SECRET_QUERY_VALUE"
	server.Close()

	result := NewProbe(2*time.Second).CheckWith(context.Background(), target, 0, Checks{})
	if result.Status != StatusUnreachable {
		t.Fatalf("Status = %q, want UNREACHABLE", result.Status)
	}
	if result.StatusCode != 0 {
		t.Errorf("StatusCode = %d, want 0", result.StatusCode)
	}
	if !strings.Contains(result.Error, "connection error") {
		t.Errorf("Error = %q, want a connection error", result.Error)
	}
	if !strings.Contains(result.Error, "127.0.0.1") {
		t.Errorf("Error = %q, want the target hostname preserved", result.Error)
	}
	if strings.Contains(result.Error, "SECRET_QUERY_VALUE") || strings.Contains(result.Error, "token=") {
		t.Errorf("Error = %q leaks query values", result.Error)
	}
}

func TestTransportErrorText(t *testing.T) {
	t.Run("url.Error uses underlying cause", func(t *testing.T) {
		cause := errors.New("stopped after 10 redirects")
		err := &url.Error{Op: "Get", URL: "https://example.com/health?token=SECRET", Err: cause}
		if got := transportErrorText("https://example.com/health?token=SECRET", err, nil); got != cause.Error() {
			t.Errorf("transportErrorText() = %q, want %q", got, cause.Error())
		}
	})

	t.Run("plain error redacts the configured query", func(t *testing.T) {
		target := "https://example.com/health?token=SECRET"
		err := fmt.Errorf(`parse %q: bad request`, target)
		got := transportErrorText(target, err, nil)
		if strings.Contains(got, "SECRET") {
			t.Errorf("transportErrorText() = %q leaks the query value", got)
		}
		if !strings.Contains(got, "?redacted") {
			t.Errorf("transportErrorText() = %q, want a redaction marker", got)
		}
	})

	t.Run("nil error", func(t *testing.T) {
		if got := transportErrorText("https://example.com/", nil, nil); got != "" {
			t.Errorf("transportErrorText() = %q, want empty", got)
		}
	})
}
