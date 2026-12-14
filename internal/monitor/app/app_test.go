package app

import (
	"bytes"
	"context"
	"database/sql"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/config"
	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/exec"
	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/state"
	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/store"
	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/probe"
)

func newTestConfig(t *testing.T, url string, interval time.Duration, failureThreshold, successThreshold int) *config.Config {
	t.Helper()
	return &config.Config{
		Workers:          2,
		QueueSize:        4,
		StateFile:        filepath.Join(t.TempDir(), "pulsecheck.db"),
		FailureThreshold: failureThreshold,
		SuccessThreshold: successThreshold,
		RetentionDays:    30,
		Monitors: []config.Monitor{{
			ID:       "api",
			Name:     "API",
			URL:      url,
			Interval: interval,
			Timeout:  2 * time.Second,
			Retries:  0,
			Enabled:  true,
		}},
	}
}

func runApp(t *testing.T, cfg *config.Config, duration time.Duration) {
	t.Helper()
	runAppWithOptions(t, cfg, duration, Options{})
}

func runAppWithOptions(t *testing.T, cfg *config.Config, duration time.Duration, opts Options) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() { done <- Run(ctx, cfg, opts) }()

	select {
	case err := <-done:
		t.Fatalf("Run returned before cancellation: %v", err)
	case <-time.After(duration):
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not stop after cancellation")
	}
}

func openDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path)+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close db: %v", err)
		}
	})
	return db
}

