package uiapp

import (
	"fmt"
	"math"
	"sort"

	"github.com/egoist/mygo/ui"
	"github.com/yeisme/clavis/internal/storage"
	"github.com/yeisme/clavis/internal/telemetry"
	"github.com/yeisme/clavis/pkg/core/i18n"
)

// Widgets of the ⌘8 Console. They follow the anchor kit_meter.go set for
// quantities: a neutral grey mark on a hairline track, system orange once a
// reading crosses its limit (with a warning glyph, never colour alone), and the
// reading itself in text ink with tabular figures. A series with one metric
// needs no legend: the row's name is its title. A sparkline carries its
// min/max/now as its accessible label, which is its table view.

const (
	consoleSparkWidth  float32 = 72
	consoleSparkHeight float32 = 18
	consoleSparkInset  float32 = 2
	consoleSparkStroke float32 = 1.5
	consoleSparkDot    float32 = 5

	consoleMetricNameWidth   float32 = 84
	consoleMeterNameWidth    float32 = 84
	consoleMeterReadingWidth float32 = 116

	// Histogram table columns.
	consoleColCount float32 = 52
	consoleColP50   float32 = 60
	consoleColP95   float32 = 60
	consoleColP99   float32 = 76
)

// sparkInk is the neutral mark colour, one step per theme (the same greys the
// clipboard sparkline and the quota meters use).
func sparkInk(t *ui.Theme) ui.Color {
	if t.Dark {
		return ui.RGBA(161, 161, 166, 0.9)
	}
	return ui.RGBA(110, 110, 115, 0.9)
}

// kitSparkline draws one series as a thin polyline: oldest at the left, newest
// at the right, autoscaled to its own range, with a dot on the latest value
// that turns warning-orange when warn is set. label is the accessible summary.
func kitSparkline(c *ui.Context, t *ui.Theme, key, label string, values []float64, warn bool) ui.Element {
	return ui.Box(c).Key(key).Label(label).Width(consoleSparkWidth).Height(consoleSparkHeight).Shrink(0).
		Draw(func(p *ui.Painter, r ui.Rect) {
			if len(values) < 2 {
				// No history yet: a hairline keeps the slot from collapsing.
				p.Fill(ui.Rect{X: r.X, Y: r.Y + r.H/2, W: r.W, H: space1}, hairline(t), 0)
				return
			}
			pts := sparklinePoints(values, r.X+consoleSparkInset, r.Y+consoleSparkInset, r.W-2*consoleSparkInset, r.H-2*consoleSparkInset)
			p.StrokePolyline(pts, consoleSparkStroke, sparkInk(t))
			dot := sparkInk(t)
			if warn {
				dot = kitStateWarningColor(t)
			}
			last := pts[len(pts)-1]
			p.Fill(ui.Rect{X: last[0] - consoleSparkDot/2, Y: last[1] - consoleSparkDot/2, W: consoleSparkDot, H: consoleSparkDot}, dot, consoleSparkDot/2)
		})
}

// consoleSparkLabel is the accessible table view of a sparkline: what it plots
// and its range, e.g. "Heap, last 3m: min 10.1 MB, max 14.8 MB, now 12.3 MB".
func consoleSparkLabel(name string, hist []ConsoleSample, values []float64, format func(float64) string) string {
	lo, hi, last, ok := consoleSeriesRange(values)
	if !ok || len(hist) < 2 {
		return name
	}
	window := formatConsoleWindow(hist[len(hist)-1].At.Sub(hist[0].At))
	return i18n.Tf("console.spark.label", name, window, format(lo), format(hi), format(last))
}

// kitMetricRow is a name, a sparkline and a reading on one row.
func kitMetricRow(c *ui.Context, t *ui.Theme, key, name, reading, sparkLabel string, values []float64, warn bool) {
	ui.Row(c).Key(key).Label(key).FillWidth().Height(space20).Gap(space8).AlignItems(ui.Center).Children(func() {
		ui.Text(c, name).FontSize(typeMicro).FontWeight(600).TextColor(secondaryInk(t)).SingleLine().Width(consoleMetricNameWidth).Shrink(0)
		kitSparkline(c, t, key+"-spark", sparkLabel, values, warn)
		if warn {
			renderSemanticIcon(c, "exclamationmark.triangle", typeMeta, kitStateWarningColor(t)).Label(i18n.T("console.warn"))
		}
		ui.Text(c, reading).FontSize(typeMeta).FontWeight(600).FontFeatures("tnum").TextColor(t.Text).SingleLine().Grow(1).MinWidth(0)
	})
}

