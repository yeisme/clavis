package uiapp

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/yeisme/clavis/internal/capture"
	internaldiag "github.com/yeisme/clavis/internal/diag"
	"github.com/yeisme/clavis/internal/storage"
	"github.com/yeisme/clavis/internal/telemetry"
	"github.com/yeisme/clavis/pkg/core/automation"
	"github.com/yeisme/clavis/pkg/core/config"
	"github.com/yeisme/clavis/pkg/core/engine"
	"github.com/yeisme/clavis/pkg/core/i18n"
	runtimecoord "github.com/yeisme/clavis/pkg/core/runtime"
)

// ConsoleTab identifies the active sub-tab inside the dual-mode Clavis Console.
type ConsoleTab string

const (
	ConsoleTabOverview ConsoleTab = "overview"
	ConsoleTabPerfDB   ConsoleTab = "perf_db"
	ConsoleTabTasks    ConsoleTab = "tasks"
	ConsoleTabAgents   ConsoleTab = "agents"
	ConsoleTabLogsOps  ConsoleTab = "logs_ops"
)

var consoleTabsOrder = []ConsoleTab{
	ConsoleTabOverview,
	ConsoleTabPerfDB,
	ConsoleTabTasks,
	ConsoleTabAgents,
	ConsoleTabLogsOps,
}

func consoleTabLabel(tab ConsoleTab) string {
	switch tab {
	case ConsoleTabPerfDB:
		return i18n.T("console.tab.perf_db")
	case ConsoleTabTasks:
		return i18n.T("console.tab.tasks")
	case ConsoleTabAgents:
		return i18n.T("console.tab.agents")
	case ConsoleTabLogsOps:
		return i18n.T("console.tab.logs_ops")
	default:
		return i18n.T("console.tab.overview")
	}
}

// ConsoleDaemonHealth carries decoupled daemon health scalars rendered in Console Overview.
type ConsoleDaemonHealth struct {
	HealthStatus           string
	Healthy                bool
	AllocMB                float64
	SysMB                  float64
	HeapGoalMB             float64
	GCPauseP99Us           float64
	NumGoroutine           int
	GoroutineLeakSuspected bool
	Uptime                 time.Duration
	CompactionRuns         uint64
	SelfHealCount          uint64
	MemorySelfHealCount    uint64
}

// ConsoleSnapshot holds a lock-free immutable view of runtime, WorkPool, cache,
// SQLite Pool, capture asset, recorder, timer, Pin, and Paste Stack state.
type ConsoleSnapshot struct {
	Loaded         bool
	Loading        bool
	LoadedAt       time.Time
	Telemetry      telemetry.TelemetrySnapshot
	Daemon         ConsoleDaemonHealth
	DBStats        *storage.DBStatsSnapshot
	SlowSQL        []storage.SlowQueryRecord
	Caches         map[string]ByteLRUStats
	CaptureStats   *storage.CaptureAssetStats
	RecentAssets   []storage.CaptureAsset
	ActiveOps      int
	Recorder       capture.RecorderStatus
	Timer          TimerSnapshot
	Pins           []PinWindowState
	PasteStack     PasteStackSnapshot
	PendingConfirm string
	LastOpMessage  string
	LastOpErr      string
}

type consoleState struct {
	mu             sync.Mutex
	activeTab      ConsoleTab
	snap           ConsoleSnapshot
	pendingConfirm string
	lastOpMsg      string
	lastOpErr      string
}

var destructiveConsoleActions = map[string]bool{
	"wal_truncate": true,
	"vacuum":       true,
	"orphan_gc":    true,
	"clear_pins":   true,
}

func consoleActionLabel(action string) string {
	switch action {
	case "wal_truncate":
		return i18n.T("console.action.db_checkpoint")
	case "vacuum":
		return i18n.T("console.action.db_vacuum")
	case "orphan_gc":
		return i18n.T("console.action.orphan_gc")
	case "clear_pins":
		return i18n.T("console.action.clear_pins")
	case "db_check":
		return i18n.T("console.action.db_check")
	case "db_optimize":
		return i18n.T("console.action.db_optimize")
	case "shrink_caches":
		return i18n.T("console.action.shrink_caches")
	case "unghost_pins":
		return i18n.T("console.action.unghost_pins")
	case "export_pprof":
		return i18n.T("console.action.export_pprof")
	case "export_diag":
		return i18n.T("console.action.export_diag")
	case "backup":
		return i18n.T("console.action.backup")
	default:
		return action
	}
}

func (c *AppController) effectiveMediaDir() string {
	if c == nil {
		return ""
	}
	if strings.TrimSpace(c.mediaDir) != "" {
		return c.mediaDir
	}
	if d := strings.TrimSpace(c.effectiveDataDir()); d != "" {
		return filepath.Join(d, "clipboard-media")
	}
	return ""
}

// ConsoleTab returns the active tab inside Clavis Console.
func (c *AppController) ConsoleTab() ConsoleTab {
	if c == nil {
		return ConsoleTabOverview
	}
	c.console.mu.Lock()
	tab := c.console.activeTab
	c.console.mu.Unlock()
	if tab == "" {
		return ConsoleTabOverview
	}
	return tab
}

// SetConsoleTab selects the active tab inside Clavis Console and requests refresh if needed.
func (c *AppController) SetConsoleTab(tab ConsoleTab) {
	if c == nil {
		return
	}
	if tab == "" {
		tab = ConsoleTabOverview
	}
	c.console.mu.Lock()
	c.console.activeTab = tab
	c.console.pendingConfirm = ""
	c.console.mu.Unlock()
	c.ensureConsoleRefresh()
	c.triggerRepaint()
}

