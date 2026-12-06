package runner

import (
	"context"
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
			if current > maxActive {
				atomic.CompareAndSwapInt32(&maxActive, maxActive, current)
			}
			time.Sleep(50 * time.Millisecond)
			atomic.AddInt32(&active, -1)
			break
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	const numWorkers = 3
	const numJobs = 10

	pool := NewPool(numWorkers, 5*time.Second, 0)
	pool.Start()

	ctx := context.Background()
	for i := 0; i < numJobs; i++ {
		pool.Submit(server.URL, 0)
	}

	pool.Shutdown()

	for range pool.Results() {
	}

	if maxActive > numWorkers {
		t.Errorf("Max concurrent workers exceeded limit: got %d, want <= %d", maxActive, numWorkers)
	}
	if maxActive < numWorkers {
		t.Logf("Max concurrent workers: %d (expected up to %d)", maxActive, numWorkers)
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

	ctx := context.Background()
	for i := 0; i < numJobs; i++ {
		pool.Submit(server.URL, 0)
	}

	pool.Shutdown()

	count := 0
	for result := range pool.Results() {
		count++
		if result.Status != probe.StatusUp {
			t.Errorf("Expected UP, got %s", result.Status)
		}
	}

	if count != numJobs {
		t.Errorf("Expected %d results, got %d", numJobs, count)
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

	ctx := context.Background()
	pool.Submit(server.URL, 0)
	pool.Submit(server.URL, 0)

	pool.Cancel()
	pool.Shutdown()

	count := 0
	for range pool.Results() {
		count++
	}

	if count > 2 {
		t.Errorf("Expected at most 2 results after cancel, got %d", count)
	}
}

func TestPool_SubmitAfterCancel(t *testing.T) {
	pool := NewPool(1, 5*time.Second, 0)
	pool.Start()

	pool.Cancel()
	pool.Submit("https://example.com", 0)

	pool.Shutdown()

	count := 0
	for range pool.Results() {
		count++
	}

	if count != 0 {
		t.Errorf("Expected 0 results after submit on cancelled pool, got %d", count)
	}
}