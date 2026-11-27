package telemetry

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestFixedHistogramZeroAllocsAndQuantiles(t *testing.T) {
	h := NewFixedHistogram()
	allocs := testing.AllocsPerRun(1000, func() {
		h.Observe(125 * time.Microsecond)
	})
	if allocs != 0 {
		t.Fatalf("FixedHistogram.Observe allocs = %v, want 0", allocs)
	}

	h.Reset()
	samples := []time.Duration{
		5 * time.Microsecond,
		50 * time.Microsecond,
		500 * time.Microsecond,
		5 * time.Millisecond,
		50 * time.Millisecond,
	}
	for _, d := range samples {
		h.Observe(d)
	}
	snap := h.Snapshot()
	if snap.Count != uint64(len(samples)) {
		t.Fatalf("count=%d, want %d", snap.Count, len(samples))
	}
	if snap.MinUs != 5 || snap.MaxUs != 50_000 {
		t.Fatalf("min/max = (%v, %v), want (5, 50000)", snap.MinUs, snap.MaxUs)
	}
	if snap.P50Us < 500 || snap.P99Us < snap.P50Us {
		t.Fatalf("unexpected quantiles: %+v", snap)
	}
}

func TestRuntimeSamplerSample(t *testing.T) {
	s := NewRuntimeSampler()
	s1 := s.Sample()
	if s1.HeapAllocBytes == 0 || s1.SysBytes == 0 || s1.NumGoroutine <= 0 {
		t.Fatalf("unexpected initial runtime sample: %+v", s1)
	}
	if s1.GCPauseP99Us < 0 || s1.SchedLatencyP99Us < 0 {
		t.Fatalf("negative quantile in sample: %+v", s1)
	}
	s2 := s.Sample()
	if s2.CapturedAt.Before(s1.CapturedAt) {
		t.Fatalf("timestamps went backwards: %v < %v", s2.CapturedAt, s1.CapturedAt)
	}
}

func TestRingsWrapCleanly(t *testing.T) {
	sqlRing := NewSlowSQLRing(defaultSlowSQLRingSize)
	for i := 0; i < 45; i++ {
		sqlRing.Record(SlowSQLEntry{
			Op:      "search",
			ExecMs:  float64(i + 1),
			Rows:    i,
			IsWrite: false,
		})
	}
	gotSQL := sqlRing.Snapshot()
	if len(gotSQL) != defaultSlowSQLRingSize {
		t.Fatalf("slowSQL len=%d, want %d", len(gotSQL), defaultSlowSQLRingSize)
	}
	if sqlRing.Count() != 45 {
		t.Fatalf("slowSQL total count=%d, want 45", sqlRing.Count())
	}
	if gotSQL[0].Rows != 44 || gotSQL[len(gotSQL)-1].Rows != 45-defaultSlowSQLRingSize {
		t.Fatalf("unexpected newest/oldest order: first=%+v last=%+v", gotSQL[0], gotSQL[len(gotSQL)-1])
	}

	evRing := NewEventRing(defaultEventRingSize)
	for i := 0; i < 160; i++ {
		evRing.Record("info", "test", string(rune('A'+(i%26))))
	}
	gotEv := evRing.Snapshot()
	if len(gotEv) != defaultEventRingSize {
		t.Fatalf("eventRing len=%d, want %d", len(gotEv), defaultEventRingSize)
	}
}

func TestGoroutineSentinelDetectionAndRecovery(t *testing.T) {
	sent := NewGoroutineSentinel(GoroutineSentinelOptions{
		WindowSize:           10,
		ConsecutiveIncreases: 5,
		MinDelta:             32,
	})
	t0 := time.Now().UTC()

	// Sudden temporary spike does not count as consecutive monotonic growth.
	st := sent.Observe(t0, 20)
	if st.LeakSuspected {
		t.Fatal("unexpected leak on first sample")
	}
	st = sent.Observe(t0.Add(time.Second), 90)
	if st.LeakSuspected {
		t.Fatal("unexpected leak on single spike")
	}
	// Plateau resets consecutive increases.
	st = sent.Observe(t0.Add(2*time.Second), 90)
	if st.LeakSuspected || st.ConsecutiveIncreases != 0 {
		t.Fatalf("expected plateau reset, got %+v", st)
	}

	// Sustained monotonic climb exceeding MinDelta=32 triggers leak alert.
	for i := 1; i <= 5; i++ {
		st = sent.Observe(t0.Add(time.Duration(2+i)*time.Second), 90+i*10)
	}
	if !st.LeakSuspected {
		t.Fatalf("expected LeakSuspected=true after sustained climb, got %+v", st)
	}

	// Stabilization clears suspicion.
	st = sent.Observe(t0.Add(10*time.Second), 140)
	if st.LeakSuspected {
		t.Fatalf("expected LeakSuspected=false after plateau, got %+v", st)
	}
}

func TestCollectorConcurrentObserveAndSnapshot(t *testing.T) {
	col := NewCollector(CollectorOptions{SlowSQLThreshold: 10 * time.Millisecond})
	col.SetWorkPoolProvider(func() WorkPoolSnapshot {
		return WorkPoolSnapshot{Workers: 4}
	})
	col.SetDBProvider(func(context.Context) (DBMetricsSummary, error) {
		return DBMetricsSummary{SchemaVersion: 5, ReaderCount: 4}, nil
	})

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				col.Observe("clipboard_search", 300*time.Microsecond)
				if i%20 == 0 {
					col.RecordSQLQuery("search", false, time.Millisecond, 15*time.Millisecond, 5, nil)
				}
				if i == 50 && id == 0 {
					col.RecordSQLQuery("write", true, 0, time.Millisecond, 0, errors.New("busy"))
				}
				col.RecordEvent("info", "bench", "ok")
				_ = col.Snapshot(context.Background())
			}
		}(g)
	}
	wg.Wait()

	snap := col.Snapshot(context.Background())
	if snap.Histograms["clipboard_search"].Count != 800 {
		t.Fatalf("clipboard_search count=%d, want 800", snap.Histograms["clipboard_search"].Count)
	}
	if snap.SlowSQLCount == 0 || len(snap.RecentSlow) == 0 {
		t.Fatalf("expected slow SQL entries recorded: %+v", snap)
	}
	if snap.WorkPool == nil || snap.WorkPool.Workers != 4 || snap.DB == nil || snap.DB.SchemaVersion != 5 {
		t.Fatalf("missing provider data in snapshot: %+v", snap)
	}
}
