package runtime

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
)

// Lane identifies the scheduling priority tier of a WorkPool task.
type Lane int

const (
	LaneInteractive Lane = 0
	LaneIO          Lane = 1
	LaneBackground  Lane = 2
)

const numLanes = 3

// String returns the canonical lowercase lane name.
func (l Lane) String() string {
	switch l {
	case LaneInteractive:
		return "interactive"
	case LaneIO:
		return "io"
	case LaneBackground:
		return "background"
	default:
		return "unknown"
	}
}

var (
	// ErrPoolClosed is returned when submitting work to a closed WorkPool.
	ErrPoolClosed = errors.New("runtime: work pool closed")
	// ErrQueueFull is returned when a lane's bounded queue is at capacity.
	ErrQueueFull = errors.New("runtime: work pool queue full")
)

// TaskEvent reports execution timings and terminal outcome for one scheduled task.
type TaskEvent struct {
	Lane         Lane
	Name         string
	QueueWait    time.Duration
	ExecDuration time.Duration
	Superseded   bool
	Panicked     bool
	Err          error
}

// WorkPoolOptions configures worker counts, per-lane queue capacities, and telemetry observer.
type WorkPoolOptions struct {
	InteractiveConcurrency int
	IOConcurrency          int
	BackgroundConcurrency  int
	QueueCapacity          [numLanes]int
	Observer               func(TaskEvent)
}

// LaneStats reports per-lane queue and execution counters.
type LaneStats struct {
	Concurrency int    `json:"concurrency"`
	QueueCap    int    `json:"queueCap"`
	Queued      int    `json:"queued"`
	InFlight    int    `json:"inFlight"`
	Completed   uint64 `json:"completed"`
	Dropped     uint64 `json:"dropped"`
	Superseded  uint64 `json:"superseded"`
	Panics      uint64 `json:"panics"`
}

// WorkPoolStats captures a point-in-time snapshot of WorkPool utilization.
type WorkPoolStats struct {
	Workers             int                 `json:"workers"`
	Closed              bool                `json:"closed"`
	Lanes               [numLanes]LaneStats `json:"lanes"`
	SingleflightDeduped uint64              `json:"singleflightDeduped"`
}

type workTask struct {
	lane       Lane
	name       string
	ctx        context.Context
	cancel     context.CancelFunc
	stopPoolFn func() bool
	fn         func(context.Context) error
	done       chan error
	enqueuedAt time.Time
	latestKey  string
	latestSeq  uint64
}

type latestEntry struct {
	seq    uint64
	cancel context.CancelFunc
	queued *workTask
}

type flightCall struct {
	ctx      context.Context
	cancel   context.CancelFunc
	stopFn   func() bool
	done     chan struct{}
	val      any
	err      error
	waiters  int
	finished bool
}

// WorkPool is a fixed-worker, strict-priority bounded goroutine pool with
// LatestWins superseding queues and Singleflight deduplication.
type WorkPool struct {
	observer func(TaskEvent)
	baseCtx  context.Context
	cancel   context.CancelFunc

	mu         sync.Mutex
	cond       *sync.Cond
	closed     bool
	laneCap    [numLanes]int
	queueCap   [numLanes]int
	queues     [numLanes][]*workTask
	inFlight   [numLanes]int
	completed  [numLanes]atomic.Uint64
	dropped    [numLanes]atomic.Uint64
	superseded [numLanes]atomic.Uint64
	panics     [numLanes]atomic.Uint64
	deduped    atomic.Uint64

	latest  map[string]*latestEntry
	flights map[string]*flightCall

	totalWorkers int
	wg           sync.WaitGroup
}

func normalizeWorkPoolOptions(opts WorkPoolOptions) WorkPoolOptions {
	procs := runtime.GOMAXPROCS(0)
	if procs < 1 {
		procs = 1
	}
	if opts.InteractiveConcurrency <= 0 {
		n := procs / 2
		if n < 2 {
			n = 2
		}
		if n > 4 {
			n = 4
		}
		opts.InteractiveConcurrency = n
	}
	if opts.IOConcurrency <= 0 {
		n := procs
		if n < 2 {
			n = 2
		}
		if n > 4 {
			n = 4
		}
		opts.IOConcurrency = n
	}
	if opts.BackgroundConcurrency <= 0 {
		opts.BackgroundConcurrency = 2
	}
	defaults := [numLanes]int{64, 128, 64}
	for i := 0; i < numLanes; i++ {
		if opts.QueueCapacity[i] <= 0 {
			opts.QueueCapacity[i] = defaults[i]
		}
	}
	return opts
}

