package uiapp

import (
	"fmt"
	"math"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/yeisme/clavis/internal/storage"
	"github.com/yeisme/clavis/internal/telemetry"
	"github.com/yeisme/clavis/pkg/core/i18n"
)

// This file holds the pure decisions behind the ⌘8 Console: how the header
// lays out at a given width, which tab a chord selects, how readings are
// formatted and when one is worth a warning. Nothing here touches a
// *ui.Context or the controller, so every rule is a table-driven test.

// ---------------------------------------------------------------- header --

// consoleHeaderMode is how the ⌘8 header places its controls.
type consoleHeaderMode uint8

const (
	// consoleHeaderOneRow: Back, the tab chips and the tool chips share a row.
	consoleHeaderOneRow consoleHeaderMode = iota
	// consoleHeaderTwoRows: Back and the tool chips on the first row, the tab
	// chips on a row of their own that wraps when even that is too wide.
	consoleHeaderTwoRows
)

// consoleHeaderSlack is room left over so that a measurement that is a hair
// short of the laid-out width never squeezes the last chip.
const consoleHeaderSlack float32 = space8

// pickConsoleHeaderMode keeps one row while everything fits side by side. The
// header used to be one non-wrapping row of Shrink(0) chips, so below ~520dp
// Pop Out and Settings were squeezed to zero width and could not be clicked.
func pickConsoleHeaderMode(avail, need float32) consoleHeaderMode {
	if need+consoleHeaderSlack <= avail {
		return consoleHeaderOneRow
	}
	return consoleHeaderTwoRows
}

// consoleGridSingleColumnBelow is the content width under which the Console's
// two-column card grids fold to one column: two cards at 190dp each cannot
// show a single-line reading.
const consoleGridSingleColumnBelow float32 = 520

// consoleGridColumns is the column count of a Console card grid.
func consoleGridColumns(avail float32) int {
	if avail < consoleGridSingleColumnBelow {
		return 1
	}
	return 2
}

// consoleChipWidth is the laid-out width of a header chip: the label at the
// chip type size plus the chip's padding and border, and an optional leading
// glyph. The label is measured in the weight the chip draws it in.
func consoleChipWidth(c *ui.Context, label string, glyph bool) float32 {
	w, _ := c.MeasureText(0, ui.Span{Text: label, Size: typeMicro, Weight: 600})
	w += 2*space6 + 2*space1
	if glyph {
		w += typeMicro + space4
	}
	return w
}

// ------------------------------------------------------------------ tabs --

// consoleTabIndex is the position of tab in the strip; an unknown tab is the
// first one, as ConsoleTab() treats it.
func consoleTabIndex(tab ConsoleTab) int {
	for i, t := range consoleTabsOrder {
		if t == tab {
			return i
		}
	}
	return 0
}

// consoleTabStep moves delta tabs along the strip and wraps at both ends.
func consoleTabStep(cur ConsoleTab, delta int) ConsoleTab {
	n := len(consoleTabsOrder)
	return consoleTabsOrder[((consoleTabIndex(cur)+delta)%n+n)%n]
}

// consoleChordTab decides what a key chord does to the Console tab strip. The
// horizontal tab chords of the Capsule (⇧Tab, ⌘←, ⌘→ — interaction-spec §3.1)
// drive the strip the user can see while the Manage hub covers the Omnibox;
// direct is the modifier that, with a digit, jumps straight to a tab (⌥ in the
// Capsule, where ⌘1–6 are Omnibox tabs; ⌘ in the pop-out window). An
// unmodified Tab is never taken: it stays focus movement.
func consoleChordTab(cur ConsoleTab, key ui.Key, mods ui.Modifiers, direct ui.Modifiers) (ConsoleTab, bool) {
	switch {
	case key == ui.KeyTab && mods == ui.Shift:
		return consoleTabStep(cur, +1), true
	case key == ui.KeyRight && isPrimaryMod(mods):
		return consoleTabStep(cur, +1), true
	case key == ui.KeyLeft && isPrimaryMod(mods):
		return consoleTabStep(cur, -1), true
	}
	if mods == direct && mods != 0 {
		if idx, ok := numberKeyIndex(key); ok && idx < len(consoleTabsOrder) {
			return consoleTabsOrder[idx], true
		}
	}
	return cur, false
}

// ----------------------------------------------------------------- clock --

var consoleClockFn atomic.Pointer[func() time.Time]

// consoleClock is the Console's notion of now. Tests replace it so that TTLs
// and freshness are decided without sleeping.
func consoleClock() time.Time {
	if fn := consoleClockFn.Load(); fn != nil {
		return (*fn)()
	}
	return time.Now()
}

// setConsoleClockForTest swaps the Console clock and returns the restore func.
func setConsoleClockForTest(fn func() time.Time) func() {
	prev := consoleClockFn.Load()
	consoleClockFn.Store(&fn)
	return func() { consoleClockFn.Store(prev) }
}

