// Package executor runs monitor checks on a bounded worker pool.
//
// The executor owns a fixed number of workers and a bounded queue. It rejects
// a second check for a monitor that is already queued or running, recovers
// panics explicitly, and drops queued-but-not-started checks on shutdown while
// letting in-flight checks finish.
package executor

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/exec"
)

var (
	// ErrShutdown is returned by Submit after Stop has been called.
	ErrShutdown = errors.New("executor: shut down")
	// ErrQueueFull is returned when the bounded queue cannot accept the job.
	ErrQueueFull = errors.New("executor: queue full")
	// ErrOverlap is returned when a monitor already has a check queued or
	// running.
	ErrOverlap = errors.New("executor: monitor check already in flight")
)

// Executor is a bounded worker pool for monitor checks.
type Executor struct {
	ctx     context.Context
	workers int
	check   exec.CheckFunc

	jobs    chan exec.Job
	results chan exec.Result

	mu     sync.Mutex
	closed bool
	busy   map[string]struct{}

	stopping atomic.Bool
	stopOnce sync.Once
	wg       sync.WaitGroup
}

// New starts an executor and its workers. The context bounds all checks: when
// it is canceled, in-flight checks observe cancellation.
func New(ctx context.Context, workers, queueSize int, check exec.CheckFunc) (*Executor, error) {
	if ctx == nil {
		return nil, errors.New("executor: context is required")
	}
	if workers < 1 {
		return nil, errors.New("executor: workers must be at least 1")
	}
	if queueSize < 1 {
		return nil, errors.New("executor: queue size must be at least 1")
	}
	if check == nil {
		return nil, errors.New("executor: check function is required")
	}

	e := &Executor{
		ctx:     ctx,
		workers: workers,
		check:   check,
		jobs:    make(chan exec.Job, queueSize),
		results: make(chan exec.Result, workers),
		busy:    make(map[string]struct{}),
	}
	e.wg.Add(workers)
	for i := 0; i < workers; i++ {
		go e.worker()
	}
	return e, nil
}

// Submit queues one job without blocking. It returns ErrQueueFull when the
// queue is full and ErrOverlap when the monitor is already busy.
func (e *Executor) Submit(job exec.Job) error {
	if job.MonitorID == "" {
		return errors.New("executor: job monitor ID must not be empty")
	}

	e.mu.Lock()
	defer e.mu.Unlock()

	if e.closed {
		return ErrShutdown
	}
	if _, ok := e.busy[job.MonitorID]; ok {
		return ErrOverlap
	}
	select {
	case e.jobs <- job:
		e.busy[job.MonitorID] = struct{}{}
		return nil
	default:
		return ErrQueueFull
	}
}

// Results returns the stream of completed checks. The channel closes after
// Stop and after every in-flight check has produced a result.
func (e *Executor) Results() <-chan exec.Result { return e.results }

// Stop rejects new jobs, drops queued-but-not-started jobs, waits for
// in-flight checks, and then closes the result stream. It is idempotent and
// does not block.
func (e *Executor) Stop() {
	e.stopOnce.Do(func() {
		e.stopping.Store(true)
		e.mu.Lock()
		e.closed = true
		close(e.jobs)
		e.mu.Unlock()

		go func() {
			e.wg.Wait()
			close(e.results)
		}()
	})
}

func (e *Executor) worker() {
	defer e.wg.Done()
	for job := range e.jobs {
		if e.stopping.Load() {
			continue
		}
		e.run(job)
	}
}

func (e *Executor) run(job exec.Job) {
	result := e.safeCheck(job)

	e.mu.Lock()
	delete(e.busy, job.MonitorID)
	e.mu.Unlock()

	e.results <- result
}

func (e *Executor) safeCheck(job exec.Job) (result exec.Result) {
	defer func() {
		if recovered := recover(); recovered != nil {
			now := time.Now()
			result = exec.Result{
				MonitorID:   job.MonitorID,
				URL:         job.URL,
				Status:      exec.StatusUnreachable,
				Error:       fmt.Sprintf("panic: %v", recovered),
				Attempts:    1,
				CheckedAt:   now,
				CompletedAt: now,
				Panic:       true,
			}
		}
	}()

	ctx, cancel := context.WithTimeout(e.ctx, job.Timeout)
	defer cancel()
	return e.check(ctx, job)
}
