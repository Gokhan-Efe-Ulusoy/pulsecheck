package runner

import (
	"context"
	"sync"
	"time"

	"github.com/gokhan/pulsecheck/internal/probe"
)

type Pool struct {
	workers    int
	probe      *probe.Probe
	jobs       chan Job
	results    chan *probe.Result
	wg         sync.WaitGroup
	ctx        context.Context
	cancel     context.CancelFunc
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

func (p *Pool) Results() <-chan *probe.Result {
	return p.results
}

func (p *Pool) Shutdown() {
	close(p.jobs)
	p.wg.Wait()
	close(p.results)
}

func (p *Pool) Cancel() {
	p.cancel()
}

func (p *Pool) Context() context.Context {
	return p.ctx
}