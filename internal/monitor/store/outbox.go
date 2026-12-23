package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/state"
)

// Notification payload and delivery limits. They are deliberately small so a
// malformed monitor name or incident cause cannot inflate the outbox or an
// external request.
const (
	notificationPayloadVersion    = 1
	maxNotificationNameRunes      = 200
	maxNotificationSummaryRunes   = 2000
	maxNotificationPayloadBytes   = 16 * 1024
	maxDeliveryErrorRunes         = 512
	notificationEventIDFormatting = "%s:%d"
)

// NotificationType identifies an incident lifecycle transition that should be
// announced. Only genuine UP/DOWN transitions produce these values.
type NotificationType string

// Supported notification event types.
const (
	NotificationIncidentOpened   NotificationType = "incident.opened"
	NotificationIncidentResolved NotificationType = "incident.resolved"
)

func (t NotificationType) valid() bool {
	switch t {
	case NotificationIncidentOpened, NotificationIncidentResolved:
		return true
	default:
		return false
	}
}

// DeliveryStatus is the persisted state of one channel delivery.
type DeliveryStatus string

// Delivery states. A lease is orthogonal to the status: a PENDING row may or
// may not be leased by a worker.
const (
	DeliveryPending   DeliveryStatus = "PENDING"
	DeliveryDelivered DeliveryStatus = "DELIVERED"
	DeliveryFailed    DeliveryStatus = "FAILED"
)

// Notification describes the outbox event to enqueue with an outcome. It is
// intentionally free of channel configuration: no URL, token, or header ever
// reaches the store.
type Notification struct {
	Type           NotificationType
	MonitorName    string
	PreviousStatus state.Status
	CurrentStatus  state.Status
	Summary        string
	ChannelIDs     []string
}

// ClaimedDelivery is one delivery row leased by a dispatcher. Owner must be
// supplied to every completion, renewal, or failure update; a stale owner can
// never overwrite a row claimed by someone else.
type ClaimedDelivery struct {
	EventID    int64
	ChannelID  string
	Owner      string
	Attempts   int
	EventType  NotificationType
	MonitorID  string
	IncidentID int64
	OccurredAt time.Time
	Payload    []byte
}

// notificationPayload is the versioned JSON contract persisted in
// notification_events.payload_json. Phase 2 decodes this exact shape.
type notificationPayload struct {
	Version    int                  `json:"version"`
	EventID    string               `json:"event_id"`
	Event      string               `json:"event"`
	OccurredAt string               `json:"occurred_at"`
	Monitor    notificationMonitor  `json:"monitor"`
	Incident   notificationIncident `json:"incident"`
	Status     notificationStatus   `json:"status"`
	Summary    string               `json:"summary"`
}

type notificationMonitor struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type notificationIncident struct {
	ID int64 `json:"id"`
}

type notificationStatus struct {
	Previous string `json:"previous"`
	Current  string `json:"current"`
}

