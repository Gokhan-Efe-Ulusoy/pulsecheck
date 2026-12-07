package stats

import (
	"math"
	"testing"

	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/probe"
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
	if summary.P75Latency != 250 {
		t.Errorf("P75Latency = %f, want 250", summary.P75Latency)
	}
	if summary.P90Latency != 280 {
		t.Errorf("P90Latency = %f, want 280", summary.P90Latency)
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
		{"p75 even", []float64{10, 20, 30, 40}, 75, 32.5},
		{"p90 even", []float64{10, 20, 30, 40}, 90, 37},
		{"p95", []float64{10, 20, 30, 40, 50, 60, 70, 80, 90, 100}, 95, 95.5},
		{"duplicates", []float64{10, 10, 10, 10}, 95, 10},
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

func TestCalculateSummary_Duplicates(t *testing.T) {
	results := []*probe.Result{
		{Status: probe.StatusUp, LatencyMS: 10},
		{Status: probe.StatusUp, LatencyMS: 10},
		{Status: probe.StatusUp, LatencyMS: 10},
		{Status: probe.StatusUp, LatencyMS: 10},
	}

	summary := CalculateSummary(results)

	for name, got := range map[string]float64{
		"Average": summary.AverageLatency,
		"Min":     summary.MinLatency,
		"Max":     summary.MaxLatency,
		"P50":     summary.P50Latency,
		"P75":     summary.P75Latency,
		"P90":     summary.P90Latency,
		"P95":     summary.P95Latency,
	} {
		if got != 10 {
			t.Errorf("%s = %f, want 10", name, got)
		}
	}
}

func TestCalculateSummary_LargeDataset(t *testing.T) {
	const n = 1000
	results := make([]*probe.Result, n)
	for i := 0; i < n; i++ {
		results[i] = &probe.Result{Status: probe.StatusUp, LatencyMS: float64(i + 1)}
	}

	summary := CalculateSummary(results)

	if summary.Total != n || summary.Healthy != n {
		t.Fatalf("Total=%d Healthy=%d, want %d/%d", summary.Total, summary.Healthy, n, n)
	}

	const epsilon = 1e-9
	cases := []struct {
		name string
		got  float64
		want float64
	}{
		{"P50", summary.P50Latency, 500.5},
		{"P75", summary.P75Latency, 750.25},
		{"P90", summary.P90Latency, 900.1},
		{"P95", summary.P95Latency, 950.05},
	}
	for _, c := range cases {
		if math.Abs(c.got-c.want) > epsilon {
			t.Errorf("%s = %f, want %f", c.name, c.got, c.want)
		}
	}
}
