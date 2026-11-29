package uiapp

import (
	"context"
	"errors"
	"fmt"
	"math"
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
	"github.com/yeisme/clavis/pkg/core/agentsession"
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
	AssetMetrics   AssetBoardPerformance
	RecentAssets   []storage.CaptureAsset
	ActiveOps      int
	Recorder       capture.RecorderStatus
	Timer          TimerSnapshot
	Pins           []PinWindowState
	PasteStack     PasteStackSnapshot
	PendingConfirm string
	// ConfirmRemaining is what is left of the armed confirmation's TTL.
	ConfirmRemaining time.Duration
	LastOpMessage    string
	LastOpErr        string
	// Busy names the maintenance actions currently running.
	Busy map[string]bool
	// History is the live sample ring, oldest first (a copy).
	History []ConsoleSample
}

type consoleState struct {
	mu             sync.Mutex
	activeTab      ConsoleTab
	snap           ConsoleSnapshot
	pendingConfirm string
	confirmArmedAt time.Time
	confirmTimer   *time.Timer
	lastOpMsg      string
	lastOpErr      string
	// inflight maps a running maintenance action to when it started.
	inflight map[string]time.Time
	history  []ConsoleSample
	// lastRenderAt, pollTimer and pollArmed drive the visibility heartbeat
	// (console_live.go).
	lastRenderAt time.Time
	pollTimer    *time.Timer
	pollArmed    bool
	// beforeRun is a test seam: it runs inside an action, after it was marked
	// in flight and before it executes.
	beforeRun func(action string)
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
	c.clearConsoleConfirmLocked()
	c.console.mu.Unlock()
	c.ensureConsoleRefresh()
	c.triggerRepaint()
}

// clearConsoleConfirmLocked drops an armed confirmation and its expiry timer.
// console.mu is held.
func (c *AppController) clearConsoleConfirmLocked() {
	c.console.pendingConfirm = ""
	c.console.confirmArmedAt = time.Time{}
	if c.console.confirmTimer != nil {
		c.console.confirmTimer.Stop()
		c.console.confirmTimer = nil
	}
}

// ClearConsoleTransient forgets everything the Console only meant for the
// current visit: an armed confirmation and the last operation's result. It runs
// when the surface is left, so that ⌘8 never reopens on a stale "Confirm".
func (c *AppController) ClearConsoleTransient() {
	if c == nil {
		return
	}
	c.console.mu.Lock()
	c.clearConsoleConfirmLocked()
	c.console.lastOpMsg = ""
	c.console.lastOpErr = ""
	c.console.mu.Unlock()
}

