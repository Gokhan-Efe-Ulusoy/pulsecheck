package store

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/config"
	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/state"
)

func syncOne(t *testing.T, s *Store, id string, at time.Time) {
	t.Helper()
	if _, err := s.SyncConfig(context.Background(), []config.Monitor{
		testMonitor(id, "https://example.com/"+id, true),
	}, at); err != nil {
		t.Fatalf("SyncConfig: %v", err)
	}
}

func openIncident(t *testing.T, s *Store, id string, at time.Time) int64 {
	t.Helper()
	if err := s.ApplyOutcome(context.Background(), Outcome{
		Result:   failureResult(id, at),
		Snapshot: state.Snapshot{Status: state.Down, ConsecutiveFailures: 2},
		Incident: state.EventIncidentOpened,
		Cause:    "connection refused",
		Now:      at,
	}); err != nil {
		t.Fatalf("ApplyOutcome open: %v", err)
	}
	return openIncidentID(t, s, id)
}

func openIncidentWithNotification(t *testing.T, s *Store, id string, channels []string, at time.Time) int64 {
	t.Helper()
	if err := s.ApplyOutcome(context.Background(), Outcome{
		Result:   failureResult(id, at),
		Snapshot: state.Snapshot{Status: state.Down, ConsecutiveFailures: 2},
		Incident: state.EventIncidentOpened,
		Cause:    "connection refused",
		Now:      at,
		Notification: &Notification{
			Type:           NotificationIncidentOpened,
			MonitorName:    "API Health",
			PreviousStatus: state.Up,
			CurrentStatus:  state.Down,
			Summary:        "connection refused",
			ChannelIDs:     channels,
		},
	}); err != nil {
		t.Fatalf("ApplyOutcome open with notification: %v", err)
	}
	return openIncidentID(t, s, id)
}

func resolveWithNotification(t *testing.T, s *Store, id string, channels []string, at time.Time) int64 {
	t.Helper()
	if err := s.ApplyOutcome(context.Background(), Outcome{
		Result:   upResult(id, at),
		Snapshot: state.Snapshot{Status: state.Up, ConsecutiveSuccesses: 2},
		Incident: state.EventIncidentResolved,
		Now:      at,
		Notification: &Notification{
			Type:           NotificationIncidentResolved,
			MonitorName:    "API Health",
			PreviousStatus: state.Down,
			CurrentStatus:  state.Up,
			ChannelIDs:     channels,
		},
	}); err != nil {
		t.Fatalf("ApplyOutcome resolve with notification: %v", err)
	}
	var incidentID int64
	if err := s.db.QueryRow(`
		SELECT id FROM incidents
		WHERE monitor_id = ? AND resolved_at IS NOT NULL
		ORDER BY resolved_at DESC LIMIT 1`, id).Scan(&incidentID); err != nil {
		t.Fatalf("resolved incident ID: %v", err)
	}
	return incidentID
}

func openIncidentID(t *testing.T, s *Store, id string) int64 {
	t.Helper()
	var incidentID int64
	if err := s.db.QueryRow(`
		SELECT id FROM incidents
		WHERE monitor_id = ? AND resolved_at IS NULL`, id).Scan(&incidentID); err != nil {
		t.Fatalf("open incident ID: %v", err)
	}
	return incidentID
}

