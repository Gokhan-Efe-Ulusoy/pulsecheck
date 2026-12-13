// Package exec defines the job and result values shared by the monitor
// scheduler, the bounded executor, and the probe adapter.
package exec

import (
	"context"
	"time"

	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/probe"
)

// Status is the outcome of one check.
type Status string

// Check outcomes. These strings are persisted in SQLite.
const (
	StatusUp          Status = "UP"
	StatusHTTPError   Status = "HTTP_ERROR"
	StatusUnreachable Status = "UNREACHABLE"
	StatusCheckFailed Status = "CHECK_FAILED"
)

// OK reports whether the check counts as a success for the state machine.
// Only an UP response is healthy; HTTP errors, assertion failures, and
// network errors are not.
func (s Status) OK() bool { return s == StatusUp }

// Job is one scheduled check.
type Job struct {
	MonitorID string
	URL       string
	Timeout   time.Duration
	Retries   int
	DueAt     time.Time
	// Request carries the optional HTTP method, headers, body, and
	// authentication for this monitor. The zero value is a GET request,
	// preserving the original behavior.
	Request probe.RequestSpec
	// Checks carries the optional application-level assertions for this
	// monitor. The zero value performs no additional checks.
	Checks probe.Checks
}

// Result is one completed check.
type Result struct {
	MonitorID      string
	URL            string
	Status         Status
	HTTPStatusCode int
	Latency        time.Duration
	Duration       time.Duration
	Attempts       int
	Error          string
	CheckedAt      time.Time
	CompletedAt    time.Time
	// Canceled marks a check aborted because the run context ended. Canceled
	// results must not change monitor state or open an incident.
	Canceled bool
	// Panic marks a check that panicked. It is a real failure, not a
	// cancellation, so the state machine counts it.
	Panic bool
}

// CheckFunc performs one check. Implementations must respect ctx and must not
// panic; the executor recovers panics defensively.
type CheckFunc func(ctx context.Context, job Job) Result