// OpenConsole opens the Capsule on the ⌘8 Console hub surface cleanly.
func (c *AppController) OpenConsole() {
	if c == nil {
		return
	}
	c.SetConsoleTab(ConsoleTabOverview)
	c.OpenManagementView()
	c.RefreshConsoleAsync()
}

// OpenConsoleWindow pops out the standalone persistent Console window when wired,
// falling back to the Capsule Console hub in headless environments.
func (c *AppController) OpenConsoleWindow() {
	if c == nil {
		return
	}
	c.RefreshConsoleAsync()
	c.mu.Lock()
	fn := c.OnOpenConsoleWindow
	c.mu.Unlock()
	if fn != nil {
		fn()
		return
	}
	c.OpenConsole()
}

// CloseConsoleWindow closes the standalone Console window if open.
func (c *AppController) CloseConsoleWindow() {
	if c == nil {
		return
	}
	c.mu.Lock()
	fn := c.OnCloseConsoleWindow
	c.mu.Unlock()
	if fn != nil {
		fn()
	}
}

// ConsoleSnapshot returns the latest lock-free cached Console snapshot merged
// with instantaneous in-memory controller state (caches, pins, timer, recorder, paste stack).
func (c *AppController) ConsoleSnapshot() ConsoleSnapshot {
	if c == nil {
		return ConsoleSnapshot{}
	}
	c.console.mu.Lock()
	snap := c.console.snap
	snap.PendingConfirm = c.console.pendingConfirm
	snap.LastOpMessage = c.console.lastOpMsg
	snap.LastOpErr = c.console.lastOpErr
	c.console.mu.Unlock()

	snap.Caches = c.CacheStats()
	snap.ActiveOps = c.ActiveOperations()
	snap.Recorder = c.RecorderStatus()
	snap.Timer = c.ActiveTimerSnapshot()
	snap.Pins = c.ListPins()
	snap.PasteStack = c.PasteStackSnapshot()
	if c.telemetry != nil && !snap.Loaded {
		snap.Telemetry.Runtime = c.telemetry.SampleRuntime()
		snap.Telemetry.Sentinel = c.telemetry.SentinelStatus()
	}
	if !snap.Loaded && c.daemonHealthProvider != nil {
		snap.Daemon = c.daemonHealthProvider()
	}
	return snap
}

func (c *AppController) ensureConsoleRefresh() {
	if c == nil || c.isClosed() {
		return
	}
	c.console.mu.Lock()
	should := !c.console.snap.Loading && (!c.console.snap.Loaded || time.Since(c.console.snap.LoadedAt) > 3*time.Second)
	c.console.mu.Unlock()
	if should {
		c.RefreshConsoleAsync()
	}
}

// RefreshConsoleAsync refreshes Telemetry, WorkPool, DBPool, and CaptureAssets off the UI thread.
func (c *AppController) RefreshConsoleAsync() {
	if c == nil || c.isClosed() {
		return
	}
	c.console.mu.Lock()
	if c.console.snap.Loading {
		c.console.mu.Unlock()
		return
	}
	c.console.snap.Loading = true
	c.console.mu.Unlock()

	run := func(ctx context.Context) error {
		qCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()

		var telSnap telemetry.TelemetrySnapshot
		if c.telemetry != nil {
			telSnap = c.telemetry.Snapshot(qCtx)
		}
		var daemonSnap ConsoleDaemonHealth
		if c.daemonHealthProvider != nil {
			daemonSnap = c.daemonHealthProvider()
		} else if c.telemetry != nil {
			daemonSnap = ConsoleDaemonHealth{
				HealthStatus:           "healthy",
				Healthy:                !telSnap.Sentinel.LeakSuspected,
				AllocMB:                telSnap.Runtime.AllocMB,
				SysMB:                  telSnap.Runtime.SysMB,
				HeapGoalMB:             telSnap.Runtime.HeapGoalMB,
				GCPauseP99Us:           telSnap.Runtime.GCPauseP99Us,
				NumGoroutine:           telSnap.Runtime.NumGoroutine,
				GoroutineLeakSuspected: telSnap.Sentinel.LeakSuspected,
			}
			if !daemonSnap.Healthy {
				daemonSnap.HealthStatus = "degraded"
			}
		}

		var dbStats *storage.DBStatsSnapshot
		var slowSQL []storage.SlowQueryRecord
		if c.dbPool != nil {
			if st, err := c.dbPool.InspectStats(qCtx); err == nil {
				dbStats = &st
			}
			slowSQL = c.dbPool.RecentSlowQueries()
		}

		var capStats *storage.CaptureAssetStats
		var recentAssets []storage.CaptureAsset
		if c.captureAssets != nil {
			if st, err := c.captureAssets.Stats(qCtx); err == nil {
				capStats = &st
			}
			if list, err := c.captureAssets.List(qCtx, "", 8); err == nil {
				recentAssets = list
			}
		}

		c.console.mu.Lock()
		c.console.snap.Loaded = true
		c.console.snap.Loading = false
		c.console.snap.LoadedAt = time.Now().UTC()
		c.console.snap.Telemetry = telSnap
		c.console.snap.Daemon = daemonSnap
		c.console.snap.DBStats = dbStats
		c.console.snap.SlowSQL = slowSQL
		c.console.snap.CaptureStats = capStats
		c.console.snap.RecentAssets = recentAssets
		c.console.mu.Unlock()

		c.triggerRepaint()
		return nil
	}

	lifeCtx := c.lifeCtx()
	c.mu.Lock()
	wp := c.workPool
	c.mu.Unlock()
	if wp != nil {
		if _, err := wp.Submit(lifeCtx, runtimecoord.LaneIO, "console.refresh", run); err == nil {
			return
		}
	}
	c.startBackground(func() {
		_ = run(lifeCtx)
	})
}

