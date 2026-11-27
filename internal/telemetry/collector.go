package telemetry

import (
	"context"
	"sync"
	"time"
)

const defaultSlowSQLThreshold = 15 * time.Millisecond

// CollectorOptions configures thresholds and ring sizes for telemetry.Collector.
type CollectorOptions struct {
	SlowSQLThreshold time.Duration
	SlowSQLRingSize  int
	EventRingSize    int
	SentinelOptions  GoroutineSentinelOptions
}

// WorkPoolLaneSnapshot mirrors per-lane runtime/WorkPool statistics cleanly.
type WorkPoolLaneSnapshot struct {
	Name        string `json:"name"`
	Concurrency int    `json:"concurrency"`
	QueueCap    int    `json:"queueCap"`
	Queued      int    `json:"queued"`
	InFlight    int    `json:"inFlight"`
	Completed   uint64 `json:"completed"`
	Dropped     uint64 `json:"dropped"`
	Superseded  uint64 `json:"superseded"`
	Panics      uint64 `json:"panics"`
}

// WorkPoolSnapshot summarizes WorkPool saturation without coupling packages.
type WorkPoolSnapshot struct {
	Workers             int                    `json:"workers"`
	Closed              bool                   `json:"closed"`
	SingleflightDeduped uint64                 `json:"singleflightDeduped"`
	Lanes               []WorkPoolLaneSnapshot `json:"lanes,omitempty"`
}

// DBMetricsSummary carries decoupled storage pool counters for snapshots.
type DBMetricsSummary struct {
	Path          string `json:"path,omitempty"`
	SchemaVersion int    `json:"schemaVersion"`
	DBSizeBytes   int64  `json:"dbSizeBytes"`
	WALSizeBytes  int64  `json:"walSizeBytes"`
	FreelistCount int64  `json:"freelistCount"`
	ReaderCount   int    `json:"readerCount"`
	TotalReads    uint64 `json:"totalReads"`
	TotalWrites   uint64 `json:"totalWrites"`
	SlowQueries   uint64 `json:"slowQueries"`
}

// TelemetrySnapshot aggregates runtime, latency histograms, slow SQL, sentinel,
// work-pool, database stats, and recent sanitized events for Console & CLI views.
type TelemetrySnapshot struct {
	CapturedAt   time.Time                    `json:"capturedAt"`
	Runtime      RuntimeSample                `json:"runtime"`
	Sentinel     GoroutineSentinelStatus      `json:"sentinel"`
	Histograms   map[string]HistogramSnapshot `json:"histograms,omitempty"`
	SlowSQLCount uint64                       `json:"slowSqlCount"`
	RecentSlow   []SlowSQLEntry               `json:"recentSlow,omitempty"`
	RecentEvents []RuntimeEvent               `json:"recentEvents,omitempty"`
	WorkPool     *WorkPoolSnapshot            `json:"workPool,omitempty"`
	DB           *DBMetricsSummary            `json:"db,omitempty"`
}

var preallocatedMetrics = []string{
	"ui_frame",
	"clipboard_search",
	"clipboard_write",
	"db_read",
	"db_write",
	"workpool_interactive",
	"workpool_io",
	"workpool_background",
	"keystroke",
}

// Collector unifies Zero-STW runtime metrics, fixed-bucket latency histograms,
// slow-SQL reporting, event logs, and the goroutine leak sentinel.
type Collector struct {
	slowSQLThreshold time.Duration
	sampler          *RuntimeSampler
	slowSQL          *SlowSQLRing
	events           *EventRing
	sentinel         *GoroutineSentinel

	histMu     sync.RWMutex
	histograms map[string]*FixedHistogram

	providerMu       sync.RWMutex
	workPoolProvider func() WorkPoolSnapshot
	dbProvider       func(context.Context) (DBMetricsSummary, error)
}

// NewCollector builds a Collector ready for hot-path concurrent recording.
func NewCollector(opts CollectorOptions) *Collector {
	threshold := opts.SlowSQLThreshold
	if threshold <= 0 {
		threshold = defaultSlowSQLThreshold
	}
	hists := make(map[string]*FixedHistogram, len(preallocatedMetrics))
	for _, name := range preallocatedMetrics {
		hists[name] = NewFixedHistogram()
	}
	return &Collector{
		slowSQLThreshold: threshold,
		sampler:          NewRuntimeSampler(),
		slowSQL:          NewSlowSQLRing(opts.SlowSQLRingSize),
		events:           NewEventRing(opts.EventRingSize),
		sentinel:         NewGoroutineSentinel(opts.SentinelOptions),
		histograms:       hists,
	}
}

