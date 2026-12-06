package stats

import (
	"sort"

	"github.com/gokhan/pulsecheck/internal/probe"
)

type Summary struct {
	Total           int
	Healthy         int
	HTTPErrors      int
	Unreachable     int
	AverageLatency  float64
	MinLatency      float64
	MaxLatency      float64
	P50Latency      float64
	P95Latency      float64
}

func CalculateSummary(results []*probe.Result) Summary {
	if len(results) == 0 {
		return Summary{}
	}

	var latencies []float64
	summary := Summary{Total: len(results)}

	for _, r := range results {
		switch r.Status {
		case probe.StatusUp:
			summary.Healthy++
			latencies = append(latencies, r.LatencyMS)
		case probe.StatusHTTPError:
			summary.HTTPErrors++
		case probe.StatusUnreachable:
			summary.Unreachable++
		}
	}

	if len(latencies) > 0 {
		sort.Float64s(latencies)
		summary.MinLatency = latencies[0]
		summary.MaxLatency = latencies[len(latencies)-1]

		var sum float64
		for _, l := range latencies {
			sum += l
		}
		summary.AverageLatency = sum / float64(len(latencies))

		summary.P50Latency = percentile(latencies, 50)
		summary.P95Latency = percentile(latencies, 95)
	}

	return summary
}

func percentile(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	if len(sorted) == 1 {
		return sorted[0]
	}

	index := p / 100.0 * float64(len(sorted)-1)
	lower := int(index)
	upper := lower + 1

	if upper >= len(sorted) {
		return sorted[len(sorted)-1]
	}

	weight := index - float64(lower)
	return sorted[lower]*(1-weight) + sorted[upper]*weight
}