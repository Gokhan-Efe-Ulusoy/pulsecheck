package check

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/exec"
	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/probe"
)

type fixedClock struct{ now time.Time }

func (c fixedClock) Now() time.Time { return c.now }

func newChecker() *Checker {
	return New(fixedClock{now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)})
}

func checkURL(checker *Checker, url string, timeout time.Duration, retries int) exec.Result {
	return checker.Check(context.Background(), exec.Job{
		MonitorID: "m",
		URL:       url,
		Timeout:   timeout,
		Retries:   retries,
	})
}

func TestCheckSuccess(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	checker := newChecker()
	defer checker.Close()

	res := checkURL(checker, server.URL, time.Second, 0)
	if res.Status != exec.StatusUp {
		t.Fatalf("Status = %q, want UP (%+v)", res.Status, res)
	}
	if !res.Status.OK() {
		t.Error("UP should be healthy")
	}
	if res.HTTPStatusCode != http.StatusOK {
		t.Errorf("HTTPStatusCode = %d, want 200", res.HTTPStatusCode)
	}
	if res.Attempts != 1 {
		t.Errorf("Attempts = %d, want 1", res.Attempts)
	}
	if res.Canceled {
		t.Error("Canceled = true, want false")
	}
	if res.MonitorID != "m" || res.URL != server.URL {
		t.Errorf("identity = %q/%q", res.MonitorID, res.URL)
	}
	if !res.CheckedAt.Equal(res.CompletedAt) {
		t.Errorf("timestamps = %v/%v, want the injected clock", res.CheckedAt, res.CompletedAt)
	}
}

func TestCheckStatusMapping(t *testing.T) {
	tests := []struct {
		name    string
		code    int
		retries int
		want    exec.Status
		healthy bool
	}{
		{"ok", http.StatusOK, 0, exec.StatusUp, true},
		{"no content", http.StatusNoContent, 0, exec.StatusUp, true},
		{"redirect without location", http.StatusFound, 0, exec.StatusUp, true},
		{"not found", http.StatusNotFound, 0, exec.StatusHTTPError, false},
		{"server error", http.StatusInternalServerError, 1, exec.StatusHTTPError, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.code)
			}))
			defer server.Close()

			checker := newChecker()
			defer checker.Close()
			res := checkURL(checker, server.URL, time.Second, tt.retries)

			if res.Status != tt.want {
				t.Fatalf("Status = %q, want %q", res.Status, tt.want)
			}
			if res.Status.OK() != tt.healthy {
				t.Errorf("OK = %v, want %v", res.Status.OK(), tt.healthy)
			}
			if res.Canceled {
				t.Error("Canceled = true, want false")
			}
		})
	}
}

func TestCheckMapsAssertionFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("starting up"))
	}))
	defer server.Close()

	checker := newChecker()
	defer checker.Close()

	res := checker.Check(context.Background(), exec.Job{
		MonitorID: "m",
		URL:       server.URL,
		Timeout:   time.Second,
		Checks:    probe.Checks{BodyContains: "healthy"},
	})
	if res.Status != exec.StatusCheckFailed {
		t.Fatalf("Status = %q, want CHECK_FAILED (%+v)", res.Status, res)
	}
	if res.Status.OK() {
		t.Error("CHECK_FAILED must not be healthy")
	}
	if res.Error == "" {
		t.Error("Error is empty, want a diagnostic")
	}
	if res.HTTPStatusCode != http.StatusOK {
		t.Errorf("HTTPStatusCode = %d, want 200", res.HTTPStatusCode)
	}
}

