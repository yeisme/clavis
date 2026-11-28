package uiapp

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/yeisme/clavis/internal/storage"
	"github.com/yeisme/clavis/internal/telemetry"
	"github.com/yeisme/clavis/pkg/core/automation"
	"github.com/yeisme/clavis/pkg/core/i18n"
)

var consoleTestNow = time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)

// freezeConsole pins the Console clock and stops the heartbeat from replacing
// seeded readings, for tests that render a fixed snapshot.
func freezeConsole(t *testing.T) {
	t.Helper()
	t.Cleanup(setConsoleClockForTest(func() time.Time { return consoleTestNow }))
	t.Cleanup(setConsolePollForTest(time.Hour, time.Hour))
}

func useEnglish(t *testing.T) {
	t.Helper()
	prev := i18n.Current()
	t.Cleanup(func() { i18n.SetLanguage(prev) })
	i18n.SetLanguage(i18n.English)
}

// seedConsole replaces the loaded snapshot and history with a fixed fixture: a
// heavily loaded system (a nearly full WAL and freelist, a saturated lane that
// dropped work, a lane that panicked, a frame p99 over budget).
func seedConsole(ctrl *AppController) {
	hist := make([]ConsoleSample, 0, 60)
	for i := 0; i < 60; i++ {
		hist = append(hist, ConsoleSample{
			At:      consoleTestNow.Add(time.Duration(i-60) * 2 * time.Second),
			AllocMB: 10 + float64(i%17)*0.4, HeapGoalMB: 45, Goroutines: 80 + i%9,
			DBReads: uint64(1000 + i*12), DBWrites: uint64(100 + i*2), LaneQueued: i % 7, LaneInFlight: 2,
		})
	}
	ctrl.console.mu.Lock()
	defer ctrl.console.mu.Unlock()
	snap := &ctrl.console.snap
	snap.Loaded, snap.Loading, snap.LoadedAt = true, false, consoleTestNow.Add(-3*time.Second)
	snap.Telemetry = telemetry.TelemetrySnapshot{
		Runtime:  telemetry.RuntimeSample{AllocMB: 12.3, SysMB: 80.1, HeapGoalMB: 45.6, NumGoroutine: 87, RunnableGoroutines: 3, GCPauseP99Us: 120, SchedLatencyP99Us: 950},
		Sentinel: telemetry.GoroutineSentinelStatus{Baseline: 80},
		Histograms: map[string]telemetry.HistogramSnapshot{
			"ui_frame":         {Count: 12040, P50Us: 4100, P95Us: 9000, P99Us: 18200},
			"db_read":          {Count: 880, P50Us: 220, P95Us: 900, P99Us: 2400},
			"clipboard_search": {Count: 31, P50Us: 1500, P95Us: 6100, P99Us: 12000},
		},
		WorkPool: &telemetry.WorkPoolSnapshot{Workers: 8, SingleflightDeduped: 1204, Lanes: []telemetry.WorkPoolLaneSnapshot{
			{Name: "interactive", Concurrency: 4, QueueCap: 64, Queued: 60, InFlight: 4, Completed: 123456, Dropped: 3, Superseded: 7},
			{Name: "io", Concurrency: 4, QueueCap: 128, Queued: 5, InFlight: 2, Completed: 8800},
			{Name: "background", Concurrency: 2, QueueCap: 256, Completed: 410, Panics: 1},
		}},
	}
	snap.DBStats = &storage.DBStatsSnapshot{SchemaVersion: 5, DBSizeBytes: 190 << 20, WALSizeBytes: 60 << 20, PageSize: 4096, PageCount: 48640, FreelistCount: 12000, ReaderCount: 4, TotalReads: 9100, TotalWrites: 802, SlowQueries: 3}
	snap.SlowSQL = []storage.SlowQueryRecord{{Op: "clipboard.search", WaitMs: 1.2, ExecMs: 41.5, Rows: 120}, {Op: "capture_assets.list", WaitMs: 0.4, ExecMs: 18, Rows: 8}}
	snap.Daemon = ConsoleDaemonHealth{HealthStatus: "healthy", Healthy: true, Uptime: 3*time.Hour + 12*time.Minute, CompactionRuns: 3, SelfHealCount: 1}
	ctrl.console.history = hist
}

