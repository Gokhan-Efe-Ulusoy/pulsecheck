package store

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/config"
	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/exec"
	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/state"
	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/probe"
)

var testNow = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

func testMonitor(id, url string, enabled bool) config.Monitor {
	return config.Monitor{
		ID:       id,
		Name:     id,
		URL:      url,
		Interval: 30 * time.Second,
		Timeout:  5 * time.Second,
		Retries:  1,
		Enabled:  enabled,
	}
}

func upResult(monitorID string, completed time.Time) exec.Result {
	return exec.Result{
		MonitorID:      monitorID,
		URL:            "https://example.com/" + monitorID,
		Status:         exec.StatusUp,
		HTTPStatusCode: 200,
		Latency:        5 * time.Millisecond,
		Duration:       10 * time.Millisecond,
		Attempts:       1,
		CheckedAt:      completed.Add(-time.Second),
		CompletedAt:    completed,
	}
}

func failureResult(monitorID string, completed time.Time) exec.Result {
	return exec.Result{
		MonitorID:   monitorID,
		URL:         "https://example.com/" + monitorID,
		Status:      exec.StatusUnreachable,
		Duration:    2 * time.Second,
		Attempts:    3,
		Error:       "connection refused",
		CheckedAt:   completed.Add(-2 * time.Second),
		CompletedAt: completed,
	}
}

func apply(t *testing.T, s *Store, result exec.Result, snap state.Snapshot, event state.Event, cause string) {
	t.Helper()
	err := s.ApplyOutcome(context.Background(), Outcome{
		Result:   result,
		Snapshot: snap,
		Incident: event,
		Cause:    cause,
		Now:      result.CompletedAt.Add(time.Second),
	})
	if err != nil {
		t.Fatalf("ApplyOutcome: %v", err)
	}
}

func TestSyncConfigAddsMonitors(t *testing.T) {
	s := openClean(t)
	ctx := context.Background()

	report, err := s.SyncConfig(ctx, []config.Monitor{
		testMonitor("api", "https://api.example.com/health", true),
		testMonitor("web", "https://example.com/", false),
	}, testNow)
	if err != nil {
		t.Fatalf("SyncConfig: %v", err)
	}
	if report.Added != 2 || report.Updated != 0 || report.Reset != 0 || report.Disabled != 0 {
		t.Fatalf("report = %+v, want 2 added", report)
	}

	monitors, err := s.LoadMonitors(ctx)
	if err != nil {
		t.Fatalf("LoadMonitors: %v", err)
	}
	if len(monitors) != 2 {
		t.Fatalf("monitors = %d, want 2", len(monitors))
	}
	if monitors[0].ID != "api" || monitors[1].ID != "web" {
		t.Fatalf("order = %q/%q, want api/web", monitors[0].ID, monitors[1].ID)
	}
	if monitors[0].Status != state.Unknown || monitors[0].ConsecutiveFailures != 0 || monitors[0].ConsecutiveSuccesses != 0 {
		t.Errorf("new state = %+v, want UNKNOWN with zero counters", monitors[0])
	}
	if !monitors[0].Enabled || monitors[1].Enabled {
		t.Errorf("enabled = %v/%v, want true/false", monitors[0].Enabled, monitors[1].Enabled)
	}
	if !monitors[0].LastCheckedAt.IsZero() {
		t.Errorf("LastCheckedAt = %v, want zero", monitors[0].LastCheckedAt)
	}
}

func TestSyncConfigPreservesRuntimeState(t *testing.T) {
	s := openClean(t)
	ctx := context.Background()
	if _, err := s.SyncConfig(ctx, []config.Monitor{
		testMonitor("api", "https://api.example.com/health", true),
	}, testNow); err != nil {
		t.Fatal(err)
	}

	completed := testNow.Add(time.Minute)
	apply(t, s, upResult("api", completed), state.Snapshot{Status: state.Up, ConsecutiveSuccesses: 2}, state.EventNone, "")

	updated := testNow.Add(2 * time.Minute)
	renamed := testMonitor("api", "https://api.example.com/health", true)
	renamed.Name = "API Health"
	renamed.Interval = 45 * time.Second
	renamed.Timeout = 10 * time.Second
	renamed.Retries = 2
	report, err := s.SyncConfig(ctx, []config.Monitor{renamed}, updated)
	if err != nil {
		t.Fatalf("SyncConfig: %v", err)
	}
	if report.Updated != 1 || report.Reset != 0 {
		t.Fatalf("report = %+v, want one update without reset", report)
	}

	m := loadOne(t, s, "api")
	if m.Status != state.Up || m.ConsecutiveSuccesses != 2 {
		t.Errorf("state = %+v, want preserved UP with 2 successes", m)
	}
	if !m.LastCheckedAt.Equal(completed) {
		t.Errorf("LastCheckedAt = %v, want %v", m.LastCheckedAt, completed)
	}
	if m.Name != "API Health" || m.Interval != 45*time.Second || m.Timeout != 10*time.Second || m.Retries != 2 {
		t.Errorf("config not updated: %+v", m)
	}
}