// kitMeterRow draws name, a track filled to used/limit and the reading. warn
// turns the fill orange and adds the glyph in front of the name.
func kitMeterRow(c *ui.Context, t *ui.Theme, key, name, reading string, used, limit float64, warn bool) {
	r := quotaMeterRatio(used, limit)
	fill := quotaMeterFill(t, min(r, quotaMeterWarnAt-0.01))
	if warn {
		fill = kitStateWarningColor(t)
	}
	ui.Row(c).Key(key).Label(key).FillWidth().Height(space20).Gap(space8).AlignItems(ui.Center).Children(func() {
		ui.Row(c).Width(consoleMeterNameWidth).Shrink(0).Gap(space4).AlignItems(ui.Center).Children(func() {
			if warn {
				renderSemanticIcon(c, "exclamationmark.triangle", typeMeta, kitStateWarningColor(t)).Label(i18n.T("console.warn"))
			}
			ui.Text(c, name).FontSize(typeMicro).FontWeight(600).TextColor(secondaryInk(t)).SingleLine().Grow(1).MinWidth(0)
		})
		// The track is a meter to assistive technology: its name, its range, and its
		// reading as the value text, so "WAL, 60.0 MB / 64.0 MB" is announced and not
		// just drawn.
		track := ui.Box(c).Role(ui.RoleMeter).Label(name).Range(0, max(limit, 1), min(max(used, 0), max(limit, 1))).Value(reading).
			Grow(1).MinWidth(0).Height(quotaMeterTrackHeight).Radius(quotaMeterTrackRadius).
			Background(tileFill(t)).Border(space1, hairline(t))
		if warn {
			track.Description(i18n.T("console.warn"))
		}
		track.Draw(func(p *ui.Painter, rect ui.Rect) {
			if r <= 0 {
				return
			}
			w := max(float32(r)*rect.W, quotaMeterTrackHeight)
			p.Fill(ui.Rect{X: rect.X, Y: rect.Y, W: w, H: rect.H}, fill, quotaMeterTrackRadius)
		})
		ui.Text(c, reading).FontSize(typeMicro).FontWeight(600).FontFeatures("tnum").TextColor(t.Text).
			SingleLine().Width(consoleMeterReadingWidth).Shrink(0).TextAlign(ui.End)
	})
}

// consoleActionButton is a maintenance button that reads "Label…" and ignores
// clicks while its action is in flight, so a double click cannot run it twice.
func consoleActionButton(c *ui.Context, snap ConsoleSnapshot, key, action, label string, onClick func()) {
	if snap.Busy[action] {
		ui.Button(c, label+"…").Key(key).Disabled(true).Description(i18n.T("console.busy.running"))
		return
	}
	if ui.Button(c, label).Key(key).Clicked() {
		onClick()
	}
}

// renderConsoleButtonRow lays maintenance buttons out in a row that wraps, so
// a narrow Capsule shows all of them instead of clipping the last.
func renderConsoleButtonRow(c *ui.Context, children func()) {
	ui.Row(c).FillWidth().Wrap().Gap(space6).AlignItems(ui.Center).Children(children)
}

// renderConsoleFreshness is the "Live · 2s" chip: how current the numbers are.
// Its dot only animates while a refresh is in flight, so an idle Console asks
// for no frames.
func renderConsoleFreshness(c *ui.Context, theme *ui.Theme, snap ConsoleSnapshot) {
	state, age := consoleFreshnessOf(snap, consoleClock())
	tone := chipNeutral
	var label string
	switch state {
	case consoleWaiting:
		label = i18n.T("console.live.waiting")
	case consoleRefreshing:
		label = i18n.T("console.live.refreshing")
	case consoleLive:
		tone, label = chipSuccess, i18n.T("console.live.live")+" · "+formatConsoleAge(age)
	case consoleStale:
		tone, label = chipWarning, i18n.T("console.live.stale")+" · "+formatConsoleAge(age)
	}
	ui.Row(c).Key("console-freshness").Label("console-freshness").Gap(space4).AlignItems(ui.Center).Shrink(0).Children(func() {
		if snap.Loading {
			kitStatusDot(c, kitStateLoadingColor(theme), true)
		}
		kitStatusPill(c, theme, label, tone)
	})
}

