package telemetry

import (
	"math"
	"runtime"
	"runtime/metrics"
	"sync"
	"time"
)

const (
	metricHeapObjectsBytes      = "/memory/classes/heap/objects:bytes"
	metricTotalSysBytes         = "/memory/classes/total:bytes"
	metricHeapReleasedBytes     = "/memory/classes/heap/released:bytes"
	metricHeapLiveBytes         = "/gc/heap/live:bytes"
	metricHeapGoalBytes         = "/gc/heap/goal:bytes"
	metricGCCyclesTotal         = "/gc/cycles/total:gc-cycles"
	metricSchedGoroutines       = "/sched/goroutines:goroutines"
	metricSchedRunnable         = "/sched/goroutines/runnable:goroutines"
	metricSchedGCPausesTotal    = "/sched/pauses/total/gc:seconds"
	metricSchedLatenciesSeconds = "/sched/latencies:seconds"
)

// RuntimeSample captures zero-STW memory, GC, and scheduler telemetry.
type RuntimeSample struct {
	CapturedAt         time.Time `json:"capturedAt"`
	HeapAllocBytes     uint64    `json:"heapAllocBytes"`
	HeapLiveBytes      uint64    `json:"heapLiveBytes"`
	HeapGoalBytes      uint64    `json:"heapGoalBytes"`
	HeapReleasedBytes  uint64    `json:"heapReleasedBytes"`
	SysBytes           uint64    `json:"sysBytes"`
	AllocMB            float64   `json:"allocMb"`
	SysMB              float64   `json:"sysMb"`
	HeapGoalMB         float64   `json:"heapGoalMb"`
	GCCycles           uint64    `json:"gcCycles"`
	NumGoroutine       int       `json:"numGoroutine"`
	RunnableGoroutines int       `json:"runnableGoroutines"`
	GCPauseP99Us       float64   `json:"gcPauseP99Us"`
	LastGCPauseP99Us   float64   `json:"lastGcPauseP99Us"`
	SchedLatencyP99Us  float64   `json:"schedLatencyP99Us"`
}

// RuntimeSampler reads Go runtime/metrics without triggering stop-the-world pauses.
type RuntimeSampler struct {
	mu          sync.Mutex
	samples     []metrics.Sample
	prevGCPause []uint64
}

// NewRuntimeSampler constructs a reusable Zero-STW RuntimeSampler.
func NewRuntimeSampler() *RuntimeSampler {
	return &RuntimeSampler{
		samples: []metrics.Sample{
			{Name: metricHeapObjectsBytes},
			{Name: metricTotalSysBytes},
			{Name: metricHeapReleasedBytes},
			{Name: metricHeapLiveBytes},
			{Name: metricHeapGoalBytes},
			{Name: metricGCCyclesTotal},
			{Name: metricSchedGoroutines},
			{Name: metricSchedRunnable},
			{Name: metricSchedGCPausesTotal},
			{Name: metricSchedLatenciesSeconds},
		},
	}
}

// Sample reads current runtime metrics and returns a RuntimeSample.
func (s *RuntimeSampler) Sample() RuntimeSample {
	if s == nil {
		return RuntimeSample{
			CapturedAt:   time.Now().UTC(),
			NumGoroutine: runtime.NumGoroutine(),
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	metrics.Read(s.samples)
	out := RuntimeSample{
		CapturedAt:        time.Now().UTC(),
		HeapAllocBytes:    readUint64(s.samples[0].Value),
		SysBytes:          readUint64(s.samples[1].Value),
		HeapReleasedBytes: readUint64(s.samples[2].Value),
		HeapLiveBytes:     readUint64(s.samples[3].Value),
		HeapGoalBytes:     readUint64(s.samples[4].Value),
		GCCycles:          readUint64(s.samples[5].Value),
		NumGoroutine:      int(readUint64(s.samples[6].Value)),
	}
	if out.NumGoroutine <= 0 {
		out.NumGoroutine = runtime.NumGoroutine()
	}
	out.RunnableGoroutines = int(readUint64(s.samples[7].Value))
	if out.SysBytes == 0 {
		out.SysBytes = out.HeapAllocBytes
	}
	out.AllocMB = float64(out.HeapAllocBytes) / (1024 * 1024)
	out.SysMB = float64(out.SysBytes) / (1024 * 1024)
	out.HeapGoalMB = float64(out.HeapGoalBytes) / (1024 * 1024)

	if s.samples[8].Value.Kind() == metrics.KindFloat64Histogram {
		hist := s.samples[8].Value.Float64Histogram()
		out.GCPauseP99Us = histogramQuantileUs(hist.Buckets, hist.Counts, nil, 0.99)
		if len(s.prevGCPause) == len(hist.Counts) {
			out.LastGCPauseP99Us = histogramQuantileUs(hist.Buckets, hist.Counts, s.prevGCPause, 0.99)
		} else {
			out.LastGCPauseP99Us = out.GCPauseP99Us
		}
		if cap(s.prevGCPause) < len(hist.Counts) {
			s.prevGCPause = make([]uint64, len(hist.Counts))
		} else {
			s.prevGCPause = s.prevGCPause[:len(hist.Counts)]
		}
		copy(s.prevGCPause, hist.Counts)
	}
	if s.samples[9].Value.Kind() == metrics.KindFloat64Histogram {
		hist := s.samples[9].Value.Float64Histogram()
		out.SchedLatencyP99Us = histogramQuantileUs(hist.Buckets, hist.Counts, nil, 0.99)
	}
	return out
}

func readUint64(v metrics.Value) uint64 {
	if v.Kind() == metrics.KindUint64 {
		return v.Uint64()
	}
	return 0
}

func histogramQuantileUs(buckets []float64, counts []uint64, prev []uint64, q float64) float64 {
	if len(counts) == 0 || len(buckets) < len(counts)+1 {
		return 0
	}
	var total uint64
	for i, c := range counts {
		if prev != nil && c >= prev[i] {
			total += c - prev[i]
		} else if prev == nil {
			total += c
		}
	}
	if total == 0 {
		return 0
	}
	target := uint64(math.Ceil(float64(total) * q))
	if target < 1 {
		target = 1
	}
	var acc uint64
	for i, c := range counts {
		delta := c
		if prev != nil {
			if c >= prev[i] {
				delta = c - prev[i]
			} else {
				delta = 0
			}
		}
		acc += delta
		if acc >= target {
			ub := buckets[i+1]
			if math.IsInf(ub, 1) || ub <= 0 {
				ub = buckets[i]
			}
			if math.IsInf(ub, 0) || ub < 0 {
				return 0
			}
			return ub * 1_000_000.0
		}
	}
	return 0
}
