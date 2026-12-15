package store

import (
	"context"
	"database/sql"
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

// openV1 creates a database that contains only the original migration. It is
// used to exercise upgrades from an existing Sprint 1 state file.
func openV1(t *testing.T, path string) *Store {
	t.Helper()
	ctx := context.Background()
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if _, err := s.db.Exec(`
		CREATE TABLE schema_migrations (
			version    INTEGER PRIMARY KEY,
			applied_at INTEGER NOT NULL
		)`); err != nil {
		_ = s.Close()
		t.Fatalf("create schema_migrations: %v", err)
	}
	body, err := migrationFS.ReadFile("migrations/0001_init.sql")
	if err != nil {
		_ = s.Close()
		t.Fatalf("read v1 migration: %v", err)
	}
	if _, err := s.db.Exec(string(body)); err != nil {
		_ = s.Close()
		t.Fatalf("apply v1 schema: %v", err)
	}
	if _, err := s.db.Exec(
		`INSERT INTO schema_migrations (version, applied_at) VALUES (1, ?)`,
		time.Now().UTC().UnixMilli()); err != nil {
		_ = s.Close()
		t.Fatalf("record v1 migration: %v", err)
	}
	return s
}

func sequenceValue(t *testing.T, s *Store, name string) int64 {
	t.Helper()
	var seq int64
	err := s.db.QueryRow(`SELECT seq FROM sqlite_sequence WHERE name = ?`, name).Scan(&seq)
	if errors.Is(err, sql.ErrNoRows) {
		return 0
	}
	if err != nil {
		t.Fatalf("read sqlite_sequence for %q: %v", name, err)
	}
	return seq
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
	if got := countRows(t, s, "schema_migrations"); got != 3 {
		t.Fatalf("schema_migrations rows = %d, want 3", got)
	}
	var version int
	if err := s.db.QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != 3 {
		t.Fatalf("latest version = %d, want 3", version)
	}
}

// TestMigrationFromV1PreservesHistory builds a database with the original
// schema, then applies the current migrations. Existing rows, indexes, and
// foreign keys must survive, and CHECK_FAILED must become valid.
func TestMigrationFromV1PreservesHistory(t *testing.T) {
	ctx := context.Background()
	path := testPath(t)
	now := time.Now().UTC().Truncate(time.Millisecond)

	s, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if _, err := s.db.Exec(`
		CREATE TABLE schema_migrations (
			version    INTEGER PRIMARY KEY,
			applied_at INTEGER NOT NULL
		)`); err != nil {
		t.Fatalf("create schema_migrations: %v", err)
	}
	body, err := migrationFS.ReadFile("migrations/0001_init.sql")
	if err != nil {
		t.Fatalf("read v1 migration: %v", err)
	}
	if _, err := s.db.Exec(string(body)); err != nil {
		t.Fatalf("apply v1 schema: %v", err)
	}
	if _, err := s.db.Exec(
		`INSERT INTO schema_migrations (version, applied_at) VALUES (1, ?)`,
		now.UnixMilli()); err != nil {
		t.Fatalf("record v1 migration: %v", err)
	}
	insertMonitor(t, s, "api")
	for i, status := range []string{"UP", "HTTP_ERROR", "UNREACHABLE"} {
		at := now.Add(time.Duration(i) * time.Second).UnixMilli()
		if _, err := s.db.Exec(`
			INSERT INTO check_results
				(monitor_id, checked_at, completed_at, status, latency_ms, total_duration_ms, attempts)
			VALUES ('api', ?, ?, ?, 1, 1, 1)`, at, at, status); err != nil {
			t.Fatalf("insert %s result: %v", status, err)
		}
	}
	if _, err := s.db.Exec(`
		INSERT INTO incidents (monitor_id, started_at, cause, created_at)
		VALUES ('api', ?, 'old incident', ?)`, now.UnixMilli(), now.UnixMilli()); err != nil {
		t.Fatalf("insert incident: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("close v1 database: %v", err)
	}

	s2 := openAt(t, path)
	defer func() {
		if err := s2.Close(); err != nil {
			t.Errorf("close migrated database: %v", err)
		}
	}()

	if got := countRows(t, s2, "schema_migrations"); got != 3 {
		t.Fatalf("schema_migrations rows = %d, want 3", got)
	}
	if got := countRows(t, s2, "check_results"); got != 3 {
		t.Fatalf("check_results rows after migration = %d, want 3", got)
	}
	if got := countRows(t, s2, "incidents"); got != 1 {
		t.Fatalf("incidents after migration = %d, want 1", got)
	}

	var sqlText string
	if err := s2.db.QueryRow(
		`SELECT sql FROM sqlite_master WHERE type = 'table' AND name = 'check_results'`).Scan(&sqlText); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(sqlText, "CHECK_FAILED") {
		t.Fatalf("migrated check_results does not allow CHECK_FAILED: %s", sqlText)
	}

	rows, err := s2.db.Query(`
		SELECT name FROM sqlite_master
		WHERE type = 'index' AND tbl_name = 'check_results' ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	var indexes []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			_ = rows.Close()
			t.Fatal(err)
		}
		indexes = append(indexes, name)
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	wantIndexes := []string{"idx_check_results_checked", "idx_check_results_monitor_checked"}
	if strings.Join(indexes, ",") != strings.Join(wantIndexes, ",") {
		t.Errorf("indexes = %v, want %v", indexes, wantIndexes)
	}

	inserted, err := s2.db.Exec(`
		INSERT INTO check_results
			(monitor_id, checked_at, completed_at, status, latency_ms, total_duration_ms, attempts)
		VALUES ('api', ?, ?, 'CHECK_FAILED', 1, 1, 1)`,
		now.Add(time.Minute).UnixMilli(), now.Add(time.Minute).UnixMilli())
	if err != nil {
		t.Fatalf("insert CHECK_FAILED after migration: %v", err)
	}
	if id, err := inserted.LastInsertId(); err != nil {
		t.Fatal(err)
	} else if id <= 3 {
		t.Errorf("new result id = %d, want greater than the migrated ids", id)
	}

	constraints := []struct {
		name string
		sql  string
		args []any
	}{
		{
			name: "invalid status",
			sql: `INSERT INTO check_results
				(monitor_id, checked_at, completed_at, status, latency_ms, total_duration_ms, attempts)
				VALUES ('api', ?, ?, 'BOGUS', 1, 1, 1)`,
			args: []any{now.UnixMilli(), now.UnixMilli()},
		},
		{
			name: "zero attempts",
			sql: `INSERT INTO check_results
				(monitor_id, checked_at, completed_at, status, latency_ms, total_duration_ms, attempts)
				VALUES ('api', ?, ?, 'UP', 1, 1, 0)`,
			args: []any{now.UnixMilli(), now.UnixMilli()},
		},
		{
			name: "completed before checked",
			sql: `INSERT INTO check_results
				(monitor_id, checked_at, completed_at, status, latency_ms, total_duration_ms, attempts)
				VALUES ('api', ?, ?, 'UP', 1, 1, 1)`,
			args: []any{now.UnixMilli(), now.UnixMilli() - 1},
		},
	}
	for _, constraint := range constraints {
		t.Run("constraint_"+constraint.name, func(t *testing.T) {
			if _, err := s2.db.Exec(constraint.sql, constraint.args...); err == nil {
				t.Fatalf("migrated schema accepted %s", constraint.name)
			}
		})
	}

	if _, err := s2.db.Exec(`
		INSERT INTO check_results
			(monitor_id, checked_at, completed_at, status, latency_ms, total_duration_ms, attempts)
		VALUES ('missing', ?, ?, 'UP', 1, 1, 1)`, now.UnixMilli(), now.UnixMilli()); err == nil {
		t.Error("foreign key to monitors was lost during migration")
	}
	if _, err := s2.db.Exec(`DELETE FROM monitors WHERE id = 'api'`); err == nil {
		t.Error("ON DELETE RESTRICT was lost during migration")
	}
}

// TestMigrationFromV2PreservesHistory builds a database with the original two
// migrations, seeds monitors, results, and an incident, then applies migration
// 0003. History must survive and the outbox tables must be usable immediately.
func TestMigrationFromV2PreservesHistory(t *testing.T) {
	path := testPath(t)
	now := time.Now().UTC().Truncate(time.Millisecond)

	s := openV1(t, path)
	body, err := migrationFS.ReadFile("migrations/0002_check_failed_status.sql")
	if err != nil {
		t.Fatalf("read v2 migration: %v", err)
	}
	if _, err := s.db.Exec(string(body)); err != nil {
		t.Fatalf("apply v2 schema: %v", err)
	}
	if _, err := s.db.Exec(
		`INSERT INTO schema_migrations (version, applied_at) VALUES (2, ?)`,
		now.UnixMilli()); err != nil {
		t.Fatalf("record v2 migration: %v", err)
	}
	insertMonitor(t, s, "api")
	insertResult(t, s, "api", now.UnixMilli())
	if _, err := s.db.Exec(`
		INSERT INTO incidents (monitor_id, started_at, cause, created_at)
		VALUES ('api', ?, 'old incident', ?)`, now.UnixMilli(), now.UnixMilli()); err != nil {
		t.Fatalf("insert incident: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("close v2 database: %v", err)
	}

	s2 := openAt(t, path)
	defer func() {
		if err := s2.Close(); err != nil {
			t.Errorf("close migrated database: %v", err)
		}
	}()

	if got := countRows(t, s2, "schema_migrations"); got != 3 {
		t.Fatalf("schema_migrations rows = %d, want 3", got)
	}
	if got := countRows(t, s2, "monitors"); got != 1 {
		t.Errorf("monitors after migration = %d, want 1", got)
	}
	if got := countRows(t, s2, "check_results"); got != 1 {
		t.Errorf("check_results after migration = %d, want 1", got)
	}
	if got := countRows(t, s2, "incidents"); got != 1 {
		t.Errorf("incidents after migration = %d, want 1", got)
	}

	var incidentID int64
	if err := s2.db.QueryRow(`SELECT id FROM incidents WHERE monitor_id = 'api'`).Scan(&incidentID); err != nil {
		t.Fatal(err)
	}
	res, err := s2.db.Exec(`
		INSERT INTO notification_events
			(event_type, monitor_id, incident_id, occurred_at, payload_version, payload_json, created_at)
		VALUES ('incident.opened', 'api', ?, ?, 1, '{"version":1}', ?)`,
		incidentID, now.UnixMilli(), now.UnixMilli())
	if err != nil {
		t.Fatalf("insert migrated notification event: %v", err)
	}
	eventID, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s2.db.Exec(`
		INSERT INTO notification_deliveries
			(event_id, channel_id, status, attempts, next_attempt_at, updated_at)
		VALUES (?, 'ops', 'PENDING', 0, ?, ?)`,
		eventID, now.UnixMilli(), now.UnixMilli()); err != nil {
		t.Fatalf("insert migrated notification delivery: %v", err)
	}

	// A delivery must cascade with its event, but incident history stays.
	if _, err := s2.db.Exec(`DELETE FROM notification_events WHERE id = ?`, eventID); err != nil {
		t.Fatalf("delete notification event: %v", err)
	}
	if got := countRows(t, s2, "notification_deliveries"); got != 0 {
		t.Errorf("notification_deliveries after cascade = %d, want 0", got)
	}
	if got := countRows(t, s2, "incidents"); got != 1 {
		t.Errorf("incidents after cascade = %d, want 1", got)
	}
}

// TestMigrationPreservesAutoincrementHighWaterMark reproduces the retention
// case: the highest IDs were deleted, but SQLite still reserves them. The
// rebuild must preserve that reservation so recycled IDs are impossible.
func TestMigrationPreservesAutoincrementHighWaterMark(t *testing.T) {
	const (
		totalRows  = 10000
		lastLiveID = 8000
	)

	path := testPath(t)
	s := openV1(t, path)
	insertMonitor(t, s, "api")
	if _, err := s.db.Exec(`
		WITH RECURSIVE seq(n) AS (
			SELECT 1
			UNION ALL
			SELECT n + 1 FROM seq WHERE n < ?
		)
		INSERT INTO check_results
			(monitor_id, checked_at, completed_at, status, latency_ms, total_duration_ms, attempts)
		SELECT 'api', n, n, 'UP', 1, 1, 1 FROM seq`, totalRows); err != nil {
		t.Fatalf("seed check results: %v", err)
	}
	if _, err := s.db.Exec(`DELETE FROM check_results WHERE id > ?`, lastLiveID); err != nil {
		t.Fatalf("prune high IDs: %v", err)
	}
	if got := countRows(t, s, "check_results"); got != lastLiveID {
		t.Fatalf("surviving rows = %d, want %d", got, lastLiveID)
	}
	if got := sequenceValue(t, s, "check_results"); got != totalRows {
		t.Fatalf("pre-migration sequence = %d, want %d", got, totalRows)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("close v1 database: %v", err)
	}

	s2 := openAt(t, path)
	defer func() {
		if err := s2.Close(); err != nil {
			t.Errorf("close migrated database: %v", err)
		}
	}()

	if got := countRows(t, s2, "check_results"); got != lastLiveID {
		t.Fatalf("check_results after migration = %d, want %d", got, lastLiveID)
	}
	var maxID int64
	if err := s2.db.QueryRow(`SELECT MAX(id) FROM check_results`).Scan(&maxID); err != nil {
		t.Fatal(err)
	}
	if maxID != lastLiveID {
		t.Fatalf("MAX(id) = %d, want %d", maxID, lastLiveID)
	}
	if got := sequenceValue(t, s2, "check_results"); got != totalRows {
		t.Fatalf("post-migration sequence = %d, want the preserved high-water mark %d", got, totalRows)
	}

	inserted, err := s2.db.Exec(`
		INSERT INTO check_results
			(monitor_id, checked_at, completed_at, status, latency_ms, total_duration_ms, attempts)
		VALUES ('api', ?, ?, 'UP', 1, 1, 1)`, totalRows+1, totalRows+1)
	if err != nil {
		t.Fatalf("insert after migration: %v", err)
	}
	id, err := inserted.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	if id <= totalRows {
		t.Fatalf("new id = %d, want greater than the consumed high-water mark %d", id, totalRows)
	}
	if got := sequenceValue(t, s2, "check_results"); got != id {
		t.Fatalf("sequence after insert = %d, want %d", got, id)
	}
}

func TestMigrationEmptyDatabaseStartsAtOne(t *testing.T) {
	s := openClean(t)
	if got := countRows(t, s, "check_results"); got != 0 {
		t.Fatalf("check_results = %d, want 0", got)
	}
	if got := sequenceValue(t, s, "check_results"); got != 0 {
		t.Fatalf("sequence = %d, want no reserved IDs", got)
	}

	now := insertMonitor(t, s, "api")
	inserted, err := s.db.Exec(`
		INSERT INTO check_results
			(monitor_id, checked_at, completed_at, status, latency_ms, total_duration_ms, attempts)
		VALUES ('api', ?, ?, 'UP', 1, 1, 1)`, now, now)
	if err != nil {
		t.Fatalf("insert into empty migrated database: %v", err)
	}
	id, err := inserted.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	if id != 1 {
		t.Fatalf("first id = %d, want 1", id)
	}
}

// TestMigrationFailureRollsBack verifies the migration runner's transaction:
// a failing migration must not record its version or damage the old table.
func TestMigrationFailureRollsBack(t *testing.T) {
	ctx := context.Background()
	path := testPath(t)
	s := openV1(t, path)
	now := insertMonitor(t, s, "api")
	insertResult(t, s, "api", now)
	insertResult(t, s, "api", now+1)
	if _, err := s.db.Exec(`CREATE TABLE check_results_new (id INTEGER)`); err != nil {
		t.Fatalf("create conflicting table: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("close v1 database: %v", err)
	}

	s2, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() {
		if err := s2.Close(); err != nil {
			t.Errorf("close database: %v", err)
		}
	}()
	if err := s2.Migrate(ctx); err == nil {
		t.Fatal("migration succeeded despite the conflicting table")
	}
	if got := countRows(t, s2, "schema_migrations"); got != 1 {
		t.Errorf("schema_migrations after failed migration = %d, want 1", got)
	}
	if got := countRows(t, s2, "check_results"); got != 2 {
		t.Errorf("check_results after failed migration = %d, want 2", got)
	}
	var tableSQL string
	if err := s2.db.QueryRow(
		`SELECT sql FROM sqlite_master WHERE type = 'table' AND name = 'check_results'`).Scan(&tableSQL); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(tableSQL, "CHECK_FAILED") {
		t.Errorf("failed migration partially modified check_results: %s", tableSQL)
	}

	if _, err := s2.db.Exec(`DROP TABLE check_results_new`); err != nil {
		t.Fatalf("drop conflicting table: %v", err)
	}
	if err := s2.Migrate(ctx); err != nil {
		t.Fatalf("Migrate after removing the conflict: %v", err)
	}
	if got := countRows(t, s2, "schema_migrations"); got != 3 {
		t.Errorf("schema_migrations after retry = %d, want 3", got)
	}
	if got := countRows(t, s2, "check_results"); got != 2 {
		t.Errorf("check_results after retry = %d, want 2", got)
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
