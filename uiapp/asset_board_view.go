package uiapp

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/yeisme/clavis/internal/storage"
	"github.com/yeisme/clavis/pkg/core/annotate"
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

// AssetBoardPerformance is the read-only metric card payload shared with the
// Cmd+8 Console. FrameBudget is the 120Hz budget used by the Board surface.
type AssetBoardPerformance struct {
	FrameBudget    time.Duration
	LastFrame      time.Duration
	FrameBudgetMs  float64
	LastFrameMs    float64
	VisibleNodes   int
	TotalNodes     int
	Cache          ByteLRUStats
	CacheHitRate   float64
	ByteLRUHitRate float64
	OCRQueueDepth  int
}

const assetBoardFrameBudget = time.Second / 120

// AssetBoardNote and AssetBoardArrow reuse the annotation model's text and
// arrow semantics so Board consumers can share the same vocabulary as the
// screenshot annotation editor.
type AssetBoardAnnotation struct {
	Tool  annotate.ToolKind
	P1    annotate.Point
	P2    annotate.Point
	Text  string
	Color annotate.ColorRGBA
}

// EncodeAssetBoardAnnotation stores annotate semantics in the existing
// canvas_nodes state column without requiring a schema migration.
func EncodeAssetBoardAnnotation(annotation AssetBoardAnnotation) string {
	raw, err := json.Marshal(annotation)
	if err != nil {
		return ""
	}
	return "annotation:" + string(raw)
}

func DecodeAssetBoardAnnotation(state string) (AssetBoardAnnotation, bool) {
	if !strings.HasPrefix(state, "annotation:") {
		return AssetBoardAnnotation{}, false
	}
	var annotation AssetBoardAnnotation
	if err := json.Unmarshal([]byte(strings.TrimPrefix(state, "annotation:")), &annotation); err != nil {
		return AssetBoardAnnotation{}, false
	}
	if annotation.Tool != annotate.ToolText && annotation.Tool != annotate.ToolArrow {
		return AssetBoardAnnotation{}, false
	}
	return annotation, true
}

func SetAssetBoardAnnotation(node storage.CanvasNode, annotation AssetBoardAnnotation) storage.CanvasNode {
	node.State = EncodeAssetBoardAnnotation(annotation)
	return node
}

func NewAssetBoardNote(at annotate.Point, text string) AssetBoardAnnotation {
	return AssetBoardAnnotation{Tool: annotate.ToolText, P1: at, Text: strings.TrimSpace(text), Color: annotate.DefaultPalette()[1].Color}
}

func NewAssetBoardArrow(from, to annotate.Point) AssetBoardAnnotation {
	return AssetBoardAnnotation{Tool: annotate.ToolArrow, P1: from, P2: to, Color: annotate.DefaultPalette()[1].Color}
}

