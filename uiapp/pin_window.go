package uiapp

import (
	"bytes"
	"context"
	"fmt"
	"image/png"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"
	"github.com/yeisme/clavis/internal/vision"
	"github.com/yeisme/clavis/pkg/core/i18n"
	runtimecoord "github.com/yeisme/clavis/pkg/core/runtime"
)

const (
	maxPinWindows = 8
	pinMinZoom    = 0.25
	pinMaxZoom    = 4.00
	pinMinOpacity = 0.20
	pinMaxOpacity = 1.00
)

// PinWindowState holds immutable geometry and visual configuration for one floating Pin window.
type PinWindowState struct {
	ID        string
	Width     int
	Height    int
	Zoom      float64
	Opacity   float64
	Ghost     bool
	PNG       []byte
	CreatedAt time.Time
}

type pinRecord struct {
	state PinWindowState
	bmp   *ui.Bitmap
}

type pinManagerState struct {
	mu    sync.Mutex
	seq   uint64
	order []string
	pins  map[string]*pinRecord
}

func clampPinFloat(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// PinImagePNG creates a floating always-on-top Pin window displaying pngBytes (up to 8 active pins).
func (c *AppController) PinImagePNG(pngBytes []byte) (string, error) {
	if c == nil || len(pngBytes) == 0 {
		return "", fmt.Errorf("pin: empty image")
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(pngBytes))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return "", fmt.Errorf("pin: invalid png: %w", err)
	}
	bmp, _ := ui.DecodeBitmap(pngBytes)

	c.pinMgr.mu.Lock()
	if len(c.pinMgr.order) >= maxPinWindows {
		c.pinMgr.mu.Unlock()
		c.ShowToastOrHUD(i18n.Tf("pin.max_reached", maxPinWindows))
		return "", fmt.Errorf("pin limit %d reached", maxPinWindows)
	}
	if c.pinMgr.pins == nil {
		c.pinMgr.pins = make(map[string]*pinRecord)
	}
	c.pinMgr.seq++
	id := fmt.Sprintf("pin-%d", c.pinMgr.seq)
	st := PinWindowState{
		ID:        id,
		Width:     cfg.Width,
		Height:    cfg.Height,
		Zoom:      1.0,
		Opacity:   1.0,
		PNG:       append([]byte(nil), pngBytes...),
		CreatedAt: time.Now(),
	}
	c.pinMgr.pins[id] = &pinRecord{state: st, bmp: bmp}
	c.pinMgr.order = append(c.pinMgr.order, id)
	c.pinMgr.mu.Unlock()

	c.mu.Lock()
	onOpen := c.OnOpenPinWindow
	c.mu.Unlock()
	if onOpen != nil {
		onOpen(id)
	}
	return id, nil
}

// PinSnapshot returns a copy of the PinWindowState for id.
func (c *AppController) PinSnapshot(id string) (PinWindowState, bool) {
	if c == nil {
		return PinWindowState{}, false
	}
	c.pinMgr.mu.Lock()
	defer c.pinMgr.mu.Unlock()
	rec := c.pinMgr.pins[id]
	if rec == nil {
		return PinWindowState{}, false
	}
	st := rec.state
	st.PNG = append([]byte(nil), rec.state.PNG...)
	return st, true
}

// ListPins returns snapshots for all active Pin windows in creation order.
func (c *AppController) ListPins() []PinWindowState {
	if c == nil {
		return nil
	}
	c.pinMgr.mu.Lock()
	defer c.pinMgr.mu.Unlock()
	out := make([]PinWindowState, 0, len(c.pinMgr.order))
	for _, id := range c.pinMgr.order {
		if rec := c.pinMgr.pins[id]; rec != nil {
			st := rec.state
			st.PNG = append([]byte(nil), rec.state.PNG...)
			out = append(out, st)
		}
	}
	return out
}

// HasGhostPins reports whether any active Pin window is in click-through Ghost mode.
func (c *AppController) HasGhostPins() bool {
	if c == nil {
		return false
	}
	c.pinMgr.mu.Lock()
	defer c.pinMgr.mu.Unlock()
	for _, rec := range c.pinMgr.pins {
		if rec != nil && rec.state.Ghost {
			return true
		}
	}
	return false
}

// AdjustPinZoom scales a Pin window between 25% and 400%.
func (c *AppController) AdjustPinZoom(id string, delta float64) (PinWindowState, bool) {
	return c.updatePinState(id, func(st *PinWindowState) {
		st.Zoom = clampPinFloat(st.Zoom+delta, pinMinZoom, pinMaxZoom)
	})
}