func consoleOKEvents(audit *automation.AuditLog, action string) int {
	n := 0
	for _, ev := range audit.Snapshot() {
		if ev.Tool == action && ev.Status == "ok" {
			n++
		}
	}
	return n
}

func consoleHistoryLen(ctrl *AppController) int {
	ctrl.console.mu.Lock()
	defer ctrl.console.mu.Unlock()
	return len(ctrl.console.history)
}

// ---------------------------------------------------------------- live --

// The heartbeat keeps a Console that is being drawn fresh, and lets go of one
// that is not: no frame, no refresh, no timer left running for a hidden window.
func TestConsoleHeartbeatRefreshesWhileDrawnAndLapsesWhenHidden(t *testing.T) {
	t.Cleanup(setConsolePollForTest(15*time.Millisecond, 15*time.Millisecond))
	ctrl, _, _, _ := newConsoleTestController(t)
	tt := ui.NewTester(ctrl.ConsoleView, 960, 660)
	tt.Frame() // the first frame asks for the first sample and arms the heartbeat

	// In production each finished refresh repaints, which draws the next frame.
	deadline := time.Now().Add(3 * time.Second)
	last := -1
	for consoleHistoryLen(ctrl) < 4 && time.Now().Before(deadline) {
		if n := consoleHistoryLen(ctrl); n != last {
			last = n
			tt.Frame()
		}
		time.Sleep(2 * time.Millisecond)
	}
	if got := consoleHistoryLen(ctrl); got < 4 {
		t.Fatalf("a Console that keeps being drawn collected only %d samples", got)
	}

	// The window is hidden: frames stop. Sampling must stop with them.
	time.Sleep(250 * time.Millisecond) // well past the visibility window; lets one in-flight refresh land
	settled := consoleHistoryLen(ctrl)
	time.Sleep(250 * time.Millisecond)
	if got := consoleHistoryLen(ctrl); got != settled {
		t.Fatalf("a Console that stopped being drawn kept sampling: %d -> %d", settled, got)
	}
	ctrl.console.mu.Lock()
	armed, timer := ctrl.console.pollArmed, ctrl.console.pollTimer
	ctrl.console.mu.Unlock()
	if armed || timer != nil {
		t.Fatalf("the heartbeat left a timer behind after lapsing: armed=%v timer=%v", armed, timer)
	}

	// Drawing again revives it.
	before := consoleHistoryLen(ctrl)
	last = -1
	deadline = time.Now().Add(3 * time.Second)
	for consoleHistoryLen(ctrl) <= before && time.Now().Before(deadline) {
		if n := consoleHistoryLen(ctrl); n != last {
			last = n
			tt.Frame()
		}
		time.Sleep(2 * time.Millisecond)
	}
	if consoleHistoryLen(ctrl) <= before {
		t.Fatal("drawing the Console again did not revive the heartbeat")
	}
}

func TestConsoleHeartbeatStopsOnClose(t *testing.T) {
	t.Cleanup(setConsolePollForTest(10*time.Millisecond, 10*time.Millisecond))
	ctrl, _, _, _ := newConsoleTestController(t)
	tt := ui.NewTester(ctrl.ConsoleView, 960, 660)
	tt.Frame()
	waitUntil(t, 3*time.Second, func() bool { return consoleHistoryLen(ctrl) >= 1 }, "first sample")
	ctrl.RequestConsoleConfirm("vacuum") // arms the expiry timer as well
	ctrl.Close()
	ctrl.console.mu.Lock()
	armed, timer, confirm, confirmTimer := ctrl.console.pollArmed, ctrl.console.pollTimer, ctrl.console.pendingConfirm, ctrl.console.confirmTimer
	ctrl.console.mu.Unlock()
	if armed || timer != nil || confirm != "" || confirmTimer != nil {
		t.Fatalf("Close left Console timers or armed intent behind: armed=%v timer=%v confirm=%q confirmTimer=%v", armed, timer, confirm, confirmTimer)
	}
	settled := consoleHistoryLen(ctrl)
	time.Sleep(120 * time.Millisecond)
	if got := consoleHistoryLen(ctrl); got != settled {
		t.Fatalf("the Console kept sampling after Close: %d -> %d", settled, got)
	}
}

