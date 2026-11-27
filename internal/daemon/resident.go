package daemon

import (
	"context"
	"fmt"
	"runtime/debug"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/yeisme/clavis/internal/telemetry"
	"github.com/yeisme/clavis/pkg/core/config"
)

const (
	HealthStatusHealthy      = "healthy"
	HealthStatusDegraded     = "degraded"
	HealthStatusInitializing = "initializing"
	HealthStatusStopped      = "stopped"

	defaultMemoryHealCooldown = 60 * time.Second
	memoryHealTimeout         = 5 * time.Second
	keystrokeRingCap          = 2048
)

type CompactionHook func(context.Context) error
type WatchdogProbe func(context.Context) (bool, error)

type HealthSnapshot struct {
	AllocMB                float64
	SysMB                  float64
	HeapGoalMB             float64
	GCPauseP99Us           float64
	NumGoroutine           int
	GoroutineLeakSuspected bool
	Uptime                 time.Duration
	CurrentWPM             float64
	CurrentCharsPerMinute  float64
	CurrentWordsPerMinute  float64
	P50LatencyUs           float64
	TotalKeystrokes        uint64
	P99LatencyUs           float64
	CompactionRuns         uint64
	SelfHealCount          uint64
	MemorySelfHealCount    uint64
	Healthy                bool
	HealthStatus           string
}

type telemetryEvent struct {
	at      time.Time
	latency int64
	runes   int
}

// ResidentSupervisor maintains bounded process health and Zero-STW telemetry for a resident daemon.
type ResidentSupervisor struct {
	cfg               config.DaemonConfig
	started           time.Time
	sampler           *telemetry.RuntimeSampler
	lastInteraction   atomic.Int64
	mu                sync.Mutex
	events            [keystrokeRingCap]telemetryEvent
	evHead            int
	evCount           int
	hooks             []CompactionHook
	probes            []WatchdogProbe
	probeHealthy      []bool
	probeObserved     []bool
	onHealthCheck     func(HealthSnapshot)
	collector         *telemetry.Collector
	samplerOverride   func() telemetry.RuntimeSample
	activeWorkChecker func() bool
	memHealCooldown   time.Duration
	idleCompacted     bool
	lastMemoryCompact atomic.Int64
	compactions       atomic.Uint64
	heals             atomic.Uint64
	memoryHeals       atomic.Uint64
	total             atomic.Uint64
	cancel            context.CancelFunc
	done              chan struct{}
	intervalReset     chan time.Duration
}

func NewResidentSupervisor(cfg config.DaemonConfig) *ResidentSupervisor {
	s := &ResidentSupervisor{
		cfg:             cfg,
		started:         time.Now(),
		sampler:         telemetry.NewRuntimeSampler(),
		memHealCooldown: defaultMemoryHealCooldown,
	}
	s.lastInteraction.Store(s.started.UnixNano())
	return s
}

// WatchdogInterval returns the effective watchdog polling interval for cfg.
func WatchdogInterval(cfg config.DaemonConfig) time.Duration {
	interval := time.Duration(cfg.WatchdogIntervalMs) * time.Millisecond
	if interval <= 0 {
		return time.Second
	}
	return interval
}

// SetTelemetry attaches an optional telemetry.Collector updated on watchdog cycles.
func (s *ResidentSupervisor) SetTelemetry(c *telemetry.Collector) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.collector = c
	s.mu.Unlock()
}

// SetMemoryHealCooldown sets the minimum duration between mild memory self-heal cycles.
func (s *ResidentSupervisor) SetMemoryHealCooldown(d time.Duration) {
	if s == nil {
		return
	}
	s.mu.Lock()
	if d > 0 {
		s.memHealCooldown = d
	} else {
		s.memHealCooldown = defaultMemoryHealCooldown
	}
	s.mu.Unlock()
}

// SetMemorySamplerForTest injects a deterministic RuntimeSample provider for testing.
func (s *ResidentSupervisor) SetMemorySamplerForTest(fn func() telemetry.RuntimeSample) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.samplerOverride = fn
	s.mu.Unlock()
}

// SetActiveWorkChecker registers a predicate reporting whether an interactive user task
// is currently active so memory self-healing avoids FreeOSMemory stalls.
func (s *ResidentSupervisor) SetActiveWorkChecker(fn func() bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.activeWorkChecker = fn
	s.mu.Unlock()
}

// UpdateConfig hot-reloads daemon thresholds and resets the watchdog ticker if WatchdogIntervalMs changed.
func (s *ResidentSupervisor) UpdateConfig(cfg config.DaemonConfig) {
	if s == nil {
		return
	}
	s.mu.Lock()
	oldInterval := WatchdogInterval(s.cfg)
	s.cfg = cfg
	newInterval := WatchdogInterval(cfg)
	resetCh := s.intervalReset
	s.mu.Unlock()
	if resetCh != nil && newInterval != oldInterval {
		select {
		case <-resetCh:
		default:
		}
		select {
		case resetCh <- newInterval:
		default:
		}
	}
}

