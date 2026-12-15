// Package notify decodes persisted notification events and dispatches them to
// configured channels with at-least-once semantics.
//
// The store owns the durable outbox; this package owns the delivery loop. It
// never opens a transaction around a network call: a delivery is claimed,
// sent, and then completed with a separate ownership-checked update.
package notify

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/monitor/state"
)

// Payload contract limits. They mirror the writer in the store so a corrupted
// row can never make the dispatcher allocate unbounded memory or forward
// oversized text.
const (
	PayloadVersion      = 1
	MaxPayloadBytes     = 16 * 1024
	MaxMonitorNameRunes = 200
	MaxSummaryRunes     = 2000
	maxMonitorIDRunes   = 128
)

// Sentinel errors for callers that need to distinguish an unusable payload
// from a delivery failure. Decode errors never include the payload or any of
// its text fields.
var (
	ErrInvalidPayload     = errors.New("notify: invalid notification payload")
	ErrUnsupportedVersion = errors.New("notify: unsupported notification payload version")
	ErrUnknownEventType   = errors.New("notify: unknown notification event type")
)

// EventType identifies an incident lifecycle transition.
type EventType string

// Supported event types. Only genuine UP/DOWN transitions are announced.
const (
	EventIncidentOpened   EventType = "incident.opened"
	EventIncidentResolved EventType = "incident.resolved"
)

// Valid reports whether the event type is supported by this payload version.
func (t EventType) Valid() bool {
	switch t {
	case EventIncidentOpened, EventIncidentResolved:
		return true
	default:
		return false
	}
}

// Monitor is the safe subset of monitor metadata exposed to channels. It
// never contains a URL, request headers, a body, or credentials.
type Monitor struct {
	ID   string
	Name string
}

// Incident identifies the incident an event belongs to.
type Incident struct {
	ID int64
}

// Status is the incident transition carried by the event.
type Status struct {
	Previous state.Status
	Current  state.Status
}

// Event is the decoded, validated form of notification_events.payload_json.
type Event struct {
	Version    int
	ID         string
	Type       EventType
	OccurredAt time.Time
	Monitor    Monitor
	Incident   Incident
	Status     Status
	Summary    string
}

type rawEvent struct {
	Version    int         `json:"version"`
	EventID    string      `json:"event_id"`
	Event      string      `json:"event"`
	OccurredAt string      `json:"occurred_at"`
	Monitor    rawMonitor  `json:"monitor"`
	Incident   rawIncident `json:"incident"`
	Status     rawStatus   `json:"status"`
	Summary    string      `json:"summary"`
}

type rawMonitor struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type rawIncident struct {
	ID int64 `json:"id"`
}

type rawStatus struct {
	Previous string `json:"previous"`
	Current  string `json:"current"`
}

// DecodeEvent strictly decodes the version 1 payload contract. Unknown fields,
// trailing documents, unsupported versions, missing required values, invalid
// transitions, and oversized text are all rejected.
func DecodeEvent(payload []byte) (Event, error) {
	if len(payload) == 0 {
		return Event{}, invalid("payload is empty")
	}
	if len(payload) > MaxPayloadBytes {
		return Event{}, invalid("payload is %d bytes, limit is %d", len(payload), MaxPayloadBytes)
	}

	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()

	var raw rawEvent
	if err := decoder.Decode(&raw); err != nil {
		return Event{}, invalid("invalid JSON: %v", err)
	}
	var extra any
	switch err := decoder.Decode(&extra); {
	case err == nil:
		return Event{}, invalid("payload contains trailing data")
	case !errors.Is(err, io.EOF):
		return Event{}, invalid("payload contains trailing data: %v", err)
	}

	occurredAt, err := time.Parse(time.RFC3339Nano, raw.OccurredAt)
	if err != nil {
		return Event{}, invalid("occurred_at must be an RFC3339 timestamp")
	}

	event := Event{
		Version:    raw.Version,
		ID:         raw.EventID,
		Type:       EventType(raw.Event),
		OccurredAt: occurredAt.UTC(),
		Monitor: Monitor{
			ID:   raw.Monitor.ID,
			Name: raw.Monitor.Name,
		},
		Incident: Incident{ID: raw.Incident.ID},
		Status: Status{
			Previous: state.Status(raw.Status.Previous),
			Current:  state.Status(raw.Status.Current),
		},
		Summary: raw.Summary,
	}
	if err := event.Validate(); err != nil {
		return Event{}, err
	}
	return event, nil
}