func TestConsoleHistoryStaysBoundedAcrossRefreshes(t *testing.T) {
	t.Cleanup(setConsolePollForTest(time.Hour, time.Hour))
	ctrl, _, _, _ := newConsoleTestController(t)
	waitConsoleLoaded(t, ctrl)
	ctrl.console.mu.Lock()
	for i := 0; i < consoleHistoryCap; i++ {
		ctrl.console.history = appendConsoleSample(ctrl.console.history, ConsoleSample{Goroutines: i})
	}
	ctrl.console.mu.Unlock()
	for i := 0; i < 3; i++ {
		before := ctrl.ConsoleSnapshot().LoadedAt
		ctrl.RefreshConsoleAsync()
		waitUntil(t, 3*time.Second, func() bool {
			s := ctrl.ConsoleSnapshot()
			return !s.Loading && s.LoadedAt.After(before)
		}, "refresh lands")
	}
	snap := ctrl.ConsoleSnapshot()
	if len(snap.History) != consoleHistoryCap {
		t.Fatalf("history length = %d after refreshes, want the cap %d", len(snap.History), consoleHistoryCap)
	}
	// The snapshot hands out a copy: mutating it must not reach the ring.
	snap.History[0].Goroutines = -1
	if ctrl.ConsoleSnapshot().History[0].Goroutines == -1 {
		t.Fatal("ConsoleSnapshot().History aliases the live ring")
	}
}

func TestConsoleFreshnessClassification(t *testing.T) {
	now := consoleTestNow
	for _, tc := range []struct {
		name string
		snap ConsoleSnapshot
		want consoleFreshness
		age  time.Duration
	}{
		{"nothing yet", ConsoleSnapshot{}, consoleWaiting, 0},
		{"first sample on its way", ConsoleSnapshot{Loading: true}, consoleRefreshing, 0},
		{"fresh", ConsoleSnapshot{Loaded: true, LoadedAt: now.Add(-time.Second)}, consoleLive, time.Second},
		{"refreshing but loaded still reads live", ConsoleSnapshot{Loaded: true, Loading: true, LoadedAt: now.Add(-2 * time.Second)}, consoleLive, 2 * time.Second},
		{"at the stale edge", ConsoleSnapshot{Loaded: true, LoadedAt: now.Add(-consoleStaleAfter)}, consoleLive, consoleStaleAfter},
		{"stale", ConsoleSnapshot{Loaded: true, LoadedAt: now.Add(-consoleStaleAfter - time.Second)}, consoleStale, consoleStaleAfter + time.Second},
		{"clock skew never reads negative", ConsoleSnapshot{Loaded: true, LoadedAt: now.Add(time.Minute)}, consoleLive, 0},
	} {
		got, age := consoleFreshnessOf(tc.snap, now)
		if got != tc.want || age != tc.age {
			t.Errorf("%s: got (%v, %v), want (%v, %v)", tc.name, got, age, tc.want, tc.age)
		}
	}
}

// ---------------------------------------------------------- confirmation --