func (s *ResidentSupervisor) RegisterCompactionHook(h CompactionHook) {
	if s == nil || h == nil {
		return
	}
	s.mu.Lock()
	s.hooks = append(s.hooks, h)
	s.mu.Unlock()
}

func (s *ResidentSupervisor) RegisterWatchdogProbe(p WatchdogProbe) {
	if s == nil || p == nil {
		return
	}
	s.mu.Lock()
	s.probes = append(s.probes, p)
	s.probeHealthy = append(s.probeHealthy, false)
	s.probeObserved = append(s.probeObserved, false)
	s.mu.Unlock()
}

// SetOnHealthCheck registers a callback invoked with a fresh HealthSnapshot at the end of
// each watchdog cycle. The callback runs on the watchdog goroutine and must not block on
// the UI main thread.
func (s *ResidentSupervisor) SetOnHealthCheck(fn func(HealthSnapshot)) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.onHealthCheck = fn
	s.mu.Unlock()
}

func (s *ResidentSupervisor) RecordInteraction() {
	if s == nil {
		return
	}
	s.lastInteraction.Store(time.Now().UnixNano())
	s.mu.Lock()
	s.idleCompacted = false
	s.mu.Unlock()
}

func (s *ResidentSupervisor) RecordKeystroke(latencyNs int64, committedRunes int) {
	if s == nil {
		return
	}
	now := time.Now()
	s.lastInteraction.Store(now.UnixNano())
	s.total.Add(1)
	s.mu.Lock()
	s.idleCompacted = false
	if s.evCount == keystrokeRingCap {
		s.evCount--
	}
	s.events[s.evHead] = telemetryEvent{at: now, latency: latencyNs, runes: committedRunes}
	s.evHead = (s.evHead + 1) % keystrokeRingCap
	s.evCount++
	s.trimLocked(now)
	col := s.collector
	s.mu.Unlock()

	if col != nil && latencyNs >= 0 {
		col.Observe("keystroke", time.Duration(latencyNs))
	}
}

func (s *ResidentSupervisor) trimLocked(now time.Time) {
	cut := now.Add(-60 * time.Second)
	for s.evCount > 0 {
		oldest := (s.evHead - s.evCount + keystrokeRingCap) % keystrokeRingCap
		if !s.events[oldest].at.Before(cut) {
			break
		}
		s.events[oldest] = telemetryEvent{}
		s.evCount--
	}
}

func (s *ResidentSupervisor) Start(ctx context.Context) {
	if s == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	s.mu.Lock()
	if s.cancel != nil {
		s.mu.Unlock()
		return
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	resetCh := make(chan time.Duration, 1)
	s.cancel = cancel
	s.done = done
	s.intervalReset = resetCh
	interval := WatchdogInterval(s.cfg)
	s.mu.Unlock()

	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-runCtx.Done():
				return
			case newInterval := <-resetCh:
				if newInterval > 0 {
					ticker.Reset(newInterval)
				}
			case <-ticker.C:
				s.watchdog(runCtx)
			}
		}
	}()
}

