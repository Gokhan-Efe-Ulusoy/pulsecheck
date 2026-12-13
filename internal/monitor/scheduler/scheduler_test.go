package scheduler

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/config"
	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/exec"
	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/executor"
	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/probe"
)

var base = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func monitor(id string, interval time.Duration) config.Monitor {
	return config.Monitor{
		ID:       id,
		Name:     id,
		URL:      "https://example.com/" + id,
		Interval: interval,
		Timeout:  5 * time.Second,
		Retries:  1,
		Enabled:  true,
	}
}

type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*fakeTimer
}

type fakeTimer struct {
	clock   *fakeClock
	at      time.Time
	ch      chan time.Time
	stopped bool
	fired   bool
}

func newFakeClock(now time.Time) *fakeClock { return &fakeClock{now: now} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) NewTimer(d time.Duration) Timer {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &fakeTimer{clock: c, at: c.now.Add(d), ch: make(chan time.Time, 1)}
	if !t.at.After(c.now) {
		t.fired = true
		t.ch <- c.now
		return t
	}
	c.timers = append(c.timers, t)
	return t
}

func (c *fakeClock) pending() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, t := range c.timers {
		if !t.stopped && !t.fired {
			n++
		}
	}
	return n
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	now := c.now
	kept := c.timers[:0]
	for _, t := range c.timers {
		if t.stopped {
			continue
		}
		if !t.at.After(now) {
			t.fired = true
			select {
			case t.ch <- now:
			default:
			}
			continue
		}
		kept = append(kept, t)
	}
	c.timers = kept
}

func (t *fakeTimer) C() <-chan time.Time { return t.ch }

func (t *fakeTimer) Stop() bool {
	c := t.clock
	c.mu.Lock()
	defer c.mu.Unlock()
	active := !t.stopped && !t.fired
	t.stopped = true
	return active
}

type fakeRunner struct {
	jobCh     chan exec.Job
	resultsCh chan exec.Result

	mu          sync.Mutex
	submitErrs  []error
	stopped     bool
	stopResults []exec.Result
}

func newFakeRunner() *fakeRunner {
	return &fakeRunner{
		jobCh:     make(chan exec.Job, 32),
		resultsCh: make(chan exec.Result, 32),
	}
}

func (r *fakeRunner) Submit(job exec.Job) error {
	r.mu.Lock()
	if len(r.submitErrs) > 0 {
		err := r.submitErrs[0]
		r.submitErrs = r.submitErrs[1:]
		r.mu.Unlock()
		return err
	}
	r.mu.Unlock()

	r.jobCh <- job
	return nil
}

func (r *fakeRunner) Results() <-chan exec.Result { return r.resultsCh }

func (r *fakeRunner) Stop() {
	r.mu.Lock()
	if r.stopped {
		r.mu.Unlock()
		return
	}
	r.stopped = true
	results := r.stopResults
	r.stopResults = nil
	r.mu.Unlock()

	for _, res := range results {
		r.resultsCh <- res
	}
	close(r.resultsCh)
}

func waitJob(t *testing.T, jobs <-chan exec.Job) exec.Job {
	t.Helper()
	select {
	case job := <-jobs:
		return job
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for a submitted job")
		return exec.Job{}
	}
}

func expectNoJob(t *testing.T, jobs <-chan exec.Job) {
	t.Helper()
	select {
	case job := <-jobs:
		t.Fatalf("unexpected job for %q", job.MonitorID)
	case <-time.After(60 * time.Millisecond):
	}
}

func waitPending(t *testing.T, clock *fakeClock, want int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if clock.pending() >= want {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("timed out waiting for %d pending timers, have %d", want, clock.pending())
}

func waitDone(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for Run to return")
		return nil
	}
}

func start(t *testing.T, s *Scheduler, runner *fakeRunner, handle func(exec.Result) error) (context.CancelFunc, <-chan error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx, runner, handle) }()
	return cancel, done
}

func noopHandle(exec.Result) error { return nil }

