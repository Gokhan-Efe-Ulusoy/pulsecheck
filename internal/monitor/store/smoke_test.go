package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/config"
	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/exec"
	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/state"
)

// TestStoreSmoke exercises the full persistence path with the real SQLite
// driver. The CI OS matrix runs only this test on Linux, macOS, and Windows so
// driver and filesystem problems surface outside the Linux-only quality job.
func TestStoreSmoke(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "pulsecheck.db")
	now := time.Now().UTC().Truncate(time.Millisecond)

	s, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := s.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	monitors := []config.Monitor{{
		ID:       "smoke",
		Name:     "Smoke",
		URL:      "https://example.com/health",
		Interval: 30 * time.Second,
		Timeout:  5 * time.Second,
		Retries:  1,
		Enabled:  true,
	}}
	report, err := s.SyncConfig(ctx, monitors, now)
	if err != nil {
		t.Fatalf("SyncConfig: %v", err)
	}
	if report.Added != 1 {
		t.Fatalf("SyncConfig added = %d, want 1", report.Added)
	}

	up := exec.Result{
		MonitorID:      "smoke",
		URL:            monitors[0].URL,
		Status:         exec.StatusUp,
		HTTPStatusCode: 200,
		Latency:        2 * time.Millisecond,
		Duration:       3 * time.Millisecond,
		Attempts:       1,
		CheckedAt:      now,
		CompletedAt:    now,
	}
	if err := s.ApplyOutcome(ctx, Outcome{
		Result:   up,
		Snapshot: state.Snapshot{Status: state.Up, ConsecutiveSuccesses: 2},
		Now:      now,
	}); err != nil {
		t.Fatalf("ApplyOutcome up: %v", err)
	}

	down := up
	down.Status = exec.StatusUnreachable
	down.HTTPStatusCode = 0
	down.Error = "connection refused"
	down.Attempts = 2
	down.CheckedAt = now.Add(time.Minute)
	down.CompletedAt = now.Add(time.Minute)
	if err := s.ApplyOutcome(ctx, Outcome{
		Result:   down,
		Snapshot: state.Snapshot{Status: state.Down, ConsecutiveFailures: 2},
		Incident: state.EventIncidentOpened,
		Cause:    down.Error,
		Now:      down.CompletedAt,
		Notification: &Notification{
			Type:           NotificationIncidentOpened,
			MonitorName:    "Smoke",
			PreviousStatus: state.Up,
			CurrentStatus:  state.Down,
			Summary:        down.Error,
			ChannelIDs:     []string{"smoke-a", "smoke-b"},
		},
	}); err != nil {
		t.Fatalf("ApplyOutcome down: %v", err)
	}
	if got := countRows(t, s, "notification_events"); got != 1 {
		t.Fatalf("notification events = %d, want 1", got)
	}
	if got := countRows(t, s, "notification_deliveries"); got != 2 {
		t.Fatalf("notification deliveries = %d, want 2", got)
	}
	claimed, err := s.ClaimDeliveries(ctx, down.CompletedAt, 10, time.Minute, []string{"smoke-a"})
	if err != nil {
		t.Fatalf("ClaimDeliveries opened: %v", err)
	}
	if len(claimed) != 1 || claimed[0].ChannelID != "smoke-a" {
		t.Fatalf("claimed opened = %+v, want smoke-a", claimed)
	}
	if ok, err := s.MarkDelivered(ctx, claimed[0].EventID, "smoke-a", claimed[0].Owner, down.CompletedAt); err != nil || !ok {
		t.Fatalf("MarkDelivered smoke-a = %v, %v", ok, err)
	}

	var open int
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM incidents WHERE resolved_at IS NULL`).Scan(&open); err != nil {
		t.Fatalf("count open incidents: %v", err)
	}
	if open != 1 {
		t.Fatalf("open incidents = %d, want 1", open)
	}

	checkFailed := up
	checkFailed.Status = exec.StatusCheckFailed
	checkFailed.Error = "response body did not contain the configured expected text"
	checkFailed.CheckedAt = now.Add(30 * time.Second)
	checkFailed.CompletedAt = checkFailed.CheckedAt
	if err := s.ApplyOutcome(ctx, Outcome{
		Result:   checkFailed,
		Snapshot: state.Snapshot{Status: state.Down, ConsecutiveFailures: 3},
		Now:      checkFailed.CompletedAt,
	}); err != nil {
		t.Fatalf("ApplyOutcome CHECK_FAILED: %v", err)
	}

	recovered := up
	recovered.CheckedAt = now.Add(2 * time.Minute)
	recovered.CompletedAt = recovered.CheckedAt
	if err := s.ApplyOutcome(ctx, Outcome{
		Result:   recovered,
		Snapshot: state.Snapshot{Status: state.Up, ConsecutiveSuccesses: 2},
		Incident: state.EventIncidentResolved,
		Now:      recovered.CompletedAt,
		Notification: &Notification{
			Type:           NotificationIncidentResolved,
			MonitorName:    "Smoke",
			PreviousStatus: state.Down,
			CurrentStatus:  state.Up,
			ChannelIDs:     []string{"smoke-a"},
		},
	}); err != nil {
		t.Fatalf("ApplyOutcome recovered: %v", err)
	}
	claimed, err = s.ClaimDeliveries(ctx, recovered.CompletedAt, 10, time.Minute, []string{"smoke-a"})
	if err != nil {
		t.Fatalf("ClaimDeliveries resolved: %v", err)
	}
	if len(claimed) != 1 || claimed[0].EventType != NotificationIncidentResolved {
		t.Fatalf("claimed resolved = %+v", claimed)
	}
	if ok, err := s.MarkDelivered(ctx, claimed[0].EventID, "smoke-a", claimed[0].Owner, recovered.CompletedAt); err != nil || !ok {
		t.Fatalf("MarkDelivered resolved = %v, %v", ok, err)
	}

	if _, err := s.PruneResults(ctx, now.Add(24*time.Hour)); err != nil {
		t.Fatalf("PruneResults: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	s, err = Open(ctx, path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer func() {
		if err := s.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	}()

	loaded, err := s.LoadMonitors(ctx)
	if err != nil {
		t.Fatalf("LoadMonitors: %v", err)
	}
	if len(loaded) != 1 {
		t.Fatalf("monitors after reopen = %d, want 1", len(loaded))
	}
	if loaded[0].Status != state.Up {
		t.Errorf("status after reopen = %q, want UP", loaded[0].Status)
	}

	var results, incidents int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM check_results`).Scan(&results); err != nil {
		t.Fatalf("count results: %v", err)
	}
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM incidents`).Scan(&incidents); err != nil {
		t.Fatalf("count incidents: %v", err)
	}
	if results != 0 {
		t.Errorf("check_results after prune = %d, want 0", results)
	}
	if incidents != 1 {
		t.Errorf("incidents after prune = %d, want history preserved", incidents)
	}

	// The opened event's smoke-b delivery was never claimed before shutdown.
	claimed, err = s.ClaimDeliveries(ctx, now.Add(3*time.Minute), 10, time.Minute, []string{"smoke-b"})
	if err != nil {
		t.Fatalf("ClaimDeliveries after reopen: %v", err)
	}
	if len(claimed) != 1 || claimed[0].ChannelID != "smoke-b" || claimed[0].EventType != NotificationIncidentOpened {
		t.Fatalf("pending delivery after restart = %+v", claimed)
	}
	if ok, err := s.MarkDelivered(ctx, claimed[0].EventID, "smoke-b", claimed[0].Owner, now.Add(3*time.Minute)); err != nil || !ok {
		t.Fatalf("MarkDelivered after reopen = %v, %v", ok, err)
	}

	var events, delivered int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM notification_events`).Scan(&events); err != nil {
		t.Fatalf("count notification events: %v", err)
	}
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM notification_deliveries WHERE status = 'DELIVERED'`).Scan(&delivered); err != nil {
		t.Fatalf("count delivered notifications: %v", err)
	}
	if events != 2 {
		t.Errorf("notification events = %d, want 2", events)
	}
	if delivered != 3 {
		t.Errorf("delivered notifications = %d, want 3", delivered)
	}
}
