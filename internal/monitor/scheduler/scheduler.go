// Package scheduler owns the single monitoring loop.
//
// One loop drives every monitor through a priority queue. There is no
// per-monitor goroutine or ticker. The next check of a monitor is scheduled
// from its completion time (fixed delay), so a slow check can never overlap
// with the next one.
package scheduler

import (
	"container/heap"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/config"
	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/exec"
	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/executor"
)

// queueRetryDelay is how long the scheduler waits before retrying a job that
// was rejected because the executor queue was full. The scheduler never blocks
// on a full queue.
const queueRetryDelay = 100 * time.Millisecond

// Clock abstracts time so tests can drive the loop deterministically.
type Clock interface {
	Now() time.Time
	NewTimer(time.Duration) Timer
}

// Timer is a single-shot timer.
type Timer interface {
	C() <-chan time.Time
	Stop() bool
}

// Runner accepts check jobs and streams their results.
type Runner interface {
	Submit(exec.Job) error
	Results() <-chan exec.Result
	Stop()
}

// Scheduler schedules checks for a fixed set of monitors.
type Scheduler struct {
	clock    Clock
	monitors []config.Monitor
}

// New creates a scheduler. A nil clock uses the system clock.
func New(monitors []config.Monitor, clock Clock) *Scheduler {
	if clock == nil {
		clock = systemClock{}
	}
	return &Scheduler{clock: clock, monitors: monitors}
}

// Run schedules checks until ctx is canceled or the handler fails.
//
// Outcomes are handed to handle synchronously before the monitor is scheduled
// again, so persistence failures fail fast. On shutdown no new checks are
// submitted, queued checks are dropped by the executor, in-flight checks are
// drained, and their non-canceled results are still passed to handle.
func (s *Scheduler) Run(ctx context.Context, runner Runner, handle func(exec.Result) error) error {
	if runner == nil {
		return errors.New("scheduler: runner is required")
	}
	if handle == nil {
		return errors.New("scheduler: outcome handler is required")
	}

	queue := make(entries, 0, len(s.monitors))
	byID := make(map[string]*entry, len(s.monitors))
	start := s.clock.Now()
	for i := range s.monitors {
		monitor := s.monitors[i]
		if !monitor.Enabled {
			continue
		}
		e := &entry{monitor: monitor, index: i, due: start}
		queue = append(queue, e)
		byID[monitor.ID] = e
	}
	heap.Init(&queue)

	var runErr error

submitLoop:
	for {
		if err := ctx.Err(); err != nil {
			break
		}

		now := s.clock.Now()
		if queue.Len() > 0 && !queue[0].due.After(now) {
			next := heap.Pop(&queue).(*entry)
			job := exec.Job{
				MonitorID: next.monitor.ID,
				URL:       next.monitor.URL,
				Timeout:   next.monitor.Timeout,
				Retries:   next.monitor.Retries,
				DueAt:     next.due,
				Request:   next.monitor.Request,
				Checks:    next.monitor.Checks,
			}
			switch err := runner.Submit(job); {
			case err == nil:
				next.inflight = true
			case errors.Is(err, executor.ErrQueueFull):
				next.due = now.Add(queueRetryDelay)
				next.inflight = false
				heap.Push(&queue, next)
			case errors.Is(err, executor.ErrShutdown):
				break submitLoop
			default:
				runErr = fmt.Errorf("scheduler: submit %s: %w", next.monitor.ID, err)
				break submitLoop
			}
			continue
		}

		var timer Timer
		var timerC <-chan time.Time
		if queue.Len() > 0 {
			wait := queue[0].due.Sub(now)
			if wait <= 0 {
				wait = time.Nanosecond
			}
			timer = s.clock.NewTimer(wait)
			timerC = timer.C()
		}

		select {
		case <-ctx.Done():
			stopTimer(timer)
			break submitLoop
		case <-timerC:
			stopTimer(timer)
		case result, ok := <-runner.Results():
			stopTimer(timer)
			if !ok {
				return errors.New("scheduler: result stream closed unexpectedly")
			}
			if runErr = s.consume(&queue, byID, result, handle); runErr != nil {
				break submitLoop
			}
		}
	}

	return s.shutdown(runner, handle, runErr)
}

// consume applies one result and schedules the monitor again from the moment
// the check completed.
func (s *Scheduler) consume(queue *entries, byID map[string]*entry, result exec.Result, handle func(exec.Result) error) error {
	e, ok := byID[result.MonitorID]
	if !ok {
		return fmt.Errorf("scheduler: result for unknown monitor %q", result.MonitorID)
	}
	if !e.inflight {
		return fmt.Errorf("scheduler: unexpected result for idle monitor %q", result.MonitorID)
	}
	e.inflight = false

	if result.Canceled {
		return nil
	}
	if err := handle(result); err != nil {
		return fmt.Errorf("scheduler: handle %s: %w", result.MonitorID, err)
	}

	completed := result.CompletedAt
	if completed.IsZero() {
		completed = s.clock.Now()
	}
	e.due = completed.Add(e.monitor.Interval)
	heap.Push(queue, e)
	return nil
}

// shutdown stops submissions, drains every remaining result, and persists
// completed checks. Canceled checks are ignored. The first error wins.
func (s *Scheduler) shutdown(runner Runner, handle func(exec.Result) error, runErr error) error {
	runner.Stop()
	for result := range runner.Results() {
		if result.Canceled {
			continue
		}
		if runErr != nil {
			continue
		}
		if err := handle(result); err != nil {
			runErr = fmt.Errorf("scheduler: handle %s: %w", result.MonitorID, err)
		}
	}
	return runErr
}

func stopTimer(timer Timer) {
	if timer != nil {
		timer.Stop()
	}
}

type entry struct {
	monitor  config.Monitor
	index    int
	due      time.Time
	inflight bool
}

type entries []*entry

func (e entries) Len() int { return len(e) }

func (e entries) Less(i, j int) bool {
	if e[i].due.Equal(e[j].due) {
		// Deterministic order for monitors that share a due time.
		return e[i].index < e[j].index
	}
	return e[i].due.Before(e[j].due)
}

func (e entries) Swap(i, j int) { e[i], e[j] = e[j], e[i] }

func (e *entries) Push(x any) { *e = append(*e, x.(*entry)) }

func (e *entries) Pop() any {
	old := *e
	n := len(old)
	item := old[n-1]
	old[n-1] = nil
	*e = old[:n-1]
	return item
}

// SystemClock returns the real-time clock.
func SystemClock() Clock { return systemClock{} }

type systemClock struct{}

func (systemClock) Now() time.Time { return time.Now() }

func (systemClock) NewTimer(d time.Duration) Timer {
	return systemTimer{timer: time.NewTimer(d)}
}

type systemTimer struct {
	timer *time.Timer
}

func (t systemTimer) C() <-chan time.Time { return t.timer.C }

func (t systemTimer) Stop() bool { return t.timer.Stop() }