// TestSubmittedJobCarriesRequestAndChecks guards the scheduler-to-executor
// boundary: a monitor's request specification and assertions must reach the
// probe unchanged.
func TestSubmittedJobCarriesRequestAndChecks(t *testing.T) {
	clock := newFakeClock(base)
	m := monitor("api", time.Minute)
	m.Request = probe.RequestSpec{
		Method:      http.MethodPost,
		Headers:     []probe.RequestHeader{{Name: "X-Api-Key", Value: "secret"}},
		Body:        []byte(`{"status":"ok"}`),
		HasBody:     true,
		ContentType: "application/json",
		Auth:        probe.Auth{Kind: probe.AuthBearer, Token: "token"},
	}
	m.Checks = probe.Checks{
		JSON: []probe.JSONAssertion{{Path: "status", Op: probe.JSONExists, Exists: true}},
	}
	s := New([]config.Monitor{m}, clock)
	runner := newFakeRunner()
	cancel, done := start(t, s, runner, noopHandle)

	job := waitJob(t, runner.jobCh)
	if job.Request.Method != http.MethodPost || !job.Request.HasBody || job.Request.ContentType != "application/json" {
		t.Errorf("Request = %#v, want the configured POST body", job.Request)
	}
	if len(job.Request.Headers) != 1 || job.Request.Headers[0].Name != "X-Api-Key" {
		t.Errorf("Headers = %#v, want the configured header", job.Request.Headers)
	}
	if job.Request.Auth.Kind != probe.AuthBearer || job.Request.Auth.Token != "token" {
		t.Errorf("Auth = %#v, want the configured bearer token", job.Request.Auth)
	}
	if len(job.Checks.JSON) != 1 || job.Checks.JSON[0].Path != "status" {
		t.Errorf("Checks.JSON = %#v, want the configured assertion", job.Checks.JSON)
	}

	cancel()
	if err := waitDone(t, done); err != nil {
		t.Fatalf("Run: %v", err)
	}
}

func TestInitialChecksAreImmediateAndOrdered(t *testing.T) {
	clock := newFakeClock(base)
	runner := newFakeRunner()
	s := New([]config.Monitor{
		monitor("a", 30*time.Second),
		monitor("b", 45*time.Second),
		monitor("c", 60*time.Second),
	}, clock)
	cancel, done := start(t, s, runner, noopHandle)
	defer cancel()

	for _, want := range []string{"a", "b", "c"} {
		job := waitJob(t, runner.jobCh)
		if job.MonitorID != want {
			t.Fatalf("job = %q, want %q", job.MonitorID, want)
		}
		if !job.DueAt.Equal(base) {
			t.Errorf("%s due = %v, want %v", want, job.DueAt, base)
		}
		if job.URL != "https://example.com/"+want {
			t.Errorf("%s url = %q", want, job.URL)
		}
		if job.Timeout != 5*time.Second || job.Retries != 1 {
			t.Errorf("%s timeout/retries = %v/%d", want, job.Timeout, job.Retries)
		}
	}

	cancel()
	if err := waitDone(t, done); err != nil {
		t.Fatalf("Run: %v", err)
	}
}

func TestFixedDelayFromCompletion(t *testing.T) {
	clock := newFakeClock(base)
	runner := newFakeRunner()
	s := New([]config.Monitor{monitor("a", 30*time.Second)}, clock)
	handled := make(chan exec.Result, 4)
	cancel, done := start(t, s, runner, func(res exec.Result) error {
		handled <- res
		return nil
	})
	defer cancel()

	waitJob(t, runner.jobCh)

	runner.resultsCh <- exec.Result{
		MonitorID:   "a",
		Status:      exec.StatusUp,
		CompletedAt: base.Add(2 * time.Second),
	}
	select {
	case <-handled:
	case <-time.After(2 * time.Second):
		t.Fatal("outcome was not handled")
	}
	waitPending(t, clock, 1)

	// Completion was at base+2s, so the next check is due at base+32s, not
	// base+30s as a fixed-rate schedule would have it.
	clock.Advance(31 * time.Second)
	waitPending(t, clock, 1)
	expectNoJob(t, runner.jobCh)

	clock.Advance(time.Second)
	next := waitJob(t, runner.jobCh)
	if want := base.Add(32 * time.Second); !next.DueAt.Equal(want) {
		t.Errorf("next due = %v, want %v", next.DueAt, want)
	}

	cancel()
	if err := waitDone(t, done); err != nil {
		t.Fatalf("Run: %v", err)
	}
}

func TestInFlightMonitorIsNotResubmitted(t *testing.T) {
	clock := newFakeClock(base)
	runner := newFakeRunner()
	s := New([]config.Monitor{monitor("a", time.Second)}, clock)
	cancel, done := start(t, s, runner, noopHandle)
	defer cancel()

	waitJob(t, runner.jobCh)
	clock.Advance(time.Hour)
	expectNoJob(t, runner.jobCh)

	cancel()
	if err := waitDone(t, done); err != nil {
		t.Fatalf("Run: %v", err)
	}
}

func TestQueueFullRetriesAfterDelay(t *testing.T) {
	clock := newFakeClock(base)
	runner := newFakeRunner()
	runner.submitErrs = []error{executor.ErrQueueFull}
	s := New([]config.Monitor{monitor("a", 30*time.Second)}, clock)
	cancel, done := start(t, s, runner, noopHandle)
	defer cancel()

	waitPending(t, clock, 1)
	expectNoJob(t, runner.jobCh)

	clock.Advance(queueRetryDelay)
	job := waitJob(t, runner.jobCh)
	if want := base.Add(queueRetryDelay); !job.DueAt.Equal(want) {
		t.Errorf("retry due = %v, want %v", job.DueAt, want)
	}

	cancel()
	if err := waitDone(t, done); err != nil {
		t.Fatalf("Run: %v", err)
	}
}

