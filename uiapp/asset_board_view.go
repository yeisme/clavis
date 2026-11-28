package uiapp

import (
	"context"
	"fmt"
	"math"
	"os"
	"strings"
	"sync"

	"github.com/egoist/mygo/ui"
	"github.com/yeisme/clavis/internal/storage"
	"github.com/yeisme/clavis/pkg/core/i18n"
)

// AssetBoardViewport is a logical canvas viewport in content coordinates.
type AssetBoardViewport struct {
	X      float64
	Y      float64
	Width  float64
	Height float64
	Zoom   float64
}

// AssetBoardImageCache keeps decoded thumbnails under an explicit byte budget.
type AssetBoardImageCache struct {
	mu  sync.RWMutex
	lru *ByteLRU[string, *ui.Bitmap]
}

func NewAssetBoardImageCache(maxBytes int64) *AssetBoardImageCache {
	return &AssetBoardImageCache{lru: NewByteLRU[string, *ui.Bitmap](maxBytes)}
}
func (c *AssetBoardImageCache) Get(key string) (*ui.Bitmap, bool) {
	if c == nil {
		return nil, false
	}
	c.mu.RLock()
	lru := c.lru
	c.mu.RUnlock()
	if lru == nil {
		return nil, false
	}
	return lru.Get(key)
}
func (c *AssetBoardImageCache) Put(key string, bitmap *ui.Bitmap, bytes int64) {
	if c == nil {
		return
	}
	c.mu.Lock()
	if c.lru == nil {
		c.lru = NewByteLRU[string, *ui.Bitmap](64 << 20)
	}
	lru := c.lru
	c.mu.Unlock()
	lru.Put(key, bitmap, bytes)
}
func (c *AssetBoardImageCache) Stats() ByteLRUStats {
	if c == nil {
		return ByteLRUStats{}
	}
	c.mu.RLock()
	lru := c.lru
	c.mu.RUnlock()
	if lru == nil {
		return ByteLRUStats{}
	}
	return lru.Stats()
}

// VisibleAssetBoardNodes applies viewport culling before layout work.
func VisibleAssetBoardNodes(nodes []storage.CanvasNode, viewport AssetBoardViewport) []storage.CanvasNode {
	zoom := viewport.Zoom
	if zoom <= 0 {
		zoom = 1
	}
	left, top := viewport.X, viewport.Y
	right, bottom := left+viewport.Width/zoom, top+viewport.Height/zoom
	out := make([]storage.CanvasNode, 0, len(nodes))
	for _, node := range nodes {
		if node.X+node.Width < left || node.X > right || node.Y+node.Height < top || node.Y > bottom {
			continue
		}
		out = append(out, node)
	}
	return out
}

// SetAssetBoardViewport atomically updates pan and zoom, clamping zoom to a useful range.
func (a *AppController) SetAssetBoardViewport(v AssetBoardViewport) {
	if a == nil {
		return
	}
	if v.Zoom < 0.25 {
		v.Zoom = 0.25
	}
	if v.Zoom > 4 {
		v.Zoom = 4
	}
	a.uiState.assetLibrary.mu.Lock()
	a.uiState.assetLibrary.panX, a.uiState.assetLibrary.panY, a.uiState.assetLibrary.zoom = v.X, v.Y, v.Zoom
	a.uiState.assetLibrary.mu.Unlock()
	a.triggerRepaint()
}

func (a *AppController) MoveAssetBoardNode(ctx context.Context, node storage.CanvasNode, x, y float64) error {
	if a == nil || a.dbPool == nil {
		return fmt.Errorf("asset library database is unavailable")
	}
	node.X, node.Y = x, y
	_, err := storage.NewAssetLibraryStore(a.dbPool).UpsertCanvasNode(ctx, node)
	return err
}

// AssetBoardView renders the Board without requiring the Pocket rail.
func (a *AppController) AssetBoardView(c *ui.Context) {
	cfg := a.Config()
	theme := resolveAppearanceTheme(c, cfg.Main.Appearance.Theme)
	c.SetTheme(theme)
	a.renderAssetBoardView(c, theme, a.assetLibrarySnapshot())
}

// PinAsset opens an image asset in the existing PinWindow path, creating a
// bidirectional board-to-pin handoff without adding a second window manager.
func (a *AppController) PinAsset(ctx context.Context, assetID string) (string, error) {
	if a == nil || a.captureAssets == nil {
		return "", fmt.Errorf("capture assets are unavailable")
	}
	asset, ok, err := a.captureAssets.Get(ctx, assetID)
	if err != nil || !ok {
		if err == nil {
			err = fmt.Errorf("asset %q not found", assetID)
		}
		return "", err
	}
	if strings.HasPrefix(strings.ToLower(asset.Mime), "video/") {
		return "", fmt.Errorf("pinning video assets is unsupported")
	}
	if strings.Contains(strings.ToLower(asset.FilePath), "vault") {
		return "", fmt.Errorf("pinning protected assets is unsupported")
	}
	data, err := osReadFile(asset.FilePath)
	if err != nil {
		return "", err
	}
	return a.PinImagePNG(data)
}

// osReadFile is a variable seam for headless UI tests.
var osReadFile = func(path string) ([]byte, error) { return os.ReadFile(path) }

func (a *AppController) renderAssetBoardView(c *ui.Context, theme *ui.Theme, snap AssetLibraryViewState) {
	viewport := AssetBoardViewport{X: snap.PanX, Y: snap.PanY, Width: 900, Height: 520, Zoom: snap.Zoom}
	visible := VisibleAssetBoardNodes(snap.Nodes, viewport)
	ui.Column(c).Fill().Gap(space6).Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(space6).Children(func() {
			ui.Text(c, i18n.T("assets.library.board")).FontSize(typeLabel).FontWeight(600).TextColor(theme.Text)
			ui.Text(c, fmt.Sprintf("%d nodes · %.0f%%", len(visible), viewport.Zoom*100)).FontSize(typeMicro).TextColor(theme.TextMuted)
			ui.Spacer(c)
			if ui.Button(c, "−").Key("asset-board-zoom-out").Clicked() {
				viewport.Zoom = math.Max(0.25, viewport.Zoom-0.25)
				a.SetAssetBoardViewport(viewport)
			}
			if ui.Button(c, "+").Key("asset-board-zoom-in").Clicked() {
				viewport.Zoom = math.Min(4, viewport.Zoom+0.25)
				a.SetAssetBoardViewport(viewport)
			}
		})
		ui.Scroll(c).Fill().Children(func() {
			ui.Column(c).FillWidth().Gap(space4).Children(func() {
				for _, node := range visible {
					n := node
					ui.Row(c).FillWidth().Gap(space6).Padding(space6, space8).Background(theme.Surface).Border(space1, hairline(theme)).Children(func() {
						ui.Text(c, n.AssetID).FontSize(typeMeta).TextColor(theme.Text).Grow(1)
						ui.Text(c, fmt.Sprintf("%.0f, %.0f · %.0fx%.0f", n.X, n.Y, n.Width, n.Height)).FontSize(typeMicro).TextColor(theme.TextMuted)
						if ui.Button(c, i18n.T("assets.library.pin")).Key("asset-board-pin:" + n.AssetID).Clicked() {
							_, _ = a.PinAsset(a.lifeCtx(), n.AssetID)
						}
					})
				}
			})
		})
	})
}