// OpenConsole opens the Capsule on the ⌘8 Console hub surface cleanly.
func (c *AppController) OpenConsole() {
	if c == nil {
		return
	}
	c.ClearConsoleTransient()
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
	c.ClearConsoleTransient()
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
	c.ClearConsoleTransient()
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
	now := consoleClock()
	c.console.mu.Lock()
	if c.console.pendingConfirm != "" && consoleConfirmRemaining(c.console.confirmArmedAt, now) == 0 {
		c.clearConsoleConfirmLocked() // the TTL ran out: armed intent does not linger
	}
	snap := c.console.snap
	snap.PendingConfirm = c.console.pendingConfirm
	snap.ConfirmRemaining = consoleConfirmRemaining(c.console.confirmArmedAt, now)
	snap.LastOpMessage = c.console.lastOpMsg
	snap.LastOpErr = c.console.lastOpErr
	if len(c.console.inflight) > 0 {
		snap.Busy = make(map[string]bool, len(c.console.inflight))
		for action, since := range c.console.inflight {
			if now.Sub(since) < consoleActionStaleAfter {
				snap.Busy[action] = true
			}
		}
	}
	snap.History = append([]ConsoleSample(nil), c.console.history...)
	c.console.mu.Unlock()

	snap.Caches = c.CacheStats()
	snap.AssetMetrics = c.AssetBoardPerformance()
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

		now := consoleClock().UTC()
		c.console.mu.Lock()
		c.console.snap.Loaded = true
		c.console.snap.Loading = false
		c.console.snap.LoadedAt = now
		c.console.snap.Telemetry = telSnap
		c.console.snap.Daemon = daemonSnap
		c.console.snap.DBStats = dbStats
		c.console.snap.SlowSQL = slowSQL
		c.console.snap.CaptureStats = capStats
		c.console.snap.RecentAssets = recentAssets
		c.console.history = appendConsoleSample(c.console.history, consoleSampleFrom(now, telSnap, daemonSnap, dbStats))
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

// RequestConsoleConfirm arms the pinned confirmation for a maintenance action.
// The confirmation expires after consoleConfirmTTL on its own.
func (c *AppController) RequestConsoleConfirm(action string) {
	if c == nil {
		return
	}
	action = strings.TrimSpace(action)
	armedAt := consoleClock()
	c.console.mu.Lock()
	c.console.pendingConfirm = action
	c.console.confirmArmedAt = armedAt
	c.console.lastOpErr = ""
	// Repaint at expiry so a confirmation nobody acts on disappears from a
	// surface that is otherwise idle; the arming time keys it so a later
	// confirmation is never cut short by an earlier one's timer.
	if c.console.confirmTimer != nil {
		c.console.confirmTimer.Stop()
	}
	c.console.confirmTimer = time.AfterFunc(consoleConfirmTTL, func() { c.expireConsoleConfirm(armedAt) })
	c.console.mu.Unlock()
	c.triggerRepaint()
}

func (c *AppController) expireConsoleConfirm(armedAt time.Time) {
	if c == nil || c.isClosed() {
		return
	}
	c.console.mu.Lock()
	expired := c.console.pendingConfirm != "" && c.console.confirmArmedAt.Equal(armedAt)
	if expired {
		c.clearConsoleConfirmLocked()
	}
	c.console.mu.Unlock()
	if expired {
		c.triggerRepaint()
	}
}

// CancelConsoleConfirm clears any pending Console confirmation prompt.
func (c *AppController) CancelConsoleConfirm() {
	if c == nil {
		return
	}
	c.console.mu.Lock()
	c.clearConsoleConfirmLocked()
	c.console.mu.Unlock()
	c.triggerRepaint()
}

// consumeConsoleConfirm is the only way a click on the confirm button becomes an
// execution: it atomically checks that action is still the armed, unexpired
// confirmation and disarms it. A second click, or a click on a banner that has
// since expired or been replaced, finds nothing to consume and does nothing.
func (c *AppController) consumeConsoleConfirm(action string) bool {
	if c == nil {
		return false
	}
	c.console.mu.Lock()
	defer c.console.mu.Unlock()
	if c.console.pendingConfirm != action || consoleConfirmRemaining(c.console.confirmArmedAt, consoleClock()) == 0 {
		return false
	}
	c.clearConsoleConfirmLocked()
	return true
}

// HasConsoleConfirm reports whether a maintenance confirmation is armed, so the
// Capsule's Esc can cancel it before it leaves the hub.
func (c *AppController) HasConsoleConfirm() bool {
	if c == nil {
		return false
	}
	return c.ConsoleSnapshot().PendingConfirm != ""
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
	c.clearConsoleConfirmLocked()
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

// beginConsoleAction marks action as running. It reports false when the same
// action is already in flight, so a double click runs a maintenance action once.
func (c *AppController) beginConsoleAction(action string) bool {
	now := consoleClock()
	c.console.mu.Lock()
	defer c.console.mu.Unlock()
	if since, running := c.console.inflight[action]; running && now.Sub(since) < consoleActionStaleAfter {
		return false
	}
	if c.console.inflight == nil {
		c.console.inflight = make(map[string]time.Time)
	}
	c.console.inflight[action] = now
	return true
}

func (c *AppController) endConsoleAction(action string) {
	c.console.mu.Lock()
	delete(c.console.inflight, action)
	c.console.mu.Unlock()
	c.triggerRepaint()
}

// dispatchConsoleActionAsync runs a maintenance action off the UI thread. A
// destructive action only runs from its armed confirmation: confirmed must be
// true and the confirmation must still be the armed one (consumeConsoleConfirm).
func (c *AppController) dispatchConsoleActionAsync(action string, confirmed bool) {
	if c == nil || c.isClosed() {
		return
	}
	if destructiveConsoleActions[action] {
		if !confirmed {
			c.RequestConsoleConfirm(action)
			return
		}
		if !c.consumeConsoleConfirm(action) {
			return
		}
	}
	if !c.beginConsoleAction(action) {
		return
	}
	c.triggerRepaint() // show the action as running at once
	lifeCtx := c.lifeCtx()
	c.mu.Lock()
	wp := c.workPool
	c.mu.Unlock()
	run := func(runCtx context.Context) error {
		defer c.endConsoleAction(action)
		c.console.mu.Lock()
		hook := c.console.beforeRun
		c.console.mu.Unlock()
		if hook != nil {
			hook(action)
		}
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
	snap := a.ConsoleSnapshot()
	root := applyTextLocale(ui.Column(c).Key("console-window-root").Label("console-window-root").Fill().Background(theme.Background).Padding(space10, space12).Gap(space8))
	root.Children(func() {
		ui.Row(c).FillWidth().Gap(space8).AlignItems(ui.Center).Children(func() {
			renderSemanticIcon(c, "gearshape", IconSize16, secondaryInk(theme))
			ui.Text(c, i18n.T("console.title")).FontSize(typeBody).FontWeight(700).TextColor(theme.Text).SingleLine()
			ui.Spacer(c)
			renderConsoleFreshness(c, theme, snap)

			refLbl := i18n.T("console.refresh")
			if ui.Button(c, refLbl).Key("console-win-refresh").Clicked() {
				a.RefreshConsoleAsync()
				a.AgentRefresh()
			}
		})

		a.renderConsoleTabBar(c, theme)
		a.renderConsoleFeedback(c, theme, snap)

		ui.Scroll(c).Key("console-win-scroll:" + string(activeTab)).FillWidth().Grow(1).MinHeight(0).Children(func() {
			a.renderConsoleBody(c, theme, cfg, activeTab, false)
		})
	})

	// Tab chords. The window has no Omnibox tabs, so ⌘1–5 jump straight to a
	// Console tab; ⇧Tab and ⌘←/→ step along the strip as they do in the Capsule.
	chords := []struct {
		mods ui.Modifiers
		key  ui.Key
	}{
		{ui.Shift, ui.KeyTab}, {primaryMod(), ui.KeyLeft}, {primaryMod(), ui.KeyRight},
		{primaryMod(), ui.Key1}, {primaryMod(), ui.Key2}, {primaryMod(), ui.Key3}, {primaryMod(), ui.Key4}, {primaryMod(), ui.Key5},
	}
	for _, ch := range chords {
		if c.Shortcut(ch.mods, ch.key) {
			if next, ok := consoleChordTab(a.ConsoleTab(), ch.key, ch.mods, primaryMod()); ok {
				a.SetConsoleTab(next)
			}
		}
	}
	// Esc cancels an armed confirmation first; only then does it close the window.
	if c.Shortcut(0, ui.KeyEscape) {
		if a.HasConsoleConfirm() {
			a.CancelConsoleConfirm()
		} else {
			a.CloseConsoleWindow()
		}
	}
}

func consoleIsDegraded(snap ConsoleSnapshot) bool {
	return snap.Telemetry.Sentinel.LeakSuspected ||
		snap.Daemon.HealthStatus == "degraded" ||
		(snap.Daemon.HealthStatus != "" && !snap.Daemon.Healthy)
}

// consoleRuntimeView is the runtime reading the Console shows: the telemetry
// collector's, or the daemon's own health scalars when none is wired.
type consoleRuntimeView struct {
	AllocMB, SysMB, HeapGoalMB float64
	GCPauseP99Us, SchedP99Us   float64
	Goroutines, Runnable       int
}

func consoleRuntimeOf(snap ConsoleSnapshot) consoleRuntimeView {
	rt := snap.Telemetry.Runtime
	v := consoleRuntimeView{
		AllocMB: rt.AllocMB, SysMB: rt.SysMB, HeapGoalMB: rt.HeapGoalMB,
		GCPauseP99Us: rt.GCPauseP99Us, SchedP99Us: rt.SchedLatencyP99Us,
		Goroutines: rt.NumGoroutine, Runnable: rt.RunnableGoroutines,
	}
	if v.AllocMB == 0 && snap.Daemon.AllocMB > 0 {
		v.AllocMB, v.SysMB, v.HeapGoalMB = snap.Daemon.AllocMB, snap.Daemon.SysMB, snap.Daemon.HeapGoalMB
		v.GCPauseP99Us, v.Goroutines = snap.Daemon.GCPauseP99Us, snap.Daemon.NumGoroutine
	}
	return v
}

// renderConsoleInlineTabs draws the five Console tab chips. They are tabs to
// assistive technology (role, selected state, position in the set) and carry
// the selection in the fill as well, never by colour alone: the selected chip
// is the only one with an accent fill and its label stays readable on it.
func (a *AppController) renderConsoleInlineTabs(c *ui.Context, theme *ui.Theme) {
	active := a.ConsoleTab()
	for i, tab := range consoleTabsOrder {
		t := tab
		lbl := consoleTabLabel(t)
		bg := tileFill(theme)
		fg := secondaryInk(theme)
		if t == active {
			bg = theme.Accent
			fg = theme.AccentText
		}
		btn := ui.ButtonBase(c).Key("capsule-console-tab-"+string(t)).Role(ui.RoleTab).Label(lbl).
			AccessSelected(t == active).PositionInSet(i+1, len(consoleTabsOrder)).
			Padding(space2, space6).Radius(radiusChip).Background(bg).Border(space1, hairline(theme)).FocusRing(false).Shrink(0)
		btn.Children(func() {
			ui.Text(c, lbl).FontSize(typeMicro).FontWeight(600).TextColor(fg).SingleLine()
		})
		if btn.Clicked() {
			a.SetConsoleTab(t)
		}
	}
}

// consoleTabsWidth is the laid-out width of the whole chip strip.
func consoleTabsWidth(c *ui.Context) float32 {
	var w float32
	for _, tab := range consoleTabsOrder {
		w += consoleChipWidth(c, consoleTabLabel(tab), false)
	}
	return w + float32(len(consoleTabsOrder)-1)*space4
}

// renderConsoleTabStrip is the tab list of the ⌘8 header. wrap lets the chips
// flow onto a second line when the strip is alone on its row and still too wide.
func (a *AppController) renderConsoleTabStrip(c *ui.Context, theme *ui.Theme, wrap bool) {
	strip := ui.Row(c).Key("capsule-console-tab-bar").Role(ui.RoleTabList).Label(i18n.T("console.title")).Gap(space4).AlignItems(ui.Center)
	if wrap {
		strip.FillWidth().Wrap()
	} else {
		strip.Shrink(0)
	}
	strip.Children(func() { a.renderConsoleInlineTabs(c, theme) })
}

// renderConsoleTabBar is the pop-out window's tab bar.
func (a *AppController) renderConsoleTabBar(c *ui.Context, theme *ui.Theme) {
	active := a.ConsoleTab()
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

// renderConsoleCompactHealthStrip is the one-line health summary under the
// Management cards of the Capsule's Overview.
func (a *AppController) renderConsoleCompactHealthStrip(c *ui.Context, theme *ui.Theme, snap ConsoleSnapshot) {
	availW, _ := c.Size()
	rt := consoleRuntimeOf(snap)
	showSpark := availW-2*space14 >= consoleGridSingleColumnBelow
	ui.Row(c).Key("console-compact-health").FillWidth().Padding(space4, space8).Gap(space6).
		AlignItems(ui.Center).Radius(radiusChip).Background(theme.Surface).Border(space1, hairline(theme)).Children(func() {
		statusLbl := i18n.T("console.status.healthy")
		tone := chipSuccess
		if consoleIsDegraded(snap) {
			statusLbl = i18n.T("console.status.degraded")
			tone = chipWarning
		}
		kitStatusPill(c, theme, statusLbl, tone)
		ui.Text(c, fmt.Sprintf("%.1f/%.1f MB · G=%d · GC=%s · Ops=%d · Pin=%d",
			rt.AllocMB,
			rt.SysMB,
			rt.Goroutines,
			formatConsoleMicros(rt.GCPauseP99Us),
			snap.ActiveOps,
			len(snap.Pins),
		)).FontSize(typeMicro).FontFeatures("tnum").TextColor(theme.TextMuted).SingleLine().Grow(1).MinWidth(0)
		if showSpark {
			alloc := consoleSeries(snap.History, func(s ConsoleSample) float64 { return s.AllocMB })
			kitSparkline(c, theme, "console-compact-spark",
				consoleSparkLabel(i18n.T("console.metric.heap"), snap.History, alloc, func(v float64) string { return fmt.Sprintf("%.1f MB", v) }),
				alloc, false)
		}
		if snap.Recorder.Recording {
			kitStatusPill(c, theme, i18n.T("console.status.recording"), chipDanger)
		}
		if snap.Telemetry.Sentinel.LeakSuspected {
			kitStatusPill(c, theme, i18n.T("console.status.leak_suspected"), chipWarning)
		}
		renderConsoleFreshness(c, theme, snap)
	})
}

// renderConsoleFeedback is the zone pinned under the header: the last
// operation's result and the armed confirmation. It lives outside the scrolling
// body, so a confirmation asked for at the bottom of a long tab is on screen
// whatever the scroll position — a destructive prompt must never sit off-screen.
func (a *AppController) renderConsoleFeedback(c *ui.Context, theme *ui.Theme, snap ConsoleSnapshot) {
	if snap.LastOpErr == "" && snap.LastOpMessage == "" && snap.PendingConfirm == "" {
		return
	}
	ui.Column(c).Key("console-feedback").Label("console-feedback").FillWidth().Gap(space6).Children(func() {
		if snap.LastOpErr != "" {
			kitErrorBanner(c, theme, i18n.Tf("console.status.failed", snap.LastOpErr))
		} else if snap.LastOpMessage != "" {
			kitStatusPill(c, theme, i18n.Tf("console.status.done", snap.LastOpMessage), chipSuccess)
		}
		if snap.PendingConfirm != "" {
			a.renderConsoleConfirmBar(c, theme, snap)
		}
	})
}

// renderConsoleConfirmBar is the confirmation of a destructive maintenance
// action. The button names the action it runs and the line above it says what
// it does; the bar expires by itself, and Esc cancels it.
func (a *AppController) renderConsoleConfirmBar(c *ui.Context, theme *ui.Theme, snap ConsoleSnapshot) {
	action := snap.PendingConfirm
	label := consoleActionLabel(action)
	warning := kitStateWarningColor(theme)
	bg := warning.Alpha(alphaSubtle)
	ink := readableOn(warning, theme.Text, bg.Over(surfaceBase(theme)), minTextContrast)
	// The countdown is the TTL, not a ticking clock: the Console repaints on its
	// heartbeat, not every second, so a live count would be wrong between frames.
	secs := int(consoleConfirmTTL / time.Second)
	ui.Column(c).Key("console-confirm-bar").Label("console-confirm-bar").FillWidth().Padding(space8, space10).Gap(space6).
		Radius(radius8).Background(bg).Border(space1, warning.Alpha(alphaHalf)).Children(func() {
		ui.Row(c).FillWidth().Gap(space6).AlignItems(ui.Center).Children(func() {
			renderSemanticIcon(c, "exclamationmark.triangle", typeLabel, ink)
			ui.Text(c, i18n.Tf("console.confirm.prompt", label)).FontSize(typeMeta).FontWeight(600).TextColor(ink).Wrap().Grow(1).MinWidth(0)
		})
		if impact := consoleConfirmImpact(action, len(snap.Pins)); impact != "" {
			ui.Text(c, impact).FontSize(typeMeta).TextColor(ink).Wrap()
		}
		ui.Row(c).FillWidth().Wrap().Gap(space6).AlignItems(ui.Center).Children(func() {
			yes := i18n.Tf("console.confirm.run", label)
			if ui.PrimaryButton(c, yes).Key("console-confirm-yes").Label(yes).Clicked() {
				a.dispatchConsoleActionAsync(action, true)
			}
			if ui.Button(c, i18n.T("console.confirm.cancel")).Key("console-confirm-cancel").Clicked() {
				a.CancelConsoleConfirm()
			}
			ui.Spacer(c)
			ui.Text(c, i18n.Tf("console.confirm.expires", secs)).FontSize(typeMicro).FontFeatures("tnum").TextColor(ink).SingleLine()
		})
	})
}

func (a *AppController) renderConsoleBody(c *ui.Context, theme *ui.Theme, _ config.ClavisConfig, tab ConsoleTab, _ bool) {
	snap := a.ConsoleSnapshot()
	ui.Column(c).Key("console-body-" + string(tab)).FillWidth().Gap(space8).Children(func() {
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

// consoleColumns is the column count of a card grid at the current width.
func consoleColumns(c *ui.Context) int {
	w, _ := c.Size()
	return consoleGridColumns(w - 2*space14)
}

func (a *AppController) renderConsoleOverviewTab(c *ui.Context, theme *ui.Theme, snap ConsoleSnapshot) {
	ui.Grid(c).Columns(consoleColumns(c)).Gap(space10).FillWidth().Children(func() {
		a.renderConsoleHealthCard(c, theme, snap)
		a.renderConsoleAssetMetricsCard(c, theme, snap)

		renderHubMetricCard(c, theme, "console-card-quick-ops", "sparkles", i18n.T("console.section.quick_ops"), "", nil, func() {
			renderConsoleButtonRow(c, func() {
				consoleActionButton(c, snap, "console-ov-pprof", "export_pprof", i18n.T("console.action.export_pprof"), func() { a.dispatchConsoleActionAsync("export_pprof", false) })
				consoleActionButton(c, snap, "console-ov-diag", "export_diag", i18n.T("console.action.export_diag"), func() { a.dispatchConsoleActionAsync("export_diag", false) })
			})
			renderConsoleButtonRow(c, func() {
				consoleActionButton(c, snap, "console-ov-shrink", "shrink_caches", i18n.T("console.action.shrink_caches"), func() { a.dispatchConsoleActionAsync("shrink_caches", false) })
				consoleActionButton(c, snap, "console-ov-unghost", "unghost_pins", i18n.T("console.action.unghost_pins"), func() { a.dispatchConsoleActionAsync("unghost_pins", false) })
			})
		})
	})
}

// renderConsoleAssetMetricsCard exposes the lightweight asset pipeline's
// production budgets in Cmd+8 without crossing the Vault boundary.
func (a *AppController) renderConsoleAssetMetricsCard(c *ui.Context, theme *ui.Theme, snap ConsoleSnapshot) {
	m := snap.AssetMetrics
	renderHubMetricCard(c, theme, "console-card-assets", "photo.on.rectangle", i18n.T("console.section.assets_performance"), "", nil, func() {
		ui.Row(c).FillWidth().Wrap().Gap(space6).Children(func() {
			kitStatusPill(c, theme, i18n.Tf("console.assets.visible", m.VisibleNodes, m.TotalNodes), chipNeutral)
			kitStatusPill(c, theme, i18n.Tf("console.assets.frame_budget", formatConsoleMicros(float64(m.FrameBudget.Microseconds())), formatConsoleMicros(float64(m.LastFrame.Microseconds()))), func() chipTone {
				if m.LastFrame > m.FrameBudget {
					return chipWarning
				}
				return chipSuccess
			}())
		})
		ui.Text(c, i18n.Tf("console.assets.cache_hit", m.CacheHitRate*100, m.Cache.Entries, formatConsoleBytes(m.Cache.UsedBytes), formatConsoleBytes(m.Cache.MaxBytes))).FontSize(typeMicro).FontFeatures("tnum").TextColor(theme.TextMuted).SingleLine()
		ui.Text(c, i18n.Tf("console.assets.ocr_queue", m.OCRQueueDepth)).FontSize(typeMicro).FontFeatures("tnum").TextColor(theme.TextMuted).SingleLine()
	})
}

// renderConsoleHealthCard is the live runtime card: heap and goroutine
// sparklines over the last three minutes, GC and scheduler latency, and the
// daemon's own housekeeping counters.
func (a *AppController) renderConsoleHealthCard(c *ui.Context, theme *ui.Theme, snap ConsoleSnapshot) {
	rt := consoleRuntimeOf(snap)
	renderHubMetricCard(c, theme, "console-card-health", "gearshape", i18n.T("console.section.health"), i18n.T("console.refresh"), func() {
		a.RefreshConsoleAsync()
	}, func() {
		tone := chipSuccess
		lbl := i18n.T("console.status.healthy")
		if consoleIsDegraded(snap) {
			tone = chipWarning
			lbl = i18n.T("console.status.degraded")
		}
		ui.Row(c).FillWidth().Wrap().Gap(space6).AlignItems(ui.Center).Children(func() {
			kitStatusPill(c, theme, lbl, tone)
			if snap.Telemetry.Sentinel.LeakSuspected {
				kitStatusPill(c, theme, i18n.T("console.status.leak_suspected"), chipWarning)
			}
			renderConsoleFreshness(c, theme, snap)
		})
		alloc := consoleSeries(snap.History, func(s ConsoleSample) float64 { return s.AllocMB })
		kitMetricRow(c, theme, "console-metric-heap", i18n.T("console.metric.heap"), fmt.Sprintf("%.1f MB", rt.AllocMB),
			consoleSparkLabel(i18n.T("console.metric.heap"), snap.History, alloc, func(v float64) string { return fmt.Sprintf("%.1f MB", v) }), alloc, false)
		gor := consoleSeries(snap.History, func(s ConsoleSample) float64 { return float64(s.Goroutines) })
		kitMetricRow(c, theme, "console-metric-goroutines", i18n.T("console.metric.goroutines"), fmt.Sprintf("%d", rt.Goroutines),
			consoleSparkLabel(i18n.T("console.metric.goroutines"), snap.History, gor, func(v float64) string { return fmt.Sprintf("%.0f", v) }), gor,
			snap.Telemetry.Sentinel.LeakSuspected)
		detail := func(text string) {
			ui.Text(c, text).FontSize(typeMicro).FontFeatures("tnum").TextColor(theme.TextMuted).Wrap()
		}
		detail(i18n.Tf("console.health.heap_detail", fmt.Sprintf("%.1f MB", rt.HeapGoalMB), fmt.Sprintf("%.1f MB", rt.SysMB)))
		detail(i18n.Tf("console.health.sched", snap.Telemetry.Sentinel.Baseline, rt.Runnable))
		detail(i18n.Tf("console.health.latency", formatConsoleMicros(rt.GCPauseP99Us), formatConsoleMicros(rt.SchedP99Us)))
		detail(i18n.Tf("console.health.uptime", formatConsoleUptime(snap.Daemon.Uptime), snap.Daemon.CompactionRuns, snap.Daemon.SelfHealCount, snap.Daemon.MemorySelfHealCount))
	})
}

func (a *AppController) renderConsolePerfDBTab(c *ui.Context, theme *ui.Theme, snap ConsoleSnapshot) {
	a.renderConsoleDBCard(c, theme, snap)

	renderHubMetricCard(c, theme, "console-card-hist", "clock", i18n.T("console.section.histograms"), "", nil, func() {
		renderConsoleHistograms(c, theme, snap.Telemetry.Histograms)
	})

	ui.Grid(c).Columns(consoleColumns(c)).Gap(space10).FillWidth().Children(func() {
		a.renderConsoleWorkPoolCard(c, theme, snap)
		a.renderConsoleCachesCard(c, theme, snap)
	})

	renderHubMetricCard(c, theme, "console-card-slowsql", "exclamationmark.triangle", i18n.T("console.section.slow_sql"), "", nil, func() {
		if len(snap.SlowSQL) == 0 {
			ui.Text(c, i18n.T("console.status.no_data")).FontSize(typeMeta).TextColor(theme.TextMuted).SingleLine()
			return
		}
		for _, sq := range consoleSlowSQLTop(snap.SlowSQL, 5) {
			ui.Row(c).FillWidth().Gap(space8).AlignItems(ui.Center).Children(func() {
				ui.Text(c, sq.Op).FontSize(typeMicro).FontWeight(500).TextColor(theme.Text).SingleLine().Grow(1).MinWidth(0)
				ui.Text(c, i18n.Tf("console.slow.line", formatConsoleMillis(sq.WaitMs+sq.ExecMs), formatConsoleMillis(sq.WaitMs), sq.Rows)).
					FontSize(typeMicro).FontFeatures("tnum").TextColor(theme.TextMuted).SingleLine().Shrink(0)
			})
		}
	})
}

// formatConsoleMillis renders a duration given in milliseconds.
func formatConsoleMillis(ms float64) string {
	return formatConsoleMicros(ms * 1000)
}

// renderConsoleDBCard is the SQLite card: structure, the WAL and free-page
// meters, the live read/write rate and the maintenance actions. Sizes are in
// human units, and a WAL that has outgrown its checkpoints or a freelist worth
// vacuuming is flagged in words as well as colour.
func (a *AppController) renderConsoleDBCard(c *ui.Context, theme *ui.Theme, snap ConsoleSnapshot) {
	renderHubMetricCard(c, theme, "console-card-db", "square.3.layers.3d", i18n.T("console.section.database"), "", nil, func() {
		switch {
		case snap.DBStats != nil:
			st := *snap.DBStats
			ui.Row(c).FillWidth().Wrap().Gap(space6).AlignItems(ui.Center).Children(func() {
				kitStatusPill(c, theme, i18n.Tf("console.db.schema", st.SchemaVersion), chipNeutral)
				kitStatusPill(c, theme, i18n.Tf("console.db.readers", st.ReaderCount), chipNeutral)
				if st.SlowQueries > 0 {
					kitStatusPill(c, theme, i18n.Tf("console.db.slow", formatConsoleCount(st.SlowQueries)), chipWarning)
				}
			})
			ui.Text(c, i18n.Tf("console.db.size", formatConsoleBytes(st.DBSizeBytes), fmtInt(int(min(st.PageCount, math.MaxInt32))), formatConsoleBytes(st.PageSize))).
				FontSize(typeMeta).FontFeatures("tnum").TextColor(theme.Text).Wrap()
			walWarn := float64(st.WALSizeBytes) >= float64(consoleWALWarnBytes)*quotaMeterWarnAt
			kitMeterRow(c, theme, "console-db-wal", i18n.T("console.db.wal"),
				formatConsoleBytes(st.WALSizeBytes)+" / "+formatConsoleBytes(consoleWALWarnBytes),
				float64(st.WALSizeBytes), float64(consoleWALWarnBytes), walWarn)
			// The meter fills at a quarter of the file being free; its reading is the true share.
			kitMeterRow(c, theme, "console-db-free", i18n.T("console.db.free"), consoleDBFreeReading(st),
				float64(st.FreelistCount), float64(max(st.PageCount/4, 1)), consoleFreeHigh(st))
			ui.Text(c, i18n.Tf("console.db.counters", formatConsoleCount(st.TotalReads), formatConsoleCount(st.TotalWrites))).
				FontSize(typeMicro).FontFeatures("tnum").TextColor(theme.TextMuted).SingleLine()
			reads := consoleRateSeries(snap.History, func(s ConsoleSample) uint64 { return s.DBReads })
			writes := consoleRateSeries(snap.History, func(s ConsoleSample) uint64 { return s.DBWrites })
			if len(reads) > 0 && len(writes) > 0 {
				kitMetricRow(c, theme, "console-db-rate", i18n.T("console.db.rate"),
					i18n.Tf("console.db.rates", reads[len(reads)-1], writes[len(writes)-1]),
					consoleSparkLabel(i18n.T("console.db.rate"), snap.History[1:], reads, func(v float64) string { return fmt.Sprintf("%.0f/s", v) }), reads, false)
			}
			if consoleFreeHigh(st) {
				ui.Row(c).FillWidth().Gap(space6).AlignItems(ui.Center).Children(func() {
					renderSemanticIcon(c, "exclamationmark.triangle", typeMeta, kitStateWarningColor(theme)).Label(i18n.T("console.warn"))
					ui.Text(c, i18n.T("console.db.vacuum_hint")).FontSize(typeMicro).TextColor(theme.Text).Wrap().Grow(1).MinWidth(0)
				})
			}
		case snap.Loading:
			kitInlineLoading(c, theme, "console-db-loading", i18n.T("console.status.loading"))
		default:
			ui.Text(c, i18n.T("console.status.unavailable")).FontSize(typeMeta).TextColor(theme.TextMuted).SingleLine()
		}
		renderConsoleButtonRow(c, func() {
			consoleActionButton(c, snap, "console-db-check", "db_check", i18n.T("console.action.db_check"), func() { a.dispatchConsoleActionAsync("db_check", false) })
			consoleActionButton(c, snap, "console-db-optimize", "db_optimize", i18n.T("console.action.db_optimize"), func() { a.dispatchConsoleActionAsync("db_optimize", false) })
			consoleActionButton(c, snap, "console-db-checkpoint", "wal_truncate", i18n.T("console.action.db_checkpoint"), func() { a.RequestConsoleConfirm("wal_truncate") })
			consoleActionButton(c, snap, "console-db-vacuum", "vacuum", i18n.T("console.action.db_vacuum"), func() { a.RequestConsoleConfirm("vacuum") })
			consoleActionButton(c, snap, "console-db-gc", "orphan_gc", i18n.T("console.action.orphan_gc"), func() { a.RequestConsoleConfirm("orphan_gc") })
		})
	})
}

func (a *AppController) renderConsoleWorkPoolCard(c *ui.Context, theme *ui.Theme, snap ConsoleSnapshot) {
	renderHubMetricCard(c, theme, "console-card-workpool", "terminal", i18n.T("console.section.workpool"), "", nil, func() {
		wp := snap.Telemetry.WorkPool
		if wp == nil || len(wp.Lanes) == 0 {
			ui.Text(c, i18n.T("console.status.no_data")).FontSize(typeMeta).TextColor(theme.TextMuted).SingleLine()
			return
		}
		ui.Row(c).FillWidth().Wrap().Gap(space6).AlignItems(ui.Center).Children(func() {
			ui.Text(c, i18n.Tf("console.workpool.summary", wp.Workers, formatConsoleCount(wp.SingleflightDeduped))).
				FontSize(typeMicro).FontFeatures("tnum").TextColor(theme.TextMuted).SingleLine()
			if wp.Closed {
				kitStatusPill(c, theme, i18n.T("console.workpool.closed"), chipDanger)
			}
		})
		attention := false
		queued, inflight := 0, 0
		for _, lane := range wp.Lanes {
			attention = attention || consoleLaneNeedsAttention(lane)
			queued += lane.Queued
			inflight += lane.InFlight
		}
		series := consoleSeries(snap.History, func(s ConsoleSample) float64 { return float64(s.LaneQueued + s.LaneInFlight) })
		kitMetricRow(c, theme, "console-metric-queue", i18n.T("console.metric.queue"), i18n.Tf("console.workpool.load", queued, inflight),
			consoleSparkLabel(i18n.T("console.metric.queue"), snap.History, series, func(v float64) string { return fmt.Sprintf("%.0f", v) }), series, attention)
		for _, lane := range wp.Lanes {
			renderConsoleLane(c, theme, lane)
		}
	})
}

func (a *AppController) renderConsoleCachesCard(c *ui.Context, theme *ui.Theme, snap ConsoleSnapshot) {
	renderHubMetricCard(c, theme, "console-card-caches", "photo", i18n.T("console.section.caches"), i18n.T("console.action.shrink_caches"), func() {
		a.dispatchConsoleActionAsync("shrink_caches", false)
	}, func() {
		names := make([]string, 0, len(snap.Caches))
		for k := range snap.Caches {
			names = append(names, k)
		}
		sort.Strings(names)
		if len(names) == 0 {
			ui.Text(c, i18n.T("console.status.no_data")).FontSize(typeMeta).TextColor(theme.TextMuted).SingleLine()
			return
		}
		for _, name := range names {
			st := snap.Caches[name]
			ratio := quotaMeterRatio(float64(st.UsedBytes), float64(st.MaxBytes))
			kitMeterRow(c, theme, "console-cache-"+name, name,
				formatConsoleBytes(st.UsedBytes)+" / "+formatConsoleBytes(st.MaxBytes),
				float64(st.UsedBytes), float64(st.MaxBytes), ratio >= quotaMeterWarnAt)
		}
	})
}

func (a *AppController) renderConsoleTasksTab(c *ui.Context, theme *ui.Theme, snap ConsoleSnapshot) {
	ui.Grid(c).Columns(consoleColumns(c)).Gap(space10).FillWidth().Children(func() {
		renderHubMetricCard(c, theme, "console-card-recorder", "film", i18n.T("console.section.recorder"), "", nil, func() {
			if snap.Recorder.Recording {
				kitStatusPill(c, theme, i18n.T("console.status.recording")+": "+string(snap.Recorder.Mode), chipDanger)
				renderConsoleButtonRow(c, func() {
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
				renderConsoleButtonRow(c, func() {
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

	ui.Grid(c).Columns(consoleColumns(c)).Gap(space10).FillWidth().Children(func() {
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
			renderConsoleButtonRow(c, func() {
				consoleActionButton(c, snap, "console-pins-unghost", "unghost_pins", i18n.T("console.action.unghost_pins"), func() { a.dispatchConsoleActionAsync("unghost_pins", false) })
				consoleActionButton(c, snap, "console-pins-clear", "clear_pins", i18n.T("console.action.clear_pins"), func() { a.RequestConsoleConfirm("clear_pins") })
			})
		})

		renderHubMetricCard(c, theme, "console-card-stack", "doc.on.doc", i18n.T("console.section.paste_stack"), "", nil, func() {
			orderLbl := "FIFO"
			if !snap.PasteStack.FIFO {
				orderLbl = "LIFO"
			}
			ui.Text(c, fmt.Sprintf("%s · %d items · rec=%v", orderLbl, len(snap.PasteStack.Items), snap.PasteStack.Recording)).
				FontSize(typeMeta).FontFeatures("tnum").TextColor(theme.Text).SingleLine()
			renderConsoleButtonRow(c, func() {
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

// consoleAgentOrder lists sessions for the Console: the ones that need the
// user first, then running, idle and done, each group in discovery order.
func consoleAgentOrder(sessions []agentsession.Session) []agentsession.Session {
	out := append([]agentsession.Session(nil), sessions...)
	sort.SliceStable(out, func(i, j int) bool {
		return agentLaneRank(classifyAgentSessionLane(out[i])) < agentLaneRank(classifyAgentSessionLane(out[j]))
	})
	return out
}

// openAgentTabFromConsole shows the Agent tab: it switches the open Capsule to
// it, or opens the Capsule on it when the Console is a window of its own.
func (a *AppController) openAgentTabFromConsole() {
	a.CloseHubSurface()
	if a.State().Phase != engine.PhaseOmnibox {
		a.Dispatch(engine.Event{Type: engine.EventOpenOmnibox, Tab: config.TabAgent})
		return
	}
	a.Dispatch(engine.Event{Type: engine.EventSwitchTab, Tab: config.TabAgent})
}

// renderConsoleAgentsTab is a status page, not a control surface: the gated
// actions (send, rename, launch) stay in the Agent tab behind their own
// confirmations. It answers "does anything need me?" first.
func (a *AppController) renderConsoleAgentsTab(c *ui.Context, theme *ui.Theme) {
	sessions, diagnostics := a.cachedAgentData()
	workspaces := a.cachedAgentWorkspaces()
	counts := countAgentLanes(sessions)
	renderHubMetricCard(c, theme, "console-card-agents", "terminal", i18n.T("console.tab.agents"), i18n.T("console.refresh"), func() {
		a.AgentRefresh()
	}, func() {
		if len(sessions) == 0 && len(workspaces) == 0 {
			ui.Text(c, i18n.T("console.status.no_data")).FontSize(typeMeta).TextColor(theme.TextMuted).SingleLine()
		} else {
			ui.Text(c, i18n.Tf("console.agents.summary", counts.Total, counts.Running, counts.Approval, counts.Done)).
				FontSize(typeMeta).FontWeight(600).FontFeatures("tnum").TextColor(theme.Text).Wrap()
			if counts.Approval > 0 {
				review := i18n.Tf("console.agents.review", counts.Approval)
				renderConsoleButtonRow(c, func() {
					if ui.PrimaryButton(c, review).Key("console-agents-review").Label(review).Clicked() {
						capsuleUI.setLaneFilter(a, string(agentLaneApproval))
						a.mu.Lock()
						a.uiState.agentSelected = 0
						a.mu.Unlock()
						a.openAgentTabFromConsole()
					}
				})
			}
			sums := make([]herdrWorkspaceSummary, 0, len(workspaces))
			for _, ws := range workspaces {
				sums = append(sums, summarizeHerdrWorkspace(ws, sessions))
			}
			sort.SliceStable(sums, func(i, j int) bool { return agentLaneRank(sums[i].Lane) < agentLaneRank(sums[j].Lane) })
			for _, sum := range sums {
				ui.Row(c).Key("console-ws-" + sum.Workspace.WorkspaceID).FillWidth().Gap(space8).AlignItems(ui.Center).Children(func() {
					ui.Text(c, nonEmptyOr(agentsession.SanitizeDiagnosticText(sum.Workspace.Label), sum.Workspace.WorkspaceID)).
						FontSize(typeMicro).FontWeight(600).TextColor(theme.Text).SingleLine().Width(consoleMetricNameWidth).Shrink(0)
					ui.Text(c, workspaceSummaryText(sum)).FontSize(typeMicro).FontFeatures("tnum").TextColor(secondaryInk(theme)).SingleLine().Grow(1).MinWidth(0)
				})
			}
			const consoleAgentRows = 8
			ordered := consoleAgentOrder(sessions)
			for _, s := range ordered[:min(consoleAgentRows, len(ordered))] {
				ui.Row(c).Key("console-agent-" + s.Provider + ":" + s.ID).FillWidth().Gap(space8).AlignItems(ui.Center).Children(func() {
					ui.Text(c, agentLaneStatusText(classifyAgentSessionLane(s))).FontSize(typeMicro).FontWeight(600).TextColor(secondaryInk(theme)).SingleLine().Width(consoleMetricNameWidth + consoleSparkWidth/2).Shrink(0)
					ui.Text(c, agentsession.SanitizeDiagnosticText(nonEmptyOr(s.Title, s.ID))).FontSize(typeMicro).TextColor(theme.Text).SingleLine().Grow(1).MinWidth(0)
					ui.Text(c, joinNonEmptyStrings([]string{agentProviderLabel(s.Provider), agentWhere(s)}, " · ")).FontSize(typeMicro).TextColor(theme.TextMuted).SingleLine().Shrink(0)
				})
			}
			if extra := len(ordered) - consoleAgentRows; extra > 0 {
				ui.Text(c, i18n.Tf("console.agents.more", extra)).FontSize(typeMicro).TextColor(theme.TextMuted).SingleLine()
			}
		}
		if len(diagnostics) > 0 {
			kitWarningBanner(c, theme, agentsession.SanitizeDiagnosticText(diagnostics[0].Message))
		}
		renderConsoleButtonRow(c, func() {
			if ui.Button(c, i18n.T("console.agents.open")).Key("console-agents-open").Clicked() {
				a.openAgentTabFromConsole()
			}
		})
	})
}

func (a *AppController) renderConsoleLogsOpsTab(c *ui.Context, theme *ui.Theme, snap ConsoleSnapshot) {
	renderHubMetricCard(c, theme, "console-card-diag", "lock.rotation", i18n.T("console.section.diagnostics"), "", nil, func() {
		renderConsoleButtonRow(c, func() {
			consoleActionButton(c, snap, "console-diag-pprof", "export_pprof", i18n.T("console.action.export_pprof"), func() { a.dispatchConsoleActionAsync("export_pprof", false) })
			consoleActionButton(c, snap, "console-diag-bundle", "export_diag", i18n.T("console.action.export_diag"), func() { a.dispatchConsoleActionAsync("export_diag", false) })
			consoleActionButton(c, snap, "console-diag-backup", "backup", i18n.T("console.action.backup"), func() { a.dispatchConsoleActionAsync("backup", false) })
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
