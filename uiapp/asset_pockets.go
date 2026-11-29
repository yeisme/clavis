package uiapp

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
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
	selectedAssets map[string]bool
	assets         []storage.CaptureAsset
	nodes          []storage.CanvasNode
	boardCache     *AssetBoardImageCache
	boardTimers    map[string]*time.Timer
	boardPending   map[string]storage.CanvasNode
	boardMetrics   AssetBoardPerformance
	pinAssets      map[string]string
	boardDrag      boardDragState
}

type boardDragState struct {
	NodeID string
	LastX  float32
	LastY  float32
	Active bool
}

func (s *assetLibraryState) snapshot() AssetLibraryViewState {
	s.mu.RLock()
	defer s.mu.RUnlock()
	selected := make(map[string]bool, len(s.selectedAssets))
	for id, ok := range s.selectedAssets {
		if ok {
			selected[id] = true
		}
	}
	return AssetLibraryViewState{Query: s.query, SelectedPocket: s.selectedPocket, View: s.view, Density: s.density, ShowMetadata: s.showMetadata, Zoom: s.zoom, PanX: s.panX, PanY: s.panY, SelectedAsset: s.selectedAsset, SelectedAssets: selected, Assets: append([]storage.CaptureAsset(nil), s.assets...), Nodes: append([]storage.CanvasNode(nil), s.nodes...)}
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
	SelectedAssets map[string]bool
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
	if a.uiState.assetLibrary.selectedAssets == nil {
		a.uiState.assetLibrary.selectedAssets = make(map[string]bool)
	}
	if a.uiState.assetLibrary.boardTimers == nil {
		a.uiState.assetLibrary.boardTimers = make(map[string]*time.Timer)
	}
	if a.uiState.assetLibrary.boardPending == nil {
		a.uiState.assetLibrary.boardPending = make(map[string]storage.CanvasNode)
	}
	if a.uiState.assetLibrary.pinAssets == nil {
		a.uiState.assetLibrary.pinAssets = make(map[string]string)
	}
	if a.uiState.assetLibrary.boardCache == nil {
		a.uiState.assetLibrary.boardCache = NewAssetBoardImageCache(64 << 20)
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

// SetAssetBoardSelection replaces the current multi-selection with IDs that
// exist in the current node snapshot.
func (a *AppController) SetAssetBoardSelection(ids []string) {
	if a == nil {
		return
	}
	a.uiState.assetLibrary.mu.Lock()
	if a.uiState.assetLibrary.selectedAssets == nil {
		a.uiState.assetLibrary.selectedAssets = make(map[string]bool)
	}
	clear(a.uiState.assetLibrary.selectedAssets)
	for _, id := range ids {
		if strings.TrimSpace(id) != "" {
			a.uiState.assetLibrary.selectedAssets[strings.TrimSpace(id)] = true
		}
	}
	a.uiState.assetLibrary.mu.Unlock()
	a.triggerRepaint()
}

// ToggleAssetBoardSelection changes one node's selection state.
func (a *AppController) ToggleAssetBoardSelection(assetID string) bool {
	if a == nil {
		return false
	}
	assetID = strings.TrimSpace(assetID)
	if assetID == "" {
		return false
	}
	a.uiState.assetLibrary.mu.Lock()
	if a.uiState.assetLibrary.selectedAssets == nil {
		a.uiState.assetLibrary.selectedAssets = make(map[string]bool)
	}
	a.uiState.assetLibrary.selectedAssets[assetID] = !a.uiState.assetLibrary.selectedAssets[assetID]
	selected := a.uiState.assetLibrary.selectedAssets[assetID]
	a.uiState.assetLibrary.mu.Unlock()
	a.triggerRepaint()
	return selected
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

// AddScreenshotToPocket is the explicit screenshot shortcut used by capture
// surfaces after recordCaptureAssetPNG has persisted the metadata row.
func (a *AppController) AddScreenshotToPocket(ctx context.Context, pocketID, assetID string) error {
	return a.AddAssetToPocket(ctx, pocketID, assetID)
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
	if a == nil {
		return false
	}
	assets := a.captureAssets
	if assets == nil && a.dbPool != nil {
		assets = storage.NewCaptureAssetStore(a.dbPool)
	}
	if assets == nil {
		return false
	}
	asset, ok, err := assets.Get(ctx, assetID)
	if err != nil || !ok {
		return false
	}
	mediaKind := strings.TrimSpace(asset.Kind)
	if mediaKind == "" {
		mediaKind = "image"
	}
	if mediaKind == "screenshot" {
		mediaKind = "image"
	}
	media := &engine.ClipboardMedia{Kind: mediaKind, Path: asset.FilePath, Mime: asset.Mime, ThumbPath: asset.ThumbPath, Width: asset.Width, Height: asset.Height, ByteSize: asset.ByteSize, DurationMs: asset.DurationMs}
	if mediaKind == "file" || mediaKind == "recording" {
		media.Kind = "file"
		media.FilePaths = []string{asset.FilePath}
	}
	return a.pushPasteStackItem(PasteStackItem{ID: asset.ID, Preview: asset.ID, AddedAt: time.Now(), Media: media})
}

// AddPocketToPasteStack appends Pocket media in creation order so FIFO Paste
// Stack playback preserves the order in which the user collected them.
func (a *AppController) AddPocketToPasteStack(ctx context.Context, pocketID string) (int, error) {
	if a == nil || a.dbPool == nil {
		return 0, fmt.Errorf("asset library database is unavailable")
	}
	items, err := storage.NewAssetLibraryStore(a.dbPool).ListPocketItems(ctx, pocketID, 10000)
	if err != nil {
		return 0, err
	}
	sort.SliceStable(items, func(i, j int) bool { return items[i].AddedAt.Before(items[j].AddedAt) })
	added := 0
	for _, item := range items {
		if a.AddAssetToPasteStack(ctx, item.AssetID) {
			added++
		}
	}
	return added, nil
}

// AddClipboardAssetToPocket records a clipboard media path as a capture asset
// when needed, then adds its stable ID to the Pocket. Plain text never enters
// the asset library.
func (a *AppController) AddClipboardAssetToPocket(ctx context.Context, pocketID string, entry engine.OmniboxClipboardEntry) (storage.CaptureAsset, error) {
	if a == nil || a.dbPool == nil {
		return storage.CaptureAsset{}, fmt.Errorf("asset library database is unavailable")
	}
	if !entry.Media.IsMedia() {
		return storage.CaptureAsset{}, fmt.Errorf("clipboard entry is not media")
	}
	path := entry.Media.Path
	if path == "" && len(entry.Media.FilePaths) > 0 {
		path = entry.Media.FilePaths[0]
	}
	if strings.TrimSpace(path) == "" {
		return storage.CaptureAsset{}, fmt.Errorf("clipboard media path is empty")
	}
	if strings.Contains(strings.ToLower(filepath.Clean(path)), "vault") {
		return storage.CaptureAsset{}, fmt.Errorf("protected asset path")
	}
	assets := a.captureAssets
	if assets == nil {
		assets = storage.NewCaptureAssetStore(a.dbPool)
	}
	if existing, ok, getErr := assets.Get(ctx, entry.ID); getErr == nil && ok {
		if err := storage.NewAssetLibraryStore(a.dbPool).AddToPocket(ctx, pocketID, existing.ID); err != nil {
			return storage.CaptureAsset{}, err
		}
		return existing, nil
	}
	kind := strings.TrimSpace(entry.Media.Kind)
	if kind == "image" {
		kind = "screenshot"
	}
	if kind == "" {
		kind = "screenshot"
	}
	asset, err := assets.Record(ctx, storage.CaptureAsset{ID: entry.ID, Kind: kind, FilePath: path, ThumbPath: entry.Media.ThumbPath, Mime: entry.Media.Mime, Width: entry.Media.Width, Height: entry.Media.Height, ByteSize: entry.Media.ByteSize, DurationMs: entry.Media.DurationMs, CreatedAt: entry.CopiedAt})
	if err != nil {
		return storage.CaptureAsset{}, err
	}
	if err := storage.NewAssetLibraryStore(a.dbPool).AddToPocket(ctx, pocketID, asset.ID); err != nil {
		return storage.CaptureAsset{}, err
	}
	return asset, nil
}

// AddSelectedClipboardToPocket is the one-click action used by the Pocket rail.
func (a *AppController) AddSelectedClipboardToPocket(ctx context.Context, pocketID string) (storage.CaptureAsset, error) {
	if a == nil {
		return storage.CaptureAsset{}, fmt.Errorf("controller is unavailable")
	}
	state := a.State()
	if state.SelectedIndex < 0 || state.SelectedIndex >= len(state.OmniboxItems) {
		return storage.CaptureAsset{}, fmt.Errorf("no clipboard item selected")
	}
	item := state.OmniboxItems[state.SelectedIndex]
	if item.Kind != engine.ItemClipboardEntry {
		return storage.CaptureAsset{}, fmt.Errorf("selected item is not clipboard media")
	}
	entry := engine.OmniboxClipboardEntry{ID: item.ClipboardID, Content: item.ClipboardContent, Media: valueClipboardMedia(item.ClipboardMedia), CopiedAt: time.Now()}
	return a.AddClipboardAssetToPocket(ctx, pocketID, entry)
}

func valueClipboardMedia(media *engine.ClipboardMedia) engine.ClipboardMedia {
	if media == nil {
		return engine.ClipboardMedia{}
	}
	return *media
}

// AddPinToPocket snapshots an active Pin window into the local media directory
// and links the resulting screenshot asset to a Pocket.
func (a *AppController) AddPinToPocket(ctx context.Context, pocketID, pinID string) (storage.CaptureAsset, error) {
	if a == nil || a.dbPool == nil {
		return storage.CaptureAsset{}, fmt.Errorf("asset library database is unavailable")
	}
	st, ok := a.PinSnapshot(pinID)
	if !ok || len(st.PNG) == 0 {
		return storage.CaptureAsset{}, fmt.Errorf("pin %q not found", pinID)
	}
	dir := a.effectiveMediaDir()
	if strings.TrimSpace(dir) == "" {
		return storage.CaptureAsset{}, fmt.Errorf("asset media directory is unavailable")
	}
	dir = filepath.Join(dir, "asset-pins")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return storage.CaptureAsset{}, err
	}
	path := filepath.Join(dir, pinID+".png")
	if err := os.WriteFile(path, st.PNG, 0o600); err != nil {
		return storage.CaptureAsset{}, err
	}
	assets := a.captureAssets
	if assets == nil {
		assets = storage.NewCaptureAssetStore(a.dbPool)
	}
	if existing, ok, getErr := assets.Get(ctx, "pin-asset-"+pinID); getErr == nil && ok {
		a.uiState.assetLibrary.mu.Lock()
		if a.uiState.assetLibrary.pinAssets == nil {
			a.uiState.assetLibrary.pinAssets = make(map[string]string)
		}
		a.uiState.assetLibrary.pinAssets[pinID] = existing.ID
		a.uiState.assetLibrary.mu.Unlock()
		if err := storage.NewAssetLibraryStore(a.dbPool).AddToPocket(ctx, pocketID, existing.ID); err != nil {
			return storage.CaptureAsset{}, err
		}
		return existing, nil
	}
	asset, err := assets.Record(ctx, storage.CaptureAsset{ID: "pin-asset-" + pinID, Kind: "screenshot", FilePath: path, Mime: "image/png", Width: st.Width, Height: st.Height, ByteSize: int64(len(st.PNG)), CreatedAt: st.CreatedAt})
	if err != nil {
		return storage.CaptureAsset{}, err
	}
	if err := storage.NewAssetLibraryStore(a.dbPool).AddToPocket(ctx, pocketID, asset.ID); err != nil {
		return storage.CaptureAsset{}, err
	}
	a.uiState.assetLibrary.mu.Lock()
	if a.uiState.assetLibrary.pinAssets == nil {
		a.uiState.assetLibrary.pinAssets = make(map[string]string)
	}
	a.uiState.assetLibrary.pinAssets[pinID] = asset.ID
	a.uiState.assetLibrary.mu.Unlock()
	return asset, nil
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
		if snap.SelectedPocket != "" {
			ui.Row(c).FillWidth().Gap(space4).Wrap().Children(func() {
				if ui.Button(c, i18n.T("assets.library.add_clipboard")).Key("asset-add-clipboard").Clicked() {
					if _, err := a.AddSelectedClipboardToPocket(a.lifeCtx(), snap.SelectedPocket); err != nil {
						a.ShowToastOrHUD(err.Error())
					}
				}
				if ui.Button(c, i18n.T("assets.library.add_pins")).Key("asset-add-pins").Clicked() {
					added := 0
					for _, pin := range a.ListPins() {
						if _, err := a.AddPinToPocket(a.lifeCtx(), snap.SelectedPocket, pin.ID); err == nil {
							added++
						}
					}
					a.ShowToastOrHUD(i18n.Tf("assets.library.added_count", added))
				}
				if ui.Button(c, i18n.T("assets.library.to_paste_stack")).Key("asset-pocket-stack").Clicked() {
					if count, err := a.AddPocketToPasteStack(a.lifeCtx(), snap.SelectedPocket); err != nil {
						a.ShowToastOrHUD(err.Error())
					} else {
						a.ShowToastOrHUD(i18n.Tf("assets.library.added_count", count))
					}
				}
			})
		}
		a.renderAssetViewPopover(c, theme, snap)
	})
}
