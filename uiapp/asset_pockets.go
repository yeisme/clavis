package uiapp

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/yeisme/clavis/internal/storage"
	"github.com/yeisme/clavis/pkg/core/engine"
	"github.com/yeisme/clavis/pkg/core/i18n"
)

// AssetLibraryViewMode selects the compact View Popover presentation.
type AssetLibraryViewMode string

const (
	AssetViewGrid    AssetLibraryViewMode = "grid"
	AssetViewMasonry AssetLibraryViewMode = "masonry"
	AssetViewList    AssetLibraryViewMode = "list"
	AssetViewCanvas  AssetLibraryViewMode = "canvas"
)

type assetLibraryState struct {
	mu             sync.RWMutex
	query          string
	selectedPocket string
	view           AssetLibraryViewMode
	density        int
	showMetadata   bool
	zoom           float64
	panX           float64
	panY           float64
	selectedAsset  string
	assets         []storage.CaptureAsset
	nodes          []storage.CanvasNode
}

func (s *assetLibraryState) snapshot() AssetLibraryViewState {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return AssetLibraryViewState{Query: s.query, SelectedPocket: s.selectedPocket, View: s.view, Density: s.density, ShowMetadata: s.showMetadata, Zoom: s.zoom, PanX: s.panX, PanY: s.panY, SelectedAsset: s.selectedAsset, Assets: append([]storage.CaptureAsset(nil), s.assets...), Nodes: append([]storage.CanvasNode(nil), s.nodes...)}
}

// AssetLibraryViewState is a COW snapshot safe to hand to a renderer or test.
type AssetLibraryViewState struct {
	Query          string
	SelectedPocket string
	View           AssetLibraryViewMode
	Density        int
	ShowMetadata   bool
	Zoom           float64
	PanX           float64
	PanY           float64
	SelectedAsset  string
	Assets         []storage.CaptureAsset
	Nodes          []storage.CanvasNode
}

func (a *AppController) assetLibrarySnapshot() AssetLibraryViewState {
	if a == nil {
		return AssetLibraryViewState{View: AssetViewGrid, Density: 2, Zoom: 1}
	}
	a.uiState.assetLibrary.mu.Lock()
	if a.uiState.assetLibrary.view == "" {
		a.uiState.assetLibrary.view = AssetViewGrid
		a.uiState.assetLibrary.density = 2
		a.uiState.assetLibrary.zoom = 1
	}
	a.uiState.assetLibrary.mu.Unlock()
	return a.uiState.assetLibrary.snapshot()
}

// SetAssetLibraryQuery updates the debounced search state. Callers can load results
// asynchronously and then use SetAssetLibraryResults on the UI thread.
func (a *AppController) SetAssetLibraryQuery(query string) {
	if a == nil {
		return
	}
	a.uiState.assetLibrary.mu.Lock()
	a.uiState.assetLibrary.query = strings.TrimSpace(query)
	a.uiState.assetLibrary.mu.Unlock()
	a.triggerRepaint()
}

func (a *AppController) SetAssetLibraryView(mode AssetLibraryViewMode) {
	if a == nil {
		return
	}
	switch mode {
	case AssetViewGrid, AssetViewMasonry, AssetViewList, AssetViewCanvas:
	default:
		mode = AssetViewGrid
	}
	a.uiState.assetLibrary.mu.Lock()
	a.uiState.assetLibrary.view = mode
	a.uiState.assetLibrary.mu.Unlock()
	a.triggerRepaint()
}

func (a *AppController) SetAssetLibraryDensity(density int) {
	if a == nil {
		return
	}
	if density < 1 {
		density = 1
	}
	if density > 4 {
		density = 4
	}
	a.uiState.assetLibrary.mu.Lock()
	a.uiState.assetLibrary.density = density
	a.uiState.assetLibrary.mu.Unlock()
	a.triggerRepaint()
}

func (a *AppController) ToggleAssetLibraryMetadata() {
	if a == nil {
		return
	}
	a.uiState.assetLibrary.mu.Lock()
	a.uiState.assetLibrary.showMetadata = !a.uiState.assetLibrary.showMetadata
	a.uiState.assetLibrary.mu.Unlock()
	a.triggerRepaint()
}

