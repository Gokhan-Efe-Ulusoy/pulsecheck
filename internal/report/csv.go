package report

import (
	"encoding/csv"
	"io"

	"github.com/gokhan/pulsecheck/internal/probe"
	"github.com/gokhan/pulsecheck/internal/stats"
)

func WriteCSV(w io.Writer, summary stats.Summary, results []*probe.Result) error {
	cw := csv.NewWriter(w)
	defer cw.Flush()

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
			formatInt(r.StatusCode),
			formatFloat(r.LatencyMS),
			formatFloat(r.TotalDurationMS),
			formatInt(r.Attempts),
			r.CheckedAt.Format("2006-01-02T15:04:05Z07:00"),
			r.Error,
		}
		if err := cw.Write(record); err != nil {
			return err
		}
	}

	return nil
}

import "strconv"

func formatInt(i int) string {
	if i == 0 {
		return ""
	}
	return strconv.Itoa(i)
}

func formatFloat(f float64) string {
	if f == 0 {
		return ""
	}
	return strconv.FormatFloat(f, 'f', 2, 64)
}