// RequestConsoleConfirm arms the inline confirmation banner for a maintenance action.
func (c *AppController) RequestConsoleConfirm(action string) {
	if c == nil {
		return
	}
	c.console.mu.Lock()
	c.console.pendingConfirm = strings.TrimSpace(action)
	c.console.lastOpErr = ""
	c.console.mu.Unlock()
	c.triggerRepaint()
}

// CancelConsoleConfirm clears any pending Console confirmation prompt.
func (c *AppController) CancelConsoleConfirm() {
	if c == nil {
		return
	}
	c.console.mu.Lock()
	c.console.pendingConfirm = ""
	c.console.mu.Unlock()
	c.triggerRepaint()
}

// ExecuteConsoleAction performs a maintenance or diagnostic action with explicit confirmation
// enforcement for destructive actions and emits sanitized audit/telemetry logs.
func (c *AppController) ExecuteConsoleAction(ctx context.Context, action string, confirmed bool) (string, error) {
	if c == nil {
		return "", errors.New("controller nil")
	}
	if ctx == nil {
		ctx = c.lifeCtx()
	}
	action = strings.TrimSpace(action)
	if destructiveConsoleActions[action] && !confirmed {
		c.RequestConsoleConfirm(action)
		reqErr := fmt.Errorf("confirmation required for %s", action)
		c.recordConsoleAudit(action, "confirmation_required", reqErr)
		return "", reqErr
	}

	var summary string
	var err error
	switch action {
	case "wal_truncate":
		if c.dbPool == nil {
			err = errors.New(i18n.T("console.status.unavailable"))
		} else {
			busy, logFrames, checkpointed, cpErr := c.dbPool.Checkpoint(ctx, storage.CheckpointTruncate)
			err = cpErr
			summary = fmt.Sprintf("wal_truncate busy=%d log=%d checkpointed=%d", busy, logFrames, checkpointed)
		}
	case "vacuum":
		if c.dbPool == nil {
			err = errors.New(i18n.T("console.status.unavailable"))
		} else {
			err = c.dbPool.IncrementalVacuum(ctx, 256)
			summary = "incremental_vacuum pages=256"
		}
	case "orphan_gc":
		if c.dbPool == nil {
			err = errors.New(i18n.T("console.status.unavailable"))
		} else {
			res, gcErr := storage.ReconcileOrphanMedia(ctx, c.dbPool, c.effectiveMediaDir(), 10*time.Minute)
			err = gcErr
			summary = fmt.Sprintf("orphan_gc scanned=%d removed=%d reclaimed=%d", res.ScannedFiles, res.RemovedFiles, res.ReclaimedBytes)
		}
	case "clear_pins":
		n := len(c.ListPins())
		c.CloseAllPins()
		summary = fmt.Sprintf("clear_pins closed=%d", n)
	case "db_check":
		if c.dbPool == nil {
			err = errors.New(i18n.T("console.status.unavailable"))
		} else {
			err = c.dbPool.QuickCheck(ctx)
			summary = "db quick_check ok"
		}
	case "db_optimize":
		if c.dbPool == nil {
			err = errors.New(i18n.T("console.status.unavailable"))
		} else {
			err = c.dbPool.Optimize(ctx)
			summary = "db optimize ok"
		}
	case "shrink_caches":
		c.ShrinkCaches()
		summary = "shrink_caches ok"
	case "unghost_pins":
		restored := c.DisableAllPinGhost()
		summary = fmt.Sprintf("unghost_pins restored=%d", restored)
	case "export_pprof":
		res, pErr := internaldiag.ExportProfiles(ctx, internaldiag.ProfileOptions{
			OutDir:           filepath.Join(c.effectiveLogDir(), "profiles"),
			CPUDuration:      0,
			IncludeHeap:      true,
			IncludeAllocs:    true,
			IncludeGoroutine: true,
		})
		err = pErr
		if err == nil {
			summary = fmt.Sprintf("export_pprof count=%d", len(res.Files))
		}
	case "export_diag":
		out, dErr := c.ExportDiagnosticBundle()
		err = dErr
		if err == nil {
			summary = fmt.Sprintf("export_diag file=%s", filepath.Base(out))
		}
	case "backup":
		out, bErr := c.BackupConfigAndData()
		err = bErr
		if err == nil {
			summary = fmt.Sprintf("backup dir=%s", filepath.Base(out))
		}
	default:
		err = fmt.Errorf("unknown console action: %s", action)
	}

	c.recordConsoleAudit(action, summary, err)

	c.console.mu.Lock()
	c.console.pendingConfirm = ""
	if err != nil {
		c.console.lastOpErr = err.Error()
		c.console.lastOpMsg = ""
	} else {
		c.console.lastOpMsg = summary
		c.console.lastOpErr = ""
	}
	c.console.mu.Unlock()

	if err != nil {
		c.ShowToastOrHUD(i18n.Tf("console.status.failed", err.Error()))
	} else {
		c.ShowToastOrHUD(i18n.Tf("console.status.done", summary))
	}
	c.RefreshConsoleAsync()
	c.triggerRepaint()
	return summary, err
}