func TestCheckPassesAssertions(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"healthy"}`))
	}))
	defer server.Close()

	checker := newChecker()
	defer checker.Close()

	res := checker.Check(context.Background(), exec.Job{
		MonitorID: "m",
		URL:       server.URL,
		Timeout:   time.Second,
		Checks: probe.Checks{
			ExpectedStatus: []probe.StatusExpectation{{Code: 200}},
			Headers:        []probe.HeaderExpectation{{Name: "content-type", Value: "application/json"}},
			BodyContains:   "healthy",
		},
	})
	if res.Status != exec.StatusUp {
		t.Fatalf("Status = %q, want UP (%+v)", res.Status, res)
	}
}

// TestCheckForwardsRequestSpec verifies that the check adapter passes the
// configured method, headers, body, and authentication to the shared probe and
// evaluates JSON assertions with CHECK_FAILED classification.
func TestCheckForwardsRequestSpec(t *testing.T) {
	var (
		method  string
		header  string
		body    string
		auth    string
		content string
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method = r.Method
		header = r.Header.Get("X-Api-Key")
		auth = r.Header.Get("Authorization")
		content = r.Header.Get("Content-Type")
		data, _ := io.ReadAll(r.Body)
		body = string(data)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"healthy"}`))
	}))
	defer server.Close()

	checker := newChecker()
	defer checker.Close()

	assertion, err := probe.NewJSONAssertion("status", probe.JSONEquals, false,
		probe.JSONValue{Kind: probe.JSONString, String: "healthy"}, "")
	if err != nil {
		t.Fatal(err)
	}
	res := checker.Check(context.Background(), exec.Job{
		MonitorID: "m",
		URL:       server.URL,
		Timeout:   time.Second,
		Request: probe.RequestSpec{
			Method:      http.MethodPost,
			Headers:     []probe.RequestHeader{{Name: "X-Api-Key", Value: "key"}},
			Body:        []byte(`{"ping":true}`),
			HasBody:     true,
			ContentType: "application/json",
			Auth:        probe.Auth{Kind: probe.AuthBearer, Token: "token"},
		},
		Checks: probe.Checks{JSON: []probe.JSONAssertion{assertion}},
	})
	if res.Status != exec.StatusUp {
		t.Fatalf("Status = %q, want UP (%+v)", res.Status, res)
	}
	if method != http.MethodPost || header != "key" || auth != "Bearer token" || content != "application/json" {
		t.Errorf("request = %q %q %q %q, want the configured request", method, header, auth, content)
	}
	if body != `{"ping":true}` {
		t.Errorf("body = %q, want the configured literal body", body)
	}
}

