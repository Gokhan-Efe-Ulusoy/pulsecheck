package runner

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/probe"
)

func okServer(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
}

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

	pool := NewPool(context.Background(), numWorkers, 5*time.Second)
	pool.Start()

	for i := 0; i < numJobs; i++ {
		if err := pool.Submit(server.URL, 0); err != nil {
			t.Fatalf("Submit failed: %v", err)
		}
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
	server := okServer(t)
	defer server.Close()

	const numWorkers = 2
	const numJobs = 5

	pool := NewPool(context.Background(), numWorkers, 5*time.Second)
	pool.Start()

	for i := 0; i < numJobs; i++ {
		if err := pool.Submit(server.URL, 0); err != nil {
			t.Fatalf("Submit failed: %v", err)
		}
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

	pool := NewPool(context.Background(), 2, 5*time.Second)
	pool.Start()

	if err := pool.Submit(server.URL, 0); err != nil {
		t.Fatalf("Submit failed: %v", err)
	}
	if err := pool.Submit(server.URL, 0); err != nil {
		t.Fatalf("Submit failed: %v", err)
	}

	pool.Cancel()
	results := pool.Shutdown()

	if len(results) > 2 {
		t.Errorf("Expected at most 2 results after cancel, got %d", len(results))
	}
}

func TestPool_SubmitAfterCancel(t *testing.T) {
	pool := NewPool(context.Background(), 1, 5*time.Second)
	pool.Start()

	pool.Cancel()
	err := pool.Submit("https://example.com", 0)
	if err == nil {
		t.Fatal("Expected error submitting to a cancelled pool, got nil")
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("Expected context.Canceled, got %v", err)
	}

	results := pool.Shutdown()

	if len(results) != 0 {
		t.Errorf("Expected 0 results after submit on cancelled pool, got %d", len(results))
	}
}

func TestPool_EmptyJobList(t *testing.T) {
	pool := NewPool(context.Background(), 4, 5*time.Second)
	pool.Start()

	results := pool.Shutdown()

	if len(results) != 0 {
		t.Errorf("Expected 0 results for empty job list, got %d", len(results))
	}
}

func TestPool_LargeJobList(t *testing.T) {
	server := okServer(t)
	defer server.Close()

	const numWorkers = 8
	const numJobs = 200

	pool := NewPool(context.Background(), numWorkers, 5*time.Second)
	pool.Start()

	for i := 0; i < numJobs; i++ {
		if err := pool.Submit(server.URL, 0); err != nil {
			t.Fatalf("Submit %d failed: %v", i, err)
		}
	}

	results := pool.Shutdown()

	if len(results) != numJobs {
		t.Fatalf("Expected %d results, got %d", numJobs, len(results))
	}
	for i, r := range results {
		if r.Status != probe.StatusUp {
			t.Errorf("Result %d: expected UP, got %s", i, r.Status)
		}
	}
}

func TestPool_ResultOrder(t *testing.T) {
	server := okServer(t)
	defer server.Close()

	const numJobs = 25

	urls := make([]string, numJobs)
	for i := range urls {
		urls[i] = server.URL + "/" + time.Duration(i).String()
	}

	pool := NewPool(context.Background(), 5, 5*time.Second)
	pool.Start()

	for _, u := range urls {
		if err := pool.Submit(u, 0); err != nil {
			t.Fatalf("Submit failed: %v", err)
		}
	}

	results := pool.Shutdown()

	if len(results) != numJobs {
		t.Fatalf("Expected %d results, got %d", numJobs, len(results))
	}
	for i, r := range results {
		if r.URL != urls[i] {
			t.Errorf("Result %d out of order: got %q, want %q", i, r.URL, urls[i])
		}
	}
}

func TestPool_SubmitAfterShutdown(t *testing.T) {
	pool := NewPool(context.Background(), 2, 5*time.Second)
	pool.Start()

	pool.Shutdown()

	err := pool.Submit("https://example.com", 0)
	if !errors.Is(err, ErrPoolClosed) {
		t.Errorf("Expected ErrPoolClosed, got %v", err)
	}
}

func TestPool_RepeatedShutdown(t *testing.T) {
	server := okServer(t)
	defer server.Close()

	pool := NewPool(context.Background(), 2, 5*time.Second)
	pool.Start()

	for i := 0; i < 3; i++ {
		if err := pool.Submit(server.URL, 0); err != nil {
			t.Fatalf("Submit failed: %v", err)
		}
	}

	first := pool.Shutdown()
	second := pool.Shutdown()

	if len(first) != 3 {
		t.Errorf("First shutdown: expected 3 results, got %d", len(first))
	}
	if len(second) != len(first) {
		t.Errorf("Second shutdown: expected %d results, got %d", len(first), len(second))
	}
}

func TestPool_ConcurrentSubmitAndShutdown(t *testing.T) {
	server := okServer(t)
	defer server.Close()

	pool := NewPool(context.Background(), 4, 5*time.Second)
	pool.Start()

	var accepted atomic.Int64
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			// Errors are expected once shutdown begins; the point is that
			// this must never panic or deadlock.
			if err := pool.Submit(server.URL, 0); err == nil {
				accepted.Add(1)
			}
		}
	}()

	// Give the submitter a moment to start, then shut down concurrently.
	time.Sleep(5 * time.Millisecond)
	results := pool.Shutdown()
	wg.Wait()

	if results == nil {
		t.Fatal("Expected non-nil results slice")
	}
	if got, want := int64(len(results)), accepted.Load(); got != want {
		t.Errorf("Accepted %d jobs but Shutdown returned %d results", want, got)
	}
}