// AdjustPinOpacity adjusts a Pin window opacity between 20% and 100%.
func (c *AppController) AdjustPinOpacity(id string, delta float64) (PinWindowState, bool) {
	return c.updatePinState(id, func(st *PinWindowState) {
		st.Opacity = clampPinFloat(st.Opacity+delta, pinMinOpacity, pinMaxOpacity)
	})
}

// TogglePinGhost toggles click-through mouse transparency for pin id.
func (c *AppController) TogglePinGhost(id string) bool {
	st, ok := c.updatePinState(id, func(s *PinWindowState) {
		s.Ghost = !s.Ghost
	})
	if ok && st.Ghost {
		c.ShowToastOrHUD(i18n.T("pin.ghost_on"))
	}
	return ok && st.Ghost
}

// DisableAllPinGhost clears Ghost click-through mode across every active Pin window.
func (c *AppController) DisableAllPinGhost() int {
	if c == nil {
		return 0
	}
	var updated []PinWindowState
	c.pinMgr.mu.Lock()
	for _, id := range c.pinMgr.order {
		if rec := c.pinMgr.pins[id]; rec != nil && rec.state.Ghost {
			rec.state.Ghost = false
			st := rec.state
			st.PNG = append([]byte(nil), rec.state.PNG...)
			updated = append(updated, st)
		}
	}
	c.pinMgr.mu.Unlock()

	c.mu.Lock()
	onUpdate := c.OnUpdatePinWindow
	c.mu.Unlock()
	for _, st := range updated {
		if onUpdate != nil {
			onUpdate(st)
		}
	}
	if len(updated) > 0 {
		c.ShowToastOrHUD(i18n.Tf("pin.ghost_off", len(updated)))
		c.triggerRepaint()
	}
	return len(updated)
}

func (c *AppController) updatePinState(id string, mutate func(*PinWindowState)) (PinWindowState, bool) {
	if c == nil {
		return PinWindowState{}, false
	}
	c.pinMgr.mu.Lock()
	rec := c.pinMgr.pins[id]
	if rec == nil {
		c.pinMgr.mu.Unlock()
		return PinWindowState{}, false
	}
	mutate(&rec.state)
	st := rec.state
	st.PNG = append([]byte(nil), rec.state.PNG...)
	c.pinMgr.mu.Unlock()

	c.mu.Lock()
	onUpdate := c.OnUpdatePinWindow
	c.mu.Unlock()
	if onUpdate != nil {
		onUpdate(st)
	}
	c.triggerRepaint()
	return st, true
}

// ClosePin closes a single floating Pin window.
func (c *AppController) ClosePin(id string) {
	if c == nil {
		return
	}
	c.pinMgr.mu.Lock()
	if _, ok := c.pinMgr.pins[id]; !ok {
		c.pinMgr.mu.Unlock()
		return
	}
	delete(c.pinMgr.pins, id)
	filtered := c.pinMgr.order[:0]
	for _, cur := range c.pinMgr.order {
		if cur != id {
			filtered = append(filtered, cur)
		}
	}
	c.pinMgr.order = filtered
	c.pinMgr.mu.Unlock()

	c.mu.Lock()
	onClose := c.OnClosePinWindow
	c.mu.Unlock()
	if onClose != nil {
		onClose(id)
	}
}

// CloseAllPins shuts down every active floating Pin window cleanly.
func (c *AppController) CloseAllPins() {
	if c == nil {
		return
	}
	c.pinMgr.mu.Lock()
	ids := append([]string(nil), c.pinMgr.order...)
	c.pinMgr.order = nil
	clear(c.pinMgr.pins)
	c.pinMgr.mu.Unlock()

	c.mu.Lock()
	onClose := c.OnClosePinWindow
	c.mu.Unlock()
	for _, id := range ids {
		if onClose != nil {
			onClose(id)
		}
	}
}

// PinCopyImage copies a Pin window's PNG back to the system clipboard.
func (c *AppController) PinCopyImage(id string) {
	st, ok := c.PinSnapshot(id)
	if !ok || len(st.PNG) == 0 {
		return
	}
	_ = c.ignoreSelfClipboardWrite(func() error {
		if c.AnnotateCopyWriter != nil {
			return c.AnnotateCopyWriter(st.PNG)
		}
		if mygo.App.IsReady() {
			return mygo.Clipboard.Write(transfer.New(transfer.NewItem(transfer.Bytes(transfer.PNG, st.PNG))))
		}
		return nil
	})
	c.ShowToastOrHUD(i18n.T("hud.copied"))
}

