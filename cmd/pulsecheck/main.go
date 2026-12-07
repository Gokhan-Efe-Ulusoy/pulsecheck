package main

import (
	"context"
	"errors"
	"os"
	"os/signal"
	"syscall"

	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/app"
	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/config"
)

func main() {
	cfg := config.ParseFlags()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// A buffered channel lets both the graceful (first) and force (second)
	// signals through even if the handler goroutine is briefly busy.
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigCh)

	done := make(chan struct{})
	defer close(done)
	go watchSignals(sigCh, cancel, os.Exit, done)

	if err := app.Run(ctx, cfg); err != nil {
		if errors.Is(err, context.Canceled) {
			// Normal Ctrl+C after a graceful report: exit quietly.
			os.Exit(130)
		}
		os.Stderr.WriteString(err.Error() + "\n")
		os.Exit(1)
	}
}

// watchSignals translates process signals into lifecycle actions:
//
//   - the first signal calls cancel so the run stops gracefully;
//   - a second signal calls exit(130) to force termination;
//   - closing done stops the watcher (normal shutdown).
//
// cancel and exit are injected so the behavior can be tested without sending
// real signals or terminating the test process.
func watchSignals(sigCh <-chan os.Signal, cancel func(), exit func(int), done <-chan struct{}) {
	select {
	case <-sigCh:
		cancel()
	case <-done:
		return
	}

	select {
	case <-sigCh:
		exit(130)
	case <-done:
	}
}