func TestPool_ContextCancellation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(2 * time.Second):
		case <-r.Context().Done():
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	parent, cancel := context.WithCancel(context.Background())
	pool := NewPool(parent, 2, 5*time.Second)
	pool.Start()

	if err := pool.Submit(server.URL, 0); err != nil {
		t.Fatalf("Submit failed: %v", err)
	}
	if err := pool.Submit(server.URL, 0); err != nil {
		t.Fatalf("Submit failed: %v", err)
	}

	cancel()

	start := time.Now()
	results := pool.Shutdown()
	elapsed := time.Since(start)

	if elapsed > time.Second {
		t.Errorf("Shutdown after cancellation took too long: %s", elapsed)
	}
	if len(results) != 2 {
		t.Errorf("Expected 2 results (one per accepted job), got %d", len(results))
	}
	for i, r := range results {
		if r == nil {
			t.Fatalf("Result %d is nil", i)
		}
		if r.Status != probe.StatusUnreachable {
			t.Errorf("Result %d: expected UNREACHABLE after cancellation, got %s", i, r.Status)
		}
	}
}

func TestPool_GoroutineLifecycle(t *testing.T) {
	server := okServer(t)

	// Warm up and record a baseline while the server is still alive.
	runtime.GC()
	before := runtime.NumGoroutine()

	pool := NewPool(context.Background(), 4, 5*time.Second)
	pool.Start()
	pool.Start() // second call must be a no-op
	for i := 0; i < 20; i++ {
		if err := pool.Submit(server.URL, 0); err != nil {
			t.Fatalf("Submit failed: %v", err)
		}
	}
	pool.Shutdown()
	server.Close()

	deadline := time.Now().Add(2 * time.Second)
	for {
		runtime.GC()
		after := runtime.NumGoroutine()
		if after <= before+2 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("possible goroutine leak: before=%d after=%d", before, after)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestPool_DoubleStart(t *testing.T) {
	server := okServer(t)
	defer server.Close()

	const numJobs = 20

	pool := NewPool(context.Background(), 4, 5*time.Second)
	pool.Start()
	pool.Start() // must not create a second collector or extra workers

	for i := 0; i < numJobs; i++ {
		if err := pool.Submit(server.URL, 0); err != nil {
			t.Fatalf("Submit failed: %v", err)
		}
	}

	results := pool.Shutdown()

	if len(results) != numJobs {
		t.Fatalf("Expected %d results after double Start, got %d", numJobs, len(results))
	}
	for i, r := range results {
		if r == nil {
			t.Fatalf("Result %d is nil", i)
		}
		if r.Status != probe.StatusUp {
			t.Errorf("Result %d: expected UP, got %s", i, r.Status)
		}
	}
}

func TestPool_ShutdownBeforeStart(t *testing.T) {
	pool := NewPool(context.Background(), 2, 5*time.Second)

	results := pool.Shutdown()
	if len(results) != 0 {
		t.Errorf("Expected 0 results from never-started pool, got %d", len(results))
	}

	// Start after Shutdown must be a no-op and must not panic or leak.
	pool.Start()

	if err := pool.Submit("https://example.com", 0); !errors.Is(err, ErrPoolClosed) {
		t.Errorf("Expected ErrPoolClosed submitting to a shutdown pool, got %v", err)
	}

	if again := pool.Shutdown(); len(again) != 0 {
		t.Errorf("Expected 0 results on repeated shutdown, got %d", len(again))
	}
}

func TestPool_SubmitBeforeStart(t *testing.T) {
	pool := NewPool(context.Background(), 2, 5*time.Second)

	// Run Submit in a goroutine so a regression that blocks forever fails the
	// test quickly instead of hanging the whole suite.
	errCh := make(chan error, 1)
	go func() { errCh <- pool.Submit("https://example.com", 0) }()

	select {
	case err := <-errCh:
		if !errors.Is(err, ErrPoolNotStarted) {
			t.Fatalf("Expected ErrPoolNotStarted before Start, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Submit before Start blocked instead of returning ErrPoolNotStarted")
	}

	// Start must make the pool usable afterwards.
	server := okServer(t)
	defer server.Close()
	pool.Start()

	if err := pool.Submit(server.URL, 0); err != nil {
		t.Fatalf("Submit after Start failed: %v", err)
	}

	results := pool.Shutdown()
	if len(results) != 1 {
		t.Fatalf("Expected 1 result, got %d", len(results))
	}
	if results[0] == nil || results[0].Status != probe.StatusUp {
		t.Errorf("Expected an UP result, got %+v", results[0])
	}
}

func TestPool_SubmitBeforeStartCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	pool := NewPool(ctx, 1, 5*time.Second)
	// Lifecycle errors take precedence: a pool that was never started reports
	// ErrPoolNotStarted even if its context is already cancelled.
	errCh := make(chan error, 1)
	go func() { errCh <- pool.Submit("https://example.com", 0) }()

	select {
	case err := <-errCh:
		if !errors.Is(err, ErrPoolNotStarted) {
			t.Fatalf("Expected ErrPoolNotStarted, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Submit with a cancelled context blocked instead of returning ErrPoolNotStarted")
	}

	pool.Shutdown()
}

func TestPool_ShutdownDrainsAcceptedJobs(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(20 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	urls := make([]string, 50)
	for i := range urls {
		urls[i] = server.URL + "/" + time.Duration(i).String()
	}

	pool := NewPool(context.Background(), 5, 5*time.Second)
	pool.Start()

	for i, u := range urls {
		if err := pool.Submit(u, 0); err != nil {
			t.Fatalf("Submit %d failed: %v", i, err)
		}
	}

	results := pool.Shutdown()

	if len(results) != len(urls) {
		t.Fatalf("Expected all %d accepted jobs to be drained, got %d results", len(urls), len(results))
	}

	seen := make(map[string]int, len(urls))
	for i, r := range results {
		if r == nil {
			t.Fatalf("Result %d is nil", i)
		}
		if r.Status != probe.StatusUp {
			t.Errorf("Result %d: expected UP, got %s", i, r.Status)
		}
		seen[r.URL]++
	}
	// Every accepted job must produce exactly one result: no losses, no
	// duplicates.
	for _, u := range urls {
		if seen[u] != 1 {
			t.Errorf("URL %q produced %d results, want exactly 1", u, seen[u])
		}
	}
}

func TestPool_CancellationYieldsOneResultPerAcceptedJob(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(2 * time.Second):
		case <-r.Context().Done():
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	const numJobs = 5
	urls := make([]string, numJobs)
	for i := range urls {
		urls[i] = server.URL + "/" + time.Duration(i).String()
	}

	parent, cancel := context.WithCancel(context.Background())
	pool := NewPool(parent, numJobs, 5*time.Second)
	pool.Start()

	for _, u := range urls {
		if err := pool.Submit(u, 0); err != nil {
			t.Fatalf("Submit failed: %v", err)
		}
	}

	cancel()
	results := pool.Shutdown()

	if len(results) != numJobs {
		t.Fatalf("Accepted %d jobs but got %d results after cancellation", numJobs, len(results))
	}
	for i, r := range results {
		if r == nil {
			t.Fatalf("Result %d is nil", i)
		}
		if r.URL != urls[i] {
			t.Errorf("Result %d out of order: got %q, want %q", i, r.URL, urls[i])
		}
		if r.Status != probe.StatusUnreachable {
			t.Errorf("Result %d: expected UNREACHABLE, got %s", i, r.Status)
		}
	}
}

func TestPool_CancelThenShutdownTerminatesCollector(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(2 * time.Second):
		case <-r.Context().Done():
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	runtime.GC()
	before := runtime.NumGoroutine()

	parent, cancel := context.WithCancel(context.Background())
	pool := NewPool(parent, 2, 5*time.Second)
	pool.Start()

	if err := pool.Submit(server.URL, 0); err != nil {
		t.Fatalf("Submit failed: %v", err)
	}
	if err := pool.Submit(server.URL, 0); err != nil {
		t.Fatalf("Submit failed: %v", err)
	}

	// Cancel first: workers should stop, and a subsequent Shutdown must still
	// close the results channel and terminate the collector.
	cancel()

	resultCh := make(chan []*probe.Result, 1)
	go func() {
		resultCh <- pool.Shutdown()
	}()

	var results []*probe.Result
	select {
	case results = <-resultCh:
	case <-time.After(2 * time.Second):
		t.Fatal("Shutdown blocked after Cancel")
	}

	if len(results) != 2 {
		t.Errorf("Expected 2 results for 2 accepted jobs, got %d", len(results))
	}

	// Repeated shutdown must be immediate and consistent.
	if again := pool.Shutdown(); len(again) != len(results) {
		t.Errorf("Repeated Shutdown returned %d results, want %d", len(again), len(results))
	}

	// Close the test server before checking goroutine counts. Its listener and
	// connection handlers are test infrastructure, not pool goroutines.
	server.Close()

	deadline := time.Now().Add(2 * time.Second)
	for {
		runtime.GC()
		if runtime.NumGoroutine() <= before+2 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("collector/workers leaked after Cancel+Shutdown: before=%d after=%d", before, runtime.NumGoroutine())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestPool_ZeroWorkers(t *testing.T) {
	server := okServer(t)
	defer server.Close()

	// A non-positive worker count is clamped to one instead of deadlocking
	// or panicking in WaitGroup.Add.
	pool := NewPool(context.Background(), 0, 5*time.Second)
	pool.Start()

	if err := pool.Submit(server.URL, 0); err != nil {
		t.Fatalf("Submit failed: %v", err)
	}

	results := pool.Shutdown()
	if len(results) != 1 {
		t.Fatalf("Expected 1 result, got %d", len(results))
	}
	if results[0] == nil || results[0].Status != probe.StatusUp {
		t.Errorf("Expected a single UP result, got %+v", results[0])
	}
}

func TestPool_ConcurrentShutdown(t *testing.T) {
	server := okServer(t)
	defer server.Close()

	const numJobs = 10
	pool := NewPool(context.Background(), 4, 5*time.Second)
	pool.Start()

	for i := 0; i < numJobs; i++ {
		if err := pool.Submit(server.URL, 0); err != nil {
			t.Fatalf("Submit failed: %v", err)
		}
	}

	const callers = 8
	lengths := make(chan int, callers)

	var wg sync.WaitGroup
	wg.Add(callers)
	for i := 0; i < callers; i++ {
		go func() {
			defer wg.Done()
			lengths <- len(pool.Shutdown())
		}()
	}
	wg.Wait()
	close(lengths)

	for got := range lengths {
		if got != numJobs {
			t.Errorf("Concurrent shutdown returned %d results, want %d", got, numJobs)
		}
	}
}
