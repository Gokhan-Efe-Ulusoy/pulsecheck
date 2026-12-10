package store

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func testPath(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "pulsecheck.db")
}

func openAt(t *testing.T, path string) *Store {
	t.Helper()
	s, err := Open(context.Background(), path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := s.Migrate(context.Background()); err != nil {
		_ = s.Close()
		t.Fatalf("Migrate: %v", err)
	}
	return s
}

func openClean(t *testing.T) *Store {
	t.Helper()
	s := openAt(t, testPath(t))
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return s
}

func insertMonitor(t *testing.T, s *Store, id string) int64 {
	t.Helper()
	now := time.Now().UTC().UnixMilli()
	if _, err := s.db.Exec(`
		INSERT INTO monitors
			(id, name, url, interval_ms, timeout_ms, retries, enabled, created_at, updated_at)
		VALUES (?, ?, ?, 30000, 5000, 1, 1, ?, ?)`,
		id, id, "https://example.com/"+id, now, now); err != nil {
		t.Fatalf("insert monitor: %v", err)
	}
	return now
}

func insertResult(t *testing.T, s *Store, monitorID string, checkedAt int64) {
	t.Helper()
	if _, err := s.db.Exec(`
		INSERT INTO check_results
			(monitor_id, checked_at, completed_at, status, http_status_code,
			 latency_ms, total_duration_ms, attempts)
		VALUES (?, ?, ?, 'UP', 200, 1.5, 2.5, 1)`,
		monitorID, checkedAt, checkedAt); err != nil {
		t.Fatalf("insert check result: %v", err)
	}
}

func countRows(t *testing.T, s *Store, table string) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

func TestOpenAppliesPragmas(t *testing.T) {
	s := openClean(t)

	var mode string
	if err := s.db.QueryRow(`PRAGMA journal_mode`).Scan(&mode); err != nil {
		t.Fatal(err)
	}
	if strings.ToLower(mode) != "wal" {
		t.Fatalf("journal_mode = %q, want wal", mode)
	}

	checks := []struct {
		pragma string
		want   int
	}{
		{"foreign_keys", 1},
		{"busy_timeout", 5000},
		{"synchronous", 1}, // NORMAL
	}
	for _, c := range checks {
		var got int
		if err := s.db.QueryRow(`PRAGMA ` + c.pragma).Scan(&got); err != nil {
			t.Fatalf("PRAGMA %s: %v", c.pragma, err)
		}
		if got != c.want {
			t.Fatalf("PRAGMA %s = %d, want %d", c.pragma, got, c.want)
		}
	}
}

func TestOpenRejectsEmptyPath(t *testing.T) {
	if _, err := Open(context.Background(), "   "); !errors.Is(err, ErrEmptyPath) {
		t.Fatalf("err = %v, want ErrEmptyPath", err)
	}
}

func TestMigrationIsIdempotent(t *testing.T) {
	s := openClean(t)
	if err := s.Migrate(context.Background()); err != nil {
		t.Fatalf("second Migrate: %v", err)
	}
	if got := countRows(t, s, "schema_migrations"); got != 1 {
		t.Fatalf("schema_migrations rows = %d, want 1", got)
	}
	var version int
	if err := s.db.QueryRow(`SELECT version FROM schema_migrations`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != 1 {
		t.Fatalf("version = %d, want 1", version)
	}
}

func TestSchemaEnforcesRelationshipsAndOpenIncident(t *testing.T) {
	s := openClean(t)
	now := insertMonitor(t, s, "api")

	if _, err := s.db.Exec(`
		INSERT INTO check_results
			(monitor_id, checked_at, completed_at, status, latency_ms, total_duration_ms, attempts)
		VALUES ('missing', ?, ?, 'UP', 1, 1, 1)`, now, now); err == nil {
		t.Fatal("orphan check result was accepted")
	}

	insertResult(t, s, "api", now)

	if _, err := s.db.Exec(`
		INSERT INTO incidents (monitor_id, started_at, cause, created_at)
		VALUES (?, ?, 'timeout', ?)`, "api", now, now); err != nil {
		t.Fatalf("insert incident: %v", err)
	}
	if _, err := s.db.Exec(`
		INSERT INTO incidents (monitor_id, started_at, cause, created_at)
		VALUES (?, ?, 'duplicate', ?)`, "api", now, now); err == nil {
		t.Fatal("second open incident was accepted")
	}

	if _, err := s.db.Exec(`
		UPDATE incidents SET resolved_at = ?, resolution = 'recovered'
		WHERE monitor_id = ? AND resolved_at IS NULL`, now+1, "api"); err != nil {
		t.Fatalf("resolve incident: %v", err)
	}
	if _, err := s.db.Exec(`
		INSERT INTO incidents (monitor_id, started_at, cause, created_at)
		VALUES (?, ?, 'second', ?)`, "api", now+2, now+2); err != nil {
		t.Fatalf("new incident after resolution: %v", err)
	}

	if _, err := s.db.Exec(`DELETE FROM monitors WHERE id = ?`, "api"); err == nil {
		t.Fatal("monitor with history was deleted despite ON DELETE RESTRICT")
	}
}

func TestCheckResultConstraints(t *testing.T) {
	s := openClean(t)
	now := insertMonitor(t, s, "api")

	badRows := []struct {
		name string
		sql  string
		args []any
	}{
		{
			name: "invalid status",
			sql: `INSERT INTO check_results
				(monitor_id, checked_at, completed_at, status, latency_ms, total_duration_ms, attempts)
				VALUES (?, ?, ?, 'BOGUS', 1, 1, 1)`,
			args: []any{"api", now, now},
		},
		{
			name: "zero attempts",
			sql: `INSERT INTO check_results
				(monitor_id, checked_at, completed_at, status, latency_ms, total_duration_ms, attempts)
				VALUES (?, ?, ?, 'UP', 1, 1, 0)`,
			args: []any{"api", now, now},
		},
		{
			name: "completed before checked",
			sql: `INSERT INTO check_results
				(monitor_id, checked_at, completed_at, status, latency_ms, total_duration_ms, attempts)
				VALUES (?, ?, ?, 'UP', 1, 1, 1)`,
			args: []any{"api", now, now - 1},
		},
	}
	for _, tt := range badRows {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := s.db.Exec(tt.sql, tt.args...); err == nil {
				t.Fatal("invalid row was accepted")
			}
		})
	}
}

