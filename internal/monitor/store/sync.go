package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/config"
)

// SyncReport summarises what SyncConfig changed.
type SyncReport struct {
	Added    int
	Updated  int
	Reset    int
	Disabled int
}

// SyncConfig reconciles the database with the YAML configuration.
//
// New monitors are inserted as UNKNOWN. Existing monitors keep their runtime
// state, counters, timestamps, history, and open incidents when only the name,
// interval, timeout, retries, enabled flag, or checks changed. Checks are read
// from YAML on every start and are not stored in the database, so changing them
// never resets state. A URL change remains the only change that resets the
// monitor to UNKNOWN, clears its counters and timestamps, and resolves any open
// incident as a configuration change. Monitors that disappeared from the
// configuration are disabled, never deleted, so their history survives.
func (s *Store) SyncConfig(ctx context.Context, monitors []config.Monitor, now time.Time) (SyncReport, error) {
	var report SyncReport
	if now.IsZero() {
		return report, errors.New("store: sync time is required")
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return report, fmt.Errorf("store: begin config sync: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	nowMS := now.UnixMilli()
	seen := make([]string, 0, len(monitors))

	for _, m := range monitors {
		if strings.TrimSpace(m.ID) == "" {
			return report, errors.New("store: monitor ID must not be empty")
		}
		if m.Interval <= 0 || m.Timeout <= 0 {
			return report, fmt.Errorf("store: monitor %q has a non-positive interval or timeout", m.ID)
		}
		seen = append(seen, m.ID)
		enabled := 0
		if m.Enabled {
			enabled = 1
		}

		var existingURL string
		err := tx.QueryRowContext(ctx, `SELECT url FROM monitors WHERE id = ?`, m.ID).Scan(&existingURL)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO monitors
					(id, name, url, interval_ms, timeout_ms, retries, enabled,
					 current_status, consecutive_failures, consecutive_successes,
					 created_at, updated_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, 'UNKNOWN', 0, 0, ?, ?)`,
				m.ID, m.Name, m.URL,
				m.Interval.Milliseconds(), m.Timeout.Milliseconds(), m.Retries, enabled,
				nowMS, nowMS,
			); err != nil {
				return report, fmt.Errorf("store: insert monitor %q: %w", m.ID, err)
			}
			report.Added++
		case err != nil:
			return report, fmt.Errorf("store: read monitor %q: %w", m.ID, err)
		default:
			if existingURL != m.URL {
				if _, err := tx.ExecContext(ctx, `
					UPDATE monitors
					SET name = ?, url = ?, interval_ms = ?, timeout_ms = ?, retries = ?, enabled = ?,
					    current_status = 'UNKNOWN', consecutive_failures = 0, consecutive_successes = 0,
					    last_checked_at = NULL, last_success_at = NULL, last_failure_at = NULL,
					    updated_at = ?
					WHERE id = ?`,
					m.Name, m.URL,
					m.Interval.Milliseconds(), m.Timeout.Milliseconds(), m.Retries, enabled,
					nowMS, m.ID,
				); err != nil {
					return report, fmt.Errorf("store: reset monitor %q: %w", m.ID, err)
				}
				if _, err := tx.ExecContext(ctx, `
					UPDATE incidents
					SET resolved_at = ?, resolution = 'configuration changed'
					WHERE monitor_id = ? AND resolved_at IS NULL`,
					nowMS, m.ID,
				); err != nil {
					return report, fmt.Errorf("store: resolve incident for %q: %w", m.ID, err)
				}
				report.Reset++
			} else {
				if _, err := tx.ExecContext(ctx, `
					UPDATE monitors
					SET name = ?, interval_ms = ?, timeout_ms = ?, retries = ?, enabled = ?, updated_at = ?
					WHERE id = ?`,
					m.Name,
					m.Interval.Milliseconds(), m.Timeout.Milliseconds(), m.Retries, enabled,
					nowMS, m.ID,
				); err != nil {
					return report, fmt.Errorf("store: update monitor %q: %w", m.ID, err)
				}
			}
			report.Updated++
		}
	}

	disabled, err := disableMissing(ctx, tx, seen, nowMS)
	if err != nil {
		return report, err
	}
	report.Disabled = disabled

	if err := tx.Commit(); err != nil {
		return report, fmt.Errorf("store: commit config sync: %w", err)
	}
	return report, nil
}

func disableMissing(ctx context.Context, tx *sql.Tx, seen []string, nowMS int64) (int, error) {
	if len(seen) == 0 {
		res, err := tx.ExecContext(ctx,
			`UPDATE monitors SET enabled = 0, updated_at = ? WHERE enabled = 1`, nowMS)
		if err != nil {
			return 0, fmt.Errorf("store: disable monitors: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return 0, fmt.Errorf("store: disable monitors: %w", err)
		}
		return int(n), nil
	}

	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(seen)), ",")
	args := make([]any, 0, len(seen)+1)
	args = append(args, nowMS)
	for _, id := range seen {
		args = append(args, id)
	}
	res, err := tx.ExecContext(ctx,
		`UPDATE monitors SET enabled = 0, updated_at = ? WHERE enabled = 1 AND id NOT IN (`+placeholders+`)`,
		args...)
	if err != nil {
		return 0, fmt.Errorf("store: disable monitors: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("store: disable monitors: %w", err)
	}
	return int(n), nil
}
