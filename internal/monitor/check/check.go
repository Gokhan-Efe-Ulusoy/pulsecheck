// Package check adapts the existing batch probe to continuous monitoring.
//
// Each distinct timeout gets its own cached probe because the underlying
// http.Client carries a fixed timeout. Cancellation caused by the run context
// is reported separately from a real timeout or network failure so shutdown
// never produces a false incident.
package check

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/exec"
	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/probe"
)

// Clock supplies the timestamps recorded with each result.
type Clock interface {
	Now() time.Time
}

// Checker owns a small cache of probes keyed by timeout.
type Checker struct {
	clock Clock

	mu     sync.Mutex
	probes map[time.Duration]*probe.Probe
}

// New creates a checker. A nil clock uses the system clock.
func New(clock Clock) *Checker {
	if clock == nil {
		clock = systemClock{}
	}
	return &Checker{clock: clock, probes: make(map[time.Duration]*probe.Probe)}
}

// Check implements exec.CheckFunc.
func (c *Checker) Check(ctx context.Context, job exec.Job) exec.Result {
	p := c.probeFor(job.Timeout)

	started := c.clock.Now()
	raw := p.CheckRequest(ctx, job.URL, job.Retries, job.Request, job.Checks)
	completed := c.clock.Now()

	result := exec.Result{
		MonitorID:      job.MonitorID,
		URL:            job.URL,
		Status:         mapStatus(raw.Status),
		HTTPStatusCode: raw.StatusCode,
		Latency:        milliseconds(raw.LatencyMS),
		Duration:       milliseconds(raw.TotalDurationMS),
		Attempts:       raw.Attempts,
		Error:          raw.Error,
		CheckedAt:      started,
		CompletedAt:    completed,
	}
	result.Canceled = canceledByRun(ctx.Err(), raw)
	return result
}

// Close releases idle connections held by every cached probe. It is safe to
// call more than once.
func (c *Checker) Close() {
	c.mu.Lock()
	probes := c.probes
	c.probes = make(map[time.Duration]*probe.Probe)
	c.mu.Unlock()

	for _, p := range probes {
		p.CloseIdleConnections()
	}
}

func (c *Checker) probeFor(timeout time.Duration) *probe.Probe {
	c.mu.Lock()
	defer c.mu.Unlock()

	if p, ok := c.probes[timeout]; ok {
		return p
	}
	p := probe.NewProbe(timeout)
	c.probes[timeout] = p
	return p
}

// canceledByRun reports whether a failed check failed only because the run
// context was canceled. A completed success is never treated as canceled, and
// a real timeout or network error is never treated as cancellation.
//
// The probe returns the bare context error when it observes cancellation
// between attempts, but net/http wraps it as `Get "…": context canceled` when
// the request is already in flight. Both forms are recognized.
func canceledByRun(ctxErr error, raw *probe.Result) bool {
	if raw == nil || raw.Status == probe.StatusUp {
		return false
	}
	if !errors.Is(ctxErr, context.Canceled) {
		return false
	}
	return raw.Error == context.Canceled.Error() ||
		strings.Contains(raw.Error, context.Canceled.Error())
}

func mapStatus(status string) exec.Status {
	switch status {
	case probe.StatusUp:
		return exec.StatusUp
	case probe.StatusHTTPError:
		return exec.StatusHTTPError
	case probe.StatusCheckFailed:
		return exec.StatusCheckFailed
	default:
		return exec.StatusUnreachable
	}
}

func milliseconds(ms float64) time.Duration {
	if ms <= 0 {
		return 0
	}
	return time.Duration(ms * float64(time.Millisecond))
}

type systemClock struct{}

func (systemClock) Now() time.Time { return time.Now() }