func (c *AppController) recordConsoleAudit(action, summary string, err error) {
	status := "ok"
	level := "info"
	msg := summary
	if err != nil {
		status = "error"
		level = "warn"
		msg = err.Error()
	}
	if msg == "" {
		msg = action
	}
	if c.telemetry != nil {
		c.telemetry.RecordEvent(level, "console", action+": "+msg)
	}
	if c.AuditLog != nil {
		c.AuditLog.Append(automation.AuditEvent{
			Actor:         "console",
			Tool:          action,
			Target:        "clavis",
			Summary:       msg,
			Status:        status,
			ErrorCategory: automation.ErrorCategory(err),
		})
	}
}

func (c *AppController) dispatchConsoleActionAsync(action string, confirmed bool) {
	if c == nil || c.isClosed() {
		return
	}
	if destructiveConsoleActions[action] && !confirmed {
		c.RequestConsoleConfirm(action)
		return
	}
	lifeCtx := c.lifeCtx()
	c.mu.Lock()
	wp := c.workPool
	c.mu.Unlock()
	run := func(runCtx context.Context) error {
		opCtx, cancel := context.WithTimeout(runCtx, 5*time.Second)
		defer cancel()
		_, _ = c.ExecuteConsoleAction(opCtx, action, confirmed)
		return nil
	}
	if wp != nil {
		if _, err := wp.Submit(lifeCtx, runtimecoord.LaneIO, "console.action."+action, run); err == nil {
			return
		}
	}
	c.startBackground(func() {
		_ = run(lifeCtx)
	})
}

// ConsoleView renders the persistent Pop-Out Clavis Console window root view.
func (a *AppController) ConsoleView(c *ui.Context) {
	if a == nil {
		return
	}
	a.ensureConsoleRefresh()
	cfg := a.Config()
	theme := resolveAppearanceTheme(c, cfg.Main.Appearance.Theme)
	c.SetTheme(theme)

	activeTab := a.ConsoleTab()
	root := applyTextLocale(ui.Column(c).Key("console-window-root").Label("console-window-root").Fill().Background(theme.Background).Padding(space10, space12).Gap(space8))
	root.Children(func() {
		ui.Row(c).FillWidth().Gap(space8).AlignItems(ui.Center).Children(func() {
			renderSemanticIcon(c, "gearshape", IconSize16, secondaryInk(theme))
			ui.Text(c, i18n.T("console.title")).FontSize(typeBody).FontWeight(700).TextColor(theme.Text).SingleLine()
			ui.Spacer(c)

			refLbl := i18n.T("console.refresh")
			if ui.Button(c, refLbl).Key("console-win-refresh").Clicked() {
				a.RefreshConsoleAsync()
				a.AgentRefresh()
			}
		})

		a.renderConsoleTabBar(c, theme, false)

		ui.Scroll(c).Key("console-win-scroll:" + string(activeTab)).FillWidth().Grow(1).MinHeight(0).Children(func() {
			a.renderConsoleBody(c, theme, cfg, activeTab, false)
		})
	})

	if c.Shortcut(0, ui.KeyEscape) {
		a.CloseConsoleWindow()
	}
}

func consoleIsDegraded(snap ConsoleSnapshot) bool {
	return snap.Telemetry.Sentinel.LeakSuspected ||
		snap.Daemon.HealthStatus == "degraded" ||
		(snap.Daemon.HealthStatus != "" && !snap.Daemon.Healthy)
}

func (a *AppController) renderConsoleInlineTabs(c *ui.Context, theme *ui.Theme) {
	active := a.ConsoleTab()
	for _, tab := range consoleTabsOrder {
		t := tab
		lbl := consoleTabLabel(t)
		bg := tileFill(theme)
		fg := secondaryInk(theme)
		if t == active {
			bg = theme.Accent
			fg = theme.AccentText
		}
		btn := ui.ButtonBase(c).Key("capsule-console-tab-"+string(t)).Label(lbl).
			Padding(space2, space6).Radius(radiusChip).Background(bg).Border(space1, hairline(theme)).FocusRing(false).Shrink(0)
		btn.Children(func() {
			ui.Text(c, lbl).FontSize(typeMicro).FontWeight(600).TextColor(fg).SingleLine()
		})
		if btn.Clicked() {
			a.SetConsoleTab(t)
		}
	}
}

func (a *AppController) renderConsoleTabBar(c *ui.Context, theme *ui.Theme, compact bool) {
	active := a.ConsoleTab()
	if compact {
		ui.Row(c).Key("capsule-console-tab-bar").FillWidth().Gap(space4).AlignItems(ui.Center).Children(func() {
			a.renderConsoleInlineTabs(c, theme)
		})
		return
	}
	labels := make([]string, len(consoleTabsOrder))
	activeIdx := 0
	for i, tab := range consoleTabsOrder {
		labels[i] = consoleTabLabel(tab)
		if tab == active {
			activeIdx = i
		}
	}
	ui.Row(c).Key("console-tab-bar").FillWidth().Gap(space4).AlignItems(ui.Center).Children(func() {
		kitSegmentedTabs(c, theme, labels, activeIdx, func(idx int) {
			if idx >= 0 && idx < len(consoleTabsOrder) {
				a.SetConsoleTab(consoleTabsOrder[idx])
			}
		})
	})
}

