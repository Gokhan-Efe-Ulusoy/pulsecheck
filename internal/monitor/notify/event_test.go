package notify

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/state"
)

const openedPayload = `{"version":1,"event_id":"incident.opened:42","event":"incident.opened","occurred_at":"2026-12-15T10:00:00Z","monitor":{"id":"api","name":"API Health"},"incident":{"id":42},"status":{"previous":"UP","current":"DOWN"},"summary":"connection refused"}`

const resolvedPayload = `{"version":1,"event_id":"incident.resolved:43","event":"incident.resolved","occurred_at":"2026-12-15T11:02:03.456Z","monitor":{"id":"api","name":"API Health"},"incident":{"id":43},"status":{"previous":"DOWN","current":"UP"},"summary":""}`

func TestDecodeEventOpened(t *testing.T) {
	event, err := DecodeEvent([]byte(openedPayload))
	if err != nil {
		t.Fatalf("DecodeEvent: %v", err)
	}
	if event.Version != PayloadVersion {
		t.Errorf("version = %d, want %d", event.Version, PayloadVersion)
	}
	if event.ID != "incident.opened:42" {
		t.Errorf("event ID = %q", event.ID)
	}
	if event.Type != EventIncidentOpened {
		t.Errorf("type = %q", event.Type)
	}
	if !event.OccurredAt.Equal(time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)) {
		t.Errorf("occurred_at = %s", event.OccurredAt)
	}
	if event.Monitor.ID != "api" || event.Monitor.Name != "API Health" {
		t.Errorf("monitor = %+v", event.Monitor)
	}
	if event.Incident.ID != 42 {
		t.Errorf("incident = %d", event.Incident.ID)
	}
	if event.Status.Previous != state.Up || event.Status.Current != state.Down {
		t.Errorf("status = %+v", event.Status)
	}
	if event.Summary != "connection refused" {
		t.Errorf("summary = %q", event.Summary)
	}
}

func TestDecodeEventResolved(t *testing.T) {
	event, err := DecodeEvent([]byte(resolvedPayload))
	if err != nil {
		t.Fatalf("DecodeEvent: %v", err)
	}
	if event.Type != EventIncidentResolved {
		t.Errorf("type = %q", event.Type)
	}
	if event.Status.Previous != state.Down || event.Status.Current != state.Up {
		t.Errorf("status = %+v", event.Status)
	}
	if event.Summary != "" {
		t.Errorf("summary = %q, want empty", event.Summary)
	}
	if !event.OccurredAt.Equal(time.Date(2026, 12, 15, 11, 2, 3, 456_000_000, time.UTC)) {
		t.Errorf("occurred_at = %s", event.OccurredAt)
	}
}

func TestDecodeEventNormalizesOffset(t *testing.T) {
	payload := strings.Replace(openedPayload,
		`"2026-12-15T10:00:00Z"`, `"2026-12-15T12:00:00+02:00"`, 1)
	event, err := DecodeEvent([]byte(payload))
	if err != nil {
		t.Fatalf("DecodeEvent: %v", err)
	}
	if event.OccurredAt.Location() != time.UTC {
		t.Errorf("location = %s, want UTC", event.OccurredAt.Location())
	}
	if !event.OccurredAt.Equal(time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)) {
		t.Errorf("occurred_at = %s", event.OccurredAt)
	}
}