func normalizeLane(lane Lane) Lane {
	if lane < LaneInteractive || lane > LaneBackground {
		return LaneBackground
	}
	return lane
}

// NewWorkPool creates and starts a bounded WorkPool with the configured per-lane budgets.
func NewWorkPool(opts WorkPoolOptions) *WorkPool {
	opts = normalizeWorkPoolOptions(opts)
	baseCtx, cancel := context.WithCancel(context.Background())
	p := &WorkPool{
		observer:     opts.Observer,
		baseCtx:      baseCtx,
		cancel:       cancel,
		laneCap:      [numLanes]int{opts.InteractiveConcurrency, opts.IOConcurrency, opts.BackgroundConcurrency},
		queueCap:     opts.QueueCapacity,
		latest:       make(map[string]*latestEntry),
		flights:      make(map[string]*flightCall),
		totalWorkers: opts.InteractiveConcurrency + opts.IOConcurrency + opts.BackgroundConcurrency,
	}
	p.cond = sync.NewCond(&p.mu)
	p.wg.Add(p.totalWorkers)
	for i := 0; i < p.totalWorkers; i++ {
		go p.workerLoop()
	}
	return p
}

// Submit enqueues fn on lane and returns a buffered error channel resolved when execution finishes.
func (p *WorkPool) Submit(ctx context.Context, lane Lane, name string, fn func(context.Context) error) (<-chan error, error) {
	if p == nil {
		return nil, ErrPoolClosed
	}
	lane = normalizeLane(lane)
	if fn == nil {
		fn = func(context.Context) error { return nil }
	}
	if ctx == nil {
		ctx = context.Background()
	}

	taskCtx, taskCancel := context.WithCancel(ctx)
	stopPoolFn := context.AfterFunc(p.baseCtx, taskCancel)
	done := make(chan error, 1)
	t := &workTask{
		lane:       lane,
		name:       name,
		ctx:        taskCtx,
		cancel:     taskCancel,
		stopPoolFn: stopPoolFn,
		fn:         fn,
		done:       done,
		enqueuedAt: time.Now(),
	}

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		stopPoolFn()
		taskCancel()
		return nil, ErrPoolClosed
	}
	if len(p.queues[lane]) >= p.queueCap[lane] {
		p.dropped[lane].Add(1)
		p.mu.Unlock()
		stopPoolFn()
		taskCancel()
		return nil, ErrQueueFull
	}
	p.queues[lane] = append(p.queues[lane], t)
	p.cond.Signal()
	p.mu.Unlock()
	return done, nil
}

// Do submits fn on lane and waits for either task completion or ctx cancellation.
func (p *WorkPool) Do(ctx context.Context, lane Lane, name string, fn func(context.Context) error) error {
	done, err := p.Submit(ctx, lane, name, fn)
	if err != nil {
		return err
	}
	if ctx == nil {
		return <-done
	}
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// SubmitLatest enforces LatestWins semantics for key: any older still-queued task for
// key is removed from its queue immediately without running, any in-flight older task has
// its context canceled, and the new task executes with the latest key context.
func (p *WorkPool) SubmitLatest(ctx context.Context, lane Lane, key string, fn func(context.Context) error) <-chan error {
	done := make(chan error, 1)
	if p == nil {
		done <- ErrPoolClosed
		return done
	}
	lane = normalizeLane(lane)
	if fn == nil {
		fn = func(context.Context) error { return nil }
	}
	if ctx == nil {
		ctx = context.Background()
	}

	taskCtx, taskCancel := context.WithCancel(ctx)
	stopPoolFn := context.AfterFunc(p.baseCtx, taskCancel)

	var replacedQueued *workTask
	var prevCancel context.CancelFunc

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		stopPoolFn()
		taskCancel()
		done <- ErrPoolClosed
		return done
	}
	var seq uint64 = 1
	if prev, ok := p.latest[key]; ok {
		seq = prev.seq + 1
		prevCancel = prev.cancel
		if prev.queued != nil {
			replacedQueued = prev.queued
			p.removeQueuedTaskLocked(replacedQueued)
			p.superseded[replacedQueued.lane].Add(1)
		}
	}
	if len(p.queues[lane]) >= p.queueCap[lane] {
		p.dropped[lane].Add(1)
		p.mu.Unlock()
		if prevCancel != nil {
			prevCancel()
		}
		if replacedQueued != nil {
			p.finishSupersededTask(replacedQueued)
		}
		stopPoolFn()
		taskCancel()
		done <- ErrQueueFull
		return done
	}

	t := &workTask{
		lane:       lane,
		name:       key,
		ctx:        taskCtx,
		cancel:     taskCancel,
		stopPoolFn: stopPoolFn,
		fn:         fn,
		done:       done,
		enqueuedAt: time.Now(),
		latestKey:  key,
		latestSeq:  seq,
	}
	p.latest[key] = &latestEntry{
		seq:    seq,
		cancel: taskCancel,
		queued: t,
	}
	p.queues[lane] = append(p.queues[lane], t)
	p.cond.Signal()
	p.mu.Unlock()

	if prevCancel != nil {
		prevCancel()
	}
	if replacedQueued != nil {
		p.finishSupersededTask(replacedQueued)
	}
	return done
}