func (a *AppController) renderConsoleCompactHealthStrip(c *ui.Context, theme *ui.Theme, snap ConsoleSnapshot) {
	ui.Row(c).Key("console-compact-health").FillWidth().Padding(space4, space8).Gap(space6).
		AlignItems(ui.Center).Radius(radiusChip).Background(theme.Surface).Border(space1, hairline(theme)).Children(func() {
		statusLbl := i18n.T("console.status.healthy")
		tone := chipSuccess
		if consoleIsDegraded(snap) {
			statusLbl = i18n.T("console.status.degraded")
			tone = chipWarning
		}
		kitStatusPill(c, theme, statusLbl, tone)
		ui.Text(c, fmt.Sprintf("%.1f/%.1f MB · G=%d · GC=%.0fµs · Ops=%d · Pin=%d",
			snap.Telemetry.Runtime.AllocMB,
			snap.Telemetry.Runtime.SysMB,
			snap.Telemetry.Runtime.NumGoroutine,
			snap.Telemetry.Runtime.GCPauseP99Us,
			snap.ActiveOps,
			len(snap.Pins),
		)).FontSize(typeMicro).FontFeatures("tnum").TextColor(theme.TextMuted).SingleLine().Grow(1).MinWidth(0)
		if snap.Recorder.Recording {
			kitStatusPill(c, theme, i18n.T("console.status.recording"), chipDanger)
		}
		if snap.Telemetry.Sentinel.LeakSuspected {
			kitStatusPill(c, theme, i18n.T("console.status.leak_suspected"), chipWarning)
		}
	})
}

func (a *AppController) renderConsoleConfirmBanner(c *ui.Context, theme *ui.Theme, snap ConsoleSnapshot) {
	if snap.LastOpErr != "" {
		kitErrorBanner(c, theme, i18n.Tf("console.status.failed", snap.LastOpErr))
	} else if snap.LastOpMessage != "" {
		kitStatusPill(c, theme, i18n.Tf("console.status.done", snap.LastOpMessage), chipSuccess)
	}
	if snap.PendingConfirm == "" {
		return
	}
	action := snap.PendingConfirm
	ui.Row(c).Key("console-confirm-bar").FillWidth().Padding(space6, space8).Gap(space6).AlignItems(ui.Center).
		Radius(radiusChip).Background(tileFill(theme)).Border(space1, hairline(theme)).Children(func() {
		ui.Text(c, i18n.Tf("console.confirm.prompt", consoleActionLabel(action))).
			FontSize(typeMeta).FontWeight(600).TextColor(theme.Text).Grow(1).MinWidth(0)
		if ui.Button(c, i18n.T("console.confirm.yes")).Key("console-confirm-yes").Clicked() {
			a.dispatchConsoleActionAsync(action, true)
		}
		if ui.Button(c, i18n.T("console.confirm.cancel")).Key("console-confirm-cancel").Clicked() {
			a.CancelConsoleConfirm()
		}
	})
}

func (a *AppController) renderConsoleBody(c *ui.Context, theme *ui.Theme, _ config.ClavisConfig, tab ConsoleTab, _ bool) {
	snap := a.ConsoleSnapshot()
	ui.Column(c).Key("console-body-" + string(tab)).FillWidth().Gap(space8).Children(func() {
		a.renderConsoleConfirmBanner(c, theme, snap)
		switch tab {
		case ConsoleTabOverview:
			a.renderConsoleOverviewTab(c, theme, snap)
		case ConsoleTabPerfDB:
			a.renderConsolePerfDBTab(c, theme, snap)
		case ConsoleTabTasks:
			a.renderConsoleTasksTab(c, theme, snap)
		case ConsoleTabAgents:
			a.renderConsoleAgentsTab(c, theme)
		case ConsoleTabLogsOps:
			a.renderConsoleLogsOpsTab(c, theme, snap)
		}
	})
}

