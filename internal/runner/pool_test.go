package runner

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gokhan/pulsecheck/internal/probe"
)

func TestPool_ConcurrencyLimit(t *testing.T) {
	var active int32
	var maxActive int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		current := atomic.AddInt32(&active, 1)
		for {
			observed := atomic.LoadInt32(&maxActive)
			if current <= observed {
				break
			}
			if atomic.CompareAndSwapInt32(&maxActive, observed, current) {
				break
			}
		}
		time.Sleep(50 * time.Millisecond)
		atomic.AddInt32(&active, -1)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	const numWorkers = 3
	const numJobs = 10

	pool := NewPool(numWorkers, 5*time.Second, 0)
	pool.Start()

	for i := 0; i < numJobs; i++ {
		pool.Submit(server.URL, 0)
	}

	results := pool.Shutdown()

	if len(results) != numJobs {
		t.Errorf("Expected %d results, got %d", numJobs, len(results))
	}

	peak := atomic.LoadInt32(&maxActive)
	if peak > numWorkers {
		t.Errorf("Max concurrent workers exceeded limit: got %d, want <= %d", peak, numWorkers)
	}
	if peak < numWorkers {
		t.Logf("Max concurrent workers: %d (expected up to %d)", peak, numWorkers)
	}
}

func TestPool_ResultsCollected(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	const numWorkers = 2
	const numJobs = 5

	pool := NewPool(numWorkers, 5*time.Second, 0)
	pool.Start()

	for i := 0; i < numJobs; i++ {
		pool.Submit(server.URL, 0)
	}

	results := pool.Shutdown()

	if len(results) != numJobs {
		t.Errorf("Expected %d results, got %d", numJobs, len(results))
	}
	for _, result := range results {
		if result.Status != probe.StatusUp {
			t.Errorf("Expected UP, got %s", result.Status)
		}
	}
}

func TestPool_Cancel(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(100 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	pool := NewPool(2, 5*time.Second, 0)
	pool.Start()

	pool.Submit(server.URL, 0)
	pool.Submit(server.URL, 0)

	pool.Cancel()
	results := pool.Shutdown()

	if len(results) > 2 {
		t.Errorf("Expected at most 2 results after cancel, got %d", len(results))
	}
}

func TestPool_SubmitAfterCancel(t *testing.T) {
	pool := NewPool(1, 5*time.Second, 0)
	pool.Start()

	pool.Cancel()
	pool.Submit("https://example.com", 0)

	results := pool.Shutdown()

	if len(results) != 0 {
		t.Errorf("Expected 0 results after submit on cancelled pool, got %d", len(results))
	}
}