func TestSyncConfigURLChangeResetsStateAndResolvesIncident(t *testing.T) {
	s := openClean(t)
	ctx := context.Background()
	if _, err := s.SyncConfig(ctx, []config.Monitor{
		testMonitor("api", "https://api.example.com/health", true),
	}, testNow); err != nil {
		t.Fatal(err)
	}

	completed := testNow.Add(time.Minute)
	apply(t, s, failureResult("api", completed),
		state.Snapshot{Status: state.Down, ConsecutiveFailures: 2},
		state.EventIncidentOpened, "connection refused")

	if got := countRows(t, s, "incidents"); got != 1 {
		t.Fatalf("incidents = %d, want 1", got)
	}

	report, err := s.SyncConfig(ctx, []config.Monitor{
		testMonitor("api", "https://api.example.com/v2/health", true),
	}, testNow.Add(2*time.Minute))
	if err != nil {
		t.Fatalf("SyncConfig: %v", err)
	}
	if report.Reset != 1 || report.Updated != 1 {
		t.Fatalf("report = %+v, want one reset", report)
	}

	m := loadOne(t, s, "api")
	if m.Status != state.Unknown || m.ConsecutiveFailures != 0 || m.ConsecutiveSuccesses != 0 {
		t.Errorf("state = %+v, want reset to UNKNOWN", m)
	}
	if !m.LastCheckedAt.IsZero() || !m.LastSuccessAt.IsZero() || !m.LastFailureAt.IsZero() {
		t.Errorf("timestamps not cleared: %+v", m)
	}
	if got := countRows(t, s, "check_results"); got != 1 {
		t.Errorf("check_results = %d, want history preserved", got)
	}

	var resolved sql.NullInt64
	var resolution sql.NullString
	if err := s.db.QueryRow(`SELECT resolved_at, resolution FROM incidents WHERE monitor_id = 'api'`).
		Scan(&resolved, &resolution); err != nil {
		t.Fatal(err)
	}
	if !resolved.Valid {
		t.Fatal("incident is still open after URL change")
	}
	if resolution.String != "configuration changed" {
		t.Errorf("resolution = %q, want configuration changed", resolution.String)
	}
}

