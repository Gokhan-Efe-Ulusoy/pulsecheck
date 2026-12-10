package executor

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/exec"
)

type gate struct {
	started chan string
	release chan struct{}
}

func newGate() *gate {
	return &gate{started: make(chan string, 32), release: make(chan struct{})}
}

func (g *gate) check(ctx context.Context, job exec.Job) exec.Result {
	g.started <- job.MonitorID
	select {
	case <-g.release:
		return exec.Result{
			MonitorID:   job.MonitorID,
			Status:      exec.StatusUp,
			CompletedAt: time.Now(),
		}
	case <-ctx.Done():
		return exec.Result{
			MonitorID:   job.MonitorID,
			Status:      exec.StatusUnreachable,
			Canceled:    true,
			CompletedAt: time.Now(),
		}
	}
}

func waitStarted(t *testing.T, g *gate) string {
	t.Helper()
	select {
	case id := <-g.started:
		return id
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for a worker to start")
		return ""
	}
}

func collect(t *testing.T, results <-chan exec.Result, want int) []exec.Result {
	t.Helper()
	var got []exec.Result
	timeout := time.After(5 * time.Second)
	for len(got) < want {
		select {
		case res, ok := <-results:
			if !ok {
				t.Fatalf("results closed after %d, want %d", len(got), want)
			}
			got = append(got, res)
		case <-timeout:
			t.Fatalf("timed out after %d results, want %d", len(got), want)
		}
	}
	return got
}

func TestNewValidatesArguments(t *testing.T) {
	check := func(context.Context, exec.Job) exec.Result { return exec.Result{} }
	if _, err := New(nil, 1, 1, check); err == nil {
		t.Error("nil context accepted")
	}
	if _, err := New(context.Background(), 0, 1, check); err == nil {
		t.Error("zero workers accepted")
	}
	if _, err := New(context.Background(), 1, 0, check); err == nil {
		t.Error("zero queue accepted")
	}
	if _, err := New(context.Background(), 1, 1, nil); err == nil {
		t.Error("nil check accepted")
	}
}

func TestBoundedWorkers(t *testing.T) {
	g := newGate()
	var concurrent, maxConcurrent atomic.Int32
	check := func(ctx context.Context, job exec.Job) exec.Result {
		n := concurrent.Add(1)
		for {
			old := maxConcurrent.Load()
			if n <= old || maxConcurrent.CompareAndSwap(old, n) {
				break
			}
		}
		res := g.check(ctx, job)
		concurrent.Add(-1)
		return res
	}

	e, err := New(context.Background(), 2, 4, check)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Stop()

	for _, id := range []string{"a", "b", "c"} {
		if err := e.Submit(exec.Job{MonitorID: id, Timeout: time.Second}); err != nil {
			t.Fatalf("Submit(%s): %v", id, err)
		}
	}

	waitStarted(t, g)
	waitStarted(t, g)
	select {
	case id := <-g.started:
		t.Fatalf("worker %q started beyond the bound", id)
	case <-time.After(50 * time.Millisecond):
	}

	close(g.release)
	results := collect(t, e.Results(), 3)
	if len(results) != 3 {
		t.Fatalf("results = %d, want 3", len(results))
	}
	if got := maxConcurrent.Load(); got != 2 {
		t.Errorf("max concurrency = %d, want 2", got)
	}
}

func TestQueueIsBounded(t *testing.T) {
	g := newGate()
	e, err := New(context.Background(), 1, 1, g.check)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Stop()

	if err := e.Submit(exec.Job{MonitorID: "a", Timeout: time.Second}); err != nil {
		t.Fatal(err)
	}
	waitStarted(t, g)

	if err := e.Submit(exec.Job{MonitorID: "b", Timeout: time.Second}); err != nil {
		t.Fatalf("Submit(b): %v", err)
	}
	if err := e.Submit(exec.Job{MonitorID: "c", Timeout: time.Second}); !errors.Is(err, ErrQueueFull) {
		t.Fatalf("Submit(c) = %v, want ErrQueueFull", err)
	}

	close(g.release)
	if got := collect(t, e.Results(), 2); len(got) != 2 {
		t.Fatalf("results = %d, want 2", len(got))
	}
}