// ----------------------------------------------------------- confirmation --

// consoleConfirmTTL is how long an armed maintenance confirmation stays armed.
// Armed intent that nobody acts on must not wait for a stray click.
const consoleConfirmTTL = 15 * time.Second

// consoleConfirmRemaining is what is left of a confirmation armed at armedAt.
func consoleConfirmRemaining(armedAt, now time.Time) time.Duration {
	if armedAt.IsZero() {
		return 0
	}
	return max(consoleConfirmTTL-now.Sub(armedAt), 0)
}

// consoleConfirmImpact is the one-sentence consequence shown with a
// destructive action's confirmation. pins is the number of open pin windows.
func consoleConfirmImpact(action string, pins int) string {
	switch action {
	case "wal_truncate":
		return i18n.T("console.confirm.impact.wal_truncate")
	case "vacuum":
		return i18n.T("console.confirm.impact.vacuum")
	case "orphan_gc":
		return i18n.T("console.confirm.impact.orphan_gc")
	case "clear_pins":
		return i18n.Tf("console.confirm.impact.clear_pins", pins)
	}
	return ""
}

// consoleActionStaleAfter bounds the in-flight marker of an action: a task the
// WorkPool cancelled before it ever ran would otherwise leave its button
// disabled for good.
const consoleActionStaleAfter = 30 * time.Second

// ------------------------------------------------------------ formatting --

// formatConsoleBytes renders a byte count in binary units.
func formatConsoleBytes(v int64) string {
	switch {
	case v <= 0:
		return "0 B"
	case v < 1<<10:
		return fmt.Sprintf("%d B", v)
	case v < 1<<20:
		return fmt.Sprintf("%.1f KB", float64(v)/(1<<10))
	case v < 1<<30:
		return fmt.Sprintf("%.1f MB", float64(v)/(1<<20))
	default:
		return fmt.Sprintf("%.2f GB", float64(v)/(1<<30))
	}
}

// formatConsoleMicros renders a latency given in microseconds.
func formatConsoleMicros(us float64) string {
	switch {
	case math.IsNaN(us) || us <= 0:
		return "0µs"
	case us < 1000:
		return fmt.Sprintf("%.0fµs", us)
	case us < 100_000:
		return fmt.Sprintf("%.1fms", us/1000)
	default:
		return fmt.Sprintf("%.0fms", us/1000)
	}
}

// formatConsoleAge renders how long ago a sample was taken, coarsely.
func formatConsoleAge(d time.Duration) string {
	switch {
	case d < time.Second:
		return "<1s"
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d/time.Second))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d/time.Minute))
	default:
		return fmt.Sprintf("%dh", int(d/time.Hour))
	}
}

// formatConsoleWindow renders the span a sparkline covers, rounded to the
// nearest unit ("2m" for a 118 s window), where formatConsoleAge floors an age.
func formatConsoleWindow(d time.Duration) string {
	switch {
	case d < 90*time.Second:
		return fmt.Sprintf("%ds", int((d+500*time.Millisecond)/time.Second))
	case d < 90*time.Minute:
		return fmt.Sprintf("%dm", int((d+30*time.Second)/time.Minute))
	default:
		return fmt.Sprintf("%dh", int((d+30*time.Minute)/time.Hour))
	}
}

// formatConsoleUptime renders a process uptime with its two leading units.
func formatConsoleUptime(d time.Duration) string {
	if d <= 0 {
		return "0s"
	}
	days := int(d / (24 * time.Hour))
	hours := int(d%(24*time.Hour)) / int(time.Hour)
	mins := int(d%time.Hour) / int(time.Minute)
	secs := int(d%time.Minute) / int(time.Second)
	switch {
	case days > 0:
		return fmt.Sprintf("%dd %dh", days, hours)
	case hours > 0:
		return fmt.Sprintf("%dh %02dm", hours, mins)
	case mins > 0:
		return fmt.Sprintf("%dm %02ds", mins, secs)
	default:
		return fmt.Sprintf("%ds", secs)
	}
}

// ------------------------------------------------------------ thresholds --

const (
	// consoleFrameBudgetUs is the 16 ms frame budget of docs/design/visual-language.md.
	consoleFrameBudgetUs = 16_000.0
	// consoleWALWarnBytes is where the WAL meter fills up: a WAL this large
	// means checkpoints are not keeping up with writers.
	consoleWALWarnBytes int64 = 64 << 20
	// consoleFreeHighRatio and consoleFreeHighPages say when a database carries
	// enough free pages for an incremental vacuum to be worth suggesting; a tiny
	// database with one free page is not "fragmented".
	consoleFreeHighRatio       = 0.20
	consoleFreeHighPages int64 = 256
	// consoleStaleAfter is the sample age past which the reading is "Stale".
	consoleStaleAfter = 10 * time.Second
)