func TestSyncConfigDisablesRemovedMonitors(t *testing.T) {
	s := openClean(t)
	ctx := context.Background()
	if _, err := s.SyncConfig(ctx, []config.Monitor{
		testMonitor("api", "https://api.example.com/health", true),
		testMonitor("web", "https://example.com/", true),
	}, testNow); err != nil {
		t.Fatal(err)
	}
	apply(t, s, upResult("web", testNow.Add(time.Minute)),
		state.Snapshot{Status: state.Up, ConsecutiveSuccesses: 1}, state.EventNone, "")

	report, err := s.SyncConfig(ctx, []config.Monitor{
		testMonitor("api", "https://api.example.com/health", true),
	}, testNow.Add(2*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if report.Disabled != 1 {
		t.Fatalf("Disabled = %d, want 1", report.Disabled)
	}

	web := loadOne(t, s, "web")
	if web.Enabled {
		t.Error("removed monitor is still enabled")
	}
	if web.Status != state.Up {
		t.Errorf("removed monitor state = %q, want preserved UP", web.Status)
	}
	if got := countRows(t, s, "monitors"); got != 2 {
		t.Fatalf("monitors = %d, want 2 (never deleted)", got)
	}

	// A monitor listed with enabled: false is disabled but keeps its state,
	// and re-enabling it restores the same state.
	toggled := testMonitor("web", "https://example.com/", false)
	if _, err := s.SyncConfig(ctx, []config.Monitor{
		testMonitor("api", "https://api.example.com/health", true), toggled,
	}, testNow.Add(3*time.Minute)); err != nil {
		t.Fatal(err)
	}
	web = loadOne(t, s, "web")
	if web.Enabled || web.Status != state.Up {
		t.Errorf("disabled monitor = enabled %v status %q, want false/UP", web.Enabled, web.Status)
	}

	if _, err := s.SyncConfig(ctx, []config.Monitor{
		testMonitor("api", "https://api.example.com/health", true),
		testMonitor("web", "https://example.com/", true),
	}, testNow.Add(4*time.Minute)); err != nil {
		t.Fatal(err)
	}
	web = loadOne(t, s, "web")
	if !web.Enabled || web.Status != state.Up {
		t.Errorf("re-enabled monitor = enabled %v status %q, want true/UP", web.Enabled, web.Status)
	}
}

func TestSyncConfigPreservesStateWhenChecksChange(t *testing.T) {
	s := openClean(t)
	ctx := context.Background()
	monitor := testMonitor("api", "https://api.example.com/health", true)
	monitor.Checks = probe.Checks{BodyContains: "healthy"}
	if _, err := s.SyncConfig(ctx, []config.Monitor{monitor}, testNow); err != nil {
		t.Fatal(err)
	}

	completed := testNow.Add(time.Minute)
	apply(t, s, upResult("api", completed),
		state.Snapshot{Status: state.Up, ConsecutiveSuccesses: 2}, state.EventNone, "")

	updated := monitor
	updated.Checks = probe.Checks{
		ExpectedStatus: []probe.StatusExpectation{{Code: 200}},
		BodyContains:   "ready",
		Headers:        []probe.HeaderExpectation{{Name: "Content-Type", Value: "application/json"}},
	}
	report, err := s.SyncConfig(ctx, []config.Monitor{updated}, testNow.Add(2*time.Minute))
	if err != nil {
		t.Fatalf("SyncConfig: %v", err)
	}
	if report.Updated != 1 || report.Reset != 0 {
		t.Fatalf("report = %+v, want an update without a reset", report)
	}

	m := loadOne(t, s, "api")
	if m.Status != state.Up || m.ConsecutiveSuccesses != 2 {
		t.Errorf("state = %+v, want preserved UP with 2 successes", m)
	}
	if !m.LastCheckedAt.Equal(completed) {
		t.Errorf("LastCheckedAt = %v, want %v", m.LastCheckedAt, completed)
	}
}

func TestApplyOutcomePersistsCheckFailed(t *testing.T) {
	s := openClean(t)
	ctx := context.Background()
	if _, err := s.SyncConfig(ctx, []config.Monitor{
		testMonitor("api", "https://api.example.com/health", true),
	}, testNow); err != nil {
		t.Fatal(err)
	}

	completed := testNow.Add(time.Minute)
	failed := upResult("api", completed)
	failed.Status = exec.StatusCheckFailed
	failed.Error = "response body did not contain the configured expected text"
	apply(t, s, failed,
		state.Snapshot{Status: state.Down, ConsecutiveFailures: 2},
		state.EventIncidentOpened, failed.Error)

	var (
		status  string
		errMsg  string
		httpVal int
	)
	if err := s.db.QueryRow(
		`SELECT status, error_message, http_status_code FROM check_results`).
		Scan(&status, &errMsg, &httpVal); err != nil {
		t.Fatal(err)
	}
	if status != "CHECK_FAILED" {
		t.Errorf("status = %q, want CHECK_FAILED", status)
	}
	if errMsg != failed.Error {
		t.Errorf("error_message = %q, want %q", errMsg, failed.Error)
	}
	if httpVal != 200 {
		t.Errorf("http_status_code = %d, want 200", httpVal)
	}

	m := loadOne(t, s, "api")
	if m.Status != state.Down || m.ConsecutiveFailures != 2 {
		t.Errorf("state = %+v, want DOWN after CHECK_FAILED", m)
	}
	if !m.LastFailureAt.Equal(completed) {
		t.Errorf("LastFailureAt = %v, want %v", m.LastFailureAt, completed)
	}
	if got := countRows(t, s, "incidents"); got != 1 {
		t.Errorf("incidents = %d, want 1", got)
	}
}

func TestApplyOutcomePersistsResultsAndIncidentLifecycle(t *testing.T) {
	s := openClean(t)
	ctx := context.Background()
	if _, err := s.SyncConfig(ctx, []config.Monitor{
		testMonitor("api", "https://api.example.com/health", true),
	}, testNow); err != nil {
		t.Fatal(err)
	}

	first := testNow.Add(time.Minute)
	apply(t, s, failureResult("api", first),
		state.Snapshot{Status: state.Up, ConsecutiveFailures: 1},
		state.EventNone, "")

	m := loadOne(t, s, "api")
	if m.Status != state.Up || m.ConsecutiveFailures != 1 {
		t.Errorf("state after one failure = %+v", m)
	}
	if !m.LastFailureAt.Equal(first) {
		t.Errorf("LastFailureAt = %v, want %v", m.LastFailureAt, first)
	}
	if got := countRows(t, s, "incidents"); got != 0 {
		t.Errorf("incidents after one failure = %d, want 0", got)
	}

	second := first.Add(30 * time.Second)
	apply(t, s, failureResult("api", second),
		state.Snapshot{Status: state.Down, ConsecutiveFailures: 2},
		state.EventIncidentOpened, "connection refused")

	m = loadOne(t, s, "api")
	if m.Status != state.Down || m.ConsecutiveFailures != 2 {
		t.Errorf("state after threshold = %+v", m)
	}
	if got := countRows(t, s, "incidents"); got != 1 {
		t.Fatalf("incidents = %d, want 1", got)
	}

	third := second.Add(30 * time.Second)
	apply(t, s, failureResult("api", third),
		state.Snapshot{Status: state.Down, ConsecutiveFailures: 3},
		state.EventNone, "")
	if got := countRows(t, s, "incidents"); got != 1 {
		t.Errorf("repeated failure duplicated the incident: %d", got)
	}

	recoverFirst := third.Add(30 * time.Second)
	apply(t, s, upResult("api", recoverFirst),
		state.Snapshot{Status: state.Down, ConsecutiveSuccesses: 1},
		state.EventNone, "")
	if got := openIncidents(t, s, "api"); got != 1 {
		t.Errorf("incident resolved too early: %d open", got)
	}

	recoverSecond := recoverFirst.Add(30 * time.Second)
	apply(t, s, upResult("api", recoverSecond),
		state.Snapshot{Status: state.Up, ConsecutiveSuccesses: 2},
		state.EventIncidentResolved, "")

	m = loadOne(t, s, "api")
	if m.Status != state.Up || m.ConsecutiveSuccesses != 2 {
		t.Errorf("state after recovery = %+v", m)
	}
	if !m.LastSuccessAt.Equal(recoverSecond) {
		t.Errorf("LastSuccessAt = %v, want %v", m.LastSuccessAt, recoverSecond)
	}
	if got := openIncidents(t, s, "api"); got != 0 {
		t.Errorf("open incidents = %d, want 0", got)
	}
	if got := countRows(t, s, "incidents"); got != 1 {
		t.Errorf("incident history = %d rows, want 1", got)
	}
	if got := countRows(t, s, "check_results"); got != 5 {
		t.Errorf("check_results = %d, want 5", got)
	}

	var (
		status   string
		httpCode sql.NullInt64
		latency  float64
		duration float64
		attempts int
		errMsg   sql.NullString
	)
	if err := s.db.QueryRow(`
		SELECT status, http_status_code, latency_ms, total_duration_ms, attempts, error_message
		FROM check_results ORDER BY checked_at LIMIT 1`).
		Scan(&status, &httpCode, &latency, &duration, &attempts, &errMsg); err != nil {
		t.Fatal(err)
	}
	if status != "UNREACHABLE" || httpCode.Valid || attempts != 3 {
		t.Errorf("stored failure row = %s/%v/%d", status, httpCode, attempts)
	}
	if latency != 0 || duration != 2000 || errMsg.String != "connection refused" {
		t.Errorf("stored metrics = %v/%v/%q", latency, duration, errMsg.String)
	}
}

func TestApplyOutcomeUnknownMonitorRollsBack(t *testing.T) {
	s := openClean(t)
	err := s.ApplyOutcome(context.Background(), Outcome{
		Result:   upResult("ghost", testNow),
		Snapshot: state.Snapshot{Status: state.Up, ConsecutiveSuccesses: 1},
	})
	if err == nil {
		t.Fatal("expected an error for an unknown monitor")
	}
	if got := countRows(t, s, "check_results"); got != 0 {
		t.Errorf("check_results = %d after rollback, want 0", got)
	}
}

func TestApplyOutcomeRejectsInvalidInput(t *testing.T) {
	s := openClean(t)
	tests := []struct {
		name    string
		outcome Outcome
		want    string
	}{
		{
			name:    "empty monitor",
			outcome: Outcome{Snapshot: state.Snapshot{Status: state.Up}},
			want:    "monitor ID",
		},
		{
			name: "invalid status",
			outcome: Outcome{
				Result:   upResult("api", testNow),
				Snapshot: state.Snapshot{Status: state.Status("BROKEN")},
			},
			want: "invalid status",
		},
		{
			name: "missing time",
			outcome: Outcome{
				Result:   exec.Result{MonitorID: "api", Status: exec.StatusUp},
				Snapshot: state.Snapshot{Status: state.Up},
			},
			want: "completion time",
		},
		{
			name: "unknown event",
			outcome: Outcome{
				Result:   upResult("api", testNow),
				Snapshot: state.Snapshot{Status: state.Up},
				Incident: state.Event(99),
			},
			want: "unknown incident event",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := s.ApplyOutcome(context.Background(), tt.outcome)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want substring %q", err, tt.want)
			}
		})
	}
}

