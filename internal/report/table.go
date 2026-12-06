package report

import (
	"fmt"
	"io"
	"strings"

	"github.com/gokhan/pulsecheck/internal/probe"
	"github.com/gokhan/pulsecheck/internal/stats"
)

func WriteTable(w io.Writer, summary stats.Summary, results []*probe.Result) {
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

	width := 44
	horizontal := strings.Repeat(boxHorizontal, width)

	fmt.Fprintf(w, "%s%s%s\n", boxTopLeft, horizontal, boxTopRight)
	fmt.Fprintf(w, "%s %-*s %s\n", boxVertical, width-1, " PULSECHECK REPORT", boxVertical)
	fmt.Fprintf(w, "%s%s%s\n", boxTLeft, horizontal, boxTRight)
	fmt.Fprintf(w, "%s Total Targets:  %-27d %s\n", boxVertical, summary.Total, boxVertical)
	fmt.Fprintf(w, "%s Healthy:        %-27d %s\n", boxVertical, summary.Healthy, boxVertical)
	fmt.Fprintf(w, "%s HTTP Errors:    %-27d %s\n", boxVertical, summary.HTTPErrors, boxVertical)
	fmt.Fprintf(w, "%s Unreachable:    %-27d %s\n", boxVertical, summary.Unreachable, boxVertical)
	fmt.Fprintf(w, "%s                 %-27s %s\n", boxVertical, "", boxVertical)
	fmt.Fprintf(w, "%s Average Latency:  %-25.2f ms %s\n", boxVertical, summary.AverageLatency, boxVertical)
	fmt.Fprintf(w, "%s Minimum Latency:  %-25.2f ms %s\n", boxVertical, summary.MinLatency, boxVertical)
	fmt.Fprintf(w, "%s Maximum Latency:  %-25.2f ms %s\n", boxVertical, summary.MaxLatency, boxVertical)
	fmt.Fprintf(w, "%s P50 Latency:      %-25.2f ms %s\n", boxVertical, summary.P50Latency, boxVertical)
	fmt.Fprintf(w, "%s P95 Latency:      %-25.2f ms %s\n", boxVertical, summary.P95Latency, boxVertical)
	fmt.Fprintf(w, "%s%s%s\n", boxBottomLeft, horizontal, boxBottomRight)
	fmt.Fprintln(w)

	if len(results) > 0 {
		fmt.Fprintln(w, "TARGET                 STATUS       LATENCY")
		fmt.Fprintln(w, strings.Repeat("-", 50))

		for _, r := range results {
			target := truncate(extractHost(r.URL), 20)
			status := padRight(r.Status, 12)
			latency := formatLatency(r.LatencyMS, r.Status)

			fmt.Fprintf(w, "%-20s %s %s\n", target, status, latency)
		}
	}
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
