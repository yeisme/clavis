package storage

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/yeisme/clavis/internal/vision"
	runtimecoord "github.com/yeisme/clavis/pkg/core/runtime"
)

// AssetOCRIndexer schedules offline Vision OCR below interactive work. It stores
// OCR text and status metadata only, never source image bytes.
type AssetOCRIndexer struct {
	assets *CaptureAssetStore
	pool   *runtimecoord.WorkPool
}

var assetOCRQueueDepth atomic.Int64

// AssetOCRQueueDepth reports queued or running offline asset OCR jobs across
// indexers. It is a process metric only and contains no asset content.
func AssetOCRQueueDepth() int {
	depth := assetOCRQueueDepth.Load()
	if depth < 0 {
		return 0
	}
	return int(depth)
}

func NewAssetOCRIndexer(assets *CaptureAssetStore, pool *runtimecoord.WorkPool) *AssetOCRIndexer {
	return &AssetOCRIndexer{assets: assets, pool: pool}
}

// RecordAndEnqueue is the capture entry-point for image assets. The database
// write completes synchronously, while OCR stays on the background lane.
func (i *AssetOCRIndexer) RecordAndEnqueue(ctx context.Context, asset CaptureAsset) (CaptureAsset, <-chan error, error) {
	if i == nil || i.assets == nil {
		return CaptureAsset{}, nil, fmt.Errorf("asset OCR indexer is not configured")
	}
	recorded, err := i.assets.Record(ctx, asset)
	if err != nil {
		return CaptureAsset{}, nil, err
	}
	if !strings.HasPrefix(strings.ToLower(recorded.Mime), "image/") && recorded.Kind != "screenshot" {
		return recorded, nil, nil
	}
	done, err := i.Enqueue(ctx, recorded.ID, recorded.FilePath)
	if err != nil {
		return recorded, nil, err
	}
	return recorded, done, nil
}

// Enqueue schedules one OCR attempt. SubmitLatest coalesces repeated requests
// for the same asset while a previous request is queued or running.
func (i *AssetOCRIndexer) Enqueue(ctx context.Context, assetID, filePath string) (<-chan error, error) {
	if i == nil || i.assets == nil || i.pool == nil {
		return nil, fmt.Errorf("asset OCR indexer is not configured")
	}
	assetID = strings.TrimSpace(assetID)
	filePath = strings.TrimSpace(filePath)
	if assetID == "" || filePath == "" {
		return nil, fmt.Errorf("asset ID and file path are required")
	}
	if !ocrPathAllowed(filePath) {
		return nil, fmt.Errorf("asset OCR path is not eligible")
	}
	if err := i.assets.UpdateOCR(ctx, assetID, "", "pending", "", time.Now().UTC()); err != nil {
		return nil, err
	}
	assetOCRQueueDepth.Add(1)
	internalDone := i.pool.SubmitLatest(ctx, runtimecoord.LaneBackground, "asset-ocr:"+assetID, func(runCtx context.Context) error {
		return i.run(runCtx, assetID, filePath)
	})
	done := make(chan error, 1)
	go func() {
		err := <-internalDone
		assetOCRQueueDepth.Add(-1)
		done <- err
	}()
	return done, nil
}

func (i *AssetOCRIndexer) run(ctx context.Context, assetID, filePath string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	data, err := os.ReadFile(filepath.Clean(filePath))
	if err != nil {
		_ = i.assets.UpdateOCR(ctx, assetID, "", "failed", "", time.Now().UTC())
		return fmt.Errorf("read asset for OCR: %w", err)
	}
	// Color extraction is offline metadata work and follows the same protected
	// path gate as OCR. A failure does not make otherwise valid OCR unavailable.
	if i.assets != nil && i.assets.pool != nil {
		_, _ = NewAssetLibraryStore(i.assets.pool).IndexDominantColor(ctx, assetID, filePath)
	}
	result, err := vision.RecognizeText(ctx, data)
	if err != nil {
		status := "failed"
		if errors.Is(err, vision.ErrVisionUnavailable) {
			status = "unavailable"
		}
		_ = i.assets.UpdateOCR(ctx, assetID, "", status, "", time.Now().UTC())
		return err
	}
	if err := i.assets.UpdateOCR(ctx, assetID, result.Text, "ready", result.Engine, time.Now().UTC()); err != nil {
		return err
	}
	return nil
}

func ocrPathAllowed(path string) bool {
	p := strings.ToLower(filepath.Clean(path))
	if p == "." || p == "" {
		return false
	}
	for _, part := range strings.Split(filepath.ToSlash(p), "/") {
		if part == "vault" || part == "vault_secrets.enc" || strings.HasSuffix(part, ".vault") {
			return false
		}
	}
	return true
}
