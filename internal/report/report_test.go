package report

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/gokhan/pulsecheck/internal/probe"
	"github.com/gokhan/pulsecheck/internal/stats"
)

func parseTime(s string) time.Time {
	t, _ := time.Parse("2006-01-02T15:04:05Z", s)
	return t
}

func TestWriteTable(t *testing.T) {
	summary := stats.Summary{
		Total:          3,
		Healthy:        2,
		HTTPErrors:     1,
		Unreachable:    0,
		AverageLatency: 150.5,
		MinLatency:     100.0,
		MaxLatency:     200.0,
		P50Latency:     150.0,
		P95Latency:     195.0,
	}

	results := []*probe.Result{
		{URL: "https://example.com", Status: probe.StatusUp, LatencyMS: 100.0},
		{URL: "https://google.com", Status: probe.StatusUp, LatencyMS: 200.0},
		{URL: "https://httpbin.org/status/404", Status: probe.StatusHTTPError, StatusCode: 404, LatencyMS: 50.0},
	}

	var buf bytes.Buffer
	WriteTable(&buf, summary, results)

	output := buf.String()
	if !strings.Contains(output, "PULSECHECK REPORT") {
		t.Error("Table output missing header")
	}
	if !strings.Contains(output, "Total Targets:") {
		t.Error("Table output missing Total Targets")
	}
	if !strings.Contains(output, "example.com") {
		t.Error("Table output missing example.com")
	}
}

func TestWriteJSON(t *testing.T) {
	summary := stats.Summary{
		Total:           2,
		Healthy:         1,
		HTTPErrors:      1,
		Unreachable:     0,
		AverageLatency:  120.5,
		MinLatency:      100.0,
		MaxLatency:      141.0,
		P50Latency:      120.5,
		P95Latency:      138.0,
	}

	results := []*probe.Result{
		{URL: "https://example.com", Status: probe.StatusUp, StatusCode: 200, LatencyMS: 100.0, TotalDurationMS: 100.0, Attempts: 1, CheckedAt: parseTime("2024-01-01T12:00:00Z")},
		{URL: "https://httpbin.org/status/500", Status: probe.StatusHTTPError, StatusCode: 500, LatencyMS: 141.0, TotalDurationMS: 300.0, Attempts: 2, CheckedAt: parseTime("2024-01-01T12:00:01Z")},
	}

	var buf bytes.Buffer
	err := WriteJSON(&buf, summary, results)
	if err != nil {
		t.Fatalf("WriteJSON error: %v", err)
	}

	var report map[string]interface{}
	if err := json.Unmarshal(buf.Bytes(), &report); err != nil {
		t.Fatalf("Invalid JSON output: %v", err)
	}

	if report["summary"].(map[string]interface{})["total"].(float64) != 2 {
		t.Error("JSON summary total mismatch")
	}
	if len(report["results"].([]interface{})) != 2 {
		t.Error("JSON results length mismatch")
	}
}

func TestWriteCSV(t *testing.T) {
	summary := stats.Summary{
		Total: 2,
	}

	results := []*probe.Result{
		{URL: "https://example.com", Status: probe.StatusUp, StatusCode: 200, LatencyMS: 100.0, TotalDurationMS: 100.0, Attempts: 1, CheckedAt: parseTime("2024-01-01T12:00:00Z")},
		{URL: "https://httpbin.org/status/500", Status: probe.StatusHTTPError, StatusCode: 500, LatencyMS: 141.0, TotalDurationMS: 300.0, Attempts: 2, CheckedAt: parseTime("2024-01-01T12:00:01Z")},
	}

	var buf bytes.Buffer
	err := WriteCSV(&buf, summary, results)
	if err != nil {
		t.Fatalf("WriteCSV error: %v", err)
	}

	output := buf.String()
	lines := strings.Split(strings.TrimSpace(output), "\n")
	if len(lines) != 3 {
		t.Errorf("Expected 3 lines (header + 2 data), got %d", len(lines))
	}
	if !strings.Contains(lines[0], "url,status,status_code") {
		t.Error("CSV header mismatch")
	}
	if !strings.Contains(lines[1], "example.com") {
		t.Error("CSV missing example.com")
	}
	if !strings.Contains(lines[2], "500") {
		t.Error("CSV missing status code 500")
	}
}