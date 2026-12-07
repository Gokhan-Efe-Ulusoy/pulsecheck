package report

import (
	"encoding/csv"
	"io"
	"strconv"

	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/probe"
	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/stats"
)

// WriteCSV writes one row per target. Summary aggregates are not repeated on
// every row; use the JSON or table report for the run-level summary.
//
// Numeric fields are written with fixed 3-decimal precision (milliseconds,
// preserving sub-millisecond detail). status_code is left empty for targets
// that produced no HTTP response (UNREACHABLE), since there is no status code.
func WriteCSV(w io.Writer, summary stats.Summary, results []*probe.Result) error {
	_ = summary

	cw := csv.NewWriter(w)

	header := []string{
		"url",
		"status",
		"status_code",
		"latency_ms",
		"total_duration_ms",
		"attempts",
		"checked_at",
		"error",
	}
	if err := cw.Write(header); err != nil {
		return err
	}

	for _, r := range results {
		record := []string{
			r.URL,
			r.Status,
			optionalInt(r.StatusCode),
			strconv.FormatFloat(r.LatencyMS, 'f', 3, 64),
			strconv.FormatFloat(r.TotalDurationMS, 'f', 3, 64),
			strconv.Itoa(r.Attempts),
			r.CheckedAt.Format("2006-01-02T15:04:05Z07:00"),
			r.Error,
		}
		if err := cw.Write(record); err != nil {
			return err
		}
	}

	// Flush explicitly and surface any write error instead of discarding it.
	cw.Flush()
	return cw.Error()
}

func optionalInt(i int) string {
	if i == 0 {
		return ""
	}
	return strconv.Itoa(i)
}
