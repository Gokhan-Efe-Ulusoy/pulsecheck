package report

import (
	"encoding/json"
	"io"

	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/probe"
	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/stats"
)

type JSONReport struct {
	Summary SummaryJSON  `json:"summary"`
	Results []ResultJSON `json:"results"`
}

type SummaryJSON struct {
	Total            int     `json:"total"`
	Healthy          int     `json:"healthy"`
	HTTPErrors       int     `json:"http_errors"`
	Unreachable      int     `json:"unreachable"`
	AverageLatencyMS float64 `json:"average_latency_ms"`
	MinLatencyMS     float64 `json:"min_latency_ms"`
	MaxLatencyMS     float64 `json:"max_latency_ms"`
	P50LatencyMS     float64 `json:"p50_latency_ms"`
	P75LatencyMS     float64 `json:"p75_latency_ms"`
	P90LatencyMS     float64 `json:"p90_latency_ms"`
	P95LatencyMS     float64 `json:"p95_latency_ms"`
}

type ResultJSON struct {
	URL             string  `json:"url"`
	Status          string  `json:"status"`
	StatusCode      int     `json:"status_code,omitempty"`
	LatencyMS       float64 `json:"latency_ms"`
	TotalDurationMS float64 `json:"total_duration_ms"`
	Attempts        int     `json:"attempts"`
	CheckedAt       string  `json:"checked_at"`
	Error           string  `json:"error,omitempty"`
}

func WriteJSON(w io.Writer, summary stats.Summary, results []*probe.Result) error {
	report := JSONReport{
		Summary: SummaryJSON{
			Total:            summary.Total,
			Healthy:          summary.Healthy,
			HTTPErrors:       summary.HTTPErrors,
			Unreachable:      summary.Unreachable,
			AverageLatencyMS: summary.AverageLatency,
			MinLatencyMS:     summary.MinLatency,
			MaxLatencyMS:     summary.MaxLatency,
			P50LatencyMS:     summary.P50Latency,
			P75LatencyMS:     summary.P75Latency,
			P90LatencyMS:     summary.P90Latency,
			P95LatencyMS:     summary.P95Latency,
		},
		Results: make([]ResultJSON, len(results)),
	}

	for i, r := range results {
		report.Results[i] = ResultJSON{
			URL:             r.URL,
			Status:          r.Status,
			StatusCode:      r.StatusCode,
			LatencyMS:       r.LatencyMS,
			TotalDurationMS: r.TotalDurationMS,
			Attempts:        r.Attempts,
			CheckedAt:       r.CheckedAt.Format("2006-01-02T15:04:05Z07:00"),
			Error:           r.Error,
		}
	}

	encoder := json.NewEncoder(w)
	encoder.SetIndent("", "  ")
	return encoder.Encode(report)
}