func count(t *testing.T, db *sql.DB, query string, args ...any) int {
	t.Helper()
	var n int
	if err := db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func loadMonitor(t *testing.T, path string) store.MonitorState {
	t.Helper()
	st, err := store.Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	monitors, err := st.LoadMonitors(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range monitors {
		if m.ID == "api" {
			return m
		}
	}
	t.Fatal("monitor api not found")
	return store.MonitorState{}
}

func TestRunPersistsChecksAndShutsDownGracefully(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	cfg := newTestConfig(t, server.URL, 40*time.Millisecond, 2, 2)
	runApp(t, cfg, 400*time.Millisecond)

	m := loadMonitor(t, cfg.StateFile)
	if m.Status != state.Up {
		t.Errorf("status = %q, want UP", m.Status)
	}
	if m.LastCheckedAt.IsZero() {
		t.Error("LastCheckedAt is zero, want a persisted check")
	}
	if m.LastSuccessAt.IsZero() {
		t.Error("LastSuccessAt is zero")
	}

	db := openDB(t, cfg.StateFile)
	if got := count(t, db, `SELECT COUNT(*) FROM check_results`); got < 1 {
		t.Errorf("check_results = %d, want at least one row persisted before shutdown", got)
	}
	if got := count(t, db, `SELECT COUNT(*) FROM incidents`); got != 0 {
		t.Errorf("incidents = %d, want 0", got)
	}
}

func TestRunOpensAndResolvesIncident(t *testing.T) {
	var failing atomic.Bool
	failing.Store(true)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if failing.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	cfg := newTestConfig(t, server.URL, 40*time.Millisecond, 1, 1)

	runApp(t, cfg, 250*time.Millisecond)
	m := loadMonitor(t, cfg.StateFile)
	if m.Status != state.Down {
		t.Fatalf("status after failures = %q, want DOWN", m.Status)
	}
	db := openDB(t, cfg.StateFile)
	if got := count(t, db, `SELECT COUNT(*) FROM incidents WHERE resolved_at IS NULL`); got != 1 {
		t.Fatalf("open incidents = %d, want 1", got)
	}

	failing.Store(false)
	runApp(t, cfg, 250*time.Millisecond)
	m = loadMonitor(t, cfg.StateFile)
	if m.Status != state.Up {
		t.Fatalf("status after recovery = %q, want UP", m.Status)
	}
	if got := count(t, db, `SELECT COUNT(*) FROM incidents WHERE resolved_at IS NULL`); got != 0 {
		t.Errorf("open incidents after recovery = %d, want 0", got)
	}
	if got := count(t, db, `SELECT COUNT(*) FROM incidents`); got != 1 {
		t.Errorf("incident history = %d rows, want 1", got)
	}
	var resolution string
	if err := db.QueryRow(`SELECT resolution FROM incidents`).Scan(&resolution); err != nil {
		t.Fatal(err)
	}
	if resolution != "recovered" {
		t.Errorf("resolution = %q, want recovered", resolution)
	}
}

func TestRunPrunesOldResults(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	cfg := newTestConfig(t, server.URL, time.Hour, 2, 2)
	ctx := context.Background()

	st, err := store.Open(ctx, cfg.StateFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SyncConfig(ctx, cfg.Monitors, time.Now()); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-40 * 24 * time.Hour)
	if err := st.ApplyOutcome(ctx, store.Outcome{
		Result: exec.Result{
			MonitorID:      "api",
			URL:            server.URL,
			Status:         exec.StatusUp,
			HTTPStatusCode: http.StatusOK,
			Attempts:       1,
			CheckedAt:      old,
			CompletedAt:    old,
		},
		Snapshot: state.Snapshot{Status: state.Up, ConsecutiveSuccesses: 2},
		Now:      old,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	runApp(t, cfg, 200*time.Millisecond)

	db := openDB(t, cfg.StateFile)
	cutoff := time.Now().Add(-30 * 24 * time.Hour).UnixMilli()
	if got := count(t, db, `SELECT COUNT(*) FROM check_results WHERE checked_at < ?`, cutoff); got != 0 {
		t.Errorf("old rows remaining = %d, want 0", got)
	}
	if got := count(t, db, `SELECT COUNT(*) FROM monitors`); got != 1 {
		t.Errorf("monitors = %d, want 1", got)
	}
}

func TestRunApplicationChecksOpenAndResolveIncident(t *testing.T) {
	var healthy atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		if healthy.Load() {
			_, _ = w.Write([]byte(`{"status":"healthy"}`))
			return
		}
		_, _ = w.Write([]byte(`{"status":"starting"}`))
	}))
	defer server.Close()

	cfg := newTestConfig(t, server.URL, 40*time.Millisecond, 1, 1)
	cfg.Monitors[0].Checks = probe.Checks{
		ExpectedStatus: []probe.StatusExpectation{{Code: 200}},
		Headers:        []probe.HeaderExpectation{{Name: "Content-Type", Value: "application/json"}},
		BodyContains:   "healthy",
	}

	runApp(t, cfg, 250*time.Millisecond)
	m := loadMonitor(t, cfg.StateFile)
	if m.Status != state.Down {
		t.Fatalf("status after assertion failures = %q, want DOWN", m.Status)
	}
	db := openDB(t, cfg.StateFile)
	if got := count(t, db, `SELECT COUNT(*) FROM check_results WHERE status = 'CHECK_FAILED'`); got < 1 {
		t.Errorf("CHECK_FAILED rows = %d, want at least one", got)
	}
	if got := count(t, db, `SELECT COUNT(*) FROM check_results WHERE status = 'HTTP_ERROR'`); got != 0 {
		t.Errorf("HTTP_ERROR rows = %d, want 0", got)
	}
	var cause string
	if err := db.QueryRow(`SELECT cause FROM incidents WHERE resolved_at IS NULL`).Scan(&cause); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(cause, "response body did not contain the configured expected text") {
		t.Errorf("incident cause = %q, want the safe assertion diagnostic", cause)
	}

	healthy.Store(true)
	runApp(t, cfg, 250*time.Millisecond)
	m = loadMonitor(t, cfg.StateFile)
	if m.Status != state.Up {
		t.Fatalf("status after recovery = %q, want UP", m.Status)
	}
	if got := count(t, db, `SELECT COUNT(*) FROM incidents WHERE resolved_at IS NULL`); got != 0 {
		t.Errorf("open incidents after recovery = %d, want 0", got)
	}
	if got := count(t, db, `SELECT COUNT(*) FROM check_results WHERE status = 'UP'`); got < 1 {
		t.Errorf("UP rows = %d, want at least one", got)
	}
}

func TestRunAssertionDiagnosticsDoNotLeakSecrets(t *testing.T) {
	const sentinel = "PULSECHECK_SECRET_SENTINEL_9F21"

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("starting up"))
	}))
	defer server.Close()

	cfg := newTestConfig(t, server.URL, 40*time.Millisecond, 1, 1)
	cfg.Monitors[0].Checks = probe.Checks{BodyContains: sentinel}

	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	runAppWithOptions(t, cfg, 250*time.Millisecond, Options{Logger: logger})

	db := openDB(t, cfg.StateFile)
	if got := count(t, db, `SELECT COUNT(*) FROM check_results WHERE status = 'CHECK_FAILED'`); got < 1 {
		t.Fatalf("CHECK_FAILED rows = %d, want at least one", got)
	}
	if got := count(t, db,
		`SELECT COUNT(*) FROM check_results WHERE instr(error_message, ?) > 0`, sentinel); got != 0 {
		t.Errorf("check_results contain the configured body literal in %d rows", got)
	}
	if got := count(t, db,
		`SELECT COUNT(*) FROM incidents WHERE instr(cause, ?) > 0`, sentinel); got != 0 {
		t.Errorf("incident records contain the configured body literal in %d rows", got)
	}
	var safeDiagnostics int
	if err := db.QueryRow(
		`SELECT COUNT(*) FROM check_results
		 WHERE instr(error_message, 'configured expected text') > 0`).Scan(&safeDiagnostics); err != nil {
		t.Fatal(err)
	}
	if safeDiagnostics == 0 {
		t.Error("check_results do not contain an understandable safe diagnostic")
	}
	if strings.Contains(logs.String(), sentinel) {
		t.Errorf("logs leaked the configured body literal: %s", logs.String())
	}
	if !strings.Contains(logs.String(), "configured expected text") {
		t.Errorf("logs do not include the safe diagnostic: %s", logs.String())
	}
}