func TestCheckJSONAssertionFailureIsCheckFailed(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"down"}`))
	}))
	defer server.Close()

	checker := newChecker()
	defer checker.Close()

	assertion, err := probe.NewJSONAssertion("status", probe.JSONEquals, false,
		probe.JSONValue{Kind: probe.JSONString, String: "healthy"}, "")
	if err != nil {
		t.Fatal(err)
	}
	res := checker.Check(context.Background(), exec.Job{
		MonitorID: "m",
		URL:       server.URL,
		Timeout:   time.Second,
		Checks:    probe.Checks{JSON: []probe.JSONAssertion{assertion}},
	})
	if res.Status != exec.StatusCheckFailed {
		t.Fatalf("Status = %q, want CHECK_FAILED (%+v)", res.Status, res)
	}
	if res.Status.OK() {
		t.Error("CHECK_FAILED must not be healthy")
	}
}

func TestCheckRetriesServerErrors(t *testing.T) {
	var hits int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits++
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	checker := newChecker()
	defer checker.Close()
	res := checkURL(checker, server.URL, time.Second, 1)

	if hits != 2 {
		t.Errorf("hits = %d, want 2 (one retry)", hits)
	}
	if res.Attempts != 2 {
		t.Errorf("Attempts = %d, want 2", res.Attempts)
	}
}

func TestCheckUnreachable(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	url := server.URL
	server.Close()

	checker := newChecker()
	defer checker.Close()
	res := checkURL(checker, url, time.Second, 0)

	if res.Status != exec.StatusUnreachable {
		t.Fatalf("Status = %q, want UNREACHABLE", res.Status)
	}
	if res.Error == "" {
		t.Error("Error is empty")
	}
	if res.Canceled {
		t.Error("network failure must not be reported as cancellation")
	}
}

func TestCheckTimeoutIsAFailureNotCancellation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(200 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	checker := newChecker()
	defer checker.Close()
	res := checkURL(checker, server.URL, 30*time.Millisecond, 0)

	if res.Status != exec.StatusUnreachable {
		t.Fatalf("Status = %q, want UNREACHABLE", res.Status)
	}
	if res.Canceled {
		t.Error("a probe timeout must be a real failure, not cancellation")
	}
}

func TestCheckCancellationIsReported(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	checker := newChecker()
	defer checker.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	res := checker.Check(ctx, exec.Job{MonitorID: "m", URL: server.URL, Timeout: time.Second})

	if !res.Canceled {
		t.Fatalf("Canceled = false, want true (%+v)", res)
	}
	if res.Status != exec.StatusUnreachable {
		t.Errorf("Status = %q, want UNREACHABLE", res.Status)
	}
}

func TestCheckCancellationDuringRequest(t *testing.T) {
	started := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
	}))
	defer server.Close()

	checker := newChecker()
	defer checker.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-started
		cancel()
	}()

	res := checker.Check(ctx, exec.Job{MonitorID: "m", URL: server.URL, Timeout: 2 * time.Second})
	if !res.Canceled {
		t.Fatalf("Canceled = false, want true for an in-flight cancellation (%+v)", res)
	}
	if res.Status != exec.StatusUnreachable {
		t.Errorf("Status = %q, want UNREACHABLE", res.Status)
	}
}

func TestCanceledByRun(t *testing.T) {
	tests := []struct {
		name   string
		ctxErr error
		raw    *probe.Result
		want   bool
	}{
		{
			name:   "canceled failure",
			ctxErr: context.Canceled,
			raw:    &probe.Result{Status: probe.StatusUnreachable, Error: context.Canceled.Error()},
			want:   true,
		},
		{
			name:   "wrapped canceled failure",
			ctxErr: context.Canceled,
			raw:    &probe.Result{Status: probe.StatusUnreachable, Error: `Get "https://example.com/": context canceled`},
			want:   true,
		},
		{
			name:   "deadline exceeded is a failure",
			ctxErr: context.DeadlineExceeded,
			raw:    &probe.Result{Status: probe.StatusUnreachable, Error: context.DeadlineExceeded.Error()},
			want:   false,
		},
		{
			name:   "real failure is not canceled",
			ctxErr: context.Canceled,
			raw:    &probe.Result{Status: probe.StatusUnreachable, Error: "connection refused"},
			want:   false,
		},
		{
			name:   "http failure is not canceled",
			ctxErr: context.Canceled,
			raw:    &probe.Result{Status: probe.StatusHTTPError, StatusCode: 500, Error: "server error"},
			want:   false,
		},
		{
			name:   "success is never canceled",
			ctxErr: context.Canceled,
			raw:    &probe.Result{Status: probe.StatusUp},
			want:   false,
		},
		{
			name:   "no context error",
			ctxErr: nil,
			raw:    &probe.Result{Status: probe.StatusUnreachable, Error: "connection refused"},
			want:   false,
		},
		{
			name:   "nil result",
			ctxErr: context.Canceled,
			raw:    nil,
			want:   false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := canceledByRun(tt.ctxErr, tt.raw); got != tt.want {
				t.Errorf("canceledByRun = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestProbesAreCachedByTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	checker := newChecker()
	defer checker.Close()

	checkURL(checker, server.URL, time.Second, 0)
	checkURL(checker, server.URL, time.Second, 0)
	checkURL(checker, server.URL, 2*time.Second, 0)

	checker.mu.Lock()
	got := len(checker.probes)
	checker.mu.Unlock()
	if got != 2 {
		t.Errorf("cached probes = %d, want 2 distinct timeouts", got)
	}
}

func TestPerMonitorTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(80 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	slow := newChecker()
	defer slow.Close()
	if res := checkURL(slow, server.URL, 2*time.Second, 0); res.Status != exec.StatusUp {
		t.Fatalf("long timeout status = %q, want UP", res.Status)
	}

	fast := newChecker()
	defer fast.Close()
	if res := checkURL(fast, server.URL, 20*time.Millisecond, 0); res.Status != exec.StatusUnreachable {
		t.Fatalf("short timeout status = %q, want UNREACHABLE", res.Status)
	}
}

func TestCloseClearsCache(t *testing.T) {
	checker := newChecker()
	checker.Close()
	checker.Close()

	checker.mu.Lock()
	got := len(checker.probes)
	checker.mu.Unlock()
	if got != 0 {
		t.Errorf("cached probes after Close = %d, want 0", got)
	}
}

func TestMilliseconds(t *testing.T) {
	for _, ms := range []float64{0, -1, 1.5, 1000} {
		if got := milliseconds(ms); got < 0 {
			t.Errorf("milliseconds(%v) = %v, want non-negative", ms, got)
		}
	}
	if got := milliseconds(1.5); got != 1500*time.Microsecond {
		t.Errorf("milliseconds(1.5) = %v, want 1.5ms", got)
	}
}
