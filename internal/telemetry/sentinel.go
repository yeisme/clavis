package telemetry

import (
	"sync"
	"time"
)

const (
	defaultSentinelWindow    = 30
	defaultSentinelIncreases = 5
	defaultSentinelMinDelta  = 32
)

// GoroutineSentinelOptions configures leak detection over sliding goroutine samples.
type GoroutineSentinelOptions struct {
	WindowSize           int
	ConsecutiveIncreases int
	MinDelta             int
}

// GoroutineSentinelStatus reports the latest goroutine trend and leak verdict.
type GoroutineSentinelStatus struct {
	Current              int       `json:"current"`
	Baseline             int       `json:"baseline"`
	Delta                int       `json:"delta"`
	ConsecutiveIncreases int       `json:"consecutiveIncreases"`
	LeakSuspected        bool      `json:"leakSuspected"`
	LastSampleAt         time.Time `json:"lastSampleAt,omitempty"`
}

// GoroutineSentinel detects sustained monotonic goroutine growth above a minimum delta.
type GoroutineSentinel struct {
	mu      sync.Mutex
	opts    GoroutineSentinelOptions
	samples []int
	head    int
	count   int
	status  GoroutineSentinelStatus
}

// NewGoroutineSentinel builds a GoroutineSentinel with sensible defaults.
func NewGoroutineSentinel(opts GoroutineSentinelOptions) *GoroutineSentinel {
	if opts.WindowSize <= 0 {
		opts.WindowSize = defaultSentinelWindow
	}
	if opts.ConsecutiveIncreases <= 0 {
		opts.ConsecutiveIncreases = defaultSentinelIncreases
	}
	if opts.MinDelta <= 0 {
		opts.MinDelta = defaultSentinelMinDelta
	}
	return &GoroutineSentinel{
		opts:    opts,
		samples: make([]int, opts.WindowSize),
	}
}

// Observe records a goroutine count observed at `at` and updates the leak suspicion verdict.
func (s *GoroutineSentinel) Observe(at time.Time, count int) GoroutineSentinelStatus {
	if s == nil {
		return GoroutineSentinelStatus{}
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	prev := s.status.Current
	hasPrev := s.count > 0

	s.samples[s.head] = count
	s.head = (s.head + 1) % len(s.samples)
	if s.count < len(s.samples) {
		s.count++
	}

	baseline := count
	for i := 0; i < s.count; i++ {
		if s.samples[i] < baseline {
			baseline = s.samples[i]
		}
	}

	consec := 0
	if hasPrev && count > prev {
		consec = s.status.ConsecutiveIncreases + 1
	}

	delta := count - baseline
	leakSuspected := consec >= s.opts.ConsecutiveIncreases && delta >= s.opts.MinDelta
	s.status = GoroutineSentinelStatus{
		Current:              count,
		Baseline:             baseline,
		Delta:                delta,
		ConsecutiveIncreases: consec,
		LeakSuspected:        leakSuspected,
		LastSampleAt:         at,
	}
	return s.status
}

// Status returns the most recent GoroutineSentinelStatus.
func (s *GoroutineSentinel) Status() GoroutineSentinelStatus {
	if s == nil {
		return GoroutineSentinelStatus{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.status
}
