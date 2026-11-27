package telemetry

import (
	"sync"
	"time"
)

const (
	defaultSlowSQLRingSize = 32
	defaultEventRingSize   = 128
)

// SlowSQLEntry stores a sanitized slow or errored SQLite operation.
type SlowSQLEntry struct {
	At      time.Time `json:"at"`
	Op      string    `json:"op"`
	IsWrite bool      `json:"isWrite"`
	WaitMs  float64   `json:"waitMs"`
	ExecMs  float64   `json:"execMs"`
	Rows    int       `json:"rows"`
	Err     string    `json:"err,omitempty"`
}

// SlowSQLRing retains up to cap recent slow SQLite events without unbounded growth.
type SlowSQLRing struct {
	mu      sync.Mutex
	entries []SlowSQLEntry
	head    int
	count   int
	total   uint64
}

// NewSlowSQLRing constructs a bounded slow-SQL ring (defaults to 32 slots).
func NewSlowSQLRing(capacity int) *SlowSQLRing {
	if capacity <= 0 {
		capacity = defaultSlowSQLRingSize
	}
	return &SlowSQLRing{entries: make([]SlowSQLEntry, capacity)}
}

// Record appends entry into the circular ring.
func (r *SlowSQLRing) Record(entry SlowSQLEntry) {
	if r == nil || len(r.entries) == 0 {
		return
	}
	if entry.At.IsZero() {
		entry.At = time.Now().UTC()
	}
	r.mu.Lock()
	r.entries[r.head] = entry
	r.head = (r.head + 1) % len(r.entries)
	if r.count < len(r.entries) {
		r.count++
	}
	r.total++
	r.mu.Unlock()
}

// Snapshot returns retained entries ordered newest-first.
func (r *SlowSQLRing) Snapshot() []SlowSQLEntry {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.count == 0 {
		return nil
	}
	n := len(r.entries)
	out := make([]SlowSQLEntry, 0, r.count)
	for i := 0; i < r.count; i++ {
		idx := (r.head - 1 - i + n) % n
		out = append(out, r.entries[idx])
	}
	return out
}

// Count returns total entries ever recorded (including overwritten entries).
func (r *SlowSQLRing) Count() uint64 {
	if r == nil {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.total
}

// RuntimeEvent captures a bounded sanitized internal health/self-heal/ops event.
type RuntimeEvent struct {
	At       time.Time `json:"at"`
	Level    string    `json:"level"`
	Category string    `json:"category"`
	Message  string    `json:"message"`
}

// EventRing maintains a bounded newest-first buffer of RuntimeEvent items.
type EventRing struct {
	mu      sync.Mutex
	entries []RuntimeEvent
	head    int
	count   int
}

// NewEventRing constructs a bounded runtime event ring (defaults to 128 slots).
func NewEventRing(capacity int) *EventRing {
	if capacity <= 0 {
		capacity = defaultEventRingSize
	}
	return &EventRing{entries: make([]RuntimeEvent, capacity)}
}

// Record adds a sanitized runtime event to the ring.
func (r *EventRing) Record(level, category, message string) {
	if r == nil || len(r.entries) == 0 {
		return
	}
	ev := RuntimeEvent{
		At:       time.Now().UTC(),
		Level:    level,
		Category: category,
		Message:  message,
	}
	r.mu.Lock()
	r.entries[r.head] = ev
	r.head = (r.head + 1) % len(r.entries)
	if r.count < len(r.entries) {
		r.count++
	}
	r.mu.Unlock()
}

// Snapshot returns retained runtime events ordered newest-first.
func (r *EventRing) Snapshot() []RuntimeEvent {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.count == 0 {
		return nil
	}
	n := len(r.entries)
	out := make([]RuntimeEvent, 0, r.count)
	for i := 0; i < r.count; i++ {
		idx := (r.head - 1 - i + n) % n
		out = append(out, r.entries[idx])
	}
	return out
}