func TestShutdownDrainsCompletedResultsAndSkipsCanceled(t *testing.T) {
	clock := newFakeClock(base)
	runner := newFakeRunner()
	monitors := []config.Monitor{monitor("a", 30*time.Second)}
	s := New(monitors, clock)

	var mu sync.Mutex
	var handled []exec.Result
	cancel, done := start(t, s, runner, func(res exec.Result) error {
		mu.Lock()
		handled = append(handled, res)
		mu.Unlock()
		return nil
	})

	waitJob(t, runner.jobCh)
	runner.mu.Lock()
	runner.stopResults = []exec.Result{
		{MonitorID: "a", Status: exec.StatusUp, CompletedAt: base},
		{MonitorID: "a", Status: exec.StatusUnreachable, CompletedAt: base, Canceled: true},
	}
	runner.mu.Unlock()

	cancel()
	if err := waitDone(t, done); err != nil {
		t.Fatalf("Run: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(handled) != 1 {
		t.Fatalf("handled = %d results, want 1 completed and 0 canceled", len(handled))
	}
	if handled[0].Canceled {
		t.Error("canceled result was handled")
	}
}

func TestHandlerErrorFailsFast(t *testing.T) {
	clock := newFakeClock(base)
	runner := newFakeRunner()
	s := New([]config.Monitor{monitor("a", 30*time.Second)}, clock)
	cancel, done := start(t, s, runner, func(exec.Result) error {
		return errors.New("boom")
	})
	defer cancel()

	waitJob(t, runner.jobCh)
	runner.resultsCh <- exec.Result{MonitorID: "a", Status: exec.StatusUp, CompletedAt: base}

	err := waitDone(t, done)
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("Run error = %v, want boom", err)
	}
}

func TestUnknownMonitorResultIsRejected(t *testing.T) {
	clock := newFakeClock(base)
	runner := newFakeRunner()
	s := New([]config.Monitor{monitor("a", 30*time.Second)}, clock)
	cancel, done := start(t, s, runner, noopHandle)
	defer cancel()

	waitJob(t, runner.jobCh)
	runner.resultsCh <- exec.Result{MonitorID: "ghost", Status: exec.StatusUp, CompletedAt: base}

	err := waitDone(t, done)
	if err == nil || !strings.Contains(err.Error(), "unknown monitor") {
		t.Fatalf("Run error = %v, want unknown monitor", err)
	}
}

func TestClosedResultStreamIsAnError(t *testing.T) {
	clock := newFakeClock(base)
	runner := newFakeRunner()
	s := New([]config.Monitor{monitor("a", 30*time.Second)}, clock)
	cancel, done := start(t, s, runner, noopHandle)
	defer cancel()

	close(runner.resultsCh)

	err := waitDone(t, done)
	if err == nil || !strings.Contains(err.Error(), "closed unexpectedly") {
		t.Fatalf("Run error = %v, want closed-stream error", err)
	}
}

func TestDisabledMonitorsAreSkipped(t *testing.T) {
	clock := newFakeClock(base)
	runner := newFakeRunner()
	m := monitor("a", time.Second)
	m.Enabled = false
	s := New([]config.Monitor{m}, clock)
	cancel, done := start(t, s, runner, noopHandle)

	expectNoJob(t, runner.jobCh)
	cancel()
	if err := waitDone(t, done); err != nil {
		t.Fatalf("Run: %v", err)
	}
}

func TestNilRunnerOrHandlerIsRejected(t *testing.T) {
	s := New(nil, newFakeClock(base))
	if err := s.Run(context.Background(), nil, noopHandle); err == nil {
		t.Error("nil runner accepted")
	}
	if err := s.Run(context.Background(), newFakeRunner(), nil); err == nil {
		t.Error("nil handler accepted")
	}
}

func TestErrorMessagesIncludeMonitor(t *testing.T) {
	clock := newFakeClock(base)
	runner := newFakeRunner()
	runner.submitErrs = []error{fmt.Errorf("refused")}
	s := New([]config.Monitor{monitor("api", 30*time.Second)}, clock)
	cancel, done := start(t, s, runner, noopHandle)
	defer cancel()

	err := waitDone(t, done)
	if err == nil || !strings.Contains(err.Error(), "api") {
		t.Fatalf("Run error = %v, want monitor ID in message", err)
	}
}
