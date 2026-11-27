package runtime

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestWorkPoolPriorityAndBoundedConcurrency(t *testing.T) {
	pool := NewWorkPool(WorkPoolOptions{
		InteractiveConcurrency: 1,
		IOConcurrency:          1,
		BackgroundConcurrency:  1,
		QueueCapacity:          [3]int{32, 32, 32},
	})
	defer func() { _ = pool.Close(context.Background()) }()

	bgStarted := make(chan struct{})
	releaseBG := make(chan struct{})
	bgDone, err := pool.Submit(context.Background(), LaneBackground, "bg-hold", func(ctx context.Context) error {
		close(bgStarted)
		<-releaseBG
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	<-bgStarted

	// Enqueue extra background tasks that will queue behind interactive work.
	for i := 0; i < 5; i++ {
		if _, err := pool.Submit(context.Background(), LaneBackground, "bg-queued", func(ctx context.Context) error {
			time.Sleep(10 * time.Millisecond)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}

	var orderMu sync.Mutex
	var order []string
	interDone, err := pool.Submit(context.Background(), LaneInteractive, "inter-fast", func(ctx context.Context) error {
		orderMu.Lock()
		order = append(order, "interactive")
		orderMu.Unlock()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := <-interDone; err != nil {
		t.Fatalf("interactive failed: %v", err)
	}

	close(releaseBG)
	if err := <-bgDone; err != nil {
		t.Fatalf("bg-hold failed: %v", err)
	}

	orderMu.Lock()
	defer orderMu.Unlock()
	if len(order) != 1 || order[0] != "interactive" {
		t.Fatalf("expected interactive task to preempt queued background work, got %v", order)
	}
}

func TestWorkPoolSubmitLatestSupersedesBurst(t *testing.T) {
	var supersededEvents atomic.Int32
	pool := NewWorkPool(WorkPoolOptions{
		InteractiveConcurrency: 1,
		IOConcurrency:          1,
		BackgroundConcurrency:  1,
		Observer: func(ev TaskEvent) {
			if ev.Superseded {
				supersededEvents.Add(1)
			}
		},
	})
	defer func() { _ = pool.Close(context.Background()) }()

	// Hold the interactive lane momentarily so rapid SubmitLatest calls queue up cleanly.
	started := make(chan struct{})
	release := make(chan struct{})
	_, err := pool.Submit(context.Background(), LaneInteractive, "blocker", func(ctx context.Context) error {
		close(started)
		<-release
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	<-started

	var executed atomic.Int32
	var lastVal atomic.Int32
	const burst = 50
	chans := make([]<-chan error, 0, burst)
	for i := 1; i <= burst; i++ {
		v := int32(i)
		ch := pool.SubmitLatest(context.Background(), LaneInteractive, "clip-search", func(ctx context.Context) error {
			executed.Add(1)
			lastVal.Store(v)
			return nil
		})
		chans = append(chans, ch)
	}

	close(release)

	for i := 0; i < burst-1; i++ {
		if err := <-chans[i]; !errors.Is(err, context.Canceled) {
			t.Fatalf("entry %d err = %v, want context.Canceled", i, err)
		}
	}
	if err := <-chans[burst-1]; err != nil {
		t.Fatalf("final entry err = %v", err)
	}
	if executed.Load() != 1 || lastVal.Load() != burst {
		t.Fatalf("executed=%d lastVal=%d, want executed=1 lastVal=%d", executed.Load(), lastVal.Load(), burst)
	}
	if supersededEvents.Load() == 0 {
		t.Fatal("expected superseded telemetry events")
	}
}

func TestWorkPoolSingleflightDedupAndPartialCancel(t *testing.T) {
	pool := NewWorkPool(WorkPoolOptions{})
	defer func() { _ = pool.Close(context.Background()) }()

	var runs atomic.Int32
	gate := make(chan struct{})
	started := make(chan struct{}, 1)

	const callers = 20
	var wg sync.WaitGroup
	wg.Add(callers)
	results := make([]int, callers)
	sharedFlags := make([]bool, callers)
	errs := make([]error, callers)

	// One caller cancels early; the rest must still finish cleanly.
	cancelCtx, cancelOne := context.WithCancel(context.Background())
	for i := 0; i < callers; i++ {
		idx := i
		go func() {
			defer wg.Done()
			ctx := context.Background()
			if idx == 0 {
				ctx = cancelCtx
			}
			val, shared, err := pool.DoSingleflight(ctx, LaneIO, "decode:asset-1", func(runCtx context.Context) (any, error) {
				runs.Add(1)
				select {
				case started <- struct{}{}:
				default:
				}
				select {
				case <-gate:
					return 42, nil
				case <-runCtx.Done():
					return nil, runCtx.Err()
				}
			})
			errs[idx] = err
			sharedFlags[idx] = shared
			if n, ok := val.(int); ok {
				results[idx] = n
			}
		}()
	}

	<-started
	cancelOne()
	time.Sleep(20 * time.Millisecond)
	close(gate)
	wg.Wait()

	if got := runs.Load(); got != 1 {
		t.Fatalf("singleflight executed %d times, want 1", got)
	}
	if !errors.Is(errs[0], context.Canceled) {
		t.Fatalf("canceled waiter err = %v, want context.Canceled", errs[0])
	}
	sharedCount := 0
	for i := 1; i < callers; i++ {
		if errs[i] != nil || results[i] != 42 {
			t.Fatalf("caller %d got val=%d err=%v", i, results[i], errs[i])
		}
		if sharedFlags[i] {
			sharedCount++
		}
	}
	if sharedCount == 0 {
		t.Fatal("expected at least one shared=true caller")
	}

	// If the ONLY waiter cancels, the leader context itself should cancel.
	onlyStarted := make(chan struct{})
	leaderCanceled := make(chan struct{})
	onlyCtx, onlyCancel := context.WithCancel(context.Background())
	var onlyErr error
	var wg2 sync.WaitGroup
	wg2.Add(1)
	go func() {
		defer wg2.Done()
		_, _, onlyErr = pool.DoSingleflight(onlyCtx, LaneIO, "decode:only", func(runCtx context.Context) (any, error) {
			close(onlyStarted)
			<-runCtx.Done()
			close(leaderCanceled)
			return nil, runCtx.Err()
		})
	}()
	<-onlyStarted
	onlyCancel()
	<-leaderCanceled
	wg2.Wait()
	if !errors.Is(onlyErr, context.Canceled) {
		t.Fatalf("sole waiter err = %v, want context.Canceled", onlyErr)
	}
}

func TestWorkPoolPanicRecoveryAndNoGoroutineLeak(t *testing.T) {
	before := runtime.NumGoroutine()
	pool := NewWorkPool(WorkPoolOptions{
		InteractiveConcurrency: 2,
		IOConcurrency:          2,
		BackgroundConcurrency:  1,
	})

	err := pool.Do(context.Background(), LaneInteractive, "panic-test", func(ctx context.Context) error {
		panic("boom")
	})
	if err == nil {
		t.Fatal("expected panic error")
	}

	// Pool workers must remain healthy after panic.
	if err := pool.Do(context.Background(), LaneInteractive, "after-panic", func(ctx context.Context) error {
		return nil
	}); err != nil {
		t.Fatalf("follow-up task after panic failed: %v", err)
	}

	stats := pool.Stats()
	if stats.Lanes[LaneInteractive].Panics != 1 {
		t.Fatalf("panics=%d, want 1", stats.Lanes[LaneInteractive].Panics)
	}

	closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := pool.Close(closeCtx); err != nil {
		t.Fatalf("Close failed: %v", err)
	}

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) && runtime.NumGoroutine() > before+2 {
		runtime.Gosched()
		time.Sleep(10 * time.Millisecond)
	}
	if after := runtime.NumGoroutine(); after > before+2 {
		t.Fatalf("goroutines leaked: before=%d after=%d", before, after)
	}
}
