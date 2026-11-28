package uiapp

import (
	"math"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/yeisme/clavis/internal/storage"
	"github.com/yeisme/clavis/internal/telemetry"
)

func TestPickConsoleHeaderMode(t *testing.T) {
	for _, tc := range []struct {
		name        string
		avail, need float32
		want        consoleHeaderMode
	}{
		{"fits with room", 650, 544, consoleHeaderOneRow},
		{"fits exactly once slack is paid", 552, 544, consoleHeaderOneRow},
		{"a hair short is two rows", 551, 544, consoleHeaderTwoRows},
		{"narrow capsule", 390, 544, consoleHeaderTwoRows},
		{"nothing measured fits anywhere", 0, 10, consoleHeaderTwoRows},
	} {
		if got := pickConsoleHeaderMode(tc.avail, tc.need); got != tc.want {
			t.Errorf("%s: pickConsoleHeaderMode(%v, %v) = %v, want %v", tc.name, tc.avail, tc.need, got, tc.want)
		}
	}
}

func TestConsoleGridColumns(t *testing.T) {
	for _, tc := range []struct {
		avail float32
		want  int
	}{{390, 1}, {519, 1}, {520, 2}, {650, 2}, {932, 2}} {
		if got := consoleGridColumns(tc.avail); got != tc.want {
			t.Errorf("consoleGridColumns(%v) = %d, want %d", tc.avail, got, tc.want)
		}
	}
}

func TestConsoleTabStepWrapsAtBothEnds(t *testing.T) {
	n := len(consoleTabsOrder)
	if got := consoleTabStep(ConsoleTabLogsOps, +1); got != ConsoleTabOverview {
		t.Fatalf("step past the last tab = %q, want wrap to %q", got, ConsoleTabOverview)
	}
	if got := consoleTabStep(ConsoleTabOverview, -1); got != ConsoleTabLogsOps {
		t.Fatalf("step before the first tab = %q, want wrap to %q", got, ConsoleTabLogsOps)
	}
	for _, tab := range consoleTabsOrder {
		if got := consoleTabStep(tab, n); got != tab {
			t.Fatalf("a full turn from %q landed on %q", tab, got)
		}
		if got := consoleTabStep(consoleTabStep(tab, +1), -1); got != tab {
			t.Fatalf("+1 then -1 from %q landed on %q", tab, got)
		}
	}
	if got := consoleTabStep("bogus", +1); got != ConsoleTabPerfDB {
		t.Fatalf("an unknown tab reads as the first, so +1 is the second; got %q", got)
	}
}

func TestConsoleChordTab(t *testing.T) {
	cmd := primaryMod()
	for _, tc := range []struct {
		name   string
		cur    ConsoleTab
		key    ui.Key
		mods   ui.Modifiers
		direct ui.Modifiers
		want   ConsoleTab
		taken  bool
	}{
		{"shift+tab next", ConsoleTabOverview, ui.KeyTab, ui.Shift, ui.Alt, ConsoleTabPerfDB, true},
		{"cmd+right next", ConsoleTabPerfDB, ui.KeyRight, cmd, ui.Alt, ConsoleTabTasks, true},
		{"cmd+left prev", ConsoleTabPerfDB, ui.KeyLeft, cmd, ui.Alt, ConsoleTabOverview, true},
		{"alt+3 direct in the capsule", ConsoleTabOverview, ui.Key3, ui.Alt, ui.Alt, ConsoleTabTasks, true},
		{"cmd+5 direct in the pop-out", ConsoleTabOverview, ui.Key5, cmd, cmd, ConsoleTabLogsOps, true},
		{"alt+6 is not a Console tab", ConsoleTabTasks, ui.Key6, ui.Alt, ui.Alt, ConsoleTabTasks, false},
		{"cmd+3 is the Omnibox's in the capsule", ConsoleTabTasks, ui.Key3, cmd, ui.Alt, ConsoleTabTasks, false},
		// An unmodified Tab is focus movement and is never taken (interaction-spec §3.1).
		{"plain tab is left alone", ConsoleTabTasks, ui.KeyTab, 0, ui.Alt, ConsoleTabTasks, false},
		{"plain arrows are left alone", ConsoleTabTasks, ui.KeyRight, 0, ui.Alt, ConsoleTabTasks, false},
		{"plain digits are left alone", ConsoleTabTasks, ui.Key1, 0, ui.Alt, ConsoleTabTasks, false},
		{"a zero direct modifier never matches digits", ConsoleTabTasks, ui.Key1, 0, 0, ConsoleTabTasks, false},
	} {
		got, taken := consoleChordTab(tc.cur, tc.key, tc.mods, tc.direct)
		if got != tc.want || taken != tc.taken {
			t.Errorf("%s: got (%q, %v), want (%q, %v)", tc.name, got, taken, tc.want, tc.taken)
		}
	}
}

