package exec

import "testing"

func TestStatusOK(t *testing.T) {
	tests := []struct {
		status Status
		want   bool
	}{
		{StatusUp, true},
		{StatusHTTPError, false},
		{StatusUnreachable, false},
		{StatusCheckFailed, false},
	}
	for _, tt := range tests {
		t.Run(string(tt.status), func(t *testing.T) {
			if got := tt.status.OK(); got != tt.want {
				t.Errorf("%s.OK() = %v, want %v", tt.status, got, tt.want)
			}
		})
	}
}

func TestStatusCheckFailedIsPersistedValue(t *testing.T) {
	if got := string(StatusCheckFailed); got != "CHECK_FAILED" {
		t.Errorf("StatusCheckFailed = %q, want CHECK_FAILED", got)
	}
}