func TestTransactionRollbackLeavesNoPartialState(t *testing.T) {
	s := openClean(t)
	now := insertMonitor(t, s, "api")
	before := countRows(t, s, "check_results")

	tx, err := s.db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`
		INSERT INTO check_results
			(monitor_id, checked_at, completed_at, status, latency_ms, total_duration_ms, attempts)
		VALUES (?, ?, ?, 'UP', 1, 1, 1)`, "api", now, now); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if got := countRows(t, s, "check_results"); got != before {
		t.Fatalf("rows after rollback = %d, want %d", got, before)
	}
}

func TestReopenDurability(t *testing.T) {
	path := testPath(t)
	s := openAt(t, path)
	now := insertMonitor(t, s, "api")
	insertResult(t, s, "api", now)
	if err := s.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	s2 := openAt(t, path)
	defer func() {
		if err := s2.Close(); err != nil {
			t.Errorf("close reopened: %v", err)
		}
	}()
	if got := countRows(t, s2, "monitors"); got != 1 {
		t.Fatalf("monitors after reopen = %d, want 1", got)
	}
	if got := countRows(t, s2, "check_results"); got != 1 {
		t.Fatalf("check_results after reopen = %d, want 1", got)
	}
}

func TestPathWithSpacesAndUnicode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state dir", "çalışma", "pulsecheck.db")
	s := openAt(t, path)
	insertMonitor(t, s, "api")
	if err := s.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	s2 := openAt(t, path)
	defer func() {
		if err := s2.Close(); err != nil {
			t.Errorf("close reopened: %v", err)
		}
	}()
	if got := countRows(t, s2, "monitors"); got != 1 {
		t.Fatalf("monitors after reopen = %d, want 1", got)
	}
}

func TestConcurrentWritesAreSerialized(t *testing.T) {
	s := openClean(t)
	now := insertMonitor(t, s, "api")

	const writers = 25
	var wg sync.WaitGroup
	errCh := make(chan error, writers)
	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := s.db.Exec(`
				INSERT INTO check_results
					(monitor_id, checked_at, completed_at, status, latency_ms, total_duration_ms, attempts)
				VALUES (?, ?, ?, 'UP', ?, 1, 1)`,
				"api", now+int64(i), now+int64(i), float64(i))
			if err != nil {
				errCh <- err
			}
		}(i)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Errorf("concurrent insert: %v", err)
	}
	if got := countRows(t, s, "check_results"); got != writers {
		t.Fatalf("rows = %d, want %d", got, writers)
	}
}

func TestMigrationVersionParsing(t *testing.T) {
	tests := []struct {
		name    string
		want    int
		wantErr bool
	}{
		{"0001_init.sql", 1, false},
		{"0042_add_retention.sql", 42, false},
		{"init.sql", 0, true},
		{"0000_init.sql", 0, true},
	}
	for _, tt := range tests {
		version, err := migrationVersion(tt.name)
		if tt.wantErr {
			if err == nil {
				t.Fatalf("%s: expected error", tt.name)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s: %v", tt.name, err)
		}
		if version != tt.want {
			t.Fatalf("%s: version = %d, want %d", tt.name, version, tt.want)
		}
	}
}