// PinRunOfflineOCR runs offline Vision.framework OCR on a Pin window image.
func (c *AppController) PinRunOfflineOCR(id string) {
	st, ok := c.PinSnapshot(id)
	if !ok || len(st.PNG) == 0 {
		return
	}
	c.runOfflineVisionOCR(st.PNG)
}

func (c *AppController) runOfflineVisionOCR(pngBytes []byte) {
	if c == nil || len(pngBytes) == 0 {
		return
	}
	run := func(runCtx context.Context) error {
		res, err := vision.RecognizeText(runCtx, pngBytes)
		if err != nil {
			c.ShowToastOrHUD(err.Error())
			return err
		}
		txt := strings.TrimSpace(res.Text)
		if txt == "" {
			c.ShowToastOrHUD(i18n.T("annotate.ocr.empty"))
			return nil
		}
		if err := c.writeClipboardText(txt); err != nil {
			c.ShowToastOrHUD(err.Error())
			return err
		}
		c.ShowToastOrHUD(i18n.Tf("annotate.ocr.copied", len([]rune(txt))))
		return nil
	}
	c.startBackground(func() {
		if wp := c.WorkPool(); wp != nil {
			_, _ = wp.Submit(c.lifeCtx(), runtimecoord.LaneIO, "vision:ocr", run)
			return
		}
		_ = run(c.lifeCtx())
	})
}

func (c *AppController) runOfflineVisionQR(pngBytes []byte) {
	if c == nil || len(pngBytes) == 0 {
		return
	}
	run := func(runCtx context.Context) error {
		codes, err := vision.DetectBarcodes(runCtx, pngBytes)
		if err != nil {
			c.ShowToastOrHUD(err.Error())
			return err
		}
		if len(codes) == 0 {
			c.ShowToastOrHUD(i18n.T("annotate.qr.empty"))
			return nil
		}
		payload := codes[0].Payload
		if err := c.writeClipboardText(payload); err != nil {
			c.ShowToastOrHUD(err.Error())
			return err
		}
		c.ShowToastOrHUD(i18n.Tf("annotate.qr.copied", payload))
		return nil
	}
	c.startBackground(func() {
		if wp := c.WorkPool(); wp != nil {
			_, _ = wp.Submit(c.lifeCtx(), runtimecoord.LaneIO, "vision:qr", run)
			return
		}
		_ = run(c.lifeCtx())
	})
}

// PinWindowView renders the frameless floating Pin window content for pinID.
func (a *AppController) PinWindowView(c *ui.Context, pinID string) {
	cfg := a.Config()
	theme := resolveAppearanceTheme(c, cfg.Main.Appearance.Theme)
	c.SetTheme(theme)

	a.pinMgr.mu.Lock()
	rec := a.pinMgr.pins[pinID]
	var bmp *ui.Bitmap
	var st PinWindowState
	if rec != nil {
		bmp = rec.bmp
		st = rec.state
	}
	a.pinMgr.mu.Unlock()

	c.OnWindowShortcut(0, ui.KeyEscape, func() { a.ClosePin(pinID) })
	c.OnWindowShortcut(primaryMod(), ui.KeyW, func() { a.ClosePin(pinID) })
	c.OnWindowShortcut(primaryMod(), ui.KeyG, func() { a.TogglePinGhost(pinID) })
	c.OnWindowShortcut(primaryMod(), ui.KeyC, func() { a.PinCopyImage(pinID) })
	c.OnWindowShortcut(primaryMod(), ui.KeyEqual, func() { a.AdjustPinZoom(pinID, 0.25) })
	c.OnWindowShortcut(primaryMod(), ui.KeyMinus, func() { a.AdjustPinZoom(pinID, -0.25) })
	c.OnWindowShortcut(ui.Alt, ui.KeyEqual, func() { a.AdjustPinOpacity(pinID, 0.1) })
	c.OnWindowShortcut(ui.Alt, ui.KeyMinus, func() { a.AdjustPinOpacity(pinID, -0.1) })

	ui.Box(c).Fill().Radius(radius8).Border(space1, theme.Accent.Alpha(alphaHalf)).Background(theme.Background).Children(func() {
		if bmp != nil {
			ui.Image(c, bmp).Fill().Fit(ui.Contain)
		}
		ui.Row(c).Absolute().Top(space6).Right(space6).Gap(space4).AlignItems(ui.Center).Children(func() {
			if st.Ghost {
				kitStatusPill(c, theme, i18n.T("pin.ghost_badge"), chipWarning)
			}
			kitStatusPill(c, theme, fmt.Sprintf("%.0f%%", st.Zoom*100), chipNeutral)
		})
	})
}
