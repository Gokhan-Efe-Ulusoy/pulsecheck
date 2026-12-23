package notify

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/config"
	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/exec"
	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/state"
	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/store"
)

func TestRunShutdownPreservesUnstartedDeliveriesAndLaterRunRecovers(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "pulsecheck.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("store.Close: %v", err)
		}
	})
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("store.Migrate: %v", err)
	}

	now := fixedNow
	monitor := config.Monitor{
		ID:       "api",
		Name:     "API Health",
		URL:      "https://example.com/health",
		Interval: 30 * time.Second,
		Timeout:  5 * time.Second,
		Retries:  1,
		Enabled:  true,
	}
	if _, err := st.SyncConfig(ctx, []config.Monitor{monitor}, now); err != nil {
		t.Fatalf("SyncConfig: %v", err)
	}
	if err := st.ApplyOutcome(ctx, store.Outcome{
		Result: exec.Result{
			MonitorID:   "api",
			URL:         monitor.URL,
			Status:      exec.StatusUnreachable,
			Duration:    2 * time.Second,
			Attempts:    3,
			Error:       "connection refused",
			CheckedAt:   now.Add(-2 * time.Second),
			CompletedAt: now,
		},
		Snapshot: state.Snapshot{Status: state.Down, ConsecutiveFailures: 2},
		Incident: state.EventIncidentOpened,
		Cause:    "connection refused",
		Now:      now,
		Notification: &store.Notification{
			Type:           store.NotificationIncidentOpened,
			MonitorName:    "API Health",
			PreviousStatus: state.Up,
			CurrentStatus:  state.Down,
			Summary:        "connection refused",
			ChannelIDs:     []string{"a", "b", "c"},
		},
	}); err != nil {
		t.Fatalf("ApplyOutcome: %v", err)
	}

	started := make(chan struct{})
	var startOnce sync.Once
	aCh := &fakeChannel{id: "a", sendFn: func(ctx context.Context, _ Event) error {
		startOnce.Do(func() { close(started) })
		<-ctx.Done()
		return ctx.Err()
	}}
	bCh := &fakeChannel{id: "b"}
	cCh := &fakeChannel{id: "c"}
	d := newTestDispatcher(t, st, Options{
		BatchSize:       3,
		Concurrency:     1,
		PollInterval:    5 * time.Millisecond,
		RequestTimeout:  time.Hour,
		ShutdownTimeout: 40 * time.Millisecond,
		MaxAttempts:     1,
		BaseRetryDelay:  time.Second,
		MaxRetryDelay:   time.Minute,
		Jitter:          jitterPtr(0),
	}, aCh, bCh, cCh)

	runCtx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- d.Run(runCtx) }()
	<-started
	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not stop")
	}

	if got := len(aCh.sent()); got != 1 {
		t.Fatalf("started channel a sends = %d, want 1", got)
	}
	if got := len(bCh.sent()); got != 0 {
		t.Fatalf("unstarted channel b sends = %d, want 0", got)
	}
	if got := len(cCh.sent()); got != 0 {
		t.Fatalf("unstarted channel c sends = %d, want 0", got)
	}

	// The unstarted rows must still be PENDING with no attempt consumed, and
	// immediately claimable without waiting for the original lease to expire.
	pending, err := st.ClaimDeliveries(ctx, fixedNow, 10, time.Minute, []string{"a", "b", "c"})
	if err != nil {
		t.Fatalf("ClaimDeliveries after shutdown: %v", err)
	}
	if len(pending) != 2 {
		t.Fatalf("claimable deliveries after shutdown = %d, want 2 unstarted rows", len(pending))
	}
	seen := map[string]bool{}
	for _, p := range pending {
		seen[p.ChannelID] = true
		if p.Attempts != 0 {
			t.Errorf("unstarted delivery %q attempts = %d, want 0", p.ChannelID, p.Attempts)
		}
		if p.ChannelID != "b" && p.ChannelID != "c" {
			t.Errorf("unexpected claimable delivery %q", p.ChannelID)
		}
	}
	if !seen["b"] || !seen["c"] {
		t.Fatalf("claimable channels = %v, want b and c", seen)
	}
	for _, p := range pending {
		ok, err := st.ReleaseDelivery(ctx, p.EventID, p.ChannelID, p.Owner, fixedNow)
		if err != nil || !ok {
			t.Fatalf("restore release for %q = %v, %v", p.ChannelID, ok, err)
		}
	}

	// A subsequent dispatcher run must process exactly the preserved rows.
	aNext := &fakeChannel{id: "a"}
	bNext := &fakeChannel{id: "b"}
	cNext := &fakeChannel{id: "c"}
	next := newTestDispatcher(t, st, Options{
		BatchSize:      3,
		Concurrency:    1,
		RequestTimeout: time.Second,
		MaxAttempts:    3,
		BaseRetryDelay: time.Second,
		MaxRetryDelay:  time.Minute,
		Jitter:         jitterPtr(0),
	}, aNext, bNext, cNext)
	processed, err := next.RunOnce(ctx)
	if err != nil {
		t.Fatalf("subsequent RunOnce: %v", err)
	}
	if processed != 2 {
		t.Fatalf("subsequent RunOnce processed = %d, want 2 pending rows", processed)
	}
	if got := len(aNext.sent()); got != 0 {
		t.Errorf("subsequent run re-sent started channel a %d times, want 0", got)
	}
	if got := len(bNext.sent()); got != 1 {
		t.Errorf("subsequent run sends to b = %d, want 1", got)
	}
	if got := len(cNext.sent()); got != 1 {
		t.Errorf("subsequent run sends to c = %d, want 1", got)
	}

	remaining, err := st.ClaimDeliveries(ctx, fixedNow.Add(time.Hour), 10, time.Minute, []string{"a", "b", "c"})
	if err != nil {
		t.Fatalf("final ClaimDeliveries: %v", err)
	}
	if len(remaining) != 0 {
		t.Fatalf("remaining claimable deliveries = %d, want 0", len(remaining))
	}
}