func (a *AppController) renderConsoleOverviewTab(c *ui.Context, theme *ui.Theme, snap ConsoleSnapshot) {
	ui.Grid(c).Columns(2).Gap(space10).FillWidth().Children(func() {
		renderHubMetricCard(c, theme, "console-card-health", "gearshape", i18n.T("console.section.health"), i18n.T("console.refresh"), func() {
			a.RefreshConsoleAsync()
		}, func() {
			tone := chipSuccess
			lbl := i18n.T("console.status.healthy")
			if consoleIsDegraded(snap) {
				tone = chipWarning
				lbl = i18n.T("console.status.degraded")
			}
			ui.Row(c).FillWidth().Gap(space6).AlignItems(ui.Center).Children(func() {
				kitStatusPill(c, theme, lbl, tone)
				if snap.Telemetry.Sentinel.LeakSuspected {
					kitStatusPill(c, theme, i18n.T("console.status.leak_suspected"), chipWarning)
				}
			})
			ui.Text(c, fmt.Sprintf("Alloc %.1f MB · Sys %.1f MB · Goal %.1f MB",
				snap.Telemetry.Runtime.AllocMB,
				snap.Telemetry.Runtime.SysMB,
				snap.Telemetry.Runtime.HeapGoalMB,
			)).FontSize(typeMeta).FontFeatures("tnum").TextColor(theme.Text).SingleLine()
			ui.Text(c, fmt.Sprintf("Goroutines %d (base %d) · GC P99 %.0fµs · Compactions %d · Heals %d",
				snap.Telemetry.Runtime.NumGoroutine,
				snap.Telemetry.Sentinel.Baseline,
				snap.Telemetry.Runtime.GCPauseP99Us,
				snap.Daemon.CompactionRuns,
				snap.Daemon.SelfHealCount,
			)).FontSize(typeMicro).FontFeatures("tnum").TextColor(theme.TextMuted).SingleLine()
		})

		renderHubMetricCard(c, theme, "console-card-quick-ops", "sparkles", i18n.T("console.section.quick_ops"), "", nil, func() {
			ui.Row(c).FillWidth().Gap(space6).AlignItems(ui.Center).Children(func() {
				if ui.Button(c, i18n.T("console.action.export_pprof")).Key("console-ov-pprof").Clicked() {
					a.dispatchConsoleActionAsync("export_pprof", false)
				}
				if ui.Button(c, i18n.T("console.action.export_diag")).Key("console-ov-diag").Clicked() {
					a.dispatchConsoleActionAsync("export_diag", false)
				}
			})
			ui.Row(c).FillWidth().Gap(space6).AlignItems(ui.Center).Children(func() {
				if ui.Button(c, i18n.T("console.action.shrink_caches")).Key("console-ov-shrink").Clicked() {
					a.dispatchConsoleActionAsync("shrink_caches", false)
				}
				if ui.Button(c, i18n.T("console.action.unghost_pins")).Key("console-ov-unghost").Clicked() {
					a.dispatchConsoleActionAsync("unghost_pins", false)
				}
			})
		})
	})
}

