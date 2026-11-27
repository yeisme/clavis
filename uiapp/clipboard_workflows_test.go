package uiapp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yeisme/clavis/internal/secrets"
	"github.com/yeisme/clavis/internal/storage"
	"github.com/yeisme/clavis/pkg/core/clipboard"
	"github.com/yeisme/clavis/pkg/core/config"
	"github.com/yeisme/clavis/pkg/core/engine"
	runtimecoord "github.com/yeisme/clavis/pkg/core/runtime"
)

func newPhase3TestController(t *testing.T, store clipboard.Store, opts ...func(*Options)) (*AppController, *mockBridge) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	cfgStore := config.NewConfigStore(t.TempDir())
	if _, err := cfgStore.LoadOrInitialize(); err != nil {
		t.Fatal(err)
	}
	br := newMockBridge()
	wp := runtimecoord.NewWorkPool(runtimecoord.WorkPoolOptions{})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = wp.Close(ctx)
		cancel()
	})
	o := Options{
		ConfigStore:    cfgStore,
		ClipboardStore: store,
		SecretStore:    secrets.NewMemoryAPIKeyStore(),
		Bridge:         br,
		WorkPool:       wp,
	}
	for _, fn := range opts {
		fn(&o)
	}
	ctrl := NewAppController(o)
	t.Cleanup(ctrl.Close)
	return ctrl, br
}

func TestAppIconBitmapAsyncNonBlockingAndRepaints(t *testing.T) {
	var repaints atomic.Int32
	gate := make(chan struct{})
	prov := &countingAppProvider{
		apps: []engine.InstalledAppEntry{{Name: "Demo", BundleID: "com.demo", Path: "/Applications/Demo.app"}},
		iconHook: func() {
			<-gate
		},
	}
	ctrl, _ := newPhase3TestController(t, clipboard.NewMemoryStore(clipboard.NewPrivacyFilter()), func(o *Options) {
		o.AppProvider = prov
		o.OnRepaint = func() { repaints.Add(1) }
	})

	start := time.Now()
	bmp := ctrl.AppIconBitmapAsync("/Applications/Demo.app")
	if elapsed := time.Since(start); elapsed > 50*time.Millisecond {
		t.Fatalf("AppIconBitmapAsync blocked UI thread for %s", elapsed)
	}
	if bmp != nil {
		t.Fatal("expected nil on cold cache miss")
	}
	close(gate)

	deadline := time.Now().Add(2 * time.Second)
	for ctrl.AppIconBitmapAsync("/Applications/Demo.app") == nil && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if ctrl.AppIconBitmapAsync("/Applications/Demo.app") == nil {
		t.Fatal("expected cached bitmap after async decode")
	}
	if got := prov.iconCalls.Load(); got != 1 {
		t.Fatalf("expected singleflight IconPNG call = 1, got %d", got)
	}
}

type countingAppProvider struct {
	apps      []engine.InstalledAppEntry
	iconCalls atomic.Int32
	iconHook  func()
}

func (p *countingAppProvider) ListApps(context.Context) ([]engine.InstalledAppEntry, error) {
	return p.apps, nil
}

func (p *countingAppProvider) IconPNG(string, int) ([]byte, error) {
	p.iconCalls.Add(1)
	if p.iconHook != nil {
		p.iconHook()
	}
	return makeSolidPNG(16, 16), nil
}

