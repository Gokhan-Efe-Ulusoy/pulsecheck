package runner

import (
	"context"
	"errors"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/probe"
)

// ErrPoolClosed is returned by Submit after Shutdown has been called.
var ErrPoolClosed = errors.New("runner: pool is closed")

// ErrPoolNotStarted is returned by Submit when Start has not been called yet.
// It makes the Start-before-Submit contract explicit instead of blocking.
var ErrPoolNotStarted = errors.New("runner: pool is not started")

// Pool is a bounded worker pool that probes URLs concurrently.
//
// Lifecycle contract:
//   - Start is idempotent: only the first call has any effect. Calling Start
//     after Shutdown is a no-op and never starts goroutines.
//   - Start must be called before Submit. Submit before Start returns
//     ErrPoolNotStarted instead of blocking.
//   - Submit may be called concurrently with other Submit calls. It blocks
//     until a worker accepts the job, the pool starts shutting down, or the
//     context is cancelled.
//   - Every job accepted by Submit (Submit returned nil) produces exactly one
//     result. If the context is cancelled while the job is in flight, that
//     result is reported as UNREACHABLE. Results are returned by Shutdown in
//     submission order.
//   - Shutdown may be called before Start, after Start, repeatedly and
//     concurrently. It is idempotent: every call returns the same result set.
//   - Shutdown drains all accepted jobs and closes the results channel, which
//     always lets the collector goroutine exit. Cancelling the context (Cancel
//     or a cancelled parent) aborts in-flight probes and stops workers, but
//     does not discard jobs that were already accepted.
type Pool struct {
	workers int
	probe   *probe.Probe

	jobs    chan Job
	results chan indexedResult

	ctx     context.Context
	cancel  context.CancelFunc
	closing chan struct{}

	nextIndex atomic.Int64

	// mu serializes Start and the beginning of Shutdown. This prevents a
	// second Start from creating duplicate goroutines and ensures
	// WaitGroup.Add is never called concurrently with Wait.
	mu            sync.Mutex
	started       bool
	shutdownBegun bool

	workerWG    sync.WaitGroup
	collectorWG sync.WaitGroup

	// collected is written only by the collector goroutine and read by
	// Shutdown after collectorWG.Wait(), which establishes happens-before.
	collected []indexedResult

	shutdownOnce sync.Once
	finalResults []*probe.Result
}

// NewPool creates a pool bound to parent. Cancelling parent (for example via a
// signal handler on Ctrl+C) cancels every in-flight probe and stops the
// workers. If parent is nil, context.Background is used.
func NewPool(parent context.Context, workers int, timeout time.Duration) *Pool {
	if parent == nil {
		parent = context.Background()
	}
	if workers < 1 {
		// A non-positive worker count would make the pool unusable (Submit
		// would block forever) and would panic WaitGroup.Add. Clamp it.
		workers = 1
	}

	ctx, cancel := context.WithCancel(parent)

	return &Pool{
		workers: workers,
		probe:   probe.NewProbe(timeout),
		jobs:    make(chan Job),
		results: make(chan indexedResult),
		ctx:     ctx,
		cancel:  cancel,
		closing: make(chan struct{}),
	}
}

// Start launches the result collector and the worker goroutines. Extra calls
// are no-ops, including calls that race with or follow Shutdown.
func (p *Pool) Start() {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.started || p.shutdownBegun {
		return
	}
	p.started = true

	p.collectorWG.Add(1)
	go func() {
		defer p.collectorWG.Done()
		for r := range p.results {
			p.collected = append(p.collected, r)
		}
	}()

	p.workerWG.Add(p.workers)
	for i := 0; i < p.workers; i++ {
		go p.runWorker()
	}
}

// Submit enqueues a URL for probing. It returns ErrPoolNotStarted if Start has
// not been called, ErrPoolClosed if the pool is shutting down, or the context
// error if the context was cancelled.
func (p *Pool) Submit(url string, retries int) error {
	// Serialize the lifecycle check with Start/Shutdown so "not started" is
	// reported reliably instead of blocking forever on the job channel.
	p.mu.Lock()
	started := p.started
	shutdownBegun := p.shutdownBegun
	p.mu.Unlock()

	if shutdownBegun {
		return ErrPoolClosed
	}
	if !started {
		return ErrPoolNotStarted
	}

	// A closed pool is reported deterministically as ErrPoolClosed, even
	// though Shutdown also cancels the derived context. Checking closing
	// first avoids the ambiguity of a select that could otherwise pick
	// either ready channel at random.
	select {
	case <-p.closing:
		return ErrPoolClosed
	default:
	}

	select {
	case <-p.ctx.Done():
		return p.ctx.Err()
	default:
	}

	index := int(p.nextIndex.Add(1)) - 1

	select {
	case <-p.closing:
		return ErrPoolClosed
	case <-p.ctx.Done():
		return p.ctx.Err()
	case p.jobs <- Job{URL: url, Retries: retries, Index: index}:
		return nil
	}
}

// Shutdown gracefully stops the pool: no new jobs are accepted, in-flight jobs
// are allowed to finish, and all collected results are returned in submission
// order. Shutdown is idempotent and safe to call concurrently, with or without
// a prior Start.
func (p *Pool) Shutdown() []*probe.Result {
	p.shutdownOnce.Do(func() {
		p.mu.Lock()
		p.shutdownBegun = true
		close(p.closing)
		started := p.started
		p.mu.Unlock()

		if started {
			p.workerWG.Wait()
			// All workers have returned, so no further sends can occur on
			// results.
			close(p.results)
			p.collectorWG.Wait()
		}
		// All checks have completed; release keep-alive connections retained
		// by the shared HTTP transport instead of waiting for its idle timeout.
		p.probe.CloseIdleConnections()

		sort.SliceStable(p.collected, func(i, j int) bool {
			return p.collected[i].index < p.collected[j].index
		})

		results := make([]*probe.Result, len(p.collected))
		for i, r := range p.collected {
			results[i] = r.result
		}
		p.finalResults = results

		// Release the derived context so it does not stay registered with
		// the parent after the pool has fully stopped.
		p.cancel()
	})

	return p.finalResults
}

// Cancel hard-cancels the pool context. In-flight probes abort and workers
// stop. Jobs already accepted still produce a result; call Shutdown to collect
// them.
func (p *Pool) Cancel() {
	p.cancel()
}

// Context returns the pool's context, which is cancelled when the parent
// context is cancelled or when Cancel or Shutdown is called.
func (p *Pool) Context() context.Context {
	return p.ctx
}
