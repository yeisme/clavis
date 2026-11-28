package uiapp

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/yeisme/clavis/internal/storage"
	"github.com/yeisme/clavis/internal/telemetry"
	"github.com/yeisme/clavis/pkg/core/automation"
	"github.com/yeisme/clavis/pkg/core/clipboard"
	"github.com/yeisme/clavis/pkg/core/config"
	"github.com/yeisme/clavis/pkg/core/engine"
	"github.com/yeisme/clavis/pkg/core/i18n"
	runtimecoord "github.com/yeisme/clavis/pkg/core/runtime"
)

func newConsoleTestController(t *testing.T) (*AppController, *storage.DBPool, *automation.AuditLog, string) {
	t.Helper()
	// The controller discovers agent sessions in the background as soon as it is
	// built. Without these two lines that discovery runs the real `herdr` CLI and
	// reads ~/.codex of whoever runs the tests: slow, machine-dependent, and able
	// to overwrite a fixture a test installed a moment earlier.
	t.Setenv("HOME", t.TempDir())
	base := t.TempDir()
	cfgDir := filepath.Join(base, "cfg")
	dataDir := filepath.Join(base, "data")
	logDir := filepath.Join(base, "logs")
	mediaDir := filepath.Join(dataDir, "clipboard-media")
	dbPath := filepath.Join(dataDir, "clipboard.db")

	store := config.NewConfigStore(cfgDir)
	if _, err := store.LoadOrInitialize(); err != nil {
		t.Fatal(err)
	}
	clipStore, err := storage.NewSQLiteClipboardStoreWithOptions(context.Background(), dbPath, clipboard.NewPrivacyFilter(), storage.SQLiteClipboardStoreOptions{MediaDir: mediaDir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = clipStore.Close() })

	collector := telemetry.NewCollector(telemetry.CollectorOptions{SlowSQLThreshold: time.Nanosecond})
	wp := runtimecoord.NewWorkPool(runtimecoord.WorkPoolOptions{})
	t.Cleanup(func() { _ = wp.Close(context.Background()) })

	pool := clipStore.Pool()
	assets := storage.NewCaptureAssetStore(pool)
	audit := &automation.AuditLog{}

	ctrl := NewAppController(Options{
		ConfigStore:    store,
		DataDir:        dataDir,
		LogDir:         logDir,
		MediaDir:       mediaDir,
		ClipboardStore: clipStore,
		DBPool:         pool,
		WorkPool:       wp,
		Telemetry:      collector,
		CaptureAssets:  assets,
		AuditLog:       audit,
		HerdrExecutor:  disabledHerdrExecutor{},
		DaemonHealthProvider: func() ConsoleDaemonHealth {
			return ConsoleDaemonHealth{
				HealthStatus:   "healthy",
				Healthy:        true,
				CompactionRuns: 3,
				SelfHealCount:  1,
			}
		},
	})
	t.Cleanup(ctrl.Close)
	return ctrl, pool, audit, mediaDir
}