// Validate re-checks the event contract. It is safe to call on events built by
// a channel adapter or a test.
func (e Event) Validate() error {
	if e.Version != PayloadVersion {
		return fmt.Errorf("%w: got %d, want %d", ErrUnsupportedVersion, e.Version, PayloadVersion)
	}
	if !e.Type.Valid() {
		return fmt.Errorf("%w: %q", ErrUnknownEventType, string(e.Type))
	}
	if e.OccurredAt.IsZero() {
		return invalid("occurred_at is required")
	}
	if e.Incident.ID <= 0 {
		return invalid("incident.id must be positive")
	}
	if err := validateText("monitor.id", e.Monitor.ID, maxMonitorIDRunes, false); err != nil {
		return err
	}
	if err := validateText("monitor.name", e.Monitor.Name, MaxMonitorNameRunes, false); err != nil {
		return err
	}
	if err := validateText("summary", e.Summary, MaxSummaryRunes, true); err != nil {
		return err
	}

	wantID := string(e.Type) + ":" + strconv.FormatInt(e.Incident.ID, 10)
	if e.ID != wantID {
		return invalid("event_id does not match the event type and incident")
	}

	switch e.Type {
	case EventIncidentOpened:
		if e.Status.Previous != state.Up || e.Status.Current != state.Down {
			return invalid("incident.opened requires an UP to DOWN transition")
		}
	case EventIncidentResolved:
		if e.Status.Previous != state.Down || e.Status.Current != state.Up {
			return invalid("incident.resolved requires a DOWN to UP transition")
		}
	}
	return nil
}

// Payload returns the version 1 JSON contract stored in the outbox. It is the
// exact body a generic webhook delivers, so the persisted contract and the
// external contract cannot drift. The event is validated first and the payload
// never contains channel configuration or secrets.
func (e Event) Payload() ([]byte, error) {
	if err := e.Validate(); err != nil {
		return nil, err
	}
	body, err := json.Marshal(rawEvent{
		Version: PayloadVersion,
		EventID: e.ID,
		Event:   string(e.Type),
		// Match the store writer: UTC, millisecond precision, RFC3339Nano. A
		// re-marshalled outbox event is therefore byte-identical to the
		// persisted contract.
		OccurredAt: e.OccurredAt.UTC().Truncate(time.Millisecond).Format(time.RFC3339Nano),
		Monitor: rawMonitor{
			ID:   e.Monitor.ID,
			Name: e.Monitor.Name,
		},
		Incident: rawIncident{ID: e.Incident.ID},
		Status: rawStatus{
			Previous: string(e.Status.Previous),
			Current:  string(e.Status.Current),
		},
		Summary: e.Summary,
	})
	if err != nil {
		return nil, fmt.Errorf("notify: marshal notification payload: %w", err)
	}
	return body, nil
}

// validateText enforces rune limits and rejects control characters so a
// malformed outbox row cannot inject terminal escapes or line breaks into a
// channel message.
func validateText(field, value string, maxRunes int, allowEmpty bool) error {
	if !utf8.ValidString(value) {
		return invalid("%s is not valid UTF-8", field)
	}
	if !allowEmpty && strings.TrimSpace(value) == "" {
		return invalid("%s is required", field)
	}
	if utf8.RuneCountInString(value) > maxRunes {
		return invalid("%s is longer than %d characters", field, maxRunes)
	}
	for _, r := range value {
		if r < 0x20 || (r >= 0x7f && r <= 0x9f) {
			return invalid("%s contains control characters", field)
		}
	}
	return nil
}

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidPayload, fmt.Sprintf(format, args...))
}