func (s *ResidentSupervisor) Stop() {
	if s == nil {
		return
	}
	s.mu.Lock()
	cancel := s.cancel
	done := s.done
	s.cancel = nil
	s.done = nil
	s.intervalReset = nil
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

func (s *ResidentSupervisor) sampleRuntime() (telemetry.RuntimeSample, bool) {
	s.mu.Lock()
	override := s.samplerOverride
	col := s.collector
	sampler := s.sampler
	s.mu.Unlock()

	var sample telemetry.RuntimeSample
	if override != nil {
		sample = override()
		if sample.CapturedAt.IsZero() {
			sample.CapturedAt = time.Now().UTC()
		}
		if col != nil && sample.NumGoroutine > 0 {
			st := col.ObserveGoroutines(sample.CapturedAt, sample.NumGoroutine)
			return sample, st.LeakSuspected
		}
		return sample, false
	}
	if col != nil {
		sample = col.SampleRuntime()
		return sample, col.SentinelStatus().LeakSuspected
	}
	return sampler.Sample(), false
}

func (s *ResidentSupervisor) watchdog(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	now := time.Now()
	s.mu.Lock()
	cfg := s.cfg
	cooldown := s.memHealCooldown
	if cooldown <= 0 {
		cooldown = defaultMemoryHealCooldown
	}
	activeChecker := s.activeWorkChecker
	col := s.collector
	var doCompact bool
	if cfg.IdleCompactSeconds > 0 && now.Sub(time.Unix(0, s.lastInteraction.Load())) >= time.Duration(cfg.IdleCompactSeconds)*time.Second {
		doCompact = !s.idleCompacted
		if doCompact {
			s.idleCompacted = true
		}
	}
	probes := append([]WatchdogProbe(nil), s.probes...)
	healthy := append([]bool(nil), s.probeHealthy...)
	s.mu.Unlock()

	if doCompact {
		s.compact(ctx)
	}
	for i, p := range probes {
		if ctx.Err() != nil {
			return
		}
		ok, err := p(ctx)
		if err != nil {
			ok = false
		}
		if ok && (i >= len(healthy) || !healthy[i]) {
			s.heals.Add(1)
		}
		s.mu.Lock()
		if i < len(s.probeHealthy) {
			s.probeHealthy[i] = ok
		}
		if i < len(s.probeObserved) {
			s.probeObserved[i] = true
		}
		s.mu.Unlock()
	}
	if ctx.Err() != nil {
		return
	}

	sample, _ := s.sampleRuntime()
	if cfg.MaxMemoryMB > 0 && sample.HeapAllocBytes > uint64(cfg.MaxMemoryMB)*1024*1024 {
		lastNs := s.lastMemoryCompact.Load()
		if lastNs == 0 || now.Sub(time.Unix(0, lastNs)) >= cooldown {
			s.lastMemoryCompact.Store(now.UnixNano())
			healCtx, cancelHeal := context.WithTimeout(ctx, memoryHealTimeout)
			s.compact(healCtx)
			cancelHeal()
			busy := activeChecker != nil && activeChecker()
			if !busy {
				debug.FreeOSMemory()
			}
			s.memoryHeals.Add(1)
			if col != nil {
				col.RecordEvent(
					"warn",
					"self_heal",
					fmt.Sprintf("mild memory heal alloc=%.1fMB limit=%dMB active_work=%v", sample.AllocMB, cfg.MaxMemoryMB, busy),
				)
			}
		}
	}
	if ctx.Err() != nil {
		return
	}
	s.mu.Lock()
	cb := s.onHealthCheck
	s.mu.Unlock()
	if cb != nil {
		cb(s.Snapshot())
	}
}

func (s *ResidentSupervisor) compact(ctx context.Context) {
	s.compactions.Add(1)
	s.mu.Lock()
	hooks := append([]CompactionHook(nil), s.hooks...)
	s.mu.Unlock()
	for _, h := range hooks {
		_ = h(ctx)
	}
}

func (s *ResidentSupervisor) healthLocked() (bool, string) {
	if len(s.probes) == 0 {
		return true, HealthStatusHealthy
	}
	anyObserved := false
	allHealthy := true
	for i := range s.probes {
		observed := i < len(s.probeObserved) && s.probeObserved[i]
		ok := i < len(s.probeHealthy) && s.probeHealthy[i]
		if observed {
			anyObserved = true
			if !ok {
				return false, HealthStatusDegraded
			}
		} else {
			allHealthy = false
		}
	}
	if !anyObserved || !allHealthy {
		return false, HealthStatusInitializing
	}
	return true, HealthStatusHealthy
}

func (s *ResidentSupervisor) Snapshot() HealthSnapshot {
	if s == nil {
		return HealthSnapshot{Healthy: false, HealthStatus: HealthStatusStopped}
	}
	now := time.Now()
	sample, leakSuspected := s.sampleRuntime()

	s.mu.Lock()
	s.trimLocked(now)
	var runes int
	lat := make([]int64, 0, s.evCount)
	start := (s.evHead - s.evCount + keystrokeRingCap) % keystrokeRingCap
	for i := 0; i < s.evCount; i++ {
		e := s.events[(start+i)%keystrokeRingCap]
		runes += e.runes
		lat = append(lat, e.latency)
	}
	healthy, status := s.healthLocked()
	s.mu.Unlock()

	sort.Slice(lat, func(i, j int) bool { return lat[i] < lat[j] })
	var p50, p99 float64
	if len(lat) > 0 {
		p50 = float64(lat[(len(lat)*50+99)/100-1]) / 1000
		p99 = float64(lat[(len(lat)*99+99)/100-1]) / 1000
	}
	cpm := float64(runes)
	wpm := cpm / 5
	return HealthSnapshot{
		AllocMB:                sample.AllocMB,
		SysMB:                  sample.SysMB,
		HeapGoalMB:             sample.HeapGoalMB,
		GCPauseP99Us:           sample.GCPauseP99Us,
		NumGoroutine:           sample.NumGoroutine,
		GoroutineLeakSuspected: leakSuspected,
		Uptime:                 now.Sub(s.started),
		CurrentWPM:             wpm,
		CurrentCharsPerMinute:  cpm,
		CurrentWordsPerMinute:  wpm,
		P50LatencyUs:           p50,
		TotalKeystrokes:        s.total.Load(),
		P99LatencyUs:           p99,
		CompactionRuns:         s.compactions.Load(),
		SelfHealCount:          s.heals.Load(),
		MemorySelfHealCount:    s.memoryHeals.Load(),
		Healthy:                healthy,
		HealthStatus:           status,
	}
}