func TestClipboardPaginationAndTransformFullBodyResolution(t *testing.T) {
	ctx := context.Background()
	store, err := storage.NewSQLiteClipboardStoreWithOptions(ctx, ":memory:", clipboard.NewPrivacyFilter(), storage.SQLiteClipboardStoreOptions{
		MediaDir: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	// Seed 75 rows so page 1 returns 50 and page 2 returns remaining 25 via keyset cursor.
	baseTime := time.Now().Add(-2 * time.Hour)
	for i := 0; i < 75; i++ {
		if _, _, err := store.Record(ctx, clipboard.CaptureCandidate{
			Content:       fmt.Sprintf("history entry %03d", i),
			SourceAppName: "Notes",
			Timestamp:     baseTime.Add(time.Duration(i) * time.Second),
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Add a large > 1 KiB JSON entry that gets truncated in 512B summary preview.
	payloadMap := map[string]string{}
	for i := 0; i < 30; i++ {
		payloadMap[fmt.Sprintf("field_%02d", i)] = strings.Repeat("v", 24)
	}
	rawJSON, _ := json.Marshal(payloadMap)
	if _, _, err := store.Record(ctx, clipboard.CaptureCandidate{
		Content:       string(rawJSON),
		SourceAppName: "Terminal",
		Timestamp:     baseTime.Add(10 * time.Minute),
	}); err != nil {
		t.Fatal(err)
	}

	var pasted atomic.Value
	ctrl, _ := newPhase3TestController(t, store, func(o *Options) {
		o.ClipboardWriterWithError = func(text string) error {
			pasted.Store(text)
			return nil
		}
	})
	ctrl.OpenOmnibox(config.TabClipboard, "")
	deadline := time.Now().Add(2 * time.Second)
	for len(ctrl.State().ClipboardEntries) < 50 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !ctrl.HasMoreClipboardPages() {
		t.Fatal("expected HasMoreClipboardPages() == true after loading page 1")
	}

	// Ensure truncated JSON entry still resolves full body on paste/transform.
	entries := ctrl.State().ClipboardEntries
	if len(entries) == 0 || !entries[0].ContentTruncated {
		t.Fatalf("expected newest large JSON entry ContentTruncated=true, got %+v", entries[0])
	}
	ctrl.Dispatch(engine.Event{
		Type:     engine.EventExecuteItemAction,
		ActionID: "transform_json_pretty",
	})
	deadline = time.Now().Add(2 * time.Second)
	for pasted.Load() == nil && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	gotPasted, _ := pasted.Load().(string)
	if !strings.Contains(gotPasted, "\n  \"field_29\":") {
		t.Fatalf("expected full untruncated pretty JSON pasted, got len=%d", len(gotPasted))
	}

	ctrl.OpenOmnibox(config.TabClipboard, "")
	ctrl.LoadNextClipboardPage()
	deadline = time.Now().Add(2 * time.Second)
	for len(ctrl.State().ClipboardEntries) < 76 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := len(ctrl.State().ClipboardEntries); got != 76 {
		t.Fatalf("after LoadNextClipboardPage entries=%d, want 76", got)
	}
}

func TestClipboardBatchSelectDiffMergeDeleteAndPasteStack(t *testing.T) {
	ctx := context.Background()
	store := clipboard.NewMemoryStore(clipboard.NewPrivacyFilter())
	t0 := time.Now().Add(-time.Minute)
	it1, _, _ := store.Record(ctx, clipboard.CaptureCandidate{Content: "alpha line", Timestamp: t0})
	it2, _, _ := store.Record(ctx, clipboard.CaptureCandidate{Content: "alpha line modified", Timestamp: t0.Add(time.Second)})
	it3, _, _ := store.Record(ctx, clipboard.CaptureCandidate{Content: "third item", Timestamp: t0.Add(2 * time.Second)})

	var writes []string
	ctrl, br := newPhase3TestController(t, store, func(o *Options) {
		o.ClipboardWriterWithError = func(text string) error {
			writes = append(writes, text)
			return nil
		}
	})
	ctrl.SetClipboardDeleteUndoWindowForTest(30 * time.Millisecond)
	ctrl.OpenOmnibox(config.TabClipboard, "")
	deadline := time.Now().Add(2 * time.Second)
	for len(ctrl.State().ClipboardEntries) < 3 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}

	// 1. Multi-select 2 items -> Diff -> Merge Paste.
	ctrl.ToggleClipboardBatchSelect(it1.ID)
	ctrl.ToggleClipboardBatchSelect(it2.ID)
	if !ctrl.BatchDiffSelected() {
		t.Fatal("BatchDiffSelected returned false")
	}
	if ds := ctrl.batchDiffState(); !ds.active || ds.tooLarge || ds.result.Inserted == 0 {
		t.Fatalf("unexpected diff state: %+v", ds)
	}
	ctrl.CloseBatchDiff()
	_ = ctrl.BatchMergePasteSelected()
	if len(writes) == 0 || writes[len(writes)-1] != "alpha line\n\nalpha line modified" {
		t.Fatalf("unexpected merged paste write: %v", writes)
	}

	// 2. Batch Soft-Delete & Undo, then committed delete.
	ctrl.ToggleClipboardBatchSelect(it1.ID)
	ctrl.ToggleClipboardBatchSelect(it3.ID)
	if n := ctrl.BatchDeleteSelected(); n != 2 {
		t.Fatalf("BatchDeleteSelected=%d, want 2", n)
	}
	if !ctrl.HasPendingClipboardDelete() || !ctrl.UndoSoftDeleteClipboardItem() {
		t.Fatal("expected pending batch delete undo to succeed")
	}

	ctrl.ToggleClipboardBatchSelect(it3.ID)
	ctrl.BatchDeleteSelected()
	time.Sleep(80 * time.Millisecond)
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		rec, _ := store.Recent(ctx, 10)
		if len(rec) == 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if rec, _ := store.Recent(ctx, 10); len(rec) != 2 {
		t.Fatalf("expected 2 items remaining after batch delete commit, got %d", len(rec))
	}

	// 3. Paste Stack recording respects PrivacyFilter + FIFO pop uses ignoreSelfClipboardWrite.
	ctrl.TogglePasteStackRecording()
	if ctrl.OnExternalClipboardCaptured(clipboard.CaptureCandidate{Content: "sk-secret", SourceBundleID: "com.1password.mac"}) {
		t.Fatal("Paste Stack captured excluded password-manager item")
	}
	if !ctrl.OnExternalClipboardCaptured(clipboard.CaptureCandidate{Content: "first-stack", SourceAppName: "Notes"}) {
		t.Fatal("expected first-stack captured")
	}
	if !ctrl.OnExternalClipboardCaptured(clipboard.CaptureCandidate{Content: "second-stack", SourceAppName: "Notes"}) {
		t.Fatal("expected second-stack captured")
	}
	ctrl.SetPasteStackFIFO(true)
	if !ctrl.PopAndPasteFromStack() {
		t.Fatal("expected first PopAndPasteFromStack to succeed")
	}
	deadline = time.Now().Add(2 * time.Second)
	for br.getPasteClipboardCalls() < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if writes[len(writes)-1] != "first-stack" {
		t.Fatalf("expected FIFO pop 'first-stack', got %q", writes[len(writes)-1])
	}
	if snap := ctrl.PasteStackSnapshot(); len(snap.Items) != 1 || snap.Items[0].Content != "second-stack" {
		t.Fatalf("unexpected stack remaining after pop: %+v", snap)
	}
}