func TestDecodeEventRejectsInvalidPayloads(t *testing.T) {
	tooLongName := strings.Replace(openedPayload, "API Health", strings.Repeat("n", MaxMonitorNameRunes+1), 1)
	tooLongSummary := strings.Replace(openedPayload, "connection refused", strings.Repeat("s", MaxSummaryRunes+1), 1)
	longID := strings.Replace(openedPayload, `"api"`, `"`+strings.Repeat("i", maxMonitorIDRunes+1)+`"`, 1)
	oversized := `{"version":1,"summary":"` + strings.Repeat("x", MaxPayloadBytes) + `"}`
	secret := "super-secret-token-value"
	secretError := strings.Replace(openedPayload, "API Health", secret+`\u0007`, 1)

	tests := []struct {
		name    string
		payload string
		want    error
	}{
		{name: "empty", payload: ""},
		{name: "whitespace", payload: "   "},
		{name: "invalid JSON", payload: `{"version":`},
		{name: "trailing object", payload: openedPayload + ` {}`},
		{name: "trailing garbage", payload: openedPayload + ` x`},
		{name: "unknown field", payload: strings.Replace(openedPayload, `"summary"`, `"unexpected":1,"summary"`, 1)},
		{name: "unsupported version", payload: strings.Replace(openedPayload, `"version":1`, `"version":2`, 1), want: ErrUnsupportedVersion},
		{name: "missing version", payload: strings.Replace(openedPayload, `"version":1,`, ``, 1), want: ErrUnsupportedVersion},
		{name: "unknown event type", payload: strings.Replace(openedPayload, `incident.opened`, `incident.updated`, 2), want: ErrUnknownEventType},
		{name: "missing event id", payload: strings.Replace(openedPayload, `"event_id":"incident.opened:42",`, ``, 1)},
		{name: "mismatched event id", payload: strings.Replace(openedPayload, `incident.opened:42`, `incident.opened:99`, 1)},
		{name: "missing monitor id", payload: strings.Replace(openedPayload, `"id":"api"`, `"id":""`, 1)},
		{name: "missing monitor name", payload: strings.Replace(openedPayload, `"name":"API Health"`, `"name":""`, 1)},
		{name: "null monitor", payload: strings.Replace(openedPayload, `"monitor":{"id":"api","name":"API Health"}`, `"monitor":null`, 1)},
		{name: "monitor id too long", payload: longID},
		{name: "monitor name too long", payload: tooLongName},
		{name: "summary too long", payload: tooLongSummary},
		{name: "missing incident", payload: strings.Replace(openedPayload, `"incident":{"id":42}`, `"incident":{}`, 1)},
		{name: "zero incident", payload: strings.Replace(openedPayload, `"incident":{"id":42}`, `"incident":{"id":0}`, 1)},
		{name: "missing occurred at", payload: strings.Replace(openedPayload, `"occurred_at":"2026-12-15T10:00:00Z"`, `"occurred_at":""`, 1)},
		{name: "invalid occurred at", payload: strings.Replace(openedPayload, `"2026-12-15T10:00:00Z"`, `"yesterday"`, 1)},
		{name: "opened wrong transition", payload: strings.Replace(openedPayload, `"previous":"UP","current":"DOWN"`, `"previous":"UP","current":"UP"`, 1)},
		{name: "opened invalid status", payload: strings.Replace(openedPayload, `"previous":"UP"`, `"previous":"HTTP_ERROR"`, 1)},
		{name: "resolved wrong transition", payload: strings.Replace(resolvedPayload, `"previous":"DOWN","current":"UP"`, `"previous":"UP","current":"UP"`, 1)},
		{name: "control character in name", payload: strings.Replace(openedPayload, "API Health", `API\u0007Health`, 1)},
		{name: "control character in summary", payload: strings.Replace(openedPayload, "connection refused", `connection\nrefused`, 1)},
		{name: "oversized payload", payload: oversized},
		{name: "summary is not a string", payload: strings.Replace(openedPayload, `"summary":"connection refused"`, `"summary":5`, 1)},
		{name: "incident is not an integer", payload: strings.Replace(openedPayload, `"incident":{"id":42}`, `"incident":{"id":"42"}`, 1)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := DecodeEvent([]byte(tt.payload))
			if err == nil {
				t.Fatal("invalid payload accepted")
			}
			if tt.want != nil && !errors.Is(err, tt.want) {
				t.Fatalf("error = %v, want %v", err, tt.want)
			}
			if !strings.Contains(tt.name, "not a string") && strings.Contains(err.Error(), secret) {
				t.Fatalf("error leaked payload text: %v", err)
			}
		})
	}

	// The value itself must never be echoed by a validation error.
	if _, err := DecodeEvent([]byte(secretError)); err == nil {
		t.Fatal("oversized secret summary accepted")
	} else if strings.Contains(err.Error(), secret) {
		t.Fatalf("error leaked summary text: %v", err)
	}
}