func (p *WorkPool) finishSupersededTask(t *workTask) {
	if t.stopPoolFn != nil {
		t.stopPoolFn()
	}
	if t.cancel != nil {
		t.cancel()
	}
	t.done <- context.Canceled
	if p.observer != nil {
		p.observer(TaskEvent{
			Lane:       t.lane,
			Name:       t.name,
			QueueWait:  time.Since(t.enqueuedAt),
			Superseded: true,
			Err:        context.Canceled,
		})
	}
}

func (p *WorkPool) removeQueuedTaskLocked(target *workTask) bool {
	q := p.queues[target.lane]
	for i, item := range q {
		if item == target {
			copy(q[i:], q[i+1:])
			q[len(q)-1] = nil
			p.queues[target.lane] = q[:len(q)-1]
			return true
		}
	}
	return false
}

// DoSingleflight coalesces concurrent calls sharing key on lane so fn executes at most
// once while callers wait. Canceling one waiter only cancels fn if all waiters leave.
func (p *WorkPool) DoSingleflight(ctx context.Context, lane Lane, key string, fn func(context.Context) (any, error)) (val any, shared bool, err error) {
	if p == nil {
		return nil, false, ErrPoolClosed
	}
	lane = normalizeLane(lane)
	if fn == nil {
		fn = func(context.Context) (any, error) { return nil, nil }
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil, false, ErrPoolClosed
	}
	if call, ok := p.flights[key]; ok {
		call.waiters++
		p.deduped.Add(1)
		p.mu.Unlock()
		return p.awaitFlight(ctx, key, call, true)
	}

	flightCtx, flightCancel := context.WithCancel(p.baseCtx)
	call := &flightCall{
		ctx:     flightCtx,
		cancel:  flightCancel,
		done:    make(chan struct{}),
		waiters: 1,
	}
	if len(p.queues[lane]) >= p.queueCap[lane] {
		p.dropped[lane].Add(1)
		p.mu.Unlock()
		flightCancel()
		return nil, false, ErrQueueFull
	}

	taskDone := make(chan error, 1)
	t := &workTask{
		lane:       lane,
		name:       "singleflight:" + key,
		ctx:        flightCtx,
		cancel:     flightCancel,
		enqueuedAt: time.Now(),
		done:       taskDone,
		fn: func(runCtx context.Context) error {
			res, runErr := fn(runCtx)
			p.mu.Lock()
			call.val = res
			call.err = runErr
			call.finished = true
			if cur := p.flights[key]; cur == call {
				delete(p.flights, key)
			}
			p.mu.Unlock()
			close(call.done)
			flightCancel()
			return runErr
		},
	}
	p.flights[key] = call
	p.queues[lane] = append(p.queues[lane], t)
	p.cond.Signal()
	p.mu.Unlock()

	return p.awaitFlight(ctx, key, call, false)
}

func (p *WorkPool) awaitFlight(ctx context.Context, key string, call *flightCall, isShared bool) (any, bool, error) {
	select {
	case <-call.done:
		return call.val, isShared, call.err
	case <-ctx.Done():
		p.mu.Lock()
		call.waiters--
		shouldCancel := call.waiters <= 0 && !call.finished
		if shouldCancel && p.flights[key] == call {
			delete(p.flights, key)
		}
		p.mu.Unlock()
		if shouldCancel {
			call.cancel()
		}
		return nil, isShared, ctx.Err()
	}
}

