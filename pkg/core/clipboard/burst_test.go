package clipboard

import (
	"fmt"
	"testing"
	"time"
)

func TestCaptureBurstThrottleLimitsStormAndFlushesFinal(t *testing.T) {
	th := NewCaptureBurstThrottle(CaptureBurstOptions{
		MaxBurst: 8,
		Window:   2 * time.Second,
		QuietGap: 250 * time.Millisecond,
	})
	t0 := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)

	var admitted []string
	for i := 0; i < 30; i++ {
		ts := t0.Add(time.Duration(i*15) * time.Millisecond)
		cand := CaptureCandidate{Content: fmt.Sprintf("item-%d", i), Timestamp: ts}
		got, throttled := th.AllowOrCoalesce(ts, cand)
		if !throttled && got != nil {
			admitted = append(admitted, got.Content)
		}
	}
	if len(admitted) != 8 {
		t.Fatalf("admitted during storm = %d, want 8", len(admitted))
	}
	if st := th.Stats(); st.Dropped != 21 || st.Allowed != 8 {
		t.Fatalf("unexpected stats during storm: %+v", st)
	}

	// Before QuietGap elapses, FlushPending returns nil.
	lastAt := t0.Add(29 * 15 * time.Millisecond)
	if fl := th.FlushPending(lastAt.Add(100 * time.Millisecond)); fl != nil {
		t.Fatalf("flushed too early: %+v", fl)
	}

	// After QuietGap elapses, final copy item-29 is preserved and emitted.
	fl := th.FlushPending(lastAt.Add(260 * time.Millisecond))
	if fl == nil || fl.Content != "item-29" {
		t.Fatalf("expected final coalesced item-29, got %+v", fl)
	}
	if st := th.Stats(); st.Coalesced != 1 {
		t.Fatalf("expected coalesced=1, got %+v", st)
	}
}
