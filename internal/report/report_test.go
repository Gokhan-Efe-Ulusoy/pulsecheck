package report

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/probe"
	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/stats"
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
		P75Latency:     175.0,
		P90Latency:     190.0,
		P95Latency:     195.0,
	}

	results := []*probe.Result{
		{URL: "https://example.com", Status: probe.StatusUp, LatencyMS: 100.0},
		{URL: "https://google.com", Status: probe.StatusUp, LatencyMS: 200.0},
		{URL: "https://httpbin.org/status/404", Status: probe.StatusHTTPError, StatusCode: 404, LatencyMS: 50.0},
	}

	var buf bytes.Buffer
	if err := WriteTable(&buf, summary, results); err != nil {
		t.Fatalf("WriteTable error: %v", err)
	}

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
	if !strings.Contains(output, "P75 Latency:") {
		t.Error("Table output missing P75 Latency")
	}
	if !strings.Contains(output, "P90 Latency:") {
		t.Error("Table output missing P90 Latency")
	}
}

func TestWriteJSON(t *testing.T) {
	summary := stats.Summary{
		Total:          2,
		Healthy:        1,
		HTTPErrors:     1,
		Unreachable:    0,
		AverageLatency: 120.5,
		MinLatency:     100.0,
		MaxLatency:     141.0,
		P50Latency:     120.5,
		P75Latency:     130.0,
		P90Latency:     136.0,
		P95Latency:     138.0,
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

	summaryJSON := report["summary"].(map[string]interface{})
	if summaryJSON["total"].(float64) != 2 {
		t.Error("JSON summary total mismatch")
	}
	if _, ok := summaryJSON["p75_latency_ms"]; !ok {
		t.Error("JSON summary missing p75_latency_ms")
	}
	if _, ok := summaryJSON["p90_latency_ms"]; !ok {
		t.Error("JSON summary missing p90_latency_ms")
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

func TestWriteTable_Empty(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteTable(&buf, stats.Summary{}, nil); err != nil {
		t.Fatalf("WriteTable error: %v", err)
	}

	if !strings.Contains(buf.String(), "PULSECHECK REPORT") {
		t.Error("Empty table report missing header")
	}
}

func TestWriteJSON_Empty(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteJSON(&buf, stats.Summary{}, nil); err != nil {
		t.Fatalf("WriteJSON error: %v", err)
	}

	var report map[string]interface{}
	if err := json.Unmarshal(buf.Bytes(), &report); err != nil {
		t.Fatalf("Invalid JSON: %v", err)
	}

	results, ok := report["results"].([]interface{})
	if !ok {
		t.Fatal("JSON results is not an array")
	}
	if len(results) != 0 {
		t.Errorf("Expected empty results array, got %d", len(results))
	}
}

func TestWriteCSV_Empty(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteCSV(&buf, stats.Summary{}, nil); err != nil {
		t.Fatalf("WriteCSV error: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 1 {
		t.Errorf("Expected header only, got %d lines", len(lines))
	}
}

func TestWriteCSV_Escaping(t *testing.T) {
	results := []*probe.Result{
		{
			URL:             `https://example.com/a,b`,
			Status:          probe.StatusUnreachable,
			LatencyMS:       1.2345,
			TotalDurationMS: 2.5,
			Attempts:        3,
			CheckedAt:       parseTime("2024-01-01T12:00:00Z"),
			Error:           `timeout, "quoted"`,
		},
	}

	var buf bytes.Buffer
	if err := WriteCSV(&buf, stats.Summary{}, results); err != nil {
		t.Fatalf("WriteCSV error: %v", err)
	}

	records, err := csv.NewReader(&buf).ReadAll()
	if err != nil {
		t.Fatalf("CSV output not parseable: %v", err)
	}
	if len(records) != 2 {
		t.Fatalf("Expected 2 records, got %d", len(records))
	}

	row := records[1]
	if row[0] != `https://example.com/a,b` {
		t.Errorf("URL round-trip failed: %q", row[0])
	}
	if row[7] != `timeout, "quoted"` {
		t.Errorf("error round-trip failed: %q", row[7])
	}
	if row[2] != "" {
		t.Errorf("Expected empty status_code for UNREACHABLE, got %q", row[2])
	}
	if row[3] == "" || row[4] == "" {
		t.Errorf("Expected numeric latency fields, got latency=%q total=%q", row[3], row[4])
	}
}

func TestWriteJSON_SpecialCharacters(t *testing.T) {
	results := []*probe.Result{
		{
			URL:             "https://example.com/é?q=\"x\"",
			Status:          probe.StatusUp,
			StatusCode:      200,
			LatencyMS:       12.5,
			TotalDurationMS: 12.5,
			Attempts:        1,
			CheckedAt:       parseTime("2024-01-01T12:00:00Z"),
		},
	}

	var buf bytes.Buffer
	if err := WriteJSON(&buf, stats.Summary{Total: 1, Healthy: 1}, results); err != nil {
		t.Fatalf("WriteJSON error: %v", err)
	}

	var report JSONReport
	if err := json.Unmarshal(buf.Bytes(), &report); err != nil {
		t.Fatalf("Invalid JSON: %v", err)
	}
	if len(report.Results) != 1 || report.Results[0].URL != results[0].URL {
		t.Errorf("URL round-trip failed: %+v", report.Results)
	}
}

// failingWriter simulates an output sink (closed file, full disk, broken
// pipe) that rejects every write.
type failingWriter struct {
	err error
}

func (w failingWriter) Write([]byte) (int, error) {
	return 0, w.err
}

func TestWriteTable_Error(t *testing.T) {
	want := errors.New("output unavailable")
	err := WriteTable(failingWriter{err: want}, stats.Summary{Total: 1}, nil)
	if !errors.Is(err, want) {
		t.Fatalf("WriteTable error = %v, want %v", err, want)
	}
}

func TestWriteJSON_Error(t *testing.T) {
	want := errors.New("output unavailable")
	err := WriteJSON(failingWriter{err: want}, stats.Summary{Total: 1}, nil)
	if !errors.Is(err, want) {
		t.Fatalf("WriteJSON error = %v, want %v", err, want)
	}
}

func TestWriteCSV_Error(t *testing.T) {
	want := errors.New("output unavailable")
	err := WriteCSV(failingWriter{err: want}, stats.Summary{Total: 1}, nil)
	if !errors.Is(err, want) {
		t.Fatalf("WriteCSV error = %v, want %v", err, want)
	}
}
