package pulse

import "time"

// HistogramBins is the number of bins of a Histogram.
const HistogramBins = 16

// HistogramBounds are the upper bounds of a Histogram's bins; the last bin
// has no upper bound.
var HistogramBounds = [HistogramBins - 1]time.Duration{
	time.Millisecond, 2 * time.Millisecond, 5 * time.Millisecond, 10 * time.Millisecond,
	25 * time.Millisecond, 50 * time.Millisecond, 100 * time.Millisecond, 250 * time.Millisecond,
	500 * time.Millisecond, time.Second, 2500 * time.Millisecond, 5 * time.Second,
	10 * time.Second, 30 * time.Second, time.Minute,
}

// Histogram counts durations in fixed bins, so histograms of different
// buckets and nodes merge by adding.
type Histogram [HistogramBins]int64

func histBin(d time.Duration) int {
	for i, b := range HistogramBounds {
		if d <= b {
			return i
		}
	}
	return HistogramBins - 1
}

// Add counts d n times.
func (h *Histogram) Add(d time.Duration, n int64) { h[histBin(d)] += n }

// Merge adds o's counts to h.
func (h *Histogram) Merge(o *Histogram) {
	for i := range h {
		h[i] += o[i]
	}
}

// Total is the number of durations counted.
func (h Histogram) Total() int64 {
	var n int64
	for _, c := range h {
		n += c
	}
	return n
}

// Quantile estimates the q-quantile (0 < q <= 1), interpolating within its
// bin. The result never exceeds limit when limit is positive, which keeps
// an estimate in the open last bin, or above the slowest event, honest.
func (h Histogram) Quantile(q float64, limit time.Duration) time.Duration {
	total := h.Total()
	if total == 0 {
		return 0
	}
	rank := q * float64(total)
	var seen float64
	for i, c := range h {
		if c == 0 {
			continue
		}
		if seen+float64(c) >= rank {
			var lo time.Duration
			if i > 0 {
				lo = HistogramBounds[i-1]
			}
			hi := limit
			if i < len(HistogramBounds) {
				hi = HistogramBounds[i]
			}
			if hi <= lo {
				return clampTo(lo, limit)
			}
			frac := (rank - seen) / float64(c)
			return clampTo(lo+time.Duration(frac*float64(hi-lo)), limit)
		}
		seen += float64(c)
	}
	return limit
}

func clampTo(d, limit time.Duration) time.Duration {
	if limit > 0 && d > limit {
		return limit
	}
	return d
}