func TestEventValidateRejectsBuiltEvent(t *testing.T) {
	valid := Event{
		Version:    PayloadVersion,
		ID:         "incident.opened:42",
		Type:       EventIncidentOpened,
		OccurredAt: time.Now().UTC(),
		Monitor:    Monitor{ID: "api", Name: "API"},
		Incident:   Incident{ID: 42},
		Status:     Status{Previous: state.Up, Current: state.Down},
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid event rejected: %v", err)
	}

	modified := valid
	modified.ID = "incident.opened:41"
	if err := modified.Validate(); !errors.Is(err, ErrInvalidPayload) {
		t.Fatalf("error = %v, want invalid payload", err)
	}

	modified = valid
	modified.Version = 2
	if err := modified.Validate(); !errors.Is(err, ErrUnsupportedVersion) {
		t.Fatalf("error = %v, want unsupported version", err)
	}

	modified = valid
	modified.Type = "incident.updated"
	if err := modified.Validate(); !errors.Is(err, ErrUnknownEventType) {
		t.Fatalf("error = %v, want unknown event", err)
	}
}

func TestEventPayloadRoundTrip(t *testing.T) {
	original, err := DecodeEvent([]byte(resolvedPayload))
	if err != nil {
		t.Fatalf("DecodeEvent: %v", err)
	}
	body, err := original.Payload()
	if err != nil {
		t.Fatalf("Payload: %v", err)
	}
	if len(body) > MaxPayloadBytes {
		t.Fatalf("payload is %d bytes, limit is %d", len(body), MaxPayloadBytes)
	}

	decoded, err := DecodeEvent(body)
	if err != nil {
		t.Fatalf("round-tripped payload is invalid: %v", err)
	}
	if decoded.ID != original.ID || decoded.Type != original.Type {
		t.Fatalf("identity = %+v, want %+v", decoded, original)
	}
	if decoded.Monitor != original.Monitor || decoded.Incident != original.Incident || decoded.Status != original.Status {
		t.Fatalf("metadata = %+v, want %+v", decoded, original)
	}
	if decoded.Summary != original.Summary || !decoded.OccurredAt.Equal(original.OccurredAt) {
		t.Fatalf("content = %+v, want %+v", decoded, original)
	}

	var raw map[string]any
	if err := json.Unmarshal(body, &raw); err != nil {
		t.Fatalf("payload JSON: %v", err)
	}
	if raw["version"] != float64(PayloadVersion) {
		t.Fatalf("version = %v, want %d", raw["version"], PayloadVersion)
	}
	if raw["event_id"] != original.ID || raw["event"] != string(original.Type) {
		t.Fatalf("payload identity = %v/%v", raw["event_id"], raw["event"])
	}
}

func TestEventPayloadRejectsInvalidEvent(t *testing.T) {
	if _, err := (Event{}).Payload(); err == nil {
		t.Fatal("zero event produced a payload")
	}

	invalid := Event{
		Version:    PayloadVersion,
		ID:         "incident.opened:41",
		Type:       EventIncidentOpened,
		OccurredAt: time.Now().UTC(),
		Monitor:    Monitor{ID: "api", Name: "API"},
		Incident:   Incident{ID: 42},
		Status:     Status{Previous: state.Up, Current: state.Down},
		Summary:    "secret-summary",
	}
	if _, err := invalid.Payload(); !errors.Is(err, ErrInvalidPayload) {
		t.Fatalf("error = %v, want invalid payload", err)
	} else if strings.Contains(err.Error(), invalid.Summary) {
		t.Fatalf("error leaked summary: %v", err)
	}
}

func FuzzDecodeEvent(f *testing.F) {
	f.Add([]byte(openedPayload))
	f.Add([]byte(resolvedPayload))
	f.Add([]byte(`{`))
	f.Add([]byte(``))
	f.Fuzz(func(t *testing.T, payload []byte) {
		event, err := DecodeEvent(payload)
		if err != nil {
			return
		}
		if err := event.Validate(); err != nil {
			t.Fatalf("decoded event does not validate: %v", err)
		}
		if !event.Type.Valid() {
			t.Fatalf("decoded unknown event type %q", event.Type)
		}
		if event.Incident.ID <= 0 {
			t.Fatalf("decoded non-positive incident %d", event.Incident.ID)
		}
	})
}