func (a *AppController) SetAssetLibraryResults(assets []storage.CaptureAsset, nodes []storage.CanvasNode) {
	if a == nil {
		return
	}
	a.uiState.assetLibrary.mu.Lock()
	a.uiState.assetLibrary.assets = append([]storage.CaptureAsset(nil), assets...)
	a.uiState.assetLibrary.nodes = append([]storage.CanvasNode(nil), nodes...)
	a.uiState.assetLibrary.mu.Unlock()
	a.triggerRepaint()
}

// SearchAssetLibrary performs the FTS-backed search on the storage reader pool.
func (a *AppController) SearchAssetLibrary(ctx context.Context, raw string, limit int) ([]storage.CaptureAsset, error) {
	if a == nil || a.dbPool == nil {
		return nil, fmt.Errorf("asset library database is unavailable")
	}
	return storage.NewAssetLibraryStore(a.dbPool, a.annotations).Search(ctx, raw, limit)
}

// AddAssetToPocket is the Pocket collect action used by the View Popover.
func (a *AppController) AddAssetToPocket(ctx context.Context, pocketID, assetID string) error {
	if a == nil || a.dbPool == nil {
		return fmt.Errorf("asset library database is unavailable")
	}
	return storage.NewAssetLibraryStore(a.dbPool).AddToPocket(ctx, pocketID, assetID)
}

// CollectPasteStackIntoPocket links capture IDs already present in Paste Stack.
// Plain text entries remain in Paste Stack and are never copied into asset storage.
func (a *AppController) CollectPasteStackIntoPocket(ctx context.Context, pocketID string) (int, error) {
	if a == nil || a.dbPool == nil {
		return 0, fmt.Errorf("asset library database is unavailable")
	}
	store := storage.NewAssetLibraryStore(a.dbPool)
	count := 0
	for _, item := range a.PasteStackSnapshot().Items {
		if strings.TrimSpace(item.ID) == "" || item.Media == nil {
			continue
		}
		if err := store.AddToPocket(ctx, pocketID, item.ID); err != nil {
			continue
		}
		count++
	}
	return count, nil
}

// AddAssetToPasteStack links a local media asset back into the existing Paste Stack.
func (a *AppController) AddAssetToPasteStack(ctx context.Context, assetID string) bool {
	if a == nil || a.captureAssets == nil {
		return false
	}
	asset, ok, err := a.captureAssets.Get(ctx, assetID)
	if err != nil || !ok {
		return false
	}
	return a.pushPasteStackItem(PasteStackItem{ID: asset.ID, Preview: asset.ID, AddedAt: time.Now(), Media: &engine.ClipboardMedia{Kind: "image", Path: asset.FilePath, Mime: asset.Mime, ThumbPath: asset.ThumbPath, Width: asset.Width, Height: asset.Height, ByteSize: asset.ByteSize, DurationMs: asset.DurationMs}})
}

// AssetPocketsView renders the Pocket rail and the independent View Popover surface.
func (a *AppController) AssetPocketsView(c *ui.Context) {
	cfg := a.Config()
	theme := resolveAppearanceTheme(c, cfg.Main.Appearance.Theme)
	c.SetTheme(theme)
	snap := a.assetLibrarySnapshot()
	pockets := []storage.AssetPocket(nil)
	if a != nil && a.dbPool != nil {
		pockets, _ = storage.NewAssetLibraryStore(a.dbPool).ListPockets(a.lifeCtx(), false)
	}
	ui.Column(c).Fill().Background(theme.Background).Padding(space12, space12).Gap(space8).Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(space8).Children(func() {
			ui.Text(c, i18n.T("assets.library.title")).FontSize(typeTitle).FontWeight(700).TextColor(theme.Text).Grow(1)
			ui.Text(c, i18n.T("assets.library.pockets")).FontSize(typeMeta).TextColor(theme.TextMuted).SingleLine()
		})
		ui.Row(c).FillWidth().Gap(space4).Wrap().Children(func() {
			for _, pocket := range pockets {
				p := pocket
				button := ui.Button(c, p.Name).Key("asset-pocket:"+p.ID).Padding(space4, space8)
				if snap.SelectedPocket == p.ID {
					button.Background(theme.Accent).TextColor(theme.AccentText)
				} else {
					button.Background(theme.Surface).Border(space1, hairline(theme))
				}
				if button.Clicked() {
					a.uiState.assetLibrary.mu.Lock()
					a.uiState.assetLibrary.selectedPocket = p.ID
					a.uiState.assetLibrary.mu.Unlock()
				}
			}
		})
		a.renderAssetViewPopover(c, theme, snap)
	})
}