func TestConsoleConfirmExpiresByTheClockAndIsConsumedOnce(t *testing.T) {
	var mu sync.Mutex
	cur := consoleTestNow
	advance := func(d time.Duration) { mu.Lock(); cur = cur.Add(d); mu.Unlock() }
	t.Cleanup(setConsoleClockForTest(func() time.Time { mu.Lock(); defer mu.Unlock(); return cur }))
	t.Cleanup(setConsolePollForTest(time.Hour, time.Hour))
	ctrl, _, _, _ := newConsoleTestController(t)

	ctrl.RequestConsoleConfirm("vacuum")
	if s := ctrl.ConsoleSnapshot(); s.PendingConfirm != "vacuum" || s.ConfirmRemaining != consoleConfirmTTL {
		t.Fatalf("armed confirm = %q with %v left, want vacuum with the full TTL", s.PendingConfirm, s.ConfirmRemaining)
	}
	advance(consoleConfirmTTL - time.Second)
	if s := ctrl.ConsoleSnapshot(); s.PendingConfirm != "vacuum" || s.ConfirmRemaining != time.Second {
		t.Fatalf("a second before expiry: %q with %v left", s.PendingConfirm, s.ConfirmRemaining)
	}
	advance(2 * time.Second)
	if s := ctrl.ConsoleSnapshot(); s.PendingConfirm != "" {
		t.Fatalf("the confirmation outlived its TTL: %q", s.PendingConfirm)
	}
	if ctrl.consumeConsoleConfirm("vacuum") {
		t.Fatal("an expired confirmation must not be consumable")
	}

	// A second click on the same button finds nothing left to consume.
	ctrl.RequestConsoleConfirm("vacuum")
	if !ctrl.consumeConsoleConfirm("vacuum") {
		t.Fatal("the armed confirmation must be consumable once")
	}
	if ctrl.consumeConsoleConfirm("vacuum") {
		t.Fatal("a confirmation must be consumable only once")
	}

	// A banner for one action cannot be used to run another.
	ctrl.RequestConsoleConfirm("vacuum")
	if ctrl.consumeConsoleConfirm("orphan_gc") {
		t.Fatal("a confirmation for vacuum consumed as orphan_gc")
	}
	if got := ctrl.ConsoleSnapshot().PendingConfirm; got != "vacuum" {
		t.Fatalf("a refused consume must leave the armed confirmation alone, got %q", got)
	}
}

func TestConsoleDestructiveActionRunsOnlyFromTheArmedConfirmation(t *testing.T) {
	t.Cleanup(setConsolePollForTest(time.Hour, time.Hour))
	ctrl, _, audit, _ := newConsoleTestController(t)

	ctrl.dispatchConsoleActionAsync("vacuum", true) // nobody armed it
	time.Sleep(150 * time.Millisecond)
	if n := consoleOKEvents(audit, "vacuum"); n != 0 {
		t.Fatalf("an unarmed destructive action ran %d times", n)
	}

	ctrl.RequestConsoleConfirm("vacuum")
	ctrl.dispatchConsoleActionAsync("vacuum", true)
	waitUntil(t, 3*time.Second, func() bool { return consoleOKEvents(audit, "vacuum") == 1 }, "armed vacuum runs")

	ctrl.dispatchConsoleActionAsync("vacuum", true) // the confirmation was spent
	time.Sleep(150 * time.Millisecond)
	if n := consoleOKEvents(audit, "vacuum"); n != 1 {
		t.Fatalf("a spent confirmation ran vacuum again: %d runs", n)
	}
}

