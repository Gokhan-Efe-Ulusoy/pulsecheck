package runner

import (
	"context"
	"sync"
	"time"

	"github.com/gokhan/pulsecheck/internal/probe"
)

type Pool struct {
	workers int
	probe   *probe.Probe
	jobs    chan Job
	results chan *probe.Result
	wg      sync.WaitGroup
	ctx     context.Context
	cancel  context.CancelFunc

	// collected holds results drained by the collector goroutine.
	// It is written only by the collector and read by Shutdown after
	// collectorWG.Wait(), which establishes the necessary happens-before.
	collected   []*probe.Result
	collectorWG sync.WaitGroup
}

func NewPool(workers int, timeout time.Duration, retries int) *Pool {
	ctx, cancel := context.WithCancel(context.Background())
	p := probe.NewProbe(timeout)

	return &Pool{
		workers: workers,
		probe:   p,
		jobs:    make(chan Job),
		results: make(chan *probe.Result),
		ctx:     ctx,
		cancel:  cancel,
	}
}

func (p *Pool) Start() {
	// The collector continuously drains the results channel so that workers
	// are never blocked on an unbuffered send while the caller is still
	// submitting jobs. This decouples job submission from result collection.
	p.collectorWG.Add(1)
	go func() {
		defer p.collectorWG.Done()
		for r := range p.results {
			p.collected = append(p.collected, r)
		}
	}()

	p.wg.Add(p.workers)
	for i := 1; i <= p.workers; i++ {
		worker := NewWorker(i, p.probe, p.jobs, p.results, &p.wg)
		go worker.Start(p.ctx)
	}
}

func (p *Pool) Submit(url string, retries int) {
	select {
	case <-p.ctx.Done():
		return
	case p.jobs <- Job{URL: url, Retries: retries}:
	}
}

// Shutdown closes the job queue, waits for all workers to finish, closes the
// results channel, and returns every collected result. The caller must not
// call Submit after Shutdown.
func (p *Pool) Shutdown() []*probe.Result {
	close(p.jobs)
	p.wg.Wait()

	// All workers have returned, so no further sends can occur on results.
	close(p.results)
	p.collectorWG.Wait()

	return p.collected
}

func (p *Pool) Cancel() {
	p.cancel()
}

func (p *Pool) Context() context.Context {
	return p.ctx
}