// renderConsoleHistograms is the latency table: one row per recorded metric
// with its count and p50/p95/p99. The frame histogram is flagged when its p99
// is over the 16 ms frame budget.
func renderConsoleHistograms(c *ui.Context, theme *ui.Theme, hists map[string]telemetry.HistogramSnapshot) {
	if len(hists) == 0 {
		ui.Text(c, i18n.T("console.status.no_data")).FontSize(typeMeta).TextColor(theme.TextMuted).SingleLine()
		return
	}
	names := make([]string, 0, len(hists))
	for name := range hists {
		names = append(names, name)
	}
	sort.Strings(names)
	cell := func(text string, width float32, ink ui.Color, weight int) {
		ui.Text(c, text).FontSize(typeMicro).FontWeight(weight).FontFeatures("tnum").TextColor(ink).
			SingleLine().Width(width).Shrink(0).TextAlign(ui.End)
	}
	ui.Row(c).Key("console-hist-head").FillWidth().Gap(space8).AlignItems(ui.Center).Children(func() {
		ui.Text(c, i18n.T("console.hist.col.metric")).FontSize(typeMicro).FontWeight(600).TextColor(theme.TextMuted).SingleLine().Grow(1).MinWidth(0)
		cell(i18n.T("console.hist.col.count"), consoleColCount, theme.TextMuted, 600)
		cell("p50", consoleColP50, theme.TextMuted, 600)
		cell("p95", consoleColP95, theme.TextMuted, 600)
		cell("p99", consoleColP99, theme.TextMuted, 600)
	})
	for _, name := range names {
		h := hists[name]
		over := consoleOverFrameBudget(name, h)
		ui.Row(c).Key("console-hist-" + name).Label("console-hist-" + name).FillWidth().Gap(space8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, name).FontSize(typeMicro).FontWeight(500).TextColor(theme.Text).SingleLine().Grow(1).MinWidth(0)
			cell(fmtInt(int(min(h.Count, math.MaxInt32))), consoleColCount, theme.Text, 500)
			cell(formatConsoleMicros(h.P50Us), consoleColP50, theme.Text, 500)
			cell(formatConsoleMicros(h.P95Us), consoleColP95, theme.Text, 500)
			ui.Row(c).Width(consoleColP99).Shrink(0).Gap(space2).AlignItems(ui.Center).Justify(ui.End).Children(func() {
				if over {
					renderSemanticIcon(c, "exclamationmark.triangle", typeMicro, kitStateWarningColor(theme)).Label(i18n.T("console.hist.over_budget"))
				}
				ui.Text(c, formatConsoleMicros(h.P99Us)).FontSize(typeMicro).FontWeight(600).FontFeatures("tnum").TextColor(theme.Text).SingleLine()
			})
		})
	}
}

// renderConsoleLane is one WorkPool lane: a saturation meter on the queue and,
// underneath, what the lane has done. Dropped work and panics are the readings
// an operator opens this card for, so they are pills and appear only when
// non-zero.
func renderConsoleLane(c *ui.Context, theme *ui.Theme, l telemetry.WorkPoolLaneSnapshot) {
	warn := consoleLaneSaturation(l) >= quotaMeterWarnAt
	ui.Column(c).Key("console-lane-" + l.Name).Label("console-lane-" + l.Name).FillWidth().Gap(space2).Children(func() {
		kitMeterRow(c, theme, "console-lane-meter-"+l.Name, l.Name, i18n.Tf("console.workpool.queue", l.Queued, l.QueueCap),
			float64(l.Queued), float64(l.QueueCap), warn)
		ui.Row(c).FillWidth().Wrap().Gap(space6).AlignItems(ui.Center).Children(func() {
			detail := i18n.Tf("console.workpool.running", l.InFlight, l.Concurrency) + " · " + i18n.Tf("console.workpool.done", formatConsoleCount(l.Completed))
			if l.Superseded > 0 {
				detail += " · " + i18n.Tf("console.workpool.superseded", formatConsoleCount(l.Superseded))
			}
			ui.Text(c, detail).FontSize(typeMicro).FontFeatures("tnum").TextColor(theme.TextMuted).SingleLine()
			if l.Dropped > 0 {
				kitStatusPill(c, theme, i18n.Tf("console.workpool.dropped", formatConsoleCount(l.Dropped)), chipWarning)
			}
			if l.Panics > 0 {
				kitStatusPill(c, theme, i18n.Tf("console.workpool.panics", formatConsoleCount(l.Panics)), chipDanger)
			}
		})
	})
}

// consoleSlowSQLTop is the n slowest recorded queries, worst first (wait plus
// execution). It copies: the snapshot's slice is shared with the pool's ring.
func consoleSlowSQLTop(list []storage.SlowQueryRecord, n int) []storage.SlowQueryRecord {
	out := append([]storage.SlowQueryRecord(nil), list...)
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].WaitMs+out[i].ExecMs > out[j].WaitMs+out[j].ExecMs
	})
	if len(out) > n {
		out = out[:n]
	}
	return out
}

// formatConsoleCount renders a counter in plain digits, as fmtInt does elsewhere
// in the app, clamped so a runaway counter cannot overflow the int conversion.
func formatConsoleCount(v uint64) string {
	return fmtInt(int(min(v, math.MaxInt32)))
}

// consoleDBFreeReading is the free-page meter's reading: "12% (230)".
func consoleDBFreeReading(st storage.DBStatsSnapshot) string {
	return fmt.Sprintf("%.0f%% (%s)", consoleFreeRatio(st)*100, fmtInt(int(min(st.FreelistCount, math.MaxInt32))))
}