func TestRunRequestSecretsAreRedacted(t *testing.T) {
	tests := []struct {
		name    string
		secret  string
		request probe.RequestSpec
	}{
		{
			name:    "bearer token",
			secret:  "token-sentinel-9f21",
			request: probe.RequestSpec{Auth: probe.Auth{Kind: probe.AuthBearer, Token: "token-sentinel-9f21"}},
		},
		{
			name:   "custom header value",
			secret: "header-sentinel-9f21",
			request: probe.RequestSpec{
				Headers: []probe.RequestHeader{{Name: "X-Api-Key", Value: "header-sentinel-9f21"}},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// The redirect target embeds the secret in the hostname so the
			// refusal diagnostic would contain it without redaction.
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, "http://"+tt.secret+".invalid/", http.StatusFound)
			}))
			defer server.Close()

			cfg := newTestConfig(t, server.URL, 40*time.Millisecond, 1, 1)
			cfg.Monitors[0].Request = tt.request

			var logs bytes.Buffer
			logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
			runAppWithOptions(t, cfg, 250*time.Millisecond, Options{Logger: logger})

			db := openDB(t, cfg.StateFile)
			if got := count(t, db,
				`SELECT COUNT(*) FROM check_results WHERE instr(error_message, ?) > 0`, tt.secret); got != 0 {
				t.Errorf("check_results contain the request secret in %d rows", got)
			}
			if got := count(t, db,
				`SELECT COUNT(*) FROM incidents WHERE instr(cause, ?) > 0`, tt.secret); got != 0 {
				t.Errorf("incident records contain the request secret in %d rows", got)
			}
			if strings.Contains(logs.String(), tt.secret) {
				t.Errorf("logs leaked the request secret: %s", logs.String())
			}
			if !strings.Contains(logs.String(), "[REDACTED]") {
				t.Errorf("logs do not contain a redaction marker: %s", logs.String())
			}
		})
	}
}