func (p *WorkPool) workerLoop() {
	defer p.wg.Done()
	for {
		task := p.nextTask()
		if task == nil {
			return
		}
		p.runTask(task)
	}
}

func (p *WorkPool) nextTask() *workTask {
	p.mu.Lock()
	defer p.mu.Unlock()
	for {
		if p.closed {
			return nil
		}
		for l := 0; l < numLanes; l++ {
			if len(p.queues[l]) > 0 && p.inFlight[l] < p.laneCap[l] {
				task := p.queues[l][0]
				copy(p.queues[l], p.queues[l][1:])
				p.queues[l][len(p.queues[l])-1] = nil
				p.queues[l] = p.queues[l][:len(p.queues[l])-1]
				p.inFlight[l]++
				if task.latestKey != "" {
					if ent := p.latest[task.latestKey]; ent != nil && ent.queued == task {
						ent.queued = nil
					}
				}
				return task
			}
		}
		p.cond.Wait()
	}
}

func (p *WorkPool) runTask(task *workTask) {
	waitDur := time.Since(task.enqueuedAt)
	var execDur time.Duration
	var taskErr error
	var panicked bool

	if err := task.ctx.Err(); err != nil {
		taskErr = err
	} else {
		start := time.Now()
		func() {
			defer func() {
				if r := recover(); r != nil {
					panicked = true
					p.panics[task.lane].Add(1)
					taskErr = fmt.Errorf("workpool panic in %s: %v", task.name, r)
				}
			}()
			taskErr = task.fn(task.ctx)
		}()
		execDur = time.Since(start)
	}

	if task.stopPoolFn != nil {
		task.stopPoolFn()
	}
	if task.cancel != nil {
		task.cancel()
	}

	p.mu.Lock()
	p.inFlight[task.lane]--
	if task.latestKey != "" {
		if ent := p.latest[task.latestKey]; ent != nil && ent.seq == task.latestSeq {
			delete(p.latest, task.latestKey)
		}
	}
	p.completed[task.lane].Add(1)
	p.cond.Signal()
	p.mu.Unlock()

	if task.done != nil {
		task.done <- taskErr
	}
	if p.observer != nil {
		p.observer(TaskEvent{
			Lane:         task.lane,
			Name:         task.name,
			QueueWait:    waitDur,
			ExecDuration: execDur,
			Panicked:     panicked,
			Err:          taskErr,
		})
	}
}

// Stats returns a point-in-time snapshot of worker counts and queue/execution counters.
func (p *WorkPool) Stats() WorkPoolStats {
	if p == nil {
		return WorkPoolStats{Closed: true}
	}
	p.mu.Lock()
	var stats WorkPoolStats
	stats.Workers = p.totalWorkers
	stats.Closed = p.closed
	for l := 0; l < numLanes; l++ {
		stats.Lanes[l] = LaneStats{
			Concurrency: p.laneCap[l],
			QueueCap:    p.queueCap[l],
			Queued:      len(p.queues[l]),
			InFlight:    p.inFlight[l],
			Completed:   p.completed[l].Load(),
			Dropped:     p.dropped[l].Load(),
			Superseded:  p.superseded[l].Load(),
			Panics:      p.panics[l].Load(),
		}
	}
	p.mu.Unlock()
	stats.SingleflightDeduped = p.deduped.Load()
	return stats
}

// Close stops accepting new tasks, fails queued unstarted tasks with ErrPoolClosed,
// cancels active task contexts, and waits for workers to exit until ctx expires.
func (p *WorkPool) Close(ctx context.Context) error {
	if p == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	p.mu.Lock()
	if !p.closed {
		p.closed = true
		p.cancel()
		var leftover []*workTask
		for l := 0; l < numLanes; l++ {
			leftover = append(leftover, p.queues[l]...)
			p.queues[l] = nil
		}
		for _, call := range p.flights {
			call.finished = true
			close(call.done)
			call.cancel()
		}
		clear(p.flights)
		clear(p.latest)
		p.cond.Broadcast()
		p.mu.Unlock()
		for _, t := range leftover {
			if t.stopPoolFn != nil {
				t.stopPoolFn()
			}
			if t.cancel != nil {
				t.cancel()
			}
			if t.done != nil {
				t.done <- ErrPoolClosed
			}
		}
	} else {
		p.mu.Unlock()
	}

	done := make(chan struct{})
	go func() {
		p.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
