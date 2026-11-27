package clipboard

import (
	"sync"
	"time"
)

const (
	defaultBurstMax      = 8
	defaultBurstWindow   = 2 * time.Second
	defaultBurstQuietGap = 250 * time.Millisecond
)

// CaptureBurstOptions configures sliding-window capture throttling and trailing coalescing.
type CaptureBurstOptions struct {
	MaxBurst int
	Window   time.Duration
	QuietGap time.Duration
}

// BurstThrottleStats summarizes burst-throttle admissions, trailing flushes, and dropped storms.
type BurstThrottleStats struct {
	Allowed   uint64 `json:"allowed"`
	Coalesced uint64 `json:"coalesced"`
	Dropped   uint64 `json:"dropped"`
}

// CaptureBurstThrottle limits rapid copy storms (e.g. scripts mutating the pasteboard
// tens of times per second) while keeping the final candidate to flush once quiet.
type CaptureBurstThrottle struct {
	mu          sync.Mutex
	maxBurst    int
	window      time.Duration
	quietGap    time.Duration
	stamps      []time.Time
	hasPending  bool
	pending     CaptureCandidate
	lastBurstAt time.Time
	allowed     uint64
	coalesced   uint64
	dropped     uint64
}

// NewCaptureBurstThrottle constructs a CaptureBurstThrottle with sane defaults.
func NewCaptureBurstThrottle(opts CaptureBurstOptions) *CaptureBurstThrottle {
	if opts.MaxBurst <= 0 {
		opts.MaxBurst = defaultBurstMax
	}
	if opts.Window <= 0 {
		opts.Window = defaultBurstWindow
	}
	if opts.QuietGap <= 0 {
		opts.QuietGap = defaultBurstQuietGap
	}
	return &CaptureBurstThrottle{
		maxBurst: opts.MaxBurst,
		window:   opts.Window,
		quietGap: opts.QuietGap,
	}
}

// AllowOrCoalesce immediately admits candidates within MaxBurst per Window. During a copy
// storm exceeding MaxBurst, only the newest candidate is retained for FlushPending and
// (nil, true) is returned.
func (t *CaptureBurstThrottle) AllowOrCoalesce(now time.Time, cand CaptureCandidate) (accepted *CaptureCandidate, throttled bool) {
	if t == nil {
		out := cand
		return &out, false
	}
	if now.IsZero() {
		now = time.Now()
	}

	t.mu.Lock()
	defer t.mu.Unlock()

	t.pruneLocked(now)
	if len(t.stamps) < t.maxBurst {
		t.stamps = append(t.stamps, now)
		if t.hasPending {
			t.dropped++
			t.hasPending = false
			t.pending = CaptureCandidate{}
		}
		t.allowed++
		out := cand
		return &out, false
	}

	if t.hasPending {
		t.dropped++
	}
	t.pending = cand
	t.hasPending = true
	t.lastBurstAt = now
	return nil, true
}

// FlushPending emits the latest retained storm candidate once QuietGap has elapsed since
// the most recent throttled event.
func (t *CaptureBurstThrottle) FlushPending(now time.Time) *CaptureCandidate {
	if t == nil {
		return nil
	}
	if now.IsZero() {
		now = time.Now()
	}

	t.mu.Lock()
	defer t.mu.Unlock()

	if !t.hasPending || now.Sub(t.lastBurstAt) < t.quietGap {
		return nil
	}
	out := t.pending
	t.pending = CaptureCandidate{}
	t.hasPending = false
	t.pruneLocked(now)
	t.stamps = append(t.stamps, now)
	t.coalesced++
	return &out
}

// DroppedCount returns total superseded/dropped storm events.
func (t *CaptureBurstThrottle) DroppedCount() uint64 {
	if t == nil {
		return 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.dropped
}

// Stats returns admission, coalesced flush, and dropped counters.
func (t *CaptureBurstThrottle) Stats() BurstThrottleStats {
	if t == nil {
		return BurstThrottleStats{}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return BurstThrottleStats{
		Allowed:   t.allowed,
		Coalesced: t.coalesced,
		Dropped:   t.dropped,
	}
}

func (t *CaptureBurstThrottle) pruneLocked(now time.Time) {
	cut := now.Add(-t.window)
	i := 0
	for i < len(t.stamps) && t.stamps[i].Before(cut) {
		i++
	}
	if i > 0 {
		copy(t.stamps, t.stamps[i:])
		t.stamps = t.stamps[:len(t.stamps)-i]
	}
}