func TestApplyOutcomeIgnoresCanceledResult(t *testing.T) {
	cfg := newTestConfig(t, "https://example.com/", time.Hour, 2, 2)
	ctx := context.Background()
	st, err := store.Open(ctx, cfg.StateFile)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := st.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	}()
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SyncConfig(ctx, cfg.Monitors, time.Now()); err != nil {
		t.Fatal(err)
	}

	snapshots := map[string]state.Snapshot{
		"api": {Status: state.Unknown},
	}
	now := time.Now()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := applyOutcome(ctx, st, cfg, snapshots, exec.Result{
		MonitorID:   "api",
		Status:      exec.StatusUnreachable,
		Canceled:    true,
		CheckedAt:   now,
		CompletedAt: now,
	}, now, logger); err != nil {
		t.Fatalf("applyOutcome: %v", err)
	}

	want := state.Snapshot{Status: state.Unknown}
	if snapshots["api"] != want {
		t.Errorf("snapshot = %+v, want %+v", snapshots["api"], want)
	}
	db := openDB(t, cfg.StateFile)
	if got := count(t, db, `SELECT COUNT(*) FROM check_results`); got != 0 {
		t.Errorf("check_results = %d, want 0 for a canceled check", got)
	}
	m := loadMonitor(t, cfg.StateFile)
	if m.Status != state.Unknown || !m.LastCheckedAt.IsZero() {
		t.Errorf("monitor = %+v, want UNKNOWN with no check timestamp", m)
	}
}

func TestRunRequiresConfig(t *testing.T) {
	if err := Run(context.Background(), nil, Options{}); err == nil {
		t.Fatal("nil configuration was accepted")
	}
}

func TestRunContinuesWhenStartupPruneFails(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	cfg := newTestConfig(t, server.URL, 40*time.Millisecond, 2, 2)
	ctx := context.Background()

	// Seed an expired result, then make every DELETE fail. The cleanup must
	// report the failure without deleting anything and without stopping
	// monitoring.
	st, err := store.Open(ctx, cfg.StateFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SyncConfig(ctx, cfg.Monitors, time.Now()); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-40 * 24 * time.Hour)
	if err := st.ApplyOutcome(ctx, store.Outcome{
		Result: exec.Result{
			MonitorID:      "api",
			URL:            server.URL,
			Status:         exec.StatusUp,
			HTTPStatusCode: http.StatusOK,
			Attempts:       1,
			CheckedAt:      old,
			CompletedAt:    old,
		},
		Snapshot: state.Snapshot{Status: state.Up, ConsecutiveSuccesses: 2},
		Now:      old,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	db := openDB(t, cfg.StateFile)
	if _, err := db.Exec(`
		CREATE TRIGGER reject_prune
		BEFORE DELETE ON check_results
		BEGIN
			SELECT RAISE(ABORT, 'forced prune failure');
		END`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	runAppWithOptions(t, cfg, 300*time.Millisecond, Options{Logger: logger})

	logged := logs.String()
	if !strings.Contains(logged, "startup retention pruning failed") {
		t.Errorf("startup prune failure was not logged: %s", logged)
	}
	if !strings.Contains(logged, "forced prune failure") {
		t.Errorf("log does not include the prune error: %s", logged)
	}

	db = openDB(t, cfg.StateFile)
	cutoff := time.Now().Add(-30 * 24 * time.Hour).UnixMilli()
	if got := count(t, db, `SELECT COUNT(*) FROM check_results WHERE checked_at < ?`, cutoff); got != 1 {
		t.Errorf("expired rows after failed prune = %d, want 1 preserved atomically", got)
	}
	if got := count(t, db, `SELECT COUNT(*) FROM monitors`); got != 1 {
		t.Errorf("monitors = %d, want 1", got)
	}

	m := loadMonitor(t, cfg.StateFile)
	if m.LastCheckedAt.IsZero() {
		t.Error("monitoring did not start after the prune failure")
	}
}

func TestRunFailsWhenDatabaseInitializationFails(t *testing.T) {
	cfg := newTestConfig(t, "https://example.com/", time.Hour, 2, 2)
	// An existing directory cannot be opened as a SQLite database.
	cfg.StateFile = t.TempDir()

	if err := Run(context.Background(), cfg, Options{}); err == nil {
		t.Fatal("Run succeeded with an unusable state file")
	}
}