func TestApplyOutcomeNormalizesPanicAttempts(t *testing.T) {
	s := openClean(t)
	if _, err := s.SyncConfig(context.Background(), []config.Monitor{
		testMonitor("api", "https://api.example.com/health", true),
	}, testNow); err != nil {
		t.Fatal(err)
	}

	res := failureResult("api", testNow.Add(time.Minute))
	res.Attempts = 0
	res.Panic = true
	apply(t, s, res, state.Snapshot{Status: state.Down, ConsecutiveFailures: 2},
		state.EventIncidentOpened, "panic: boom")

	var attempts int
	if err := s.db.QueryRow(`SELECT attempts FROM check_results`).Scan(&attempts); err != nil {
		t.Fatal(err)
	}
	if attempts != 1 {
		t.Errorf("attempts = %d, want normalized to 1", attempts)
	}
}

func TestPruneResultsKeepsHistoryAndMonitors(t *testing.T) {
	s := openClean(t)
	ctx := context.Background()
	if _, err := s.SyncConfig(ctx, []config.Monitor{
		testMonitor("api", "https://api.example.com/health", true),
	}, testNow); err != nil {
		t.Fatal(err)
	}

	old := testNow.Add(-40 * 24 * time.Hour)
	recent := testNow.Add(-time.Hour)
	insertResult(t, s, "api", old.UnixMilli())
	insertResult(t, s, "api", recent.UnixMilli())
	if _, err := s.db.Exec(`
		INSERT INTO incidents (monitor_id, started_at, cause, created_at)
		VALUES ('api', ?, 'old incident', ?)`, old.UnixMilli(), old.UnixMilli()); err != nil {
		t.Fatal(err)
	}

	deleted, err := s.PruneResults(ctx, testNow.Add(-30*24*time.Hour))
	if err != nil {
		t.Fatalf("PruneResults: %v", err)
	}
	if deleted != 1 {
		t.Errorf("deleted = %d, want 1", deleted)
	}
	if got := countRows(t, s, "check_results"); got != 1 {
		t.Errorf("check_results = %d, want 1 recent row", got)
	}
	if got := countRows(t, s, "incidents"); got != 1 {
		t.Errorf("incidents = %d, want preserved history", got)
	}
	if got := countRows(t, s, "monitors"); got != 1 {
		t.Errorf("monitors = %d, want 1", got)
	}
}