func TestConsoleDualModeTabsAndRendering(t *testing.T) {
	prevLang := i18n.Current()
	defer i18n.SetLanguage(prevLang)
	i18n.SetLanguage(i18n.English)

	ctrl, _, _, _ := newConsoleTestController(t)
	if _, err := ctrl.PinImagePNG(makeSolidPNG(40, 24)); err != nil {
		t.Fatal(err)
	}
	ctrl.StartPomodoro(25, 5)
	ctrl.TogglePasteStackRecording()

	ctrl.RefreshConsoleAsync()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if ctrl.ConsoleSnapshot().Loaded {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !ctrl.ConsoleSnapshot().Loaded {
		t.Fatal("ConsoleSnapshot failed to load asynchronously")
	}

	// 1. Capsule mode (⌘8 Manage surface) preserves Management Hub buttons + Console sub-tabs.
	ctrl.Dispatch(engine.Event{Type: engine.EventOpenOmnibox, Tab: config.TabActions})
	ctrl.SetHubSurface(HubSurfaceManage)
	capTester := ui.NewTester(ctrl.CapsuleView, 960, 760)
	for _, tab := range consoleTabsOrder {
		ctrl.SetConsoleTab(tab)
		capTester.Frame()
	}
	ctrl.SetConsoleTab(ConsoleTabOverview)
	capTester.Frame()
	if !capTester.HasText("Sync Details") || !capTester.HasText("Security") || !capTester.HasText(i18n.T("console.pop_out")) {
		t.Fatalf("expected Management card buttons and Pop Out in Capsule Overview; texts=%v", capTester.Texts())
	}

	// Verify inline Console tabs and Pop Out stay clickable inside default Capsule size.
	defW, defH := PreferredCapsuleSize(engine.PhaseOmnibox, ctrl.Config().Main.Appearance)
	defTester := ui.NewTester(ctrl.CapsuleView, defW, defH)
	defTester.Frame()
	if !defTester.HasText(i18n.T("console.pop_out")) {
		t.Fatalf("expected Pop Out button within default Capsule %dx%d", defW, defH)
	}
	if err := defTester.Click(i18n.T("console.tab.perf_db")); err != nil {
		t.Fatalf("expected Perf & DB inline tab clickable within default Capsule %dx%d: %v", defW, defH, err)
	}
	defTester.Frame()
	if ctrl.ConsoleTab() != ConsoleTabPerfDB {
		t.Fatalf("expected ConsoleTabPerfDB after click, got %s", ctrl.ConsoleTab())
	}
	ctrl.SetConsoleTab(ConsoleTabOverview)

	// 2. Standalone Pop-Out ConsoleView renders all 5 tabs cleanly.
	poppedOut := false
	ctrl.mu.Lock()
	ctrl.OnOpenConsoleWindow = func() { poppedOut = true }
	ctrl.mu.Unlock()
	ctrl.OpenConsoleWindow()
	if !poppedOut {
		t.Fatal("expected OpenConsoleWindow to invoke OnOpenConsoleWindow")
	}

	winTester := ui.NewTester(ctrl.ConsoleView, 960, 660)
	for _, tab := range consoleTabsOrder {
		ctrl.SetConsoleTab(tab)
		winTester.Frame()
	}
	if !winTester.HasText(i18n.T("console.title")) {
		t.Fatalf("expected Console title in Pop-Out view; texts=%v", winTester.Texts())
	}
}

func TestConsoleDestructiveOpsRequireConfirmationAndAudit(t *testing.T) {
	prevLang := i18n.Current()
	defer i18n.SetLanguage(prevLang)
	i18n.SetLanguage(i18n.English)

	ctrl, _, audit, _ := newConsoleTestController(t)
	if _, err := ctrl.PinImagePNG(makeSolidPNG(32, 32)); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	for _, action := range []string{"wal_truncate", "vacuum", "orphan_gc", "clear_pins"} {
		if _, err := ctrl.ExecuteConsoleAction(ctx, action, false); err == nil {
			t.Fatalf("expected %s with confirmed=false to require confirmation", action)
		}
		if got := ctrl.ConsoleSnapshot().PendingConfirm; got != action {
			t.Fatalf("PendingConfirm = %q, want %q", got, action)
		}
		if _, err := ctrl.ExecuteConsoleAction(ctx, action, true); err != nil {
			t.Fatalf("ExecuteConsoleAction(%s, true) failed: %v", action, err)
		}
	}
	if len(ctrl.ListPins()) != 0 {
		t.Fatalf("expected clear_pins to close all pins, got %d", len(ctrl.ListPins()))
	}

	events := audit.Snapshot()
	if len(events) < 8 {
		t.Fatalf("expected audit events for denied+executed ops, got %d", len(events))
	}
	for _, ev := range events {
		if ev.Actor != "console" {
			t.Fatalf("unexpected audit actor %q", ev.Actor)
		}
		if strings.Contains(ev.Summary, "sk-") {
			t.Fatalf("audit summary leaked secret pattern: %q", ev.Summary)
		}
	}
}

func TestConsoleNonDestructiveActions(t *testing.T) {
	prevLang := i18n.Current()
	defer i18n.SetLanguage(prevLang)
	i18n.SetLanguage(i18n.English)

	ctrl, _, _, _ := newConsoleTestController(t)
	ctx := context.Background()
	for _, action := range []string{"db_check", "db_optimize", "shrink_caches", "unghost_pins", "export_pprof"} {
		sum, err := ctrl.ExecuteConsoleAction(ctx, action, false)
		if err != nil {
			t.Fatalf("ExecuteConsoleAction(%s) failed: %v", action, err)
		}
		if strings.TrimSpace(sum) == "" {
			t.Fatalf("expected non-empty summary for %s", action)
		}
	}
}