func TestConsoleActionDoubleDispatchRunsOnce(t *testing.T) {
	t.Cleanup(setConsolePollForTest(time.Hour, time.Hour))
	ctrl, _, audit, _ := newConsoleTestController(t)
	started := make(chan struct{}, 4)
	release := make(chan struct{})
	ctrl.console.mu.Lock()
	ctrl.console.beforeRun = func(string) {
		started <- struct{}{}
		<-release
	}
	ctrl.console.mu.Unlock()

	ctrl.dispatchConsoleActionAsync("db_check", false)
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("the action never started")
	}
	if !ctrl.ConsoleSnapshot().Busy["db_check"] {
		t.Fatal("a running action must be reported Busy")
	}
	ctrl.dispatchConsoleActionAsync("db_check", false) // the double click
	select {
	case <-started:
		t.Fatal("a second dispatch of a running action started another run")
	case <-time.After(150 * time.Millisecond):
	}
	close(release)
	waitUntil(t, 3*time.Second, func() bool { return !ctrl.ConsoleSnapshot().Busy["db_check"] }, "action finishes")
	if n := consoleOKEvents(audit, "db_check"); n != 1 {
		t.Fatalf("db_check ran %d times, want exactly 1", n)
	}

	// Once finished it can run again.
	ctrl.console.mu.Lock()
	ctrl.console.beforeRun = nil
	ctrl.console.mu.Unlock()
	ctrl.dispatchConsoleActionAsync("db_check", false)
	waitUntil(t, 3*time.Second, func() bool { return consoleOKEvents(audit, "db_check") == 2 }, "second run after the first finished")
}

func TestConsoleInFlightMarkerGoesStale(t *testing.T) {
	var mu sync.Mutex
	cur := consoleTestNow
	t.Cleanup(setConsoleClockForTest(func() time.Time { mu.Lock(); defer mu.Unlock(); return cur }))
	t.Cleanup(setConsolePollForTest(time.Hour, time.Hour))
	ctrl, _, _, _ := newConsoleTestController(t)

	if !ctrl.beginConsoleAction("db_check") {
		t.Fatal("the first begin must succeed")
	}
	if ctrl.beginConsoleAction("db_check") {
		t.Fatal("a second begin while running must be refused")
	}
	// A task the WorkPool cancelled before it ever ran never clears its marker;
	// the marker must not disable the button for good.
	mu.Lock()
	cur = cur.Add(consoleActionStaleAfter + time.Second)
	mu.Unlock()
	if ctrl.ConsoleSnapshot().Busy["db_check"] {
		t.Fatal("a stale in-flight marker still reads Busy")
	}
	if !ctrl.beginConsoleAction("db_check") {
		t.Fatal("a stale in-flight marker must not block a new run")
	}
}

// ---------------------------------------------------------------- display --

func TestConsoleBusyButtonReadsRunningAndIgnoresClicks(t *testing.T) {
	useEnglish(t)
	freezeConsole(t)
	ctrl, _, audit, _ := newConsoleTestController(t)
	waitConsoleLoaded(t, ctrl)
	seedConsole(ctrl)
	ctrl.console.mu.Lock()
	ctrl.console.inflight = map[string]time.Time{"db_check": consoleTestNow}
	ctrl.console.mu.Unlock()
	ctrl.SetConsoleTab(ConsoleTabPerfDB)

	tt := ui.NewTester(ctrl.ConsoleView, 960, 760)
	tt.Frame()
	if _, ok := tt.Find("QuickCheck"); ok {
		t.Fatal("a running action's button must not keep its idle label")
	}
	if !tt.HasText("QuickCheck…") {
		t.Fatalf("expected the running label, got %v", tt.Texts())
	}
	_ = tt.Click("QuickCheck…")
	time.Sleep(100 * time.Millisecond)
	if n := consoleOKEvents(audit, "db_check"); n != 0 {
		t.Fatalf("clicking a running action's button ran it %d times", n)
	}
	if _, ok := tt.Find("Optimize"); !ok {
		t.Fatal("the other actions stay available while one runs")
	}
}

