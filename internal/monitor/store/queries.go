package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/exec"
	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/state"
)

// MonitorState is the persisted configuration plus runtime state of a monitor.
type MonitorState struct {
	ID       string
	Name     string
	URL      string
	Interval time.Duration
	Timeout  time.Duration
	Retries  int
	Enabled  bool

	Status               state.Status
	ConsecutiveFailures  int
	ConsecutiveSuccesses int
	LastCheckedAt        time.Time
	LastSuccessAt        time.Time
	LastFailureAt        time.Time
}

// Snapshot returns the state-engine input for this monitor.
func (m MonitorState) Snapshot() state.Snapshot {
	return state.Snapshot{
		Status:               m.Status,
		ConsecutiveFailures:  m.ConsecutiveFailures,
		ConsecutiveSuccesses: m.ConsecutiveSuccesses,
	}
}

// Outcome is one completed check plus the state transition it produced.
type Outcome struct {
	Result   exec.Result
	Snapshot state.Snapshot
	Incident state.Event
	Cause    string
	// Now is used for updated_at and incident created_at. When zero, the
	// check completion time is used.
	Now time.Time
	// Notification, when non-nil, enqueues an outbox event and one delivery
	// per channel in the same transaction as the result and incident change.
	// A nil value preserves the pre-notification behavior.
	Notification *Notification
}