func TestConsoleConfirmRemaining(t *testing.T) {
	t0 := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name    string
		armedAt time.Time
		now     time.Time
		want    time.Duration
	}{
		{"never armed", time.Time{}, t0, 0},
		{"just armed", t0, t0, consoleConfirmTTL},
		{"half way", t0, t0.Add(consoleConfirmTTL / 2), consoleConfirmTTL / 2},
		{"exactly expired", t0, t0.Add(consoleConfirmTTL), 0},
		{"long expired", t0, t0.Add(time.Hour), 0},
		{"clock went backwards", t0, t0.Add(-time.Second), consoleConfirmTTL + time.Second},
	} {
		if got := consoleConfirmRemaining(tc.armedAt, tc.now); got != tc.want {
			t.Errorf("%s: remaining = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestFormatConsoleReadings(t *testing.T) {
	for _, tc := range []struct{ got, want string }{
		{formatConsoleBytes(-5), "0 B"},
		{formatConsoleBytes(0), "0 B"},
		{formatConsoleBytes(1023), "1023 B"},
		{formatConsoleBytes(1024), "1.0 KB"},
		{formatConsoleBytes(1536), "1.5 KB"},
		{formatConsoleBytes(190 << 20), "190.0 MB"},
		{formatConsoleBytes(3 << 30), "3.00 GB"},
		{formatConsoleMicros(math.NaN()), "0µs"},
		{formatConsoleMicros(-1), "0µs"},
		{formatConsoleMicros(850), "850µs"},
		{formatConsoleMicros(1200), "1.2ms"},
		{formatConsoleMicros(18200), "18.2ms"},
		{formatConsoleMicros(250_000), "250ms"},
		{formatConsoleAge(0), "<1s"},
		{formatConsoleAge(2 * time.Second), "2s"},
		{formatConsoleAge(90 * time.Second), "1m"},
		{formatConsoleAge(3 * time.Hour), "3h"},
		{formatConsoleUptime(0), "0s"},
		{formatConsoleUptime(42 * time.Second), "42s"},
		{formatConsoleUptime(4*time.Minute + 12*time.Second), "4m 12s"},
		{formatConsoleUptime(3*time.Hour + 5*time.Minute), "3h 05m"},
		{formatConsoleUptime(50*time.Hour + 30*time.Minute), "2d 2h"},
	} {
		if tc.got != tc.want {
			t.Errorf("got %q, want %q", tc.got, tc.want)
		}
	}
}

func TestAppendConsoleSampleKeepsTheNewestAndStaysBounded(t *testing.T) {
	var hist []ConsoleSample
	for i := 0; i < consoleHistoryCap*3; i++ {
		hist = appendConsoleSample(hist, ConsoleSample{Goroutines: i})
		if len(hist) > consoleHistoryCap {
			t.Fatalf("history grew to %d past the cap %d", len(hist), consoleHistoryCap)
		}
	}
	if len(hist) != consoleHistoryCap {
		t.Fatalf("history length = %d, want %d", len(hist), consoleHistoryCap)
	}
	if first, last := hist[0].Goroutines, hist[len(hist)-1].Goroutines; last != consoleHistoryCap*3-1 || first != last-consoleHistoryCap+1 {
		t.Fatalf("history is not the newest window in order: first=%d last=%d", first, last)
	}
}

func TestConsoleRateSeries(t *testing.T) {
	t0 := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	pick := func(s ConsoleSample) uint64 { return s.DBReads }
	if got := consoleRateSeries(nil, pick); got != nil {
		t.Fatalf("no history has no rates, got %v", got)
	}
	if got := consoleRateSeries([]ConsoleSample{{At: t0}}, pick); got != nil {
		t.Fatalf("one sample has no rates, got %v", got)
	}
	hist := []ConsoleSample{
		{At: t0, DBReads: 100},
		{At: t0.Add(2 * time.Second), DBReads: 160},  // 30/s
		{At: t0.Add(4 * time.Second), DBReads: 10},   // counter reset: 0, never negative
		{At: t0.Add(4 * time.Second), DBReads: 50},   // no time passed: 0, never +Inf
		{At: t0.Add(6 * time.Second), DBReads: 50},   // quiet: 0
		{At: t0.Add(7 * time.Second), DBReads: 1050}, // 1000/s
	}
	want := []float64{30, 0, 0, 0, 1000}
	got := consoleRateSeries(hist, pick)
	if len(got) != len(want) {
		t.Fatalf("rates = %v, want %v", got, want)
	}
	for i := range want {
		if math.Abs(got[i]-want[i]) > 1e-9 {
			t.Fatalf("rates = %v, want %v", got, want)
		}
	}
}

func TestConsoleSeriesRange(t *testing.T) {
	if _, _, _, ok := consoleSeriesRange(nil); ok {
		t.Fatal("an empty series has no range")
	}
	lo, hi, last, ok := consoleSeriesRange([]float64{3, 9, 1, 4})
	if !ok || lo != 1 || hi != 9 || last != 4 {
		t.Fatalf("range = (%v, %v, %v, %v), want (1, 9, 4, true)", lo, hi, last, ok)
	}
}

func TestSparklinePoints(t *testing.T) {
	if got := sparklinePoints(nil, 0, 0, 100, 20); got != nil {
		t.Fatalf("no values, no points: %v", got)
	}
	// A lone sample is a point on the right edge, mid-height: it must not read as a spike.
	one := sparklinePoints([]float64{5}, 10, 0, 100, 20)
	if len(one) != 1 || one[0] != [2]float32{110, 10} {
		t.Fatalf("lone sample = %v, want [[110 10]]", one)
	}
	// A flat series is a centred line, not a ramp scaled out of noise.
	flat := sparklinePoints([]float64{7, 7, 7}, 0, 0, 100, 20)
	for _, p := range flat {
		if p[1] != 10 {
			t.Fatalf("flat series left the centre line: %v", flat)
		}
	}
	// Oldest at the left edge, newest at the right; higher values are higher on screen (smaller y).
	pts := sparklinePoints([]float64{0, 5, 10}, 0, 0, 100, 20)
	if pts[0][0] != 0 || pts[2][0] != 100 {
		t.Fatalf("x extents = %v, %v, want 0 and 100", pts[0][0], pts[2][0])
	}
	if !(pts[0][1] > pts[1][1] && pts[1][1] > pts[2][1]) || pts[0][1] != 20 || pts[2][1] != 0 {
		t.Fatalf("y mapping = %v, want 20 -> 10 -> 0", pts)
	}
}

func TestConsoleFreeHighNeedsBothTheShareAndTheSize(t *testing.T) {
	for _, tc := range []struct {
		name string
		st   storage.DBStatsSnapshot
		want bool
	}{
		{"healthy", storage.DBStatsSnapshot{PageCount: 10000, FreelistCount: 100}, false},
		{"a big share of a tiny file is not worth a vacuum", storage.DBStatsSnapshot{PageCount: 100, FreelistCount: 50}, false},
		{"a large file with few free pages", storage.DBStatsSnapshot{PageCount: 1_000_000, FreelistCount: 5000}, false},
		{"fragmented", storage.DBStatsSnapshot{PageCount: 10000, FreelistCount: 3000}, true},
		{"no pages known", storage.DBStatsSnapshot{}, false},
	} {
		if got := consoleFreeHigh(tc.st); got != tc.want {
			t.Errorf("%s: consoleFreeHigh = %v, want %v", tc.name, got, tc.want)
		}
	}
	if r := consoleFreeRatio(storage.DBStatsSnapshot{PageCount: 10, FreelistCount: 30}); r != 1 {
		t.Fatalf("a freelist larger than the file clamps to 1, got %v", r)
	}
}

func TestConsoleLaneAttention(t *testing.T) {
	quiet := telemetry.WorkPoolLaneSnapshot{Name: "io", QueueCap: 100, Queued: 10}
	if consoleLaneNeedsAttention(quiet) {
		t.Fatal("a quiet lane needs no attention")
	}
	for name, l := range map[string]telemetry.WorkPoolLaneSnapshot{
		"nearly full":  {QueueCap: 100, Queued: 90},
		"dropped work": {QueueCap: 100, Dropped: 1},
		"a panic":      {QueueCap: 100, Panics: 1},
	} {
		if !consoleLaneNeedsAttention(l) {
			t.Errorf("%s must need attention", name)
		}
	}
	if s := consoleLaneSaturation(telemetry.WorkPoolLaneSnapshot{QueueCap: 0, Queued: 5}); s != 0 {
		t.Fatalf("a lane with no capacity reads 0 saturation, got %v", s)
	}
	if s := consoleLaneSaturation(telemetry.WorkPoolLaneSnapshot{QueueCap: 4, Queued: 9}); s != 1 {
		t.Fatalf("saturation clamps to 1, got %v", s)
	}
}

func TestConsoleOverFrameBudgetOnlyAppliesToTheFrameHistogram(t *testing.T) {
	slow := telemetry.HistogramSnapshot{Count: 10, P99Us: consoleFrameBudgetUs + 1}
	if !consoleOverFrameBudget("ui_frame", slow) {
		t.Fatal("a ui_frame p99 over 16 ms is over budget")
	}
	if consoleOverFrameBudget("ui_frame", telemetry.HistogramSnapshot{Count: 10, P99Us: consoleFrameBudgetUs}) {
		t.Fatal("exactly the budget is within it")
	}
	if consoleOverFrameBudget("ui_frame", telemetry.HistogramSnapshot{P99Us: 1e9}) {
		t.Fatal("a histogram with no samples is never over budget")
	}
	if consoleOverFrameBudget("db_read", slow) {
		t.Fatal("the frame budget does not apply to db_read")
	}
}

func TestConsoleSlowSQLTopSortsWorstFirstAndDoesNotAliasTheInput(t *testing.T) {
	in := []storage.SlowQueryRecord{
		{Op: "a", WaitMs: 1, ExecMs: 2},
		{Op: "b", WaitMs: 30, ExecMs: 30},
		{Op: "c", WaitMs: 0, ExecMs: 40},
	}
	got := consoleSlowSQLTop(in, 2)
	if len(got) != 2 || got[0].Op != "b" || got[1].Op != "c" {
		t.Fatalf("top 2 = %+v, want b then c", got)
	}
	if in[0].Op != "a" || in[1].Op != "b" {
		t.Fatalf("the input slice (shared with the pool's ring) was reordered: %+v", in)
	}
	if all := consoleSlowSQLTop(in, 10); len(all) != 3 {
		t.Fatalf("asking for more than exist returns them all, got %d", len(all))
	}
}