func TestOverlapIsRejectedAndCleared(t *testing.T) {
	g := newGate()
	e, err := New(context.Background(), 1, 2, g.check)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Stop()

	if err := e.Submit(exec.Job{MonitorID: "a", Timeout: time.Second}); err != nil {
		t.Fatal(err)
	}
	waitStarted(t, g)

	if err := e.Submit(exec.Job{MonitorID: "a", Timeout: time.Second}); !errors.Is(err, ErrOverlap) {
		t.Fatalf("second Submit(a) = %v, want ErrOverlap", err)
	}

	close(g.release)
	collect(t, e.Results(), 1)

	if err := e.Submit(exec.Job{MonitorID: "a", Timeout: time.Second}); err != nil {
		t.Fatalf("Submit after completion: %v", err)
	}
	collect(t, e.Results(), 1)
}

func TestPanicIsRecovered(t *testing.T) {
	check := func(_ context.Context, job exec.Job) exec.Result {
		if job.MonitorID == "panic" {
			panic("boom")
		}
		return exec.Result{MonitorID: job.MonitorID, Status: exec.StatusUp, CompletedAt: time.Now()}
	}
	e, err := New(context.Background(), 1, 2, check)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Stop()

	if err := e.Submit(exec.Job{MonitorID: "panic", Timeout: time.Second}); err != nil {
		t.Fatal(err)
	}
	res := collect(t, e.Results(), 1)[0]
	if !res.Panic {
		t.Fatalf("Panic = false, want true (result %+v)", res)
	}
	if res.Status != exec.StatusUnreachable {
		t.Errorf("Status = %q, want %q", res.Status, exec.StatusUnreachable)
	}

	if err := e.Submit(exec.Job{MonitorID: "ok", Timeout: time.Second}); err != nil {
		t.Fatalf("Submit after panic: %v", err)
	}
	res = collect(t, e.Results(), 1)[0]
	if res.Status != exec.StatusUp {
		t.Errorf("Status after panic = %q, want UP", res.Status)
	}
}

func TestStopDropsQueuedJobs(t *testing.T) {
	g := newGate()
	e, err := New(context.Background(), 1, 4, g.check)
	if err != nil {
		t.Fatal(err)
	}

	for _, id := range []string{"a", "b", "c"} {
		if err := e.Submit(exec.Job{MonitorID: id, Timeout: time.Second}); err != nil {
			t.Fatalf("Submit(%s): %v", id, err)
		}
	}
	waitStarted(t, g)
	e.Stop()
	close(g.release)

	var got []exec.Result
	for res := range e.Results() {
		got = append(got, res)
	}
	if len(got) != 1 {
		t.Fatalf("results = %d (%v), want only the in-flight check", len(got), got)
	}
	if got[0].MonitorID != "a" {
		t.Errorf("in-flight result = %q, want a", got[0].MonitorID)
	}

	if err := e.Submit(exec.Job{MonitorID: "d", Timeout: time.Second}); !errors.Is(err, ErrShutdown) {
		t.Fatalf("Submit after Stop = %v, want ErrShutdown", err)
	}
}

func TestStopIsIdempotentAndClosesResults(t *testing.T) {
	e, err := New(context.Background(), 1, 1, func(context.Context, exec.Job) exec.Result {
		return exec.Result{}
	})
	if err != nil {
		t.Fatal(err)
	}
	e.Stop()
	e.Stop()

	select {
	case _, ok := <-e.Results():
		if ok {
			t.Fatal("unexpected result after Stop without jobs")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("results channel did not close")
	}
}

func TestCancellationIsReported(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	g := newGate()
	e, err := New(ctx, 1, 1, g.check)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Stop()

	if err := e.Submit(exec.Job{MonitorID: "a", Timeout: time.Second}); err != nil {
		t.Fatal(err)
	}
	waitStarted(t, g)
	cancel()

	res := collect(t, e.Results(), 1)[0]
	if !res.Canceled {
		t.Fatalf("Canceled = false, want true (result %+v)", res)
	}
}