func TestPruneResultsRequiresCutoff(t *testing.T) {
	s := openClean(t)
	if _, err := s.PruneResults(context.Background(), time.Time{}); err == nil {
		t.Fatal("zero cutoff accepted")
	}
}

func TestPruneResultsFailureDeletesNothing(t *testing.T) {
	s := openClean(t)
	ctx := context.Background()
	if _, err := s.SyncConfig(ctx, []config.Monitor{
		testMonitor("api", "https://api.example.com/health", true),
	}, testNow); err != nil {
		t.Fatal(err)
	}

	insertResult(t, s, "api", testNow.Add(-40*24*time.Hour).UnixMilli())
	insertResult(t, s, "api", testNow.Add(-time.Hour).UnixMilli())

	if _, err := s.db.Exec(`
		CREATE TRIGGER reject_prune
		BEFORE DELETE ON check_results
		BEGIN
			SELECT RAISE(ABORT, 'forced prune failure');
		END`); err != nil {
		t.Fatal(err)
	}

	_, err := s.PruneResults(ctx, testNow)
	if err == nil {
		t.Fatal("PruneResults succeeded despite the failing trigger")
	}
	if !strings.Contains(err.Error(), "forced prune failure") {
		t.Errorf("err = %v, want the trigger failure", err)
	}
	if got := countRows(t, s, "check_results"); got != 2 {
		t.Errorf("check_results = %d after failed prune, want both rows preserved", got)
	}
	if got := countRows(t, s, "monitors"); got != 1 {
		t.Errorf("monitors = %d after failed prune, want 1", got)
	}
}