// validateNotification checks the event/transition invariant and returns the
// deduplicated, trimmed channel IDs. It is called before the transaction starts
// so invalid input never opens a write transaction.
func validateNotification(n *Notification, incident state.Event) ([]string, error) {
	if n == nil {
		return nil, nil
	}
	switch incident {
	case state.EventIncidentOpened:
		if n.Type != NotificationIncidentOpened {
			return nil, fmt.Errorf("store: notification type %q does not match opened incident", n.Type)
		}
		if n.CurrentStatus != state.Down {
			return nil, fmt.Errorf("store: opened notification requires current status DOWN, got %q", n.CurrentStatus)
		}
	case state.EventIncidentResolved:
		if n.Type != NotificationIncidentResolved {
			return nil, fmt.Errorf("store: notification type %q does not match resolved incident", n.Type)
		}
		if n.PreviousStatus != state.Down || n.CurrentStatus != state.Up {
			return nil, fmt.Errorf("store: resolved notification requires DOWN to UP, got %q to %q",
				n.PreviousStatus, n.CurrentStatus)
		}
	default:
		return nil, errors.New("store: notification requires an incident event")
	}
	if !n.PreviousStatus.Valid() || !n.CurrentStatus.Valid() {
		return nil, fmt.Errorf("store: notification has invalid status transition %q to %q",
			n.PreviousStatus, n.CurrentStatus)
	}

	seen := make(map[string]struct{}, len(n.ChannelIDs))
	ids := make([]string, 0, len(n.ChannelIDs))
	for _, raw := range n.ChannelIDs {
		id := strings.TrimSpace(raw)
		if id == "" {
			return nil, errors.New("store: notification channel ID must not be empty")
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return nil, errors.New("store: notification requires at least one channel")
	}
	return ids, nil
}

// insertNotification writes the event and one delivery per channel inside the
// caller's transaction. Any failure rolls back the incident transition too.
func insertNotification(
	ctx context.Context,
	tx *sql.Tx,
	n *Notification,
	channelIDs []string,
	monitorID string,
	incidentID int64,
	occurredAt time.Time,
) error {
	payload, err := buildNotificationPayload(n, monitorID, incidentID, occurredAt)
	if err != nil {
		return err
	}

	res, err := tx.ExecContext(ctx, `
		INSERT INTO notification_events
			(event_type, monitor_id, incident_id, occurred_at,
			 payload_version, payload_json, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		string(n.Type), monitorID, incidentID, occurredAt.UnixMilli(),
		notificationPayloadVersion, string(payload), occurredAt.UnixMilli(),
	)
	if err != nil {
		return fmt.Errorf("store: insert notification event: %w", err)
	}
	eventID, err := res.LastInsertId()
	if err != nil {
		return fmt.Errorf("store: notification event ID: %w", err)
	}

	for _, channelID := range channelIDs {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO notification_deliveries
				(event_id, channel_id, status, attempts, next_attempt_at, updated_at)
			VALUES (?, ?, 'PENDING', 0, ?, ?)`,
			eventID, channelID, occurredAt.UnixMilli(), occurredAt.UnixMilli(),
		); err != nil {
			return fmt.Errorf("store: insert notification delivery for %q: %w", channelID, err)
		}
	}
	return nil
}

func buildNotificationPayload(n *Notification, monitorID string, incidentID int64, occurredAt time.Time) ([]byte, error) {
	if !n.Type.valid() {
		return nil, fmt.Errorf("store: unknown notification type %q", n.Type)
	}
	if monitorID == "" {
		return nil, errors.New("store: notification monitor ID must not be empty")
	}
	if incidentID <= 0 {
		return nil, errors.New("store: notification incident ID must be positive")
	}

	name := truncateText(sanitizeText(n.MonitorName), maxNotificationNameRunes)
	if name == "" {
		// The decoder requires a display name. Config defaults it to the
		// monitor ID, but an explicitly empty YAML name must not produce an
		// undeliverable payload.
		name = monitorID
	}

	payload := notificationPayload{
		Version:    notificationPayloadVersion,
		EventID:    FormatEventID(n.Type, incidentID),
		Event:      string(n.Type),
		OccurredAt: occurredAt.UTC().Truncate(time.Millisecond).Format(time.RFC3339Nano),
		Monitor: notificationMonitor{
			ID:   monitorID,
			Name: name,
		},
		Incident: notificationIncident{ID: incidentID},
		Status: notificationStatus{
			Previous: string(n.PreviousStatus),
			Current:  string(n.CurrentStatus),
		},
		Summary: truncateText(sanitizeText(n.Summary), maxNotificationSummaryRunes),
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("store: marshal notification payload: %w", err)
	}
	if len(body) > maxNotificationPayloadBytes {
		return nil, fmt.Errorf("store: notification payload is %d bytes, limit is %d",
			len(body), maxNotificationPayloadBytes)
	}
	return body, nil
}

