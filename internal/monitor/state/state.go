// Package state implements the deterministic monitor state machine.
//
// It has no dependencies on storage, the network, the clock, or the CLI, so
// the same sequence of check outcomes always produces the same transitions.
package state

// Status is the persisted health of a monitor.
type Status string

// Monitor health values.
const (
	Unknown Status = "UNKNOWN"
	Up      Status = "UP"
	Down    Status = "DOWN"
)

// Event describes an incident side effect of a transition.
type Event int

// Incident events produced by Apply.
const (
	EventNone Event = iota
	EventIncidentOpened
	EventIncidentResolved
)

// Snapshot is the persisted runtime state of one monitor.
type Snapshot struct {
	Status               Status
	ConsecutiveFailures  int
	ConsecutiveSuccesses int
}

// Apply advances the state machine by one completed check outcome.
//
// A monitor becomes DOWN only after failureThreshold consecutive failures, and
// UP only after successThreshold consecutive successes. An incident opens on
// any transition into DOWN (including UNKNOWN to DOWN) and resolves only on a
// DOWN to UP transition, so repeated failures never duplicate an incident.
// Thresholds below one are treated as one.
func Apply(current Snapshot, ok bool, failureThreshold, successThreshold int) (Snapshot, Event) {
	if failureThreshold < 1 {
		failureThreshold = 1
	}
	if successThreshold < 1 {
		successThreshold = 1
	}
	if !current.Status.Valid() {
		current.Status = Unknown
	}

	next := current
	if ok {
		next.ConsecutiveSuccesses++
		next.ConsecutiveFailures = 0
		if next.Status != Up && next.ConsecutiveSuccesses >= successThreshold {
			next.Status = Up
			if current.Status == Down {
				return next, EventIncidentResolved
			}
		}
		return next, EventNone
	}

	next.ConsecutiveFailures++
	next.ConsecutiveSuccesses = 0
	if next.Status != Down && next.ConsecutiveFailures >= failureThreshold {
		next.Status = Down
		return next, EventIncidentOpened
	}
	return next, EventNone
}

// Valid reports whether s is a known status value.
func (s Status) Valid() bool {
	switch s {
	case Unknown, Up, Down:
		return true
	default:
		return false
	}
}