// Observe records duration d into the named histogram with minimal contention.
func (c *Collector) Observe(metric string, d time.Duration) {
	if c == nil || metric == "" {
		return
	}
	c.histMu.RLock()
	h := c.histograms[metric]
	c.histMu.RUnlock()
	if h == nil {
		c.histMu.Lock()
		h = c.histograms[metric]
		if h == nil {
			h = NewFixedHistogram()
			c.histograms[metric] = h
		}
		c.histMu.Unlock()
	}
	h.Observe(d)
}

// RecordSQLQuery updates db_read/db_write histograms and appends sanitized entries
// to SlowSQLRing when total latency meets SlowSQLThreshold or err != nil.
func (c *Collector) RecordSQLQuery(op string, isWrite bool, wait, exec time.Duration, rows int, err error) {
	if c == nil {
		return
	}
	total := wait + exec
	if isWrite {
		c.Observe("db_write", total)
	} else {
		c.Observe("db_read", total)
	}
	if total >= c.slowSQLThreshold || err != nil {
		errText := ""
		if err != nil {
			errText = err.Error()
		}
		c.slowSQL.Record(SlowSQLEntry{
			At:      time.Now().UTC(),
			Op:      op,
			IsWrite: isWrite,
			WaitMs:  float64(wait.Microseconds()) / 1000.0,
			ExecMs:  float64(exec.Microseconds()) / 1000.0,
			Rows:    rows,
			Err:     errText,
		})
	}
}

// RecordEvent appends a sanitized runtime event to EventRing.
func (c *Collector) RecordEvent(level, category, message string) {
	if c == nil {
		return
	}
	c.events.Record(level, category, message)
}

// SampleRuntime captures Zero-STW runtime metrics and feeds GoroutineSentinel.
func (c *Collector) SampleRuntime() RuntimeSample {
	if c == nil {
		return RuntimeSample{CapturedAt: time.Now().UTC()}
	}
	sample := c.sampler.Sample()
	c.sentinel.Observe(sample.CapturedAt, sample.NumGoroutine)
	return sample
}

// ObserveGoroutines feeds an explicit goroutine count into GoroutineSentinel.
func (c *Collector) ObserveGoroutines(at time.Time, count int) GoroutineSentinelStatus {
	if c == nil {
		return GoroutineSentinelStatus{}
	}
	return c.sentinel.Observe(at, count)
}

// SentinelStatus returns the current GoroutineSentinelStatus.
func (c *Collector) SentinelStatus() GoroutineSentinelStatus {
	if c == nil {
		return GoroutineSentinelStatus{}
	}
	return c.sentinel.Status()
}

// SetWorkPoolProvider registers an optional callback to populate TelemetrySnapshot.WorkPool.
func (c *Collector) SetWorkPoolProvider(fn func() WorkPoolSnapshot) {
	if c == nil {
		return
	}
	c.providerMu.Lock()
	c.workPoolProvider = fn
	c.providerMu.Unlock()
}

// SetDBProvider registers an optional callback to populate TelemetrySnapshot.DB.
func (c *Collector) SetDBProvider(fn func(context.Context) (DBMetricsSummary, error)) {
	if c == nil {
		return
	}
	c.providerMu.Lock()
	c.dbProvider = fn
	c.providerMu.Unlock()
}

// Snapshot collects runtime, histogram, slow-SQL, sentinel, event, WorkPool, and DB telemetry.
func (c *Collector) Snapshot(ctx context.Context) TelemetrySnapshot {
	if c == nil {
		return TelemetrySnapshot{CapturedAt: time.Now().UTC()}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	rt := c.SampleRuntime()

	c.histMu.RLock()
	hists := make(map[string]HistogramSnapshot, len(c.histograms))
	for k, h := range c.histograms {
		if snap := h.Snapshot(); snap.Count > 0 {
			hists[k] = snap
		}
	}
	c.histMu.RUnlock()

	c.providerMu.RLock()
	wpFn := c.workPoolProvider
	dbFn := c.dbProvider
	c.providerMu.RUnlock()

	out := TelemetrySnapshot{
		CapturedAt:   rt.CapturedAt,
		Runtime:      rt,
		Sentinel:     c.sentinel.Status(),
		Histograms:   hists,
		SlowSQLCount: c.slowSQL.Count(),
		RecentSlow:   c.slowSQL.Snapshot(),
		RecentEvents: c.events.Snapshot(),
	}
	if wpFn != nil {
		wp := wpFn()
		out.WorkPool = &wp
	}
	if dbFn != nil {
		if dbSum, err := dbFn(ctx); err == nil {
			out.DB = &dbSum
		}
	}
	return out
}