// ClaimDeliveries atomically leases up to limit due PENDING deliveries whose
// channel is currently enabled. Claiming pushes next_attempt_at to the lease
// expiry so the row cannot be selected again until the lease expires. Attempts
// are not incremented here; only a definitive result consumes a retry.
func (s *Store) ClaimDeliveries(
	ctx context.Context,
	now time.Time,
	limit int,
	lease time.Duration,
	enabledChannelIDs []string,
) ([]ClaimedDelivery, error) {
	if now.IsZero() {
		return nil, errors.New("store: claim time is required")
	}
	if lease <= 0 {
		return nil, errors.New("store: lease duration must be positive")
	}
	if limit <= 0 || len(enabledChannelIDs) == 0 {
		return nil, nil
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("store: begin claim: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	placeholders, args := channelPlaceholders(enabledChannelIDs)
	queryArgs := make([]any, 0, len(args)+3)
	queryArgs = append(queryArgs, now.UnixMilli(), now.UnixMilli())
	queryArgs = append(queryArgs, args...)
	queryArgs = append(queryArgs, limit)

	rows, err := tx.QueryContext(ctx, `
		SELECT d.event_id, d.channel_id, d.attempts,
		       e.event_type, e.monitor_id, e.incident_id, e.occurred_at, e.payload_json
		FROM notification_deliveries AS d
		JOIN notification_events AS e ON e.id = d.event_id
		WHERE d.status = 'PENDING'
		  AND d.next_attempt_at <= ?
		  AND (d.lease_owner IS NULL OR d.lease_expires_at IS NULL OR d.lease_expires_at <= ?)
		  AND d.channel_id IN (`+placeholders+`)
		ORDER BY d.next_attempt_at ASC, d.event_id ASC, d.channel_id ASC
		LIMIT ?`, queryArgs...)
	if err != nil {
		return nil, fmt.Errorf("store: select due deliveries: %w", err)
	}

	var candidates []ClaimedDelivery
	for rows.Next() {
		var (
			c          ClaimedDelivery
			eventType  string
			occurredAt int64
		)
		if err := rows.Scan(
			&c.EventID, &c.ChannelID, &c.Attempts,
			&eventType, &c.MonitorID, &c.IncidentID, &occurredAt, &c.Payload,
		); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("store: scan due delivery: %w", err)
		}
		c.EventType = NotificationType(eventType)
		c.OccurredAt = time.UnixMilli(occurredAt).UTC()
		candidates = append(candidates, c)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, fmt.Errorf("store: select due deliveries: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("store: close due deliveries: %w", err)
	}

	expiry := now.Add(lease)
	claimed := make([]ClaimedDelivery, 0, len(candidates))
	for _, c := range candidates {
		owner, err := newLeaseOwner()
		if err != nil {
			return nil, fmt.Errorf("store: generate lease owner: %w", err)
		}
		res, err := tx.ExecContext(ctx, `
			UPDATE notification_deliveries
			SET lease_owner = ?, lease_expires_at = ?, next_attempt_at = ?, updated_at = ?
			WHERE event_id = ? AND channel_id = ?
			  AND status = 'PENDING'
			  AND (lease_owner IS NULL OR lease_expires_at IS NULL OR lease_expires_at <= ?)`,
			owner, expiry.UnixMilli(), expiry.UnixMilli(), now.UnixMilli(),
			c.EventID, c.ChannelID, now.UnixMilli(),
		)
		if err != nil {
			return nil, fmt.Errorf("store: lease delivery: %w", err)
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return nil, fmt.Errorf("store: lease delivery: %w", err)
		}
		if affected != 1 {
			// Another dispatcher won the row between select and update.
			continue
		}
		c.Owner = owner
		claimed = append(claimed, c)
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("store: commit claim: %w", err)
	}
	return claimed, nil
}

// RenewLease extends a live lease only while owner still owns the row.
func (s *Store) RenewLease(
	ctx context.Context,
	eventID int64,
	channelID, owner string,
	newExpiry, now time.Time,
) (bool, error) {
	if err := validateDeliveryKey(eventID, channelID, owner); err != nil {
		return false, err
	}
	if newExpiry.IsZero() || now.IsZero() {
		return false, errors.New("store: lease renewal time is required")
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE notification_deliveries
		SET lease_expires_at = ?, next_attempt_at = ?, updated_at = ?
		WHERE event_id = ? AND channel_id = ? AND lease_owner = ? AND status = 'PENDING'`,
		newExpiry.UnixMilli(), newExpiry.UnixMilli(), now.UnixMilli(),
		eventID, channelID, owner,
	)
	if err != nil {
		return false, fmt.Errorf("store: renew lease: %w", err)
	}
	return rowsAffectedOne(res)
}

// ReleaseDelivery releases an unstarted claim without consuming an attempt.
// The row stays PENDING and becomes due immediately, so a later dispatcher
// run can claim it again; attempts and last_error are left untouched. Stale
// owners cannot release a claim that now belongs to another worker.
func (s *Store) ReleaseDelivery(
	ctx context.Context,
	eventID int64,
	channelID, owner string,
	now time.Time,
) (bool, error) {
	if err := validateDeliveryKey(eventID, channelID, owner); err != nil {
		return false, err
	}
	if now.IsZero() {
		return false, errors.New("store: delivery release time is required")
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE notification_deliveries
		SET next_attempt_at = ?, updated_at = ?,
		    lease_owner = NULL, lease_expires_at = NULL
		WHERE event_id = ? AND channel_id = ? AND lease_owner = ? AND status = 'PENDING'`,
		now.UnixMilli(), now.UnixMilli(), eventID, channelID, owner,
	)
	if err != nil {
		return false, fmt.Errorf("store: release delivery claim: %w", err)
	}
	return rowsAffectedOne(res)
}

// MarkDelivered records a successful delivery. It fails when owner no longer
// holds the lease, so a stale worker cannot overwrite newer state.
func (s *Store) MarkDelivered(
	ctx context.Context,
	eventID int64,
	channelID, owner string,
	at time.Time,
) (bool, error) {
	if err := validateDeliveryKey(eventID, channelID, owner); err != nil {
		return false, err
	}
	if at.IsZero() {
		return false, errors.New("store: delivery time is required")
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE notification_deliveries
		SET status = 'DELIVERED', delivered_at = ?, last_error = NULL,
		    lease_owner = NULL, lease_expires_at = NULL, updated_at = ?
		WHERE event_id = ? AND channel_id = ? AND lease_owner = ? AND status = 'PENDING'`,
		at.UnixMilli(), at.UnixMilli(), eventID, channelID, owner,
	)
	if err != nil {
		return false, fmt.Errorf("store: mark delivery delivered: %w", err)
	}
	return rowsAffectedOne(res)
}

// RescheduleDelivery records a retryable failure and releases the lease.
func (s *Store) RescheduleDelivery(
	ctx context.Context,
	eventID int64,
	channelID, owner string,
	attempt int,
	next, now time.Time,
	reason string,
) (bool, error) {
	if err := validateDeliveryKey(eventID, channelID, owner); err != nil {
		return false, err
	}
	if attempt < 1 {
		return false, errors.New("store: delivery attempt must be at least 1")
	}
	if next.IsZero() || now.IsZero() {
		return false, errors.New("store: delivery reschedule time is required")
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE notification_deliveries
		SET attempts = ?, next_attempt_at = ?, last_error = ?,
		    lease_owner = NULL, lease_expires_at = NULL, updated_at = ?
		WHERE event_id = ? AND channel_id = ? AND lease_owner = ? AND status = 'PENDING'`,
		attempt, next.UnixMilli(), sanitizeDeliveryError(reason), now.UnixMilli(),
		eventID, channelID, owner,
	)
	if err != nil {
		return false, fmt.Errorf("store: reschedule delivery: %w", err)
	}
	return rowsAffectedOne(res)
}

// FailDelivery records a terminal failure and releases the lease.
func (s *Store) FailDelivery(
	ctx context.Context,
	eventID int64,
	channelID, owner string,
	attempt int,
	now time.Time,
	reason string,
) (bool, error) {
	if err := validateDeliveryKey(eventID, channelID, owner); err != nil {
		return false, err
	}
	if attempt < 0 {
		return false, errors.New("store: delivery attempt must not be negative")
	}
	if now.IsZero() {
		return false, errors.New("store: delivery failure time is required")
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE notification_deliveries
		SET status = 'FAILED', attempts = ?, last_error = ?,
		    lease_owner = NULL, lease_expires_at = NULL, updated_at = ?
		WHERE event_id = ? AND channel_id = ? AND lease_owner = ? AND status = 'PENDING'`,
		attempt, sanitizeDeliveryError(reason), now.UnixMilli(),
		eventID, channelID, owner,
	)
	if err != nil {
		return false, fmt.Errorf("store: fail delivery: %w", err)
	}
	return rowsAffectedOne(res)
}

// ReconcileChannels marks PENDING deliveries for channels that are no longer
// configured as terminal failures. Channels that are still configured but
// disabled are deliberately left PENDING so they resume when re-enabled.
// DELIVERED and FAILED rows are never touched.
func (s *Store) ReconcileChannels(
	ctx context.Context,
	configuredChannelIDs []string,
	now time.Time,
) (int64, error) {
	if now.IsZero() {
		return 0, errors.New("store: reconcile time is required")
	}
	reason := sanitizeDeliveryError("channel is no longer configured")

	var (
		res sql.Result
		err error
	)
	if len(configuredChannelIDs) == 0 {
		res, err = s.db.ExecContext(ctx, `
			UPDATE notification_deliveries
			SET status = 'FAILED', last_error = ?,
			    lease_owner = NULL, lease_expires_at = NULL, updated_at = ?
			WHERE status = 'PENDING'`, reason, now.UnixMilli())
	} else {
		placeholders, ids := channelPlaceholders(configuredChannelIDs)
		args := make([]any, 0, len(ids)+2)
		args = append(args, reason, now.UnixMilli())
		args = append(args, ids...)
		res, err = s.db.ExecContext(ctx, `
			UPDATE notification_deliveries
			SET status = 'FAILED', last_error = ?,
			    lease_owner = NULL, lease_expires_at = NULL, updated_at = ?
			WHERE status = 'PENDING' AND channel_id NOT IN (`+placeholders+`)`, args...)
	}
	if err != nil {
		return 0, fmt.Errorf("store: reconcile notification channels: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("store: reconcile notification channels: %w", err)
	}
	return affected, nil
}

// PruneNotifications deletes events older than cutoff whose deliveries are all
// terminal. PENDING deliveries are never removed. Deliveries are deleted by the
// ON DELETE CASCADE foreign key.
func (s *Store) PruneNotifications(ctx context.Context, terminalBefore time.Time) (int64, error) {
	if terminalBefore.IsZero() {
		return 0, errors.New("store: prune cutoff is required")
	}
	res, err := s.db.ExecContext(ctx, `
		DELETE FROM notification_events
		WHERE created_at < ?
		  AND NOT EXISTS (
		      SELECT 1 FROM notification_deliveries AS d
		      WHERE d.event_id = notification_events.id AND d.status = 'PENDING'
		  )`, terminalBefore.UnixMilli())
	if err != nil {
		return 0, fmt.Errorf("store: prune notifications: %w", err)
	}
	deleted, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("store: prune notifications: %w", err)
	}
	return deleted, nil
}

func validateDeliveryKey(eventID int64, channelID, owner string) error {
	if eventID <= 0 {
		return errors.New("store: delivery event ID must be positive")
	}
	if strings.TrimSpace(channelID) == "" {
		return errors.New("store: delivery channel ID must not be empty")
	}
	if strings.TrimSpace(owner) == "" {
		return errors.New("store: delivery lease owner must not be empty")
	}
	return nil
}

func rowsAffectedOne(res sql.Result) (bool, error) {
	affected, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return affected == 1, nil
}

func channelPlaceholders(ids []string) (string, []any) {
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	args := make([]any, 0, len(ids))
	for _, id := range ids {
		args = append(args, id)
	}
	return placeholders, args
}

func newLeaseOwner() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}

// sanitizeText removes C0/C1 control characters and folds newlines and tabs to
// spaces. JSON would escape them, but plain-text channels render them, so the
// outbox stores only safe text.
func sanitizeText(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t' || r == '\r':
			return ' '
		case r < 0x20:
			return -1
		case r >= 0x7f && r <= 0x9f:
			return -1
		default:
			return r
		}
	}, s)
	return strings.TrimSpace(s)
}

func truncateText(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	return string([]rune(s)[:maxRunes])
}

func sanitizeDeliveryError(s string) string {
	return truncateText(sanitizeText(s), maxDeliveryErrorRunes)
}

// FormatEventID is exposed for tests and for callers that need the stable
// receiver-side deduplication key without decoding the payload.
func FormatEventID(eventType NotificationType, incidentID int64) string {
	return fmt.Sprintf(notificationEventIDFormatting, eventType, incidentID)
}