func (a *AppController) renderConsolePerfDBTab(c *ui.Context, theme *ui.Theme, snap ConsoleSnapshot) {
	renderHubMetricCard(c, theme, "console-card-db", "square.3.layers.3d", i18n.T("console.section.database"), "", nil, func() {
		if snap.DBStats != nil {
			ui.Text(c, fmt.Sprintf("Schema v%d · DB %d B · WAL %d B · Freelist %d · Readers %d · R=%d / W=%d",
				snap.DBStats.SchemaVersion,
				snap.DBStats.DBSizeBytes,
				snap.DBStats.WALSizeBytes,
				snap.DBStats.FreelistCount,
				snap.DBStats.ReaderCount,
				snap.DBStats.TotalReads,
				snap.DBStats.TotalWrites,
			)).FontSize(typeMeta).FontFeatures("tnum").TextColor(theme.Text).Wrap()
		} else if snap.Loading {
			kitInlineLoading(c, theme, "console-db-loading", i18n.T("console.status.loading"))
		} else {
			ui.Text(c, i18n.T("console.status.unavailable")).FontSize(typeMeta).TextColor(theme.TextMuted).SingleLine()
		}
		ui.Row(c).FillWidth().Gap(space6).AlignItems(ui.Center).Children(func() {
			if ui.Button(c, i18n.T("console.action.db_check")).Key("console-db-check").Clicked() {
				a.dispatchConsoleActionAsync("db_check", false)
			}
			if ui.Button(c, i18n.T("console.action.db_optimize")).Key("console-db-optimize").Clicked() {
				a.dispatchConsoleActionAsync("db_optimize", false)
			}
			if ui.Button(c, i18n.T("console.action.db_checkpoint")).Key("console-db-checkpoint").Clicked() {
				a.RequestConsoleConfirm("wal_truncate")
			}
			if ui.Button(c, i18n.T("console.action.db_vacuum")).Key("console-db-vacuum").Clicked() {
				a.RequestConsoleConfirm("vacuum")
			}
			if ui.Button(c, i18n.T("console.action.orphan_gc")).Key("console-db-gc").Clicked() {
				a.RequestConsoleConfirm("orphan_gc")
			}
		})
	})

	ui.Grid(c).Columns(2).Gap(space10).FillWidth().Children(func() {
		renderHubMetricCard(c, theme, "console-card-hist", "clock", i18n.T("console.section.histograms"), "", nil, func() {
			keys := make([]string, 0, len(snap.Telemetry.Histograms))
			for k := range snap.Telemetry.Histograms {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			if len(keys) == 0 {
				ui.Text(c, i18n.T("console.status.no_data")).FontSize(typeMeta).TextColor(theme.TextMuted).SingleLine()
				return
			}
			for _, k := range keys {
				h := snap.Telemetry.Histograms[k]
				ui.Text(c, fmt.Sprintf("%s: n=%d p50=%.0fµs p95=%.0fµs p99=%.0fµs",
					k, h.Count, h.P50Us, h.P95Us, h.P99Us)).
					FontSize(typeMicro).FontFeatures("tnum").TextColor(theme.Text).SingleLine()
			}
		})

		renderHubMetricCard(c, theme, "console-card-workpool", "terminal", i18n.T("console.section.workpool"), "", nil, func() {
			wp := snap.Telemetry.WorkPool
			if wp == nil || len(wp.Lanes) == 0 {
				ui.Text(c, i18n.T("console.status.no_data")).FontSize(typeMeta).TextColor(theme.TextMuted).SingleLine()
				return
			}
			ui.Text(c, fmt.Sprintf("Workers=%d · Singleflight deduped=%d", wp.Workers, wp.SingleflightDeduped)).
				FontSize(typeMicro).FontFeatures("tnum").TextColor(theme.TextMuted).SingleLine()
			for _, lane := range wp.Lanes {
				ui.Text(c, fmt.Sprintf("%s: q=%d/%d run=%d done=%d sup=%d drop=%d",
					lane.Name, lane.Queued, lane.QueueCap, lane.InFlight, lane.Completed, lane.Superseded, lane.Dropped)).
					FontSize(typeMicro).FontFeatures("tnum").TextColor(theme.Text).SingleLine()
			}
		})
	})

	ui.Grid(c).Columns(2).Gap(space10).FillWidth().Children(func() {
		renderHubMetricCard(c, theme, "console-card-caches", "photo", i18n.T("console.section.caches"), i18n.T("console.action.shrink_caches"), func() {
			a.dispatchConsoleActionAsync("shrink_caches", false)
		}, func() {
			names := make([]string, 0, len(snap.Caches))
			for k := range snap.Caches {
				names = append(names, k)
			}
			sort.Strings(names)
			for _, name := range names {
				st := snap.Caches[name]
				ui.Text(c, fmt.Sprintf("%s: %d items · %d / %d B", name, st.Entries, st.UsedBytes, st.MaxBytes)).
					FontSize(typeMicro).FontFeatures("tnum").TextColor(theme.Text).SingleLine()
			}
		})

		renderHubMetricCard(c, theme, "console-card-slowsql", "exclamationmark.triangle", i18n.T("console.section.slow_sql"), "", nil, func() {
			if len(snap.SlowSQL) == 0 {
				ui.Text(c, i18n.T("console.status.no_data")).FontSize(typeMeta).TextColor(theme.TextMuted).SingleLine()
				return
			}
			limit := min(6, len(snap.SlowSQL))
			for i := 0; i < limit; i++ {
				sq := snap.SlowSQL[i]
				ui.Text(c, fmt.Sprintf("%s wait=%.1fms exec=%.1fms rows=%d", sq.Op, sq.WaitMs, sq.ExecMs, sq.Rows)).
					FontSize(typeMicro).FontFeatures("tnum").TextColor(theme.Text).SingleLine()
			}
		})
	})
}

func (a *AppController) renderConsoleTasksTab(c *ui.Context, theme *ui.Theme, snap ConsoleSnapshot) {
	ui.Grid(c).Columns(2).Gap(space10).FillWidth().Children(func() {
		renderHubMetricCard(c, theme, "console-card-recorder", "film", i18n.T("console.section.recorder"), "", nil, func() {
			if snap.Recorder.Recording {
				kitStatusPill(c, theme, i18n.T("console.status.recording")+": "+string(snap.Recorder.Mode), chipDanger)
				ui.Row(c).FillWidth().Gap(space6).AlignItems(ui.Center).Children(func() {
					if ui.Button(c, i18n.T("console.action.record_stop_mov")).Key("console-rec-stop-mov").Clicked() {
						a.startBackground(func() { _, _ = a.StopScreenRecording("") })
					}
					if ui.Button(c, i18n.T("console.action.record_stop_mp4")).Key("console-rec-stop-mp4").Clicked() {
						a.startBackground(func() { _, _ = a.StopScreenRecording("mp4") })
					}
					if ui.Button(c, i18n.T("console.action.record_stop_gif")).Key("console-rec-stop-gif").Clicked() {
						a.startBackground(func() { _, _ = a.StopScreenRecording("gif") })
					}
				})
			} else {
				kitStatusPill(c, theme, i18n.T("console.status.idle"), chipNeutral)
				ui.Row(c).FillWidth().Gap(space6).AlignItems(ui.Center).Children(func() {
					if ui.Button(c, i18n.T("console.action.record_area")).Key("console-rec-area").Clicked() {
						a.startBackground(func() { _, _ = a.StartScreenRecording(capture.RecordOptions{Mode: capture.RecordModeArea}) })
					}
					if ui.Button(c, i18n.T("console.action.record_full")).Key("console-rec-full").Clicked() {
						a.startBackground(func() { _, _ = a.StartScreenRecording(capture.RecordOptions{Mode: capture.RecordModeFull}) })
					}
				})
			}
		})

		renderHubMetricCard(c, theme, "console-card-timer", "clock", i18n.T("console.section.timer"), "", nil, func() {
			if snap.Timer.Active {
				ui.Text(c, fmt.Sprintf("%s · %s", snap.Timer.Label, snap.Timer.Remaining.Round(time.Second))).
					FontSize(typeMeta).FontWeight(600).FontFeatures("tnum").TextColor(theme.Text).SingleLine()
				if ui.Button(c, i18n.T("console.action.timer_stop")).Key("console-timer-stop").Clicked() {
					a.StopActiveTimer()
				}
			} else {
				kitStatusPill(c, theme, i18n.T("console.status.idle"), chipNeutral)
				if ui.Button(c, i18n.T("console.action.pomo_start")).Key("console-pomo-start").Clicked() {
					a.StartPomodoro(25, 5)
				}
			}
		})
	})

	ui.Grid(c).Columns(2).Gap(space10).FillWidth().Children(func() {
		renderHubMetricCard(c, theme, "console-card-pins", "pin", i18n.T("console.section.pins"), "", nil, func() {
			if len(snap.Pins) == 0 {
				ui.Text(c, i18n.T("console.status.no_data")).FontSize(typeMeta).TextColor(theme.TextMuted).SingleLine()
			} else {
				for _, p := range snap.Pins {
					ghostTag := ""
					if p.Ghost {
						ghostTag = " · " + i18n.T("console.status.ghost")
					}
					ui.Text(c, fmt.Sprintf("%s (%dx%d · %.0f%% · op %.0f%%%s)",
						p.ID, p.Width, p.Height, p.Zoom*100, p.Opacity*100, ghostTag)).
						FontSize(typeMicro).FontFeatures("tnum").TextColor(theme.Text).SingleLine()
				}
			}
			ui.Row(c).FillWidth().Gap(space6).AlignItems(ui.Center).Children(func() {
				if ui.Button(c, i18n.T("console.action.unghost_pins")).Key("console-pins-unghost").Clicked() {
					a.dispatchConsoleActionAsync("unghost_pins", false)
				}
				if ui.Button(c, i18n.T("console.action.clear_pins")).Key("console-pins-clear").Clicked() {
					a.RequestConsoleConfirm("clear_pins")
				}
			})
		})

		renderHubMetricCard(c, theme, "console-card-stack", "doc.on.doc", i18n.T("console.section.paste_stack"), "", nil, func() {
			orderLbl := "FIFO"
			if !snap.PasteStack.FIFO {
				orderLbl = "LIFO"
			}
			ui.Text(c, fmt.Sprintf("%s · %d items · rec=%v", orderLbl, len(snap.PasteStack.Items), snap.PasteStack.Recording)).
				FontSize(typeMeta).FontFeatures("tnum").TextColor(theme.Text).SingleLine()
			ui.Row(c).FillWidth().Gap(space6).AlignItems(ui.Center).Children(func() {
				if ui.Button(c, i18n.T("console.action.paste_stack_toggle")).Key("console-stack-toggle").Clicked() {
					a.TogglePasteStackRecording()
				}
				if ui.Button(c, i18n.T("console.action.paste_stack_clear")).Key("console-stack-clear").Clicked() {
					a.ClearPasteStack()
				}
			})
			if snap.CaptureStats != nil {
				ui.Text(c, fmt.Sprintf("%s: %d (%d img / %d rec)",
					i18n.T("console.section.assets"),
					snap.CaptureStats.TotalCount,
					snap.CaptureStats.ScreenshotCnt,
					snap.CaptureStats.RecordingCnt,
				)).FontSize(typeMicro).FontFeatures("tnum").TextColor(theme.TextMuted).SingleLine()
			}
		})
	})
}

func (a *AppController) renderConsoleAgentsTab(c *ui.Context, theme *ui.Theme) {
	sessions, diagnostics := a.cachedAgentData()
	renderHubMetricCard(c, theme, "console-card-agents", "terminal", i18n.T("console.tab.agents"), i18n.T("console.refresh"), func() {
		a.AgentRefresh()
	}, func() {
		if len(sessions) == 0 {
			ui.Text(c, i18n.T("console.status.no_data")).FontSize(typeMeta).TextColor(theme.TextMuted).SingleLine()
		} else {
			limit := min(8, len(sessions))
			for i := 0; i < limit; i++ {
				s := sessions[i]
				ui.Text(c, fmt.Sprintf("%s [%s] · %s", nonEmptyOr(s.Title, s.ID), s.Status, nonEmptyOr(s.DisplayAgent, s.Provider))).
					FontSize(typeMicro).TextColor(theme.Text).SingleLine()
			}
		}
		if len(diagnostics) > 0 {
			kitWarningBanner(c, theme, diagnostics[0].Message)
		}
		if ui.Button(c, i18n.T("stats.card.ai.action")).Key("console-agents-open").Clicked() {
			a.CloseHubSurface()
			a.Dispatch(engine.Event{Type: engine.EventSwitchTab, Tab: config.TabAgent})
		}
	})
}

func (a *AppController) renderConsoleLogsOpsTab(c *ui.Context, theme *ui.Theme, snap ConsoleSnapshot) {
	renderHubMetricCard(c, theme, "console-card-diag", "lock.rotation", i18n.T("console.section.diagnostics"), "", nil, func() {
		ui.Row(c).FillWidth().Gap(space6).AlignItems(ui.Center).Children(func() {
			if ui.Button(c, i18n.T("console.action.export_pprof")).Key("console-diag-pprof").Clicked() {
				a.dispatchConsoleActionAsync("export_pprof", false)
			}
			if ui.Button(c, i18n.T("console.action.export_diag")).Key("console-diag-bundle").Clicked() {
				a.dispatchConsoleActionAsync("export_diag", false)
			}
			if ui.Button(c, i18n.T("console.action.backup")).Key("console-diag-backup").Clicked() {
				a.dispatchConsoleActionAsync("backup", false)
			}
			if ui.Button(c, i18n.T("console.action.open_logs")).Key("console-diag-logs").Clicked() {
				_ = a.OpenLogsDirectory()
			}
		})
	})

	renderHubMetricCard(c, theme, "console-card-events", "doc.text", i18n.T("console.section.events"), "", nil, func() {
		events := snap.Telemetry.RecentEvents
		if len(events) == 0 {
			ui.Text(c, i18n.T("console.status.no_data")).FontSize(typeMeta).TextColor(theme.TextMuted).SingleLine()
			return
		}
		start := max(0, len(events)-10)
		for i := len(events) - 1; i >= start; i-- {
			ev := events[i]
			ui.Text(c, fmt.Sprintf("[%s] %s · %s", ev.Level, ev.Category, ev.Message)).
				FontSize(typeMicro).FontFeatures("tnum").TextColor(theme.Text).SingleLine()
		}
	})
}
