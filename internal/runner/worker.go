package runner

import (
	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/probe"
)

// Job is a single unit of work: a URL to probe together with its retry budget
// and its submission index. Index is used to restore deterministic result
// ordering after concurrent completion.
type Job struct {
	URL     string
	Retries int
	Index   int
}

// indexedResult pairs a completed probe with the submission index of its job.
type indexedResult struct {
	index  int
	result *probe.Result
}

// runWorker executes jobs until the pool is gracefully closed (closing channel)
// or hard-cancelled (context).
//
// A job that was accepted from the channel is always probed and its result is
// always delivered. The collector goroutine runs until all workers have
// returned, so this send cannot block forever. This guarantees that an
// accepted job is never silently lost, even when the context is cancelled: the
// interrupted probe is reported as UNREACHABLE.
func (p *Pool) runWorker() {
	defer p.workerWG.Done()

	for {
		select {
		case <-p.ctx.Done():
			return
		case <-p.closing:
			return
		case job := <-p.jobs:
			result := p.probe.Check(p.ctx, job.URL, job.Retries)
			p.results <- indexedResult{index: job.Index, result: result}
		}
	}
}