func TestCheckResultsAreOrderedByNumericMillis(t *testing.T) {
	s := openClean(t)
	if _, err := s.SyncConfig(context.Background(), []config.Monitor{
		testMonitor("api", "https://api.example.com/health", true),
	}, testNow); err != nil {
		t.Fatal(err)
	}

	values := []int64{
		testNow.Add(500 * time.Millisecond).UnixMilli(),
		testNow.UnixMilli(),
		testNow.Add(5 * time.Millisecond).UnixMilli(),
	}
	for _, v := range values {
		insertResult(t, s, "api", v)
	}

	rows, err := s.db.Query(`SELECT checked_at FROM check_results ORDER BY checked_at ASC`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()

	var got []int64
	for rows.Next() {
		var v int64
		if err := rows.Scan(&v); err != nil {
			t.Fatal(err)
		}
		got = append(got, v)
	}
	want := []int64{values[1], values[2], values[0]}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("order = %v, want %v", got, want)
		}
	}
}

func TestSyncConfigEmptyListDisablesEverything(t *testing.T) {
	s := openClean(t)
	ctx := context.Background()
	if _, err := s.SyncConfig(ctx, []config.Monitor{
		testMonitor("api", "https://api.example.com/health", true),
	}, testNow); err != nil {
		t.Fatal(err)
	}

	report, err := s.SyncConfig(ctx, nil, testNow.Add(time.Minute))
	if err != nil {
		t.Fatalf("SyncConfig: %v", err)
	}
	if report.Disabled != 1 {
		t.Errorf("Disabled = %d, want 1", report.Disabled)
	}
	if m := loadOne(t, s, "api"); m.Enabled {
		t.Error("monitor is still enabled")
	}
}

func TestSyncConfigRejectsInvalidMonitor(t *testing.T) {
	s := openClean(t)
	tests := []struct {
		name string
		m    config.Monitor
	}{
		{"empty id", config.Monitor{URL: "https://example.com/", Interval: time.Second, Timeout: time.Second}},
		{"zero interval", config.Monitor{ID: "a", URL: "https://example.com/", Timeout: time.Second}},
		{"zero timeout", config.Monitor{ID: "a", URL: "https://example.com/", Interval: time.Second}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := s.SyncConfig(context.Background(), []config.Monitor{tt.m}, testNow); err == nil {
				t.Fatal("invalid monitor accepted")
			}
		})
	}
}

func TestSyncConfigRequiresTime(t *testing.T) {
	s := openClean(t)
	if _, err := s.SyncConfig(context.Background(), nil, time.Time{}); err == nil {
		t.Fatal("zero sync time accepted")
	}
}

func loadOne(t *testing.T, s *Store, id string) MonitorState {
	t.Helper()
	monitors, err := s.LoadMonitors(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range monitors {
		if m.ID == id {
			return m
		}
	}
	t.Fatalf("monitor %q not found", id)
	return MonitorState{}
}

func openIncidents(t *testing.T, s *Store, monitorID string) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow(
		`SELECT COUNT(*) FROM incidents WHERE monitor_id = ? AND resolved_at IS NULL`,
		monitorID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
