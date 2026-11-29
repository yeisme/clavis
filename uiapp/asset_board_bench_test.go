package uiapp

import (
	"fmt"
	"testing"

	"github.com/yeisme/clavis/internal/storage"
)

func BenchmarkAssetBoardViewportCulling(b *testing.B) {
	nodes := make([]storage.CanvasNode, 10000)
	for i := range nodes {
		nodes[i] = storage.CanvasNode{ID: fmt.Sprintf("node-%d", i), AssetID: fmt.Sprintf("asset-%d", i), X: float64(i%100) * 280, Y: float64(i/100) * 200, Width: 240, Height: 180}
	}
	viewport := AssetBoardViewport{X: 4200, Y: 8600, Width: 1200, Height: 800, Zoom: 1.25}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = VisibleAssetBoardNodes(nodes, viewport)
	}
}

func BenchmarkAssetBoardByteLRU(b *testing.B) {
	cache := NewAssetBoardImageCache(8 << 20)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		key := fmt.Sprintf("asset-%d", i%10000)
		cache.Put(key, nil, 16<<10)
		_, _ = cache.Get(key)
	}
	b.StopTimer()
	stats := cache.Stats()
	b.ReportMetric(float64(stats.Entries), "entries")
	b.ReportMetric(float64(stats.UsedBytes), "bytes")
	if total := stats.Hits + stats.Misses; total > 0 {
		b.ReportMetric(float64(stats.Hits)/float64(total)*100, "hit_pct")
	}
}
