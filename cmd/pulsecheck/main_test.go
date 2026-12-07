package main

import (
	"os"
	"syscall"
	"testing"
	"time"
)

// startWatcher runs watchSignals in the background and returns the channels the
// test uses to observe its behavior and to wait for it to finish. cancel and
// exit are injected so no real signal is sent and the test process is never
// terminated.
func startWatcher(t *testing.T) (sigCh chan os.Signal, cancelled <-chan struct{}, exitCodes <-chan int, done chan struct{}, finished <-chan struct{}) {
	t.Helper()

	sigCh = make(chan os.Signal, 2)
	cancelCh := make(chan struct{})
	exitCh := make(chan int, 1)
	doneCh := make(chan struct{})
	finishedCh := make(chan struct{})

	go func() {
		watchSignals(sigCh,
			func() { close(cancelCh) },
			func(code int) { exitCh <- code },
			doneCh,
		)
		close(finishedCh)
	}()

	return sigCh, cancelCh, exitCh, doneCh, finishedCh
}

func waitClosed(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func TestWatchSignals_FirstSignalCancelsWithoutExit(t *testing.T) {
	sigCh, cancelled, exitCodes, done, finished := startWatcher(t)

	sigCh <- syscall.SIGINT
	waitClosed(t, cancelled, "cancel after the first signal")

	select {
	case code := <-exitCodes:
		t.Fatalf("unexpected exit(%d) after a single signal", code)
	default:
	}

	// Closing done lets the watcher return after the graceful cancellation.
	close(done)
	waitClosed(t, finished, "watchSignals to return after done")

	select {
	case code := <-exitCodes:
		t.Fatalf("unexpected exit(%d) after done", code)
	default:
	}
}

func TestWatchSignals_SecondSignalForceExits(t *testing.T) {
	sigCh, cancelled, exitCodes, done, finished := startWatcher(t)
	defer close(done)

	sigCh <- syscall.SIGINT
	waitClosed(t, cancelled, "cancel after the first signal")

	sigCh <- syscall.SIGTERM
	select {
	case code := <-exitCodes:
		if code != 130 {
			t.Fatalf("force exit code = %d, want 130", code)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for the forced exit after the second signal")
	}

	waitClosed(t, finished, "watchSignals to return after exit")
}

func TestWatchSignals_DoneBeforeSignalSkipsCancelAndExit(t *testing.T) {
	_, cancelled, exitCodes, done, finished := startWatcher(t)

	close(done)
	waitClosed(t, finished, "watchSignals to return without signals")

	select {
	case <-cancelled:
		t.Fatal("cancel must not be called when done closes first")
	default:
	}
	select {
	case code := <-exitCodes:
		t.Fatalf("unexpected exit(%d) when done closes first", code)
	default:
	}
}

func TestWatchSignals_DoneAfterFirstSignalSkipsExit(t *testing.T) {
	sigCh, cancelled, exitCodes, done, finished := startWatcher(t)

	sigCh <- syscall.SIGINT
	waitClosed(t, cancelled, "cancel after the first signal")

	// Graceful shutdown finished before a second Ctrl+C: closing done must
	// stop the watcher instead of leaving it waiting for another signal.
	close(done)
	waitClosed(t, finished, "watchSignals to return after done")

	select {
	case code := <-exitCodes:
		t.Fatalf("unexpected exit(%d) after graceful completion", code)
	default:
	}
}

func TestWatchSignals_IgnoresExtraSignalsAfterExit(t *testing.T) {
	sigCh, cancelled, exitCodes, done, finished := startWatcher(t)
	defer close(done)

	sigCh <- syscall.SIGINT
	waitClosed(t, cancelled, "cancel after the first signal")
	sigCh <- syscall.SIGINT

	select {
	case <-exitCodes:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for the forced exit")
	}

	// A third signal must not reach the watcher: it has already returned.
	sigCh <- syscall.SIGINT
	waitClosed(t, finished, "watchSignals to return after exit")
}
