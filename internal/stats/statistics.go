package stats

import (
	"sort"

	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/probe"
)

// Summary aggregates the results of a single run.
//
// Latency statistics are computed only over successful (UP) results, because
// failed and unreachable probes do not represent a meaningful response time.
type Summary struct {
	Total          int
	Healthy        int
	HTTPErrors     int
	Unreachable    int
	AverageLatency float64
	MinLatency     float64
	MaxLatency     float64
	P50Latency     float64
	P75Latency     float64
	P90Latency     float64
	P95Latency     float64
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
		summary.P75Latency = percentile(latencies, 75)
		summary.P90Latency = percentile(latencies, 90)
		summary.P95Latency = percentile(latencies, 95)
	}

	return summary
}

// percentile returns the p-th percentile of an already sorted slice using
// linear interpolation between the two closest ranks (the R-7 method, also
// known as Excel PERCENTILE.INC and NumPy's default "linear" interpolation).
//
// The rank is computed as r = (p/100) * (n-1), where the element at integer
// rank i has value sorted[i]. If r falls between i and i+1, the result is
// sorted[i] + (r-i) * (sorted[i+1]-sorted[i]).
//
// The same convention is used for every percentile (P50, P75, P90, P95);
// nearest-rank and interpolation methods are never mixed.
func percentile(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	if len(sorted) == 1 {
		return sorted[0]
	}

	rank := p / 100.0 * float64(len(sorted)-1)
	lower := int(rank)
	upper := lower + 1

	if upper >= len(sorted) {
		return sorted[len(sorted)-1]
	}

	weight := rank - float64(lower)
	return sorted[lower]*(1-weight) + sorted[upper]*weight
}