func TestConsoleHealthCardShowsLiveReadingsAndASparklineTableView(t *testing.T) {
	useEnglish(t)
	freezeConsole(t)
	ctrl, _, _, _ := newConsoleTestController(t)
	waitConsoleLoaded(t, ctrl)
	seedConsole(ctrl)
	ctrl.SetConsoleTab(ConsoleTabOverview)
	tt := ui.NewTester(ctrl.ConsoleView, 960, 660)
	tt.Frame()
	for _, want := range []string{"Live · 3s", "12.3 MB", "Heap goal 45.6 MB · system 80.1 MB", "Goroutine baseline 80 · runnable 3",
		"GC p99 120µs · scheduler p99 950µs", "Uptime 3h 12m · compactions 3 · self-heals 1 (memory 0)"} {
		if !tt.HasText(want) {
			t.Errorf("health card is missing %q; texts=%v", want, tt.Texts())
		}
	}
	// A sparkline's label is its table view: what it plots and its range.
	var spark string
	for _, a := range tt.AccessAll() {
		if strings.HasPrefix(a.Name, "Heap,") {
			spark = a.Name
		}
	}
	if spark == "" {
		t.Fatal("the heap sparkline carries no accessible summary")
	}
	for _, want := range []string{"last 2m", "min ", "max ", "now "} {
		if !strings.Contains(spark, want) {
			t.Errorf("sparkline summary %q lacks %q", spark, want)
		}
	}
}

func TestConsolePerfDBShowsPoolDatabaseAndLatencyReadings(t *testing.T) {
	useEnglish(t)
	freezeConsole(t)
	ctrl, _, _, _ := newConsoleTestController(t)
	waitConsoleLoaded(t, ctrl)
	seedConsole(ctrl)
	ctrl.SetConsoleTab(ConsoleTabPerfDB)
	tt := ui.NewTester(ctrl.ConsoleView, 960, 900)
	tt.Frame()
	for _, want := range []string{
		"Schema v5", "4 readers", "3 slow queries", // pills
		"Database 190.0 MB · 48640 pages × 4.0 KB",
		"60.0 MB / 64.0 MB", "25% (12000)", // WAL and freelist meters, in human units
		"Many free pages",                      // the vacuum hint
		"Queue 60/64", "Dropped 3", "Panics 1", // lanes
		"65 queued · 6 running",
		"18.2ms",           // the frame p99 that is over budget
		"clipboard.search", // slow SQL, worst first
	} {
		if !tt.HasText(want) {
			t.Errorf("Perf & DB is missing %q; texts=%v", want, tt.Texts())
		}
	}
	// The over-budget row is flagged for assistive technology, not by colour alone.
	if _, ok := tt.AccessByRole(ui.RoleImage, "Over the 16 ms frame budget"); !ok {
		t.Error("the ui_frame row's over-budget flag is not exposed to assistive technology")
	}
	// The WAL meter says its name, its reading and that it is in warning, in words.
	wal, ok := tt.AccessByRole(ui.RoleMeter, "WAL")
	if !ok {
		t.Fatal("the WAL track is not exposed as a meter")
	}
	if wal.Value != "60.0 MB / 64.0 MB" || wal.Description != "Warning" {
		t.Errorf("WAL meter value=%q description=%q, want its reading and a Warning", wal.Value, wal.Description)
	}
	if q, ok := tt.AccessByRole(ui.RoleMeter, "io"); !ok || q.Description != "" {
		t.Errorf("a lane under its limit is a plain meter; got ok=%v description=%q", ok, q.Description)
	}
	// Worst first: 42.7 ms (clipboard.search) before 18.4 ms.
	a, _ := tt.Find("clipboard.search")
	b, _ := tt.Find("capture_assets.list")
	if !(a.Y < b.Y) {
		t.Errorf("slow SQL is not sorted worst first: clipboard.search y=%.0f, capture_assets.list y=%.0f", a.Y, b.Y)
	}
}