// AlignAssetBoardNodes lays selected nodes out in a deterministic grid. The
// input slice is copied and sorted by stable node ID, while size and metadata
// stay intact for persistence.
func AlignAssetBoardNodes(nodes []storage.CanvasNode, columns int, gapX, gapY float64) []storage.CanvasNode {
	out := append([]storage.CanvasNode(nil), nodes...)
	if len(out) == 0 {
		return out
	}
	if columns <= 0 {
		columns = int(math.Ceil(math.Sqrt(float64(len(out)))))
		if columns < 1 {
			columns = 1
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	maxW := 0.0
	maxH := 0.0
	for _, node := range out {
		if node.Width > maxW {
			maxW = node.Width
		}
		if node.Height > maxH {
			maxH = node.Height
		}
	}
	if maxW <= 0 {
		maxW = 240
	}
	if maxH <= 0 {
		maxH = 180
	}
	for i := range out {
		out[i].X = float64(i%columns) * (maxW + gapX)
		out[i].Y = float64(i/columns) * (maxH + gapY)
	}
	return out
}

// AutoGridAlignAssetBoardNodes is the descriptive alias used by callers that
// expose the action as “auto grid”.
func AutoGridAlignAssetBoardNodes(nodes []storage.CanvasNode, columns int, gapX, gapY float64) []storage.CanvasNode {
	return AlignAssetBoardNodes(nodes, columns, gapX, gapY)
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
	return a.PersistAssetBoardNode(ctx, node, x, y)
}

// PersistAssetBoardNode writes one node immediately. Drag handlers use the
// debounced variant below so a continuous gesture performs one write after the
// pointer settles.
func (a *AppController) PersistAssetBoardNode(ctx context.Context, node storage.CanvasNode, x, y float64) error {
	if a == nil || a.dbPool == nil {
		return fmt.Errorf("asset library database is unavailable")
	}
	node.X, node.Y = x, y
	_, err := storage.NewAssetLibraryStore(a.dbPool).UpsertCanvasNode(ctx, node)
	return err
}

// ScheduleAssetBoardNodeMove updates the in-memory placement immediately and
// persists it 300ms after the latest drag event.
func (a *AppController) ScheduleAssetBoardNodeMove(ctx context.Context, node storage.CanvasNode, x, y float64) {
	if a == nil {
		return
	}
	node.X, node.Y = x, y
	a.uiState.assetLibrary.mu.Lock()
	if a.uiState.assetLibrary.boardTimers == nil {
		a.uiState.assetLibrary.boardTimers = make(map[string]*time.Timer)
	}
	if a.uiState.assetLibrary.boardPending == nil {
		a.uiState.assetLibrary.boardPending = make(map[string]storage.CanvasNode)
	}
	key := node.AssetID
	a.uiState.assetLibrary.boardPending[key] = node
	if timer := a.uiState.assetLibrary.boardTimers[key]; timer != nil {
		timer.Stop()
	}
	a.uiState.assetLibrary.boardTimers[key] = time.AfterFunc(300*time.Millisecond, func() {
		a.uiState.assetLibrary.mu.Lock()
		pending, ok := a.uiState.assetLibrary.boardPending[key]
		delete(a.uiState.assetLibrary.boardPending, key)
		delete(a.uiState.assetLibrary.boardTimers, key)
		a.uiState.assetLibrary.mu.Unlock()
		if ok {
			_ = a.PersistAssetBoardNode(ctx, pending, pending.X, pending.Y)
		}
	})
	a.uiState.assetLibrary.mu.Unlock()
	a.updateAssetBoardNodeSnapshot(node)
}

// MoveAssetBoardNodeDebounced is the public drag-semantics alias.
func (a *AppController) MoveAssetBoardNodeDebounced(ctx context.Context, node storage.CanvasNode, x, y float64) {
	a.ScheduleAssetBoardNodeMove(ctx, node, x, y)
}

// FlushAssetBoardNodeMoves persists all pending placements, useful on view
// close and for deterministic headless tests.
func (a *AppController) FlushAssetBoardNodeMoves(ctx context.Context) int {
	if a == nil {
		return 0
	}
	a.uiState.assetLibrary.mu.Lock()
	pending := make([]storage.CanvasNode, 0, len(a.uiState.assetLibrary.boardPending))
	for key, node := range a.uiState.assetLibrary.boardPending {
		pending = append(pending, node)
		if timer := a.uiState.assetLibrary.boardTimers[key]; timer != nil {
			timer.Stop()
		}
		delete(a.uiState.assetLibrary.boardTimers, key)
		delete(a.uiState.assetLibrary.boardPending, key)
	}
	a.uiState.assetLibrary.mu.Unlock()
	for _, node := range pending {
		_ = a.PersistAssetBoardNode(ctx, node, node.X, node.Y)
	}
	return len(pending)
}

func (a *AppController) updateAssetBoardNodeSnapshot(node storage.CanvasNode) {
	a.uiState.assetLibrary.mu.Lock()
	for i := range a.uiState.assetLibrary.nodes {
		if a.uiState.assetLibrary.nodes[i].AssetID == node.AssetID {
			a.uiState.assetLibrary.nodes[i] = node
			a.uiState.assetLibrary.mu.Unlock()
			a.triggerRepaint()
			return
		}
	}
	a.uiState.assetLibrary.nodes = append(a.uiState.assetLibrary.nodes, node)
	a.uiState.assetLibrary.mu.Unlock()
	a.triggerRepaint()
}

// AlignSelectedAssetBoardNodes computes and persists the current multi-selection.
func (a *AppController) AlignSelectedAssetBoardNodes(ctx context.Context, columns int, gapX, gapY float64) ([]storage.CanvasNode, error) {
	if a == nil || a.dbPool == nil {
		return nil, fmt.Errorf("asset library database is unavailable")
	}
	a.uiState.assetLibrary.mu.RLock()
	selected := make(map[string]bool, len(a.uiState.assetLibrary.selectedAssets))
	for id, ok := range a.uiState.assetLibrary.selectedAssets {
		selected[id] = ok
	}
	all := append([]storage.CanvasNode(nil), a.uiState.assetLibrary.nodes...)
	a.uiState.assetLibrary.mu.RUnlock()
	chosen := make([]storage.CanvasNode, 0, len(selected))
	for _, node := range all {
		if selected[node.AssetID] {
			chosen = append(chosen, node)
		}
	}
	aligned := AlignAssetBoardNodes(chosen, columns, gapX, gapY)
	for _, node := range aligned {
		if _, err := storage.NewAssetLibraryStore(a.dbPool).UpsertCanvasNode(ctx, node); err != nil {
			return nil, err
		}
	}
	a.uiState.assetLibrary.mu.Lock()
	for _, node := range aligned {
		for i := range a.uiState.assetLibrary.nodes {
			if a.uiState.assetLibrary.nodes[i].AssetID == node.AssetID {
				a.uiState.assetLibrary.nodes[i] = node
			}
		}
	}
	a.uiState.assetLibrary.mu.Unlock()
	a.triggerRepaint()
	return aligned, nil
}

func (a *AppController) AssetBoardPerformance() AssetBoardPerformance {
	if a == nil {
		return AssetBoardPerformance{FrameBudget: assetBoardFrameBudget, OCRQueueDepth: storage.AssetOCRQueueDepth()}
	}
	a.uiState.assetLibrary.mu.RLock()
	metrics := a.uiState.assetLibrary.boardMetrics
	cache := a.uiState.assetLibrary.boardCache
	a.uiState.assetLibrary.mu.RUnlock()
	if cache == nil {
		a.uiState.assetLibrary.mu.Lock()
		if a.uiState.assetLibrary.boardCache == nil {
			a.uiState.assetLibrary.boardCache = NewAssetBoardImageCache(64 << 20)
		}
		cache = a.uiState.assetLibrary.boardCache
		a.uiState.assetLibrary.mu.Unlock()
	}
	metrics.FrameBudget = assetBoardFrameBudget
	metrics.FrameBudgetMs = float64(metrics.FrameBudget) / float64(time.Millisecond)
	metrics.LastFrameMs = float64(metrics.LastFrame) / float64(time.Millisecond)
	if cache != nil {
		metrics.Cache = cache.Stats()
	}
	if total := metrics.Cache.Hits + metrics.Cache.Misses; total > 0 {
		metrics.CacheHitRate = float64(metrics.Cache.Hits) / float64(total)
	}
	metrics.ByteLRUHitRate = metrics.CacheHitRate
	metrics.OCRQueueDepth = storage.AssetOCRQueueDepth()
	return metrics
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
	if a == nil {
		return "", fmt.Errorf("capture assets are unavailable")
	}
	assets := a.captureAssets
	if assets == nil && a.dbPool != nil {
		assets = storage.NewCaptureAssetStore(a.dbPool)
	}
	if assets == nil {
		return "", fmt.Errorf("capture assets are unavailable")
	}
	asset, ok, err := assets.Get(ctx, assetID)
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
	pinID, err := a.PinImagePNG(data)
	if err != nil {
		return "", err
	}
	a.uiState.assetLibrary.mu.Lock()
	if a.uiState.assetLibrary.pinAssets == nil {
		a.uiState.assetLibrary.pinAssets = make(map[string]string)
	}
	a.uiState.assetLibrary.pinAssets[pinID] = asset.ID
	a.uiState.assetLibrary.mu.Unlock()
	return pinID, nil
}

// ImportPinToAssetBoard makes a live Pin window addressable from Board. It
// stores the PNG as a normal screenshot asset and creates a persistent node.
func (a *AppController) ImportPinToAssetBoard(ctx context.Context, pinID string) (storage.CanvasNode, error) {
	asset, err := a.AddPinToAssetLibrary(ctx, pinID)
	if err != nil {
		return storage.CanvasNode{}, err
	}
	node, err := storage.NewAssetLibraryStore(a.dbPool).UpsertCanvasNode(ctx, storage.CanvasNode{AssetID: asset.ID, X: 0, Y: 0, Width: float64(asset.Width), Height: float64(asset.Height), State: "visible"})
	if err != nil {
		return storage.CanvasNode{}, err
	}
	a.uiState.assetLibrary.mu.Lock()
	if a.uiState.assetLibrary.pinAssets == nil {
		a.uiState.assetLibrary.pinAssets = make(map[string]string)
	}
	a.uiState.assetLibrary.pinAssets[pinID] = asset.ID
	a.uiState.assetLibrary.mu.Unlock()
	a.updateAssetBoardNodeSnapshot(node)
	return node, nil
}

// AddPinToAssetLibrary is the board-facing counterpart of Pocket pin import.
func (a *AppController) AddPinToAssetLibrary(ctx context.Context, pinID string) (storage.CaptureAsset, error) {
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
	return assets.Record(ctx, storage.CaptureAsset{ID: "pin-asset-" + pinID, Kind: "screenshot", FilePath: path, Mime: "image/png", Width: st.Width, Height: st.Height, ByteSize: int64(len(st.PNG)), CreatedAt: st.CreatedAt})
}

// ToggleAssetBoardGhost keeps a board node and its originating Pin in the same
// Ghost state. A missing mapping is intentionally a no-op to avoid creating a
// Pin window from a protected or stale node.
func (a *AppController) ToggleAssetBoardGhost(node storage.CanvasNode) bool {
	if a == nil {
		return false
	}
	a.uiState.assetLibrary.mu.RLock()
	var pinID string
	for id, assetID := range a.uiState.assetLibrary.pinAssets {
		if assetID == node.AssetID {
			pinID = id
			break
		}
	}
	a.uiState.assetLibrary.mu.RUnlock()
	if pinID == "" {
		return false
	}
	state, ok := a.PinSnapshot(pinID)
	if !ok {
		return false
	}
	ghost := a.TogglePinGhost(pinID)
	node.State = "visible"
	if ghost {
		node.State = "ghost"
	}
	_ = a.PersistAssetBoardNode(a.lifeCtx(), node, node.X, node.Y)
	a.updateAssetBoardNodeSnapshot(node)
	return state.Ghost != ghost
}

// SyncAssetBoardGhostMode mirrors active Pin Ghost flags onto mapped nodes and
// returns how many nodes changed.
func (a *AppController) SyncAssetBoardGhostMode(ctx context.Context) int {
	if a == nil || a.dbPool == nil {
		return 0
	}
	pins := a.ListPins()
	a.uiState.assetLibrary.mu.RLock()
	mapping := make(map[string]string, len(a.uiState.assetLibrary.pinAssets))
	for pinID, assetID := range a.uiState.assetLibrary.pinAssets {
		mapping[pinID] = assetID
	}
	a.uiState.assetLibrary.mu.RUnlock()
	changed := 0
	for _, pin := range pins {
		assetID := mapping[pin.ID]
		if assetID == "" {
			continue
		}
		a.uiState.assetLibrary.mu.RLock()
		var node storage.CanvasNode
		found := false
		for _, candidate := range a.uiState.assetLibrary.nodes {
			if candidate.AssetID == assetID {
				node, found = candidate, true
				break
			}
		}
		a.uiState.assetLibrary.mu.RUnlock()
		if !found {
			continue
		}
		want := "visible"
		if pin.Ghost {
			want = "ghost"
		}
		if node.State == want {
			continue
		}
		node.State = want
		if err := a.PersistAssetBoardNode(ctx, node, node.X, node.Y); err == nil {
			a.updateAssetBoardNodeSnapshot(node)
			changed++
		}
	}
	return changed
}

// osReadFile is a variable seam for headless UI tests.
var osReadFile = func(path string) ([]byte, error) { return os.ReadFile(path) }

func (a *AppController) renderAssetBoardView(c *ui.Context, theme *ui.Theme, snap AssetLibraryViewState) {
	viewport := AssetBoardViewport{X: snap.PanX, Y: snap.PanY, Width: 900, Height: 520, Zoom: snap.Zoom}
	frameStart := time.Now()
	visible := VisibleAssetBoardNodes(snap.Nodes, viewport)
	a.uiState.assetLibrary.mu.Lock()
	a.uiState.assetLibrary.boardMetrics.TotalNodes = len(snap.Nodes)
	a.uiState.assetLibrary.boardMetrics.VisibleNodes = len(visible)
	a.uiState.assetLibrary.boardMetrics.LastFrame = time.Since(frameStart)
	a.uiState.assetLibrary.mu.Unlock()
	ui.Column(c).Fill().Gap(space6).Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(space6).Children(func() {
			ui.Text(c, i18n.T("assets.library.board")).FontSize(typeLabel).FontWeight(600).TextColor(theme.Text)
			ui.Text(c, fmt.Sprintf("%d/%d nodes · %.0f%%", len(visible), len(snap.Nodes), viewport.Zoom*100)).FontSize(typeMicro).TextColor(theme.TextMuted)
			ui.Spacer(c)
			if len(snap.SelectedAssets) > 0 && ui.Button(c, i18n.T("assets.library.align_grid")).Key("asset-board-align-grid").Clicked() {
				_, _ = a.AlignSelectedAssetBoardNodes(a.lifeCtx(), 0, 24, 24)
			}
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
					row := ui.Row(c).FillWidth().Gap(space6).Padding(space6, space8).Background(theme.Surface).Border(space1, hairline(theme))
					row.HandleInput(func(ev ui.InputEvent) bool {
						switch ev.Kind {
						case ui.InputPointerDown:
							if ev.Button != 0 {
								return false
							}
							if ev.Mods == ui.Shift {
								a.ToggleAssetBoardSelection(n.AssetID)
							} else {
								a.SetAssetBoardSelection([]string{n.AssetID})
							}
							a.uiState.assetLibrary.mu.Lock()
							a.uiState.assetLibrary.boardDrag = boardDragState{NodeID: n.AssetID, LastX: ev.X, LastY: ev.Y, Active: true}
							a.uiState.assetLibrary.mu.Unlock()
							return true
						case ui.InputPointerMove:
							a.uiState.assetLibrary.mu.Lock()
							drag := a.uiState.assetLibrary.boardDrag
							if drag.Active && drag.NodeID == n.AssetID {
								dx, dy := float64(ev.X-drag.LastX)/viewport.Zoom, float64(ev.Y-drag.LastY)/viewport.Zoom
								drag.LastX, drag.LastY = ev.X, ev.Y
								a.uiState.assetLibrary.boardDrag = drag
								current := n
								for _, candidate := range a.uiState.assetLibrary.nodes {
									if candidate.AssetID == n.AssetID {
										current = candidate
										break
									}
								}
								a.uiState.assetLibrary.mu.Unlock()
								a.ScheduleAssetBoardNodeMove(a.lifeCtx(), current, current.X+dx, current.Y+dy)
								return true
							}
							a.uiState.assetLibrary.mu.Unlock()
						case ui.InputPointerUp:
							a.uiState.assetLibrary.mu.Lock()
							wasActive := a.uiState.assetLibrary.boardDrag.Active && a.uiState.assetLibrary.boardDrag.NodeID == n.AssetID
							a.uiState.assetLibrary.boardDrag.Active = false
							a.uiState.assetLibrary.mu.Unlock()
							return wasActive
						}
						return false
					})
					row.Children(func() {
						ui.Text(c, n.AssetID).FontSize(typeMeta).TextColor(theme.Text).Grow(1)
						ui.Text(c, fmt.Sprintf("%.0f, %.0f · %.0fx%.0f", n.X, n.Y, n.Width, n.Height)).FontSize(typeMicro).TextColor(theme.TextMuted)
						if snap.SelectedAssets[n.AssetID] {
							kitStatusPill(c, theme, i18n.T("assets.library.selected"), chipSuccess)
						}
						if n.State == "ghost" {
							kitStatusPill(c, theme, i18n.T("assets.library.ghost"), chipWarning)
						}
						if annotation, ok := DecodeAssetBoardAnnotation(n.State); ok {
							label := i18n.T("assets.library.arrow")
							if annotation.Tool == annotate.ToolText {
								label = i18n.T("assets.library.note")
							}
							kitStatusPill(c, theme, label, chipAccent)
						}
						if ui.Button(c, i18n.T("assets.library.pin")).Key("asset-board-pin:" + n.AssetID).Clicked() {
							_, _ = a.PinAsset(a.lifeCtx(), n.AssetID)
						}
					})
				}
			})
		})
	})
}
