package telemetry

import (
	"sync/atomic"
	"time"
)

const histogramBuckets = 24

// Fixed upper bounds in nanoseconds covering 10us through 300s +Inf.
var bucketBoundsNs = [histogramBuckets - 1]int64{
	10 * 1_000,
	25 * 1_000,
	50 * 1_000,
	100 * 1_000,
	250 * 1_000,
	500 * 1_000,
	1 * 1_000_000,
	2 * 1_000_000,
	5 * 1_000_000,
	10 * 1_000_000,
	15 * 1_000_000,
	25 * 1_000_000,
	50 * 1_000_000,
	100 * 1_000_000,
	250 * 1_000_000,
	500 * 1_000_000,
	1 * 1_000_000_000,
	2 * 1_000_000_000,
	5 * 1_000_000_000,
	10 * 1_000_000_000,
	30 * 1_000_000_000,
	60 * 1_000_000_000,
	300 * 1_000_000_000,
}

// HistogramSnapshot summarizes a FixedHistogram in microseconds.
type HistogramSnapshot struct {
	Count  uint64  `json:"count"`
	MinUs  float64 `json:"minUs"`
	MaxUs  float64 `json:"maxUs"`
	MeanUs float64 `json:"meanUs"`
	P50Us  float64 `json:"p50Us"`
	P95Us  float64 `json:"p95Us"`
	P99Us  float64 `json:"p99Us"`
}

// FixedHistogram records durations across 24 fixed logarithmic buckets using
// lock-free atomics with zero heap allocations on Observe.
type FixedHistogram struct {
	buckets [histogramBuckets]atomic.Uint64
	count   atomic.Uint64
	sumNs   atomic.Int64
	minNs   atomic.Int64
	maxNs   atomic.Int64
}

// NewFixedHistogram initializes a zeroed FixedHistogram.
func NewFixedHistogram() *FixedHistogram {
	h := &FixedHistogram{}
	h.minNs.Store(-1)
	return h
}

// Observe records d with zero allocations.
func (h *FixedHistogram) Observe(d time.Duration) {
	if h == nil {
		return
	}
	ns := d.Nanoseconds()
	if ns < 0 {
		ns = 0
	}
	idx := bucketIndex(ns)
	h.buckets[idx].Add(1)
	h.count.Add(1)
	h.sumNs.Add(ns)

	for {
		cur := h.minNs.Load()
		if cur >= 0 && cur <= ns {
			break
		}
		if h.minNs.CompareAndSwap(cur, ns) {
			break
		}
	}
	for {
		cur := h.maxNs.Load()
		if cur >= ns {
			break
		}
		if h.maxNs.CompareAndSwap(cur, ns) {
			break
		}
	}
}

func bucketIndex(ns int64) int {
	for i, bound := range bucketBoundsNs {
		if ns <= bound {
			return i
		}
	}
	return histogramBuckets - 1
}

// Snapshot returns summary percentiles (estimated at bucket upper bounds) in microseconds.
func (h *FixedHistogram) Snapshot() HistogramSnapshot {
	if h == nil {
		return HistogramSnapshot{}
	}
	var counts [histogramBuckets]uint64
	var total uint64
	for i := 0; i < histogramBuckets; i++ {
		c := h.buckets[i].Load()
		counts[i] = c
		total += c
	}
	if total == 0 {
		return HistogramSnapshot{}
	}
	sumNs := h.sumNs.Load()
	minNs := h.minNs.Load()
	maxNs := h.maxNs.Load()
	if minNs < 0 {
		minNs = 0
	}
	maxUs := float64(maxNs) / 1000.0
	return HistogramSnapshot{
		Count:  total,
		MinUs:  float64(minNs) / 1000.0,
		MaxUs:  maxUs,
		MeanUs: float64(sumNs) / float64(total) / 1000.0,
		P50Us:  quantileUs(counts, total, 0.50, maxUs),
		P95Us:  quantileUs(counts, total, 0.95, maxUs),
		P99Us:  quantileUs(counts, total, 0.99, maxUs),
	}
}

func quantileUs(counts [histogramBuckets]uint64, total uint64, q float64, maxUs float64) float64 {
	target := uint64(float64(total)*q + 0.999999)
	if target < 1 {
		target = 1
	}
	var acc uint64
	for i := 0; i < histogramBuckets-1; i++ {
		acc += counts[i]
		if acc >= target {
			ubUs := float64(bucketBoundsNs[i]) / 1000.0
			if ubUs > maxUs && maxUs > 0 {
				return maxUs
			}
			return ubUs
		}
	}
	return maxUs
}

// Reset zeroes all buckets and counters.
func (h *FixedHistogram) Reset() {
	if h == nil {
		return
	}
	for i := 0; i < histogramBuckets; i++ {
		h.buckets[i].Store(0)
	}
	h.count.Store(0)
	h.sumNs.Store(0)
	h.minNs.Store(-1)
	h.maxNs.Store(0)
}