// Two 190dp cards cannot show a single-line reading: under 520dp of content
// the card grids fold to one column.
func TestConsoleCardGridsFoldToOneColumnWhenNarrow(t *testing.T) {
	useEnglish(t)
	freezeConsole(t)
	ctrl, _, _, _ := newConsoleTestController(t)
	waitConsoleLoaded(t, ctrl)
	seedConsole(ctrl)

	for _, tc := range []struct {
		width      int
		sideBySide bool
	}{{420, false}, {519 + 28, false}, {680, true}, {960, true}} {
		openManageHub(ctrl)
		ctrl.SetConsoleTab(ConsoleTabPerfDB)
		tt := ui.NewTester(ctrl.CapsuleView, tc.width, 900)
		tt.Frame()
		pool, ok1 := tt.Find("console-card-workpool")
		caches, ok2 := tt.Find("console-card-caches")
		if !ok1 || !ok2 {
			t.Fatalf("w=%d: WorkPool/Caches cards missing", tc.width)
		}
		if got := pool.Y == caches.Y; got != tc.sideBySide {
			t.Errorf("w=%d: cards side by side = %v, want %v (pool y=%.0f caches y=%.0f)", tc.width, got, tc.sideBySide, pool.Y, caches.Y)
		}
		if !tc.sideBySide && pool.W < float32(tc.width)-2*space14-2 {
			t.Errorf("w=%d: a single-column card is %.0fdp wide, expected the full width", tc.width, pool.W)
		}
	}
}

func TestConsoleTabChipsAreTabsForAssistiveTechnology(t *testing.T) {
	useEnglish(t)
	freezeConsole(t)
	ctrl, _, _, _ := newConsoleTestController(t)
	waitConsoleLoaded(t, ctrl)
	openManageHub(ctrl)
	ctrl.SetConsoleTab(ConsoleTabPerfDB)
	tt := ui.NewTester(ctrl.CapsuleView, 680, 560)
	tt.Frame()

	if _, ok := tt.AccessByRole(ui.RoleTabList, ""); !ok {
		t.Fatal("the Console tab chips are not grouped as a tab list")
	}
	for i, tab := range consoleTabsOrder {
		info, ok := tt.AccessByRole(ui.RoleTab, consoleTabLabel(tab))
		if !ok {
			t.Fatalf("%q is not exposed as a tab", consoleTabLabel(tab))
		}
		if info.Selected != (tab == ConsoleTabPerfDB) {
			t.Errorf("%q selected = %v, want %v", consoleTabLabel(tab), info.Selected, tab == ConsoleTabPerfDB)
		}
		if info.PosInSet != i+1 || info.SetSize != len(consoleTabsOrder) {
			t.Errorf("%q is %d of %d, want %d of %d", consoleTabLabel(tab), info.PosInSet, info.SetSize, i+1, len(consoleTabsOrder))
		}
	}
}

// A destructive confirmation asked for at the bottom of a long tab must be on
// screen: it is pinned under the header, not placed in the scrolling body.
func TestConsoleConfirmationStaysOnScreenWhileTheBodyScrolls(t *testing.T) {
	useEnglish(t)
	freezeConsole(t)
	ctrl, _, _, _ := newConsoleTestController(t)
	waitConsoleLoaded(t, ctrl)
	seedConsole(ctrl)
	ctrl.SetConsoleTab(ConsoleTabPerfDB)
	tt := ui.NewTester(ctrl.ConsoleView, 960, 420) // far shorter than the tab
	tt.Frame()
	// Scroll the body to the bottom. The pointer must hover the scroll area first.
	tail, ok := tt.Find("Recent Slow SQL")
	if !ok {
		t.Fatal("the last card's title is missing")
	}
	tt.Move(480, 300)
	tt.Scroll(480, 300, 0, 5000)
	tt.Frame()
	if after, _ := tt.Find("Recent Slow SQL"); after.Y > tail.Y-100 {
		t.Fatalf("the body did not scroll (last card still at y=%.0f, was %.0f)", after.Y, tail.Y)
	}

	ctrl.RequestConsoleConfirm("vacuum")
	tt.Frame()
	label, ok := tt.Find("Run Incremental Vacuum")
	if !ok {
		t.Fatalf("the confirm button is not rendered; texts=%v", tt.Texts())
	}
	if label.Y < 0 || label.Y > 220 {
		t.Fatalf("the confirm button is at y=%.0f: it scrolled away with the body instead of staying pinned under the header", label.Y)
	}
	if err := tt.Click("Run Incremental Vacuum"); err != nil {
		t.Fatalf("the pinned confirm button is not clickable: %v", err)
	}
}
