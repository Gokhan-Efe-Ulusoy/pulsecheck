package report

import (
	"fmt"
	"io"
	"strings"

	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/probe"
	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/stats"
)

// WriteTable writes the human-readable terminal report. It returns the first
// write error so callers can surface output failures instead of silently
// discarding a partial report.
func WriteTable(w io.Writer, summary stats.Summary, results []*probe.Result) error {
	const (
		boxTopLeft     = "╔"
		boxTopRight    = "╗"
		boxBottomLeft  = "╚"
		boxBottomRight = "╝"
		boxHorizontal  = "═"
		boxVertical    = "║"
		boxTLeft       = "╠"
		boxTRight      = "╣"
	)

	var writeErr error
	write := func(format string, args ...any) {
		if writeErr != nil {
			return
		}
		_, writeErr = fmt.Fprintf(w, format, args...)
	}

	width := 44
	horizontal := strings.Repeat(boxHorizontal, width)

	write("%s%s%s\n", boxTopLeft, horizontal, boxTopRight)
	write("%s %-*s %s\n", boxVertical, width-1, " PULSECHECK REPORT", boxVertical)
	write("%s%s%s\n", boxTLeft, horizontal, boxTRight)
	write("%s Total Targets:  %-27d %s\n", boxVertical, summary.Total, boxVertical)
	write("%s Healthy:        %-27d %s\n", boxVertical, summary.Healthy, boxVertical)
	write("%s HTTP Errors:    %-27d %s\n", boxVertical, summary.HTTPErrors, boxVertical)
	write("%s Unreachable:    %-27d %s\n", boxVertical, summary.Unreachable, boxVertical)
	write("%s                 %-27s %s\n", boxVertical, "", boxVertical)
	write("%s Average Latency:  %-25.2f ms %s\n", boxVertical, summary.AverageLatency, boxVertical)
	write("%s Minimum Latency:  %-25.2f ms %s\n", boxVertical, summary.MinLatency, boxVertical)
	write("%s Maximum Latency:  %-25.2f ms %s\n", boxVertical, summary.MaxLatency, boxVertical)
	write("%s P50 Latency:      %-25.2f ms %s\n", boxVertical, summary.P50Latency, boxVertical)
	write("%s P75 Latency:      %-25.2f ms %s\n", boxVertical, summary.P75Latency, boxVertical)
	write("%s P90 Latency:      %-25.2f ms %s\n", boxVertical, summary.P90Latency, boxVertical)
	write("%s P95 Latency:      %-25.2f ms %s\n", boxVertical, summary.P95Latency, boxVertical)
	write("%s%s%s\n", boxBottomLeft, horizontal, boxBottomRight)
	write("\n")

	if len(results) > 0 {
		write("TARGET                 STATUS       LATENCY\n")
		write("%s\n", strings.Repeat("-", 50))

		for _, r := range results {
			target := truncate(extractHost(r.URL), 20)
			status := padRight(r.Status, 12)
			latency := formatLatency(r.LatencyMS, r.Status)

			write("%-20s %s %s\n", target, status, latency)
		}
	}

	return writeErr
}

func extractHost(url string) string {
	if idx := strings.Index(url, "://"); idx != -1 {
		url = url[idx+3:]
	}
	if idx := strings.Index(url, "/"); idx != -1 {
		url = url[:idx]
	}
	return url
}

func truncate(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen-3] + "..."
}

func padRight(s string, width int) string {
	if len(s) >= width {
		return s
	}
	return s + strings.Repeat(" ", width-len(s))
}

func formatLatency(latency float64, status string) string {
	if status != probe.StatusUp {
		return "N/A"
	}
	return fmt.Sprintf("%.2f ms", latency)
}
