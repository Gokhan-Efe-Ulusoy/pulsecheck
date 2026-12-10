package state

import "testing"

func TestApplyTransitions(t *testing.T) {
	tests := []struct {
		name             string
		start            Snapshot
		ok               bool
		failureThreshold int
		successThreshold int
		want             Snapshot
		wantEvent        Event
	}{
		{
			name:             "unknown success below threshold stays unknown",
			start:            Snapshot{Status: Unknown},
			ok:               true,
			failureThreshold: 2,
			successThreshold: 2,
			want:             Snapshot{Status: Unknown, ConsecutiveSuccesses: 1},
			wantEvent:        EventNone,
		},
		{
			name:             "unknown reaches success threshold",
			start:            Snapshot{Status: Unknown, ConsecutiveSuccesses: 1},
			ok:               true,
			failureThreshold: 2,
			successThreshold: 2,
			want:             Snapshot{Status: Up, ConsecutiveSuccesses: 2},
			wantEvent:        EventNone,
		},
		{
			name:             "unknown reaches failure threshold opens incident",
			start:            Snapshot{Status: Unknown, ConsecutiveFailures: 1},
			ok:               false,
			failureThreshold: 2,
			successThreshold: 2,
			want:             Snapshot{Status: Down, ConsecutiveFailures: 2},
			wantEvent:        EventIncidentOpened,
		},
		{
			name:             "up failure below threshold stays up",
			start:            Snapshot{Status: Up, ConsecutiveSuccesses: 5},
			ok:               false,
			failureThreshold: 2,
			successThreshold: 2,
			want:             Snapshot{Status: Up, ConsecutiveFailures: 1},
			wantEvent:        EventNone,
		},
		{
			name:             "up reaches failure threshold opens incident",
			start:            Snapshot{Status: Up, ConsecutiveFailures: 1},
			ok:               false,
			failureThreshold: 2,
			successThreshold: 2,
			want:             Snapshot{Status: Down, ConsecutiveFailures: 2},
			wantEvent:        EventIncidentOpened,
		},
		{
			name:             "down repeated failure never duplicates incident",
			start:            Snapshot{Status: Down, ConsecutiveFailures: 4},
			ok:               false,
			failureThreshold: 2,
			successThreshold: 2,
			want:             Snapshot{Status: Down, ConsecutiveFailures: 5},
			wantEvent:        EventNone,
		},
		{
			name:             "down success below threshold stays down",
			start:            Snapshot{Status: Down, ConsecutiveFailures: 3},
			ok:               true,
			failureThreshold: 2,
			successThreshold: 2,
			want:             Snapshot{Status: Down, ConsecutiveSuccesses: 1},
			wantEvent:        EventNone,
		},
		{
			name:             "down reaches success threshold resolves incident",
			start:            Snapshot{Status: Down, ConsecutiveSuccesses: 1},
			ok:               true,
			failureThreshold: 2,
			successThreshold: 2,
			want:             Snapshot{Status: Up, ConsecutiveSuccesses: 2},
			wantEvent:        EventIncidentResolved,
		},
		{
			name:             "threshold one opens immediately",
			start:            Snapshot{Status: Up},
			ok:               false,
			failureThreshold: 1,
			successThreshold: 1,
			want:             Snapshot{Status: Down, ConsecutiveFailures: 1},
			wantEvent:        EventIncidentOpened,
		},
		{
			name:             "threshold one resolves immediately",
			start:            Snapshot{Status: Down},
			ok:               true,
			failureThreshold: 1,
			successThreshold: 1,
			want:             Snapshot{Status: Up, ConsecutiveSuccesses: 1},
			wantEvent:        EventIncidentResolved,
		},
		{
			name:             "zero thresholds behave as one",
			start:            Snapshot{Status: Unknown},
			ok:               false,
			failureThreshold: 0,
			successThreshold: 0,
			want:             Snapshot{Status: Down, ConsecutiveFailures: 1},
			wantEvent:        EventIncidentOpened,
		},
		{
			name:             "negative thresholds behave as one",
			start:            Snapshot{Status: Down},
			ok:               true,
			failureThreshold: -1,
			successThreshold: -1,
			want:             Snapshot{Status: Up, ConsecutiveSuccesses: 1},
			wantEvent:        EventIncidentResolved,
		},
		{
			name:             "unrecognized status is treated as unknown",
			start:            Snapshot{Status: Status("BROKEN"), ConsecutiveFailures: 1},
			ok:               false,
			failureThreshold: 2,
			successThreshold: 2,
			want:             Snapshot{Status: Down, ConsecutiveFailures: 2},
			wantEvent:        EventIncidentOpened,
		},
		{
			name:             "opposite outcomes reset counters",
			start:            Snapshot{Status: Up, ConsecutiveSuccesses: 9},
			ok:               false,
			failureThreshold: 2,
			successThreshold: 2,
			want:             Snapshot{Status: Up, ConsecutiveFailures: 1},
			wantEvent:        EventNone,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, event := Apply(tt.start, tt.ok, tt.failureThreshold, tt.successThreshold)
			if got != tt.want {
				t.Errorf("snapshot = %+v, want %+v", got, tt.want)
			}
			if event != tt.wantEvent {
				t.Errorf("event = %v, want %v", event, tt.wantEvent)
			}
		})
	}
}

func TestApplyIncidentLifecycle(t *testing.T) {
	snap := Snapshot{Status: Unknown}
	var events []Event

	sequence := []bool{false, true, false, false, true, true, false, false, true, true}
	for _, ok := range sequence {
		var event Event
		snap, event = Apply(snap, ok, 2, 2)
		if event != EventNone {
			events = append(events, event)
		}
	}

	want := []Event{EventIncidentOpened, EventIncidentResolved, EventIncidentOpened, EventIncidentResolved}
	if len(events) != len(want) {
		t.Fatalf("events = %v, want %v", events, want)
	}
	for i := range want {
		if events[i] != want[i] {
			t.Fatalf("events = %v, want %v", events, want)
		}
	}
}

func TestApplyIsDeterministic(t *testing.T) {
	sequence := []bool{
		false, false, true, true, false, true, false, false, false,
		true, false, true, true, true, false, false, true, true,
	}

	var baseline []Snapshot
	snap := Snapshot{Status: Unknown}
	for _, ok := range sequence {
		var event Event
		snap, event = Apply(snap, ok, 3, 2)
		_ = event
		baseline = append(baseline, snap)
	}

	for run := 0; run < 100; run++ {
		snap = Snapshot{Status: Unknown}
		for i, ok := range sequence {
			snap, _ = Apply(snap, ok, 3, 2)
			if snap != baseline[i] {
				t.Fatalf("run %d step %d = %+v, want %+v", run, i, snap, baseline[i])
			}
		}
	}
}

func TestStatusValid(t *testing.T) {
	for _, s := range []Status{Unknown, Up, Down} {
		if !s.Valid() {
			t.Errorf("%q should be valid", s)
		}
	}
	for _, s := range []Status{"", "up", "down", "BROKEN"} {
		if s.Valid() {
			t.Errorf("%q should be invalid", s)
		}
	}
}