// consoleOverFrameBudget flags the one histogram the budget applies to.
func consoleOverFrameBudget(name string, h telemetry.HistogramSnapshot) bool {
	return name == "ui_frame" && h.Count > 0 && h.P99Us > consoleFrameBudgetUs
}

// consoleFreeRatio is the share of database pages that are on the freelist.
func consoleFreeRatio(st storage.DBStatsSnapshot) float64 {
	if st.PageCount <= 0 || st.FreelistCount <= 0 {
		return 0
	}
	return min(float64(st.FreelistCount)/float64(st.PageCount), 1)
}

// consoleFreeHigh reports whether the freelist is large enough to suggest a vacuum.
func consoleFreeHigh(st storage.DBStatsSnapshot) bool {
	return st.FreelistCount >= consoleFreeHighPages && consoleFreeRatio(st) >= consoleFreeHighRatio
}

// consoleLaneSaturation is the queue fill of a WorkPool lane, clamped to [0, 1].
func consoleLaneSaturation(l telemetry.WorkPoolLaneSnapshot) float64 {
	return quotaMeterRatio(float64(l.Queued), float64(l.QueueCap))
}

// consoleLaneNeedsAttention flags a lane whose queue is nearly full or that
// has dropped work or panicked: the readings an operator opens the Console for.
func consoleLaneNeedsAttention(l telemetry.WorkPoolLaneSnapshot) bool {
	return l.Panics > 0 || l.Dropped > 0 || consoleLaneSaturation(l) >= quotaMeterWarnAt
}

// -------------------------------------------------------------- history --

// consoleHistoryCap bounds the live history: 90 samples is three minutes at the
// 2 s Overview cadence.
const consoleHistoryCap = 90

// ConsoleSample is one point of the Console's live history. It carries only
// scalars, so keeping ninety of them costs a few kilobytes.
type ConsoleSample struct {
	At           time.Time
	AllocMB      float64
	HeapGoalMB   float64
	Goroutines   int
	GCPauseP99Us float64
	DBReads      uint64
	DBWrites     uint64
	WALBytes     int64
	LaneQueued   int
	LaneInFlight int
	LaneDropped  uint64
}

// appendConsoleSample appends s and drops the oldest samples beyond the cap.
func appendConsoleSample(hist []ConsoleSample, s ConsoleSample) []ConsoleSample {
	if over := len(hist) + 1 - consoleHistoryCap; over > 0 {
		hist = append(hist[:0], hist[over:]...)
	}
	return append(hist, s)
}

// consoleSeries extracts one scalar series from the history.
func consoleSeries(hist []ConsoleSample, pick func(ConsoleSample) float64) []float64 {
	out := make([]float64, len(hist))
	for i, s := range hist {
		out[i] = pick(s)
	}
	return out
}

// consoleRateSeries turns a monotonically increasing counter into a per-second
// rate between consecutive samples. A counter that went backwards (a reset)
// reads as 0 rather than a negative spike.
func consoleRateSeries(hist []ConsoleSample, pick func(ConsoleSample) uint64) []float64 {
	if len(hist) < 2 {
		return nil
	}
	out := make([]float64, 0, len(hist)-1)
	for i := 1; i < len(hist); i++ {
		dt := hist[i].At.Sub(hist[i-1].At).Seconds()
		cur, prev := pick(hist[i]), pick(hist[i-1])
		if dt <= 0 || cur < prev {
			out = append(out, 0)
			continue
		}
		out = append(out, float64(cur-prev)/dt)
	}
	return out
}

// consoleSeriesRange is the min, max and latest value of a series.
func consoleSeriesRange(values []float64) (lo, hi, last float64, ok bool) {
	if len(values) == 0 {
		return 0, 0, 0, false
	}
	lo, hi = values[0], values[0]
	for _, v := range values {
		lo, hi = min(lo, v), max(hi, v)
	}
	return lo, hi, values[len(values)-1], true
}

// sparklinePoints maps a series into the box (x, y, w, h): oldest at the left
// edge, newest at the right, autoscaled between the series' own min and max. A
// flat series draws a centred line, and a lone sample a single point on the
// right edge, so a quiet metric never looks like a spike.
func sparklinePoints(values []float64, x, y, w, h float32) [][2]float32 {
	n := len(values)
	if n == 0 {
		return nil
	}
	lo, hi, _, _ := consoleSeriesRange(values)
	pts := make([][2]float32, n)
	for i, v := range values {
		px := x + w
		if n > 1 {
			px = x + float32(i)*w/float32(n-1)
		}
		py := y + h/2
		if hi > lo {
			py = y + h - float32((v-lo)/(hi-lo))*h
		}
		pts[i] = [2]float32{px, py}
	}
	return pts
}
