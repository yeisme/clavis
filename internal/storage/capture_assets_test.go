package storage

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"
	"github.com/yeisme/clavis/pkg/core/clipboard"
)

func TestCaptureAssetStoreCRUDAndStats(t *testing.T) {
	ctx := context.Background()
	clipStore, err := NewSQLiteClipboardStore(ctx, filepath.Join(t.TempDir(), "app.db"), clipboard.NewPrivacyFilter())
	if err != nil {
		t.Fatalf("NewSQLiteClipboardStore: %v", err)
	}
	defer clipStore.Close()

	assets := NewCaptureAssetStore(clipStore.Pool())
	t0 := time.Now().UTC().Add(-time.Minute)
	if _, err := assets.Record(ctx, CaptureAsset{
		ID:        "shot-1",
		Kind:      "screenshot",
		FilePath:  "/tmp/shot-1.png",
		Mime:      "image/png",
		Width:     1200,
		Height:    800,
		ByteSize:  4096,
		CreatedAt: t0,
	}); err != nil {
		t.Fatalf("Record shot-1: %v", err)
	}
	if _, err := assets.Record(ctx, CaptureAsset{
		ID:         "rec-1",
		Kind:       "recording",
		FilePath:   "/tmp/rec-1.mov",
		Mime:       "video/quicktime",
		DurationMs: 5200,
		ByteSize:   102400,
		Pinned:     true,
		CreatedAt:  t0.Add(time.Second),
	}); err != nil {
		t.Fatalf("Record rec-1: %v", err)
	}

	got, ok, err := assets.Get(ctx, "rec-1")
	if err != nil || !ok || !got.Pinned || got.DurationMs != 5200 {
		t.Fatalf("Get rec-1 = (%+v, %v, %v)", got, ok, err)
	}

	list, err := assets.List(ctx, "recording", 10)
	if err != nil || len(list) != 1 || list[0].ID != "rec-1" {
		t.Fatalf("List recording = (%+v, %v)", list, err)
	}

	stats, err := assets.Stats(ctx)
	if err != nil || stats.TotalCount != 2 || stats.ScreenshotCnt != 1 || stats.RecordingCnt != 1 || stats.PinnedCount != 1 || stats.TotalByteSize != 106496 {
		t.Fatalf("Stats = (%+v, %v)", stats, err)
	}

	if err := assets.SetPinned(ctx, "shot-1", true); err != nil {
		t.Fatalf("SetPinned: %v", err)
	}
	if err := assets.Delete(ctx, "rec-1"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	stats, err = assets.Stats(ctx)
	if err != nil || stats.TotalCount != 1 || stats.PinnedCount != 1 {
		t.Fatalf("Stats after delete = (%+v, %v)", stats, err)
	}
}

func TestAssetLibraryPocketBoardAndFTSSearch(t *testing.T) {
	ctx := context.Background()
	clipStore, err := NewSQLiteClipboardStore(ctx, filepath.Join(t.TempDir(), "app.db"), clipboard.NewPrivacyFilter())
	if err != nil {
		t.Fatalf("NewSQLiteClipboardStore: %v", err)
	}
	defer clipStore.Close()
	assets := NewCaptureAssetStore(clipStore.Pool())
	asset, err := assets.Record(ctx, CaptureAsset{ID: "ocr-1", Kind: "screenshot", FilePath: "notes/ocr.png", Mime: "image/png", OCRText: "Clavis asset board", OCRStatus: "ready", OCREngine: "test", Tags: []string{"Review"}})
	if err != nil {
		t.Fatalf("Record: %v", err)
	}
	lib := NewAssetLibraryStore(clipStore.Pool())
	pocket, err := lib.CreatePocket(ctx, AssetPocket{Name: "Research"})
	if err != nil {
		t.Fatalf("CreatePocket: %v", err)
	}
	if err := lib.AddToPocket(ctx, pocket.ID, asset.ID); err != nil {
		t.Fatalf("AddToPocket: %v", err)
	}
	if _, err := lib.UpsertCanvasNode(ctx, CanvasNode{AssetID: asset.ID, X: 32, Y: 48}); err != nil {
		t.Fatalf("UpsertCanvasNode: %v", err)
	}
	if got, err := lib.Search(ctx, `board pocket:research`, 10); err != nil || len(got) != 1 || got[0].ID != asset.ID {
		t.Fatalf("Search = (%+v, %v)", got, err)
	}
	if got, err := lib.Search(ctx, `#review`, 10); err != nil || len(got) != 1 {
		t.Fatalf("tag Search = (%+v, %v)", got, err)
	}
	annotations, err := NewAnnotationStoreWithContext(ctx, clipStore.Pool().Writer())
	if err != nil {
		t.Fatalf("NewAnnotationStore: %v", err)
	}
	if _, err := annotations.Upsert(ctx, EntityAnnotation{EntityKind: AnnotationKindAsset, EntityKey: asset.ID, Tags: []string{"UX"}, Favorite: true}); err != nil {
		t.Fatalf("Upsert asset annotation: %v", err)
	}
	if got, err := NewAssetLibraryStore(clipStore.Pool(), annotations).Search(ctx, `#ux is:fav`, 10); err != nil || len(got) != 1 {
		t.Fatalf("annotation Search = (%+v, %v)", got, err)
	}
	nodes, err := lib.ListCanvasNodes(ctx, "")
	if err != nil || len(nodes) != 1 || nodes[0].X != 32 || nodes[0].Y != 48 {
		t.Fatalf("ListCanvasNodes = (%+v, %v)", nodes, err)
	}
}

func TestAssetOCRPathRejectsVault(t *testing.T) {
	if ocrPathAllowed("/tmp/vault/vault_secrets.enc") {
		t.Fatal("vault path must be rejected")
	}
	if !ocrPathAllowed("/tmp/captures/screenshot.png") {
		t.Fatal("capture path should be eligible")
	}
}

func TestMigrateV5ToV6FailpointRollback(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "v5.db"), sqlite.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	stmts := appV0ToV1Statements()
	v2, err := appV1ToV2Statements(ctx, db, true)
	if err != nil {
		t.Fatal(err)
	}
	stmts = append(stmts, v2...)
	stmts = append(stmts, appV2ToV3Statements()...)
	v4, err := appV3ToV4Statements(ctx, db, true)
	if err != nil {
		t.Fatal(err)
	}
	stmts = append(stmts, v4...)
	v5, err := appV4ToV5Statements(ctx, db, true, false)
	if err != nil {
		t.Fatal(err)
	}
	stmts = append(stmts, v5...)
	if _, err := db.Transaction(ctx, stmts); err != nil {
		t.Fatal(err)
	}
	for _, step := range []string{"app.v5_to_v6.before_ddl", "app.v5_to_v6.after_version"} {
		_, err := Migrate(ctx, db, DBKindApp, MigrationOptions{Failpoint: func(got string) error {
			if got == step {
				return errors.New("v6 test failpoint")
			}
			return nil
		}})
		if !errors.Is(err, ErrMigrationFailed) {
			t.Fatalf("step %s error=%v", step, err)
		}
		if got, _ := CurrentSchemaVersion(ctx, db); got != 5 {
			t.Fatalf("step %s schema=%d, want 5", step, got)
		}
	}
}