// LoadMonitors returns every persisted monitor ordered by ID.
func (s *Store) LoadMonitors(ctx context.Context) ([]MonitorState, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, url, interval_ms, timeout_ms, retries, enabled,
		       current_status, consecutive_failures, consecutive_successes,
		       last_checked_at, last_success_at, last_failure_at
		FROM monitors
		ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("store: load monitors: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var monitors []MonitorState
	for rows.Next() {
		var (
			m           MonitorState
			intervalMS  int64
			timeoutMS   int64
			enabled     int
			status      string
			lastChecked sql.NullInt64
			lastSuccess sql.NullInt64
			lastFailure sql.NullInt64
		)
		if err := rows.Scan(
			&m.ID, &m.Name, &m.URL, &intervalMS, &timeoutMS, &m.Retries, &enabled,
			&status, &m.ConsecutiveFailures, &m.ConsecutiveSuccesses,
			&lastChecked, &lastSuccess, &lastFailure,
		); err != nil {
			return nil, fmt.Errorf("store: scan monitor: %w", err)
		}
		m.Interval = time.Duration(intervalMS) * time.Millisecond
		m.Timeout = time.Duration(timeoutMS) * time.Millisecond
		m.Enabled = enabled == 1
		m.Status = state.Status(status)
		m.LastCheckedAt = fromNullMillis(lastChecked)
		m.LastSuccessAt = fromNullMillis(lastSuccess)
		m.LastFailureAt = fromNullMillis(lastFailure)
		monitors = append(monitors, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: load monitors: %w", err)
	}
	return monitors, nil
}

// ApplyOutcome persists one check result, runtime state, and any incident
// change in a single transaction.
func (s *Store) ApplyOutcome(ctx context.Context, outcome Outcome) error {
	result := outcome.Result
	if result.MonitorID == "" {
		return errors.New("store: outcome monitor ID must not be empty")
	}
	if !outcome.Snapshot.Status.Valid() {
		return fmt.Errorf("store: invalid status %q", outcome.Snapshot.Status)
	}
	completed := result.CompletedAt
	if completed.IsZero() {
		completed = result.CheckedAt
	}
	if completed.IsZero() {
		return errors.New("store: outcome completion time is required")
	}
	checked := result.CheckedAt
	if checked.IsZero() {
		checked = completed
	}
	now := outcome.Now
	if now.IsZero() {
		now = completed
	}

	switch outcome.Incident {
	case state.EventNone, state.EventIncidentOpened, state.EventIncidentResolved:
	default:
		return fmt.Errorf("store: unknown incident event %d", outcome.Incident)
	}

	channelIDs, err := validateNotification(outcome.Notification, outcome.Incident)
	if err != nil {
		return err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin outcome: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var statusCode any
	if result.HTTPStatusCode != 0 {
		statusCode = result.HTTPStatusCode
	}
	var errorMessage any
	if result.Error != "" {
		errorMessage = result.Error
	}

	attempts := result.Attempts
	if attempts < 1 {
		attempts = 1
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO check_results
			(monitor_id, checked_at, completed_at, status, http_status_code,
			 latency_ms, total_duration_ms, attempts, error_message)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		result.MonitorID,
		checked.UnixMilli(),
		completed.UnixMilli(),
		string(result.Status),
		statusCode,
		float64(result.Latency)/float64(time.Millisecond),
		float64(result.Duration)/float64(time.Millisecond),
		attempts,
		errorMessage,
	); err != nil {
		return fmt.Errorf("store: insert check result: %w", err)
	}

	var lastSuccess, lastFailure any
	if result.Status.OK() {
		lastSuccess = completed.UnixMilli()
	} else {
		lastFailure = completed.UnixMilli()
	}
	updated, err := tx.ExecContext(ctx, `
		UPDATE monitors
		SET current_status = ?, consecutive_failures = ?, consecutive_successes = ?,
		    last_checked_at = ?,
		    last_success_at = COALESCE(?, last_success_at),
		    last_failure_at = COALESCE(?, last_failure_at),
		    updated_at = ?
		WHERE id = ?`,
		string(outcome.Snapshot.Status),
		outcome.Snapshot.ConsecutiveFailures,
		outcome.Snapshot.ConsecutiveSuccesses,
		completed.UnixMilli(),
		lastSuccess,
		lastFailure,
		now.UnixMilli(),
		result.MonitorID,
	)
	if err != nil {
		return fmt.Errorf("store: update monitor: %w", err)
	}
	if rows, err := updated.RowsAffected(); err != nil {
		return fmt.Errorf("store: update monitor: %w", err)
	} else if rows == 0 {
		return fmt.Errorf("store: update monitor %q: not found", result.MonitorID)
	}

	var incidentID int64
	switch outcome.Incident {
	case state.EventIncidentOpened:
		res, err := tx.ExecContext(ctx, `
			INSERT INTO incidents (monitor_id, started_at, cause, created_at)
			VALUES (?, ?, ?, ?)`,
			result.MonitorID, completed.UnixMilli(), outcome.Cause, now.UnixMilli(),
		)
		if err != nil {
			return fmt.Errorf("store: open incident: %w", err)
		}
		incidentID, err = res.LastInsertId()
		if err != nil {
			return fmt.Errorf("store: incident ID: %w", err)
		}
	case state.EventIncidentResolved:
		if err := tx.QueryRowContext(ctx, `
			SELECT id FROM incidents
			WHERE monitor_id = ? AND resolved_at IS NULL`,
			result.MonitorID,
		).Scan(&incidentID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("store: resolve incident for %q: no open incident", result.MonitorID)
			}
			return fmt.Errorf("store: find open incident for %q: %w", result.MonitorID, err)
		}
		res, err := tx.ExecContext(ctx, `
			UPDATE incidents
			SET resolved_at = ?, resolution = ?
			WHERE id = ? AND resolved_at IS NULL`,
			completed.UnixMilli(), "recovered", incidentID,
		)
		if err != nil {
			return fmt.Errorf("store: resolve incident: %w", err)
		}
		rows, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("store: resolve incident: %w", err)
		}
		if rows == 0 {
			return fmt.Errorf("store: resolve incident %d: already resolved", incidentID)
		}
	}

	if outcome.Notification != nil {
		if err := insertNotification(ctx, tx, outcome.Notification, channelIDs, result.MonitorID, incidentID, now); err != nil {
			return err
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit outcome: %w", err)
	}
	return nil
}

// PruneResults deletes check results older than cutoff. Monitors and incident
// history are never touched.
func (s *Store) PruneResults(ctx context.Context, cutoff time.Time) (int64, error) {
	if cutoff.IsZero() {
		return 0, errors.New("store: prune cutoff is required")
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM check_results WHERE checked_at < ?`, cutoff.UnixMilli())
	if err != nil {
		return 0, fmt.Errorf("store: prune check results: %w", err)
	}
	deleted, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("store: prune check results: %w", err)
	}
	return deleted, nil
}

func fromNullMillis(v sql.NullInt64) time.Time {
	if !v.Valid {
		return time.Time{}
	}
	return time.UnixMilli(v.Int64).UTC()
}
