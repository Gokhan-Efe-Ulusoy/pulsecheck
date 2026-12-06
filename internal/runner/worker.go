package runner

import (
	"context"
	"sync"

	"github.com/gokhan/pulsecheck/internal/probe"
)

type Job struct {
	URL    string
	Retries int
}

type Worker struct {
	id       int
	probe    *probe.Probe
	jobs     <-chan Job
	results  chan<- *probe.Result
	wg       *sync.WaitGroup
}

func NewWorker(id int, p *probe.Probe, jobs <-chan Job, results chan<- *probe.Result, wg *sync.WaitGroup) *Worker {
	return &Worker{
		id:      id,
		probe:   p,
		jobs:    jobs,
		results: results,
		wg:      wg,
	}
}

func (w *Worker) Start(ctx context.Context) {
	defer w.wg.Done()

	for {
		select {
		case <-ctx.Done():
			return
		case job, ok := <-w.jobs:
			if !ok {
				return
			}
			result := w.probe.Check(ctx, job.URL, job.Retries)
			select {
			case <-ctx.Done():
				return
			case w.results <- result:
			}
		}
	}
}