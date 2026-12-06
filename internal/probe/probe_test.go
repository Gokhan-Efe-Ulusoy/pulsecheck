package probe

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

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