func insertEvent(t *testing.T, s *Store, monitorID string, incidentID int64, eventType NotificationType, at time.Time) int64 {
	t.Helper()
	res, err := s.db.Exec(`
		INSERT INTO notification_events
			(event_type, monitor_id, incident_id, occurred_at, payload_version, payload_json, created_at)
		VALUES (?, ?, ?, ?, 1, '{"version":1}', ?)`,
		string(eventType), monitorID, incidentID, at.UnixMilli(), at.UnixMilli())
	if err != nil {
		t.Fatalf("insert notification event: %v", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func insertDelivery(t *testing.T, s *Store, eventID int64, channelID string, status DeliveryStatus, at time.Time) {
	t.Helper()
	if _, err := s.db.Exec(`
		INSERT INTO notification_deliveries
			(event_id, channel_id, status, attempts, next_attempt_at, updated_at)
		VALUES (?, ?, ?, 0, ?, ?)`,
		eventID, channelID, string(status), at.UnixMilli(), at.UnixMilli()); err != nil {
		t.Fatalf("insert notification delivery: %v", err)
	}
}

func insertResolvedIncident(t *testing.T, s *Store, monitorID string, at time.Time) int64 {
	t.Helper()
	res, err := s.db.Exec(`
		INSERT INTO incidents
			(monitor_id, started_at, resolved_at, cause, resolution, created_at)
		VALUES (?, ?, ?, 'x', 'recovered', ?)`,
		monitorID, at.UnixMilli(), at.UnixMilli(), at.UnixMilli())
	if err != nil {
		t.Fatalf("insert resolved incident: %v", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func deliveryStatus(t *testing.T, s *Store, eventID int64, channelID string) (DeliveryStatus, int, *string, *string) {
	t.Helper()
	var (
		status    string
		attempts  int
		lease     *string
		lastError *string
	)
	if err := s.db.QueryRow(`
		SELECT status, attempts, lease_owner, last_error
		FROM notification_deliveries
		WHERE event_id = ? AND channel_id = ?`, eventID, channelID).
		Scan(&status, &attempts, &lease, &lastError); err != nil {
		t.Fatalf("read delivery: %v", err)
	}
	return DeliveryStatus(status), attempts, lease, lastError
}

func TestApplyOutcomeEnqueuesNotificationAtomically(t *testing.T) {
	s := openClean(t)
	syncOne(t, s, "api", testNow)
	incidentID := openIncidentWithNotification(t, s, "api", []string{"discord", "telegram"}, testNow.Add(time.Minute))

	if got := countRows(t, s, "incidents"); got != 1 {
		t.Fatalf("incidents = %d, want 1", got)
	}
	if got := countRows(t, s, "notification_events"); got != 1 {
		t.Fatalf("notification_events = %d, want 1", got)
	}
	if got := countRows(t, s, "notification_deliveries"); got != 2 {
		t.Fatalf("notification_deliveries = %d, want 2", got)
	}

	var (
		eventType   string
		monitorID   string
		eventInc    int64
		occurredAt  int64
		payloadJSON string
	)
	if err := s.db.QueryRow(`
		SELECT event_type, monitor_id, incident_id, occurred_at, payload_json
		FROM notification_events`).
		Scan(&eventType, &monitorID, &eventInc, &occurredAt, &payloadJSON); err != nil {
		t.Fatal(err)
	}
	if eventType != string(NotificationIncidentOpened) {
		t.Errorf("event_type = %q, want %q", eventType, NotificationIncidentOpened)
	}
	if monitorID != "api" || eventInc != incidentID {
		t.Errorf("event monitor/incident = %q/%d, want api/%d", monitorID, eventInc, incidentID)
	}
	if occurredAt != testNow.Add(time.Minute).UnixMilli() {
		t.Errorf("occurred_at = %d, want %d", occurredAt, testNow.Add(time.Minute).UnixMilli())
	}

	var payload notificationPayload
	if err := json.Unmarshal([]byte(payloadJSON), &payload); err != nil {
		t.Fatalf("payload JSON: %v", err)
	}
	if payload.Version != notificationPayloadVersion {
		t.Errorf("payload version = %d, want %d", payload.Version, notificationPayloadVersion)
	}
	if want := FormatEventID(NotificationIncidentOpened, incidentID); payload.EventID != want {
		t.Errorf("event_id = %q, want %q", payload.EventID, want)
	}
	if payload.Event != string(NotificationIncidentOpened) {
		t.Errorf("event = %q", payload.Event)
	}
	if payload.Monitor.ID != "api" || payload.Monitor.Name != "API Health" {
		t.Errorf("monitor = %+v", payload.Monitor)
	}
	if payload.Incident.ID != incidentID {
		t.Errorf("incident = %d, want %d", payload.Incident.ID, incidentID)
	}
	if payload.Status.Previous != "UP" || payload.Status.Current != "DOWN" {
		t.Errorf("status = %+v, want UP/DOWN", payload.Status)
	}
	if payload.Summary != "connection refused" {
		t.Errorf("summary = %q", payload.Summary)
	}
	if strings.Contains(strings.ToLower(payloadJSON), "http") || strings.Contains(payloadJSON, "example.com") {
		t.Errorf("payload leaked a URL: %s", payloadJSON)
	}

	for _, channel := range []string{"discord", "telegram"} {
		status, attempts, lease, lastError := deliveryStatus(t, s, 1, channel)
		if status != DeliveryPending || attempts != 0 || lease != nil || lastError != nil {
			t.Errorf("delivery %q = %s/%d/%v/%v, want PENDING/0/nil/nil", channel, status, attempts, lease, lastError)
		}
	}
}

func TestApplyOutcomeResolvedEnqueuesNotification(t *testing.T) {
	s := openClean(t)
	syncOne(t, s, "api", testNow)
	incidentID := openIncident(t, s, "api", testNow.Add(time.Minute))
	resolvedID := resolveWithNotification(t, s, "api", []string{"ops"}, testNow.Add(2*time.Minute))
	if resolvedID != incidentID {
		t.Fatalf("resolved incident = %d, want %d", resolvedID, incidentID)
	}

	var eventType, payloadJSON string
	if err := s.db.QueryRow(`
		SELECT event_type, payload_json FROM notification_events
		WHERE event_type = 'incident.resolved'`).Scan(&eventType, &payloadJSON); err != nil {
		t.Fatal(err)
	}
	var payload notificationPayload
	if err := json.Unmarshal([]byte(payloadJSON), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.EventID != FormatEventID(NotificationIncidentResolved, incidentID) {
		t.Errorf("event_id = %q", payload.EventID)
	}
	if payload.Status.Previous != "DOWN" || payload.Status.Current != "UP" {
		t.Errorf("status = %+v, want DOWN/UP", payload.Status)
	}
	if payload.Summary != "" {
		t.Errorf("resolved summary = %q, want empty", payload.Summary)
	}
	if got := countRows(t, s, "notification_deliveries"); got != 1 {
		t.Errorf("notification_deliveries = %d, want 1", got)
	}
	if got := countRows(t, s, "check_results"); got != 2 {
		t.Errorf("check_results = %d, want 2", got)
	}
}

func TestApplyOutcomeResolveWithoutOpenIncidentFails(t *testing.T) {
	s := openClean(t)
	syncOne(t, s, "api", testNow)

	err := s.ApplyOutcome(context.Background(), Outcome{
		Result:   upResult("api", testNow.Add(time.Minute)),
		Snapshot: state.Snapshot{Status: state.Up, ConsecutiveSuccesses: 2},
		Incident: state.EventIncidentResolved,
		Now:      testNow.Add(time.Minute),
	})
	if err == nil || !strings.Contains(err.Error(), "no open incident") {
		t.Fatalf("err = %v, want no open incident", err)
	}
	if got := countRows(t, s, "check_results"); got != 0 {
		t.Errorf("check_results = %d after rollback, want 0", got)
	}
	if got := countRows(t, s, "incidents"); got != 0 {
		t.Errorf("incidents = %d, want 0", got)
	}
}

func TestApplyOutcomeNotificationRollsBackOnFailure(t *testing.T) {
	s := openClean(t)
	syncOne(t, s, "api", testNow)
	if _, err := s.db.Exec(`
		CREATE TRIGGER reject_notification_event
		BEFORE INSERT ON notification_events
		BEGIN
			SELECT RAISE(ABORT, 'forced outbox failure');
		END`); err != nil {
		t.Fatal(err)
	}

	err := s.ApplyOutcome(context.Background(), Outcome{
		Result:   failureResult("api", testNow.Add(time.Minute)),
		Snapshot: state.Snapshot{Status: state.Down, ConsecutiveFailures: 2},
		Incident: state.EventIncidentOpened,
		Cause:    "connection refused",
		Now:      testNow.Add(time.Minute),
		Notification: &Notification{
			Type:           NotificationIncidentOpened,
			MonitorName:    "API",
			PreviousStatus: state.Up,
			CurrentStatus:  state.Down,
			Summary:        "connection refused",
			ChannelIDs:     []string{"ops"},
		},
	})
	if err == nil || !strings.Contains(err.Error(), "forced outbox failure") {
		t.Fatalf("err = %v, want forced outbox failure", err)
	}
	for _, table := range []string{"check_results", "incidents", "notification_events", "notification_deliveries"} {
		if got := countRows(t, s, table); got != 0 {
			t.Errorf("%s = %d after rollback, want 0", table, got)
		}
	}
}

func TestApplyOutcomeRejectsInvalidNotification(t *testing.T) {
	s := openClean(t)
	syncOne(t, s, "api", testNow)
	at := testNow.Add(time.Minute)

	tests := []struct {
		name  string
		event state.Event
		n     *Notification
	}{
		{
			name:  "none event",
			event: state.EventNone,
			n:     &Notification{Type: NotificationIncidentOpened, PreviousStatus: state.Up, CurrentStatus: state.Down, ChannelIDs: []string{"ops"}},
		},
		{
			name:  "type mismatch",
			event: state.EventIncidentOpened,
			n:     &Notification{Type: NotificationIncidentResolved, PreviousStatus: state.Down, CurrentStatus: state.Up, ChannelIDs: []string{"ops"}},
		},
		{
			name:  "opened wrong status",
			event: state.EventIncidentOpened,
			n:     &Notification{Type: NotificationIncidentOpened, PreviousStatus: state.Up, CurrentStatus: state.Up, ChannelIDs: []string{"ops"}},
		},
		{
			name:  "resolved wrong transition",
			event: state.EventIncidentResolved,
			n:     &Notification{Type: NotificationIncidentResolved, PreviousStatus: state.Up, CurrentStatus: state.Up, ChannelIDs: []string{"ops"}},
		},
		{
			name:  "no channels",
			event: state.EventIncidentOpened,
			n:     &Notification{Type: NotificationIncidentOpened, PreviousStatus: state.Up, CurrentStatus: state.Down},
		},
		{
			name:  "empty channel",
			event: state.EventIncidentOpened,
			n:     &Notification{Type: NotificationIncidentOpened, PreviousStatus: state.Up, CurrentStatus: state.Down, ChannelIDs: []string{" "}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := s.ApplyOutcome(context.Background(), Outcome{
				Result:       failureResult("api", at),
				Snapshot:     state.Snapshot{Status: state.Down, ConsecutiveFailures: 2},
				Incident:     tt.event,
				Now:          at,
				Notification: tt.n,
			})
			if err == nil {
				t.Fatal("invalid notification accepted")
			}
		})
	}
	if got := countRows(t, s, "check_results"); got != 0 {
		t.Errorf("check_results = %d, want 0", got)
	}
	if got := countRows(t, s, "notification_events"); got != 0 {
		t.Errorf("notification_events = %d, want 0", got)
	}
}

func TestNotificationPayloadTruncatesAndStripsControl(t *testing.T) {
	s := openClean(t)
	syncOne(t, s, "api", testNow)
	name := strings.Repeat("n", 500) + "\x00\x07"
	summary := strings.Repeat("s", 3000) + "\x01\n"

	if err := s.ApplyOutcome(context.Background(), Outcome{
		Result:   failureResult("api", testNow.Add(time.Minute)),
		Snapshot: state.Snapshot{Status: state.Down, ConsecutiveFailures: 2},
		Incident: state.EventIncidentOpened,
		Cause:    "connection refused",
		Now:      testNow.Add(time.Minute),
		Notification: &Notification{
			Type:           NotificationIncidentOpened,
			MonitorName:    name,
			PreviousStatus: state.Up,
			CurrentStatus:  state.Down,
			Summary:        summary,
			ChannelIDs:     []string{"ops"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	var payloadJSON string
	if err := s.db.QueryRow(`SELECT payload_json FROM notification_events`).Scan(&payloadJSON); err != nil {
		t.Fatal(err)
	}
	var payload notificationPayload
	if err := json.Unmarshal([]byte(payloadJSON), &payload); err != nil {
		t.Fatal(err)
	}
	if got := utf8.RuneCountInString(payload.Monitor.Name); got != maxNotificationNameRunes {
		t.Errorf("name runes = %d, want %d", got, maxNotificationNameRunes)
	}
	if got := utf8.RuneCountInString(payload.Summary); got != maxNotificationSummaryRunes {
		t.Errorf("summary runes = %d, want %d", got, maxNotificationSummaryRunes)
	}
	for _, text := range []string{payload.Monitor.Name, payload.Summary} {
		for _, r := range text {
			if r < 0x20 || (r >= 0x7f && r <= 0x9f) {
				t.Fatalf("control character %U survived sanitization", r)
			}
		}
	}
}

func TestBuildNotificationPayloadFallsBackToMonitorID(t *testing.T) {
	body, err := buildNotificationPayload(&Notification{
		Type:           NotificationIncidentOpened,
		MonitorName:    "   ",
		PreviousStatus: state.Up,
		CurrentStatus:  state.Down,
	}, "api", 7, testNow)
	if err != nil {
		t.Fatalf("buildNotificationPayload: %v", err)
	}
	var payload notificationPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("payload JSON: %v", err)
	}
	if payload.Monitor.Name != "api" {
		t.Errorf("monitor name = %q, want the monitor ID", payload.Monitor.Name)
	}
}

func TestClaimDeliveriesLeasesAndExcludesActive(t *testing.T) {
	s := openClean(t)
	syncOne(t, s, "api", testNow)
	at := testNow.Add(time.Minute)
	openIncidentWithNotification(t, s, "api", []string{"a", "b"}, at)

	now := at.Add(time.Second)
	claimed, err := s.ClaimDeliveries(context.Background(), now, 10, time.Minute, []string{"a", "b"})
	if err != nil {
		t.Fatalf("ClaimDeliveries: %v", err)
	}
	if len(claimed) != 2 {
		t.Fatalf("claimed = %d, want 2", len(claimed))
	}
	owners := map[string]bool{}
	for _, c := range claimed {
		if c.Owner == "" {
			t.Errorf("delivery %q has no owner", c.ChannelID)
		}
		if len(c.Payload) == 0 {
			t.Errorf("delivery %q has no payload", c.ChannelID)
		}
		if c.EventType != NotificationIncidentOpened {
			t.Errorf("event type = %q", c.EventType)
		}
		owners[c.Owner] = true
	}
	if len(owners) != 2 {
		t.Errorf("owner tokens are not unique: %v", owners)
	}

	again, err := s.ClaimDeliveries(context.Background(), now, 10, time.Minute, []string{"a", "b"})
	if err != nil {
		t.Fatal(err)
	}
	if len(again) != 0 {
		t.Errorf("re-claimed active leases: %d", len(again))
	}
}

func TestClaimDeliveriesRecoversExpiredLease(t *testing.T) {
	s := openClean(t)
	syncOne(t, s, "api", testNow)
	at := testNow.Add(time.Minute)
	openIncidentWithNotification(t, s, "api", []string{"ops"}, at)

	first, err := s.ClaimDeliveries(context.Background(), at, 1, time.Minute, []string{"ops"})
	if err != nil || len(first) != 1 {
		t.Fatalf("first claim = %d, %v", len(first), err)
	}
	if ok, err := s.MarkDelivered(context.Background(), first[0].EventID, "ops", "wrong-owner", at.Add(time.Second)); err != nil || ok {
		t.Fatalf("stale mark = %v, %v; want false", ok, err)
	}

	second, err := s.ClaimDeliveries(context.Background(), at.Add(2*time.Minute), 1, time.Minute, []string{"ops"})
	if err != nil || len(second) != 1 {
		t.Fatalf("expired claim = %d, %v", len(second), err)
	}
	if second[0].Owner == first[0].Owner {
		t.Error("expired lease was not reassigned")
	}
	if ok, err := s.MarkDelivered(context.Background(), second[0].EventID, "ops", second[0].Owner, at.Add(2*time.Minute)); err != nil || !ok {
		t.Fatalf("new owner mark = %v, %v; want true", ok, err)
	}
}

func TestClaimDeliveriesSkipsDisabledChannels(t *testing.T) {
	s := openClean(t)
	syncOne(t, s, "api", testNow)
	at := testNow.Add(time.Minute)
	openIncidentWithNotification(t, s, "api", []string{"a", "b"}, at)

	claimed, err := s.ClaimDeliveries(context.Background(), at, 10, time.Minute, []string{"a"})
	if err != nil || len(claimed) != 1 {
		t.Fatalf("claim a = %d, %v", len(claimed), err)
	}
	if claimed[0].ChannelID != "a" {
		t.Errorf("claimed %q, want a", claimed[0].ChannelID)
	}
	status, _, lease, _ := deliveryStatus(t, s, claimed[0].EventID, "b")
	if status != DeliveryPending || lease != nil {
		t.Errorf("disabled channel b = %s/%v, want PENDING/nil", status, lease)
	}

	claimed, err = s.ClaimDeliveries(context.Background(), at, 10, time.Minute, []string{"b"})
	if err != nil || len(claimed) != 1 {
		t.Fatalf("claim b = %d, %v", len(claimed), err)
	}
	if claimed[0].ChannelID != "b" {
		t.Errorf("claimed %q, want b", claimed[0].ChannelID)
	}

	claimed, err = s.ClaimDeliveries(context.Background(), at, 10, time.Minute, nil)
	if err != nil || len(claimed) != 0 {
		t.Fatalf("claim with no enabled channels = %d, %v", len(claimed), err)
	}
}

func TestRenewLeaseOwnership(t *testing.T) {
	s := openClean(t)
	syncOne(t, s, "api", testNow)
	at := testNow.Add(time.Minute)
	openIncidentWithNotification(t, s, "api", []string{"ops"}, at)

	claimed, err := s.ClaimDeliveries(context.Background(), at, 1, time.Minute, []string{"ops"})
	if err != nil || len(claimed) != 1 {
		t.Fatalf("claim = %d, %v", len(claimed), err)
	}
	c := claimed[0]

	if ok, err := s.RenewLease(context.Background(), c.EventID, c.ChannelID, "wrong", at.Add(2*time.Minute), at); err != nil || ok {
		t.Fatalf("wrong owner renew = %v, %v; want false", ok, err)
	}
	if ok, err := s.RenewLease(context.Background(), c.EventID, c.ChannelID, c.Owner, at.Add(5*time.Minute), at); err != nil || !ok {
		t.Fatalf("renew = %v, %v; want true", ok, err)
	}

	// The original lease would have expired at +1m; the renewal keeps it live.
	if got, err := s.ClaimDeliveries(context.Background(), at.Add(2*time.Minute), 1, time.Minute, []string{"ops"}); err != nil || len(got) != 0 {
		t.Fatalf("claimed during renewed lease = %d, %v", len(got), err)
	}
	if got, err := s.ClaimDeliveries(context.Background(), at.Add(6*time.Minute), 1, time.Minute, []string{"ops"}); err != nil || len(got) != 1 {
		t.Fatalf("claimed after renewal expiry = %d, %v", len(got), err)
	}
}

func TestReleaseDeliveryClearsLeaseWithoutConsumingAttempt(t *testing.T) {
	s := openClean(t)
	syncOne(t, s, "api", testNow)
	at := testNow.Add(time.Minute)
	openIncidentWithNotification(t, s, "api", []string{"a", "b"}, at)

	claimed, err := s.ClaimDeliveries(context.Background(), at, 10, time.Minute, []string{"a", "b"})
	if err != nil || len(claimed) != 2 {
		t.Fatalf("claim = %d, %v", len(claimed), err)
	}
	byChannel := map[string]ClaimedDelivery{}
	for _, c := range claimed {
		byChannel[c.ChannelID] = c
	}
	a, b := byChannel["a"], byChannel["b"]

	if ok, err := s.ReleaseDelivery(context.Background(), a.EventID, "a", "wrong-owner", at); err != nil || ok {
		t.Fatalf("stale release = %v, %v; want false", ok, err)
	}
	if ok, err := s.ReleaseDelivery(context.Background(), a.EventID, "a", a.Owner, at); err != nil || !ok {
		t.Fatalf("release = %v, %v; want true", ok, err)
	}
	status, attempts, lease, lastError := deliveryStatus(t, s, a.EventID, "a")
	if status != DeliveryPending || attempts != 0 || lease != nil || lastError != nil {
		t.Fatalf("released delivery = %s/%d/%v/%v, want PENDING/0/nil/nil", status, attempts, lease, lastError)
	}

	// The released row is due immediately at the same time it was released,
	// while the other lease remains active.
	again, err := s.ClaimDeliveries(context.Background(), at, 10, time.Minute, []string{"a", "b"})
	if err != nil || len(again) != 1 {
		t.Fatalf("re-claim = %d, %v; want only the released row", len(again), err)
	}
	if again[0].ChannelID != "a" || again[0].Attempts != 0 {
		t.Fatalf("re-claimed = %+v, want channel a with 0 attempts", again[0])
	}
	if ok, err := s.ReleaseDelivery(context.Background(), a.EventID, "a", a.Owner, at); err != nil || ok {
		t.Fatalf("old owner release after re-claim = %v, %v; want false", ok, err)
	}
	if status, _, lease, _ := deliveryStatus(t, s, b.EventID, "b"); status != DeliveryPending || lease == nil {
		t.Fatalf("untouched delivery b = %s/%v, want PENDING with its lease", status, lease)
	}
}

func TestRescheduleDeliverySanitizesAndReleases(t *testing.T) {
	s := openClean(t)
	syncOne(t, s, "api", testNow)
	at := testNow.Add(time.Minute)
	openIncidentWithNotification(t, s, "api", []string{"ops"}, at)

	claimed, err := s.ClaimDeliveries(context.Background(), at, 1, time.Minute, []string{"ops"})
	if err != nil || len(claimed) != 1 {
		t.Fatalf("claim = %d, %v", len(claimed), err)
	}
	c := claimed[0]
	reason := strings.Repeat("r", 1000) + "\x00\n"
	next := at.Add(30 * time.Second)
	if ok, err := s.RescheduleDelivery(context.Background(), c.EventID, c.ChannelID, c.Owner, 1, next, at, reason); err != nil || !ok {
		t.Fatalf("reschedule = %v, %v; want true", ok, err)
	}

	status, attempts, lease, lastError := deliveryStatus(t, s, c.EventID, c.ChannelID)
	if status != DeliveryPending || attempts != 1 || lease != nil {
		t.Errorf("delivery = %s/%d/%v, want PENDING/1/nil", status, attempts, lease)
	}
	if lastError == nil {
		t.Fatal("last_error not set")
	}
	if got := utf8.RuneCountInString(*lastError); got != maxDeliveryErrorRunes {
		t.Errorf("last_error runes = %d, want %d", got, maxDeliveryErrorRunes)
	}
	for _, r := range *lastError {
		if r < 0x20 || (r >= 0x7f && r <= 0x9f) {
			t.Fatalf("control character %U survived sanitization", r)
		}
	}

	if ok, err := s.RescheduleDelivery(context.Background(), c.EventID, c.ChannelID, c.Owner, 2, next, at, "again"); err != nil || ok {
		t.Fatalf("stale reschedule = %v, %v; want false", ok, err)
	}
	again, err := s.ClaimDeliveries(context.Background(), next.Add(time.Second), 1, time.Minute, []string{"ops"})
	if err != nil || len(again) != 1 {
		t.Fatalf("re-claim after reschedule = %d, %v", len(again), err)
	}
}

func TestFailDeliveryTerminal(t *testing.T) {
	s := openClean(t)
	syncOne(t, s, "api", testNow)
	at := testNow.Add(time.Minute)
	openIncidentWithNotification(t, s, "api", []string{"ops"}, at)

	claimed, err := s.ClaimDeliveries(context.Background(), at, 1, time.Minute, []string{"ops"})
	if err != nil || len(claimed) != 1 {
		t.Fatalf("claim = %d, %v", len(claimed), err)
	}
	c := claimed[0]
	if ok, err := s.FailDelivery(context.Background(), c.EventID, c.ChannelID, c.Owner, 5, at, "permanent 400"); err != nil || !ok {
		t.Fatalf("fail = %v, %v; want true", ok, err)
	}
	status, attempts, lease, lastError := deliveryStatus(t, s, c.EventID, c.ChannelID)
	if status != DeliveryFailed || attempts != 5 || lease != nil {
		t.Errorf("delivery = %s/%d/%v, want FAILED/5/nil", status, attempts, lease)
	}
	if lastError == nil || *lastError != "permanent 400" {
		t.Errorf("last_error = %v", lastError)
	}
	if got, err := s.ClaimDeliveries(context.Background(), at.Add(time.Hour), 1, time.Minute, []string{"ops"}); err != nil || len(got) != 0 {
		t.Fatalf("claimed FAILED delivery = %d, %v", len(got), err)
	}
	if ok, err := s.FailDelivery(context.Background(), c.EventID, c.ChannelID, c.Owner, 6, at, "again"); err != nil || ok {
		t.Fatalf("stale fail = %v, %v; want false", ok, err)
	}
}

func TestReconcileChannelsDisabledVsRemoved(t *testing.T) {
	s := openClean(t)
	syncOne(t, s, "api", testNow)
	at := testNow.Add(time.Minute)
	openIncidentWithNotification(t, s, "api", []string{"discord", "telegram", "webhook"}, at)

	// webhook is gone; discord and telegram are still configured (one may be
	// disabled, which is a config-level distinction the store cannot see).
	affected, err := s.ReconcileChannels(context.Background(), []string{"discord", "telegram"}, at)
	if err != nil {
		t.Fatal(err)
	}
	if affected != 1 {
		t.Errorf("reconciled = %d, want 1", affected)
	}
	if status, _, _, _ := deliveryStatus(t, s, 1, "webhook"); status != DeliveryFailed {
		t.Errorf("webhook = %s, want FAILED", status)
	}
	if status, _, _, _ := deliveryStatus(t, s, 1, "discord"); status != DeliveryPending {
		t.Errorf("discord = %s, want PENDING (configured)", status)
	}
	if status, _, _, _ := deliveryStatus(t, s, 1, "telegram"); status != DeliveryPending {
		t.Errorf("telegram = %s, want PENDING (configured)", status)
	}

	// Only telegram remains configured; discord is now removed and pending.
	if affected, err := s.ReconcileChannels(context.Background(), []string{"telegram"}, at); err != nil || affected != 1 {
		t.Fatalf("second reconcile = %d, %v; want 1", affected, err)
	}
	if status, _, _, _ := deliveryStatus(t, s, 1, "discord"); status != DeliveryFailed {
		t.Errorf("discord after removal = %s, want FAILED", status)
	}

	// Empty configuration removes the last channel.
	if affected, err := s.ReconcileChannels(context.Background(), nil, at); err != nil || affected != 1 {
		t.Fatalf("empty reconcile = %d, %v; want 1", affected, err)
	}
	if status, _, _, _ := deliveryStatus(t, s, 1, "telegram"); status != DeliveryFailed {
		t.Errorf("telegram after removal = %s, want FAILED", status)
	}

	// Re-running reconciliation must not touch terminal rows.
	if affected, err := s.ReconcileChannels(context.Background(), nil, at); err != nil || affected != 0 {
		t.Fatalf("idempotent reconcile = %d, %v; want 0", affected, err)
	}
}

func TestPruneNotificationsKeepsPending(t *testing.T) {
	s := openClean(t)
	monitorAt := insertMonitor(t, s, "api")
	old := time.UnixMilli(monitorAt).Add(-40 * 24 * time.Hour)
	recent := time.UnixMilli(monitorAt)

	inc1 := insertResolvedIncident(t, s, "api", old)
	ev1 := insertEvent(t, s, "api", inc1, NotificationIncidentOpened, old)
	insertDelivery(t, s, ev1, "pending", DeliveryPending, old)

	inc2 := insertResolvedIncident(t, s, "api", old)
	ev2 := insertEvent(t, s, "api", inc2, NotificationIncidentOpened, old)
	insertDelivery(t, s, ev2, "delivered", DeliveryDelivered, old)

	inc3 := insertResolvedIncident(t, s, "api", old)
	ev3 := insertEvent(t, s, "api", inc3, NotificationIncidentOpened, old)
	insertDelivery(t, s, ev3, "failed", DeliveryFailed, old)

	inc4 := insertResolvedIncident(t, s, "api", recent)
	ev4 := insertEvent(t, s, "api", inc4, NotificationIncidentOpened, recent)
	insertDelivery(t, s, ev4, "recent", DeliveryPending, recent)

	deleted, err := s.PruneNotifications(context.Background(), recent.Add(-24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if deleted != 2 {
		t.Errorf("deleted events = %d, want 2 (terminal only)", deleted)
	}
	if got := countRows(t, s, "notification_events"); got != 2 {
		t.Errorf("events = %d, want 2 (pending old + pending recent)", got)
	}
	if got := countRows(t, s, "notification_deliveries"); got != 2 {
		t.Errorf("deliveries = %d, want 2", got)
	}
	if status, _, _, _ := deliveryStatus(t, s, ev1, "pending"); status != DeliveryPending {
		t.Errorf("old pending was pruned")
	}
	if status, _, _, _ := deliveryStatus(t, s, ev4, "recent"); status != DeliveryPending {
		t.Errorf("recent pending was pruned")
	}
}

func TestPruneNotificationsRequiresCutoff(t *testing.T) {
	s := openClean(t)
	if _, err := s.PruneNotifications(context.Background(), time.Time{}); err == nil {
		t.Fatal("zero cutoff accepted")
	}
}

func TestClaimDeliveriesConcurrent(t *testing.T) {
	s := openClean(t)
	syncOne(t, s, "api", testNow)
	at := testNow.Add(time.Minute)
	channels := []string{"a", "b", "c", "d", "e"}
	openIncidentWithNotification(t, s, "api", channels, at)

	const callers = 10
	var (
		wg     sync.WaitGroup
		mu     sync.Mutex
		seen   = map[string]int{}
		errors = make(chan error, callers)
	)
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			claimed, err := s.ClaimDeliveries(context.Background(), at, 10, time.Minute, channels)
			if err != nil {
				errors <- err
				return
			}
			mu.Lock()
			for _, c := range claimed {
				seen[c.ChannelID]++
			}
			mu.Unlock()
		}()
	}
	wg.Wait()
	close(errors)
	for err := range errors {
		t.Errorf("concurrent claim: %v", err)
	}
	if len(seen) != 5 {
		t.Errorf("claimed %d distinct channels, want 5", len(seen))
	}
	for channel, count := range seen {
		if count != 1 {
			t.Errorf("channel %q claimed %d times, want once", channel, count)
		}
	}
}

func TestClaimDeliveriesRejectsInvalidArgs(t *testing.T) {
	s := openClean(t)
	ctx := context.Background()
	if _, err := s.ClaimDeliveries(ctx, time.Time{}, 1, time.Minute, []string{"a"}); err == nil {
		t.Error("zero now accepted")
	}
	if _, err := s.ClaimDeliveries(ctx, testNow, 1, 0, []string{"a"}); err == nil {
		t.Error("zero lease accepted")
	}
	if got, err := s.ClaimDeliveries(ctx, testNow, 0, time.Minute, []string{"a"}); err != nil || got != nil {
		t.Errorf("zero limit = %v, %v; want nil", got, err)
	}
}
