package stats

import (
	"testing"

	"github.com/gokhan/pulsecheck/internal/probe"
)

func TestCalculateSummary_Empty(t *testing.T) {
	summary := CalculateSummary([]*probe.Result{})

	if summary.Total != 0 {
		t.Errorf("Expected Total=0, got %d", summary.Total)
	}
}

func TestCalculateSummary_AllUp(t *testing.T) {
	results := []*probe.Result{
		{Status: probe.StatusUp, LatencyMS: 100},
		{Status: probe.StatusUp, LatencyMS: 200},
		{Status: probe.StatusUp, LatencyMS: 300},
	}

	summary := CalculateSummary(results)

	if summary.Total != 3 {
		t.Errorf("Total = %d, want 3", summary.Total)
	}
	if summary.Healthy != 3 {
		t.Errorf("Healthy = %d, want 3", summary.Healthy)
	}
	if summary.HTTPErrors != 0 {
		t.Errorf("HTTPErrors = %d, want 0", summary.HTTPErrors)
	}
	if summary.Unreachable != 0 {
		t.Errorf("Unreachable = %d, want 0", summary.Unreachable)
	}
	if summary.AverageLatency != 200 {
		t.Errorf("AverageLatency = %f, want 200", summary.AverageLatency)
	}
	if summary.MinLatency != 100 {
		t.Errorf("MinLatency = %f, want 100", summary.MinLatency)
	}
	if summary.MaxLatency != 300 {
		t.Errorf("MaxLatency = %f, want 300", summary.MaxLatency)
	}
	if summary.P50Latency != 200 {
		t.Errorf("P50Latency = %f, want 200", summary.P50Latency)
	}
	if summary.P95Latency != 290 {
		t.Errorf("P95Latency = %f, want 290", summary.P95Latency)
	}
}

func TestCalculateSummary_Mixed(t *testing.T) {
	results := []*probe.Result{
		{Status: probe.StatusUp, LatencyMS: 50},
		{Status: probe.StatusUp, LatencyMS: 150},
		{Status: probe.StatusHTTPError, StatusCode: 404},
		{Status: probe.StatusUnreachable, Error: "timeout"},
	}

	summary := CalculateSummary(results)

	if summary.Total != 4 {
		t.Errorf("Total = %d, want 4", summary.Total)
	}
	if summary.Healthy != 2 {
		t.Errorf("Healthy = %d, want 2", summary.Healthy)
	}
	if summary.HTTPErrors != 1 {
		t.Errorf("HTTPErrors = %d, want 1", summary.HTTPErrors)
	}
	if summary.Unreachable != 1 {
		t.Errorf("Unreachable = %d, want 1", summary.Unreachable)
	}
	if summary.AverageLatency != 100 {
		t.Errorf("AverageLatency = %f, want 100", summary.AverageLatency)
	}
	if summary.MinLatency != 50 {
		t.Errorf("MinLatency = %f, want 50", summary.MinLatency)
	}
	if summary.MaxLatency != 150 {
		t.Errorf("MaxLatency = %f, want 150", summary.MaxLatency)
	}
}

func TestCalculateSummary_SingleLatency(t *testing.T) {
	results := []*probe.Result{
		{Status: probe.StatusUp, LatencyMS: 100},
		{Status: probe.StatusHTTPError, StatusCode: 500},
	}

	summary := CalculateSummary(results)

	if summary.P50Latency != 100 {
		t.Errorf("P50Latency = %f, want 100", summary.P50Latency)
	}
	if summary.P95Latency != 100 {
		t.Errorf("P95Latency = %f, want 100", summary.P95Latency)
	}
}

func TestPercentile(t *testing.T) {
	tests := []struct {
		name     string
		data     []float64
		p        float64
		expected float64
	}{
		{"p50 even", []float64{10, 20, 30, 40}, 50, 25},
		{"p50 odd", []float64{10, 20, 30}, 50, 20},
		{"p95", []float64{10, 20, 30, 40, 50, 60, 70, 80, 90, 100}, 95, 95.5},
		{"single element", []float64{100}, 50, 100},
		{"single element p95", []float64{100}, 95, 100},
		{"empty", []float64{}, 50, 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := percentile(tt.data, tt.p)
			if result != tt.expected {
				t.Errorf("percentile(%v, %f) = %f, want %f", tt.data, tt.p, result, tt.expected)
			}
		})
	}
}
