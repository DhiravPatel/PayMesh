package analytics

import (
	"math"
)

// LatencyBounds are the upper bounds (exclusive, milliseconds) of the fixed log-scale latency
// histogram stored in analytics_rollups.latency_hist. Bucket i counts latencies in
// [LatencyBounds[i-1], LatencyBounds[i]); the last bucket (index len(LatencyBounds)) counts
// everything from the last bound up. Changing the bounds invalidates stored histograms.
var LatencyBounds = []int64{5, 10, 20, 50, 100, 200, 300, 500, 750, 1000, 1500, 2000, 3000, 5000, 7500, 10000, 15000, 20000, 30000, 60000}

// HistBuckets is the length of a latency histogram.
var HistBuckets = len(LatencyBounds) + 1

// LatencyBucket returns the histogram bucket of a latency.
func LatencyBucket(ms int64) int {
	for i, b := range LatencyBounds {
		if ms < b {
			return i
		}
	}
	return len(LatencyBounds)
}

// Percentile estimates the q-quantile (0 < q ≤ 1) from a histogram by linear interpolation
// inside the bucket holding the target rank. ok is false for an empty histogram. Values in the
// open-ended last bucket are reported as its lower bound.
func Percentile(hist []int64, q float64) (float64, bool) {
	var n int64
	for _, c := range hist {
		n += c
	}
	if n == 0 || q <= 0 {
		return 0, false
	}
	q = math.Min(q, 1)
	rank := q * float64(n)
	var cum int64
	for i, c := range hist {
		if c == 0 {
			continue
		}
		if float64(cum+c) >= rank {
			lo := 0.0
			if i > 0 {
				lo = float64(LatencyBounds[min(i, len(LatencyBounds))-1])
			}
			if i >= len(LatencyBounds) {
				return lo, true
			}
			hi := float64(LatencyBounds[i])
			frac := (rank - float64(cum)) / float64(c)
			return lo + frac*(hi-lo), true
		}
		cum += c
	}
	return float64(LatencyBounds[len(LatencyBounds)-1]), true
}

// z95 is the two-sided 95% normal quantile.
const z95 = 1.959963984540054

// Wilson returns the 95% Wilson score interval for k successes in n trials (14 §14.3.2). For
// n = 0 the interval is [0, 1] (no information).
func Wilson(k, n int64) (lo, hi float64) {
	if n <= 0 {
		return 0, 1
	}
	if k < 0 {
		k = 0
	}
	if k > n {
		k = n
	}
	nf := float64(n)
	p := float64(k) / nf
	z2 := z95 * z95
	den := 1 + z2/nf
	center := (p + z2/(2*nf)) / den
	half := z95 * math.Sqrt(p*(1-p)/nf+z2/(4*nf*nf)) / den
	lo, hi = math.Max(0, center-half), math.Min(1, center+half)
	// Exact boundaries for degenerate proportions (avoid -0 / 0.9999999 artefacts).
	if k == 0 {
		lo = 0
	}
	if k == n {
		hi = 1
	}
	return lo, hi
}

// MinSample is the sample size below which comparisons show "not enough data" (14 §14.3.2).
const MinSample = 100

// EnoughData reports whether a success rate over n ended attempts is comparable.
func EnoughData(n int64) bool { return n >= MinSample }

// round4 keeps rates readable in JSON.
func round4(v float64) float64 { return math.Round(v*10000) / 10000 }

// round1 keeps latencies readable in JSON.
func round1(v float64) float64 { return math.Round(v*10) / 10 }
