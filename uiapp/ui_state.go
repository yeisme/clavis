package uiapp

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"time"
)

// The Omnibox body splits into the result list and the preview pane at a
// divider the user drags (MyGo's SplitPercent: arrow keys move it once it
// has the focus, a double click puts it back). The percentage is the
// list's share; the limits keep both panes usable.
const (
	defaultPreviewListPercent          float32 = 38 // the preview takes 62%
	defaultClipboardPreviewListPercent float32 = 42 // Clipboard balanced workbench split (42:58)
	minPreviewListPercent              float32 = 35 // the list keeps at least 35%
	maxPreviewListPercent              float32 = 75 // the preview keeps at least 25%
)

// clampPreviewListPercent bounds a split percentage; zero, NaN or anything
// unset falls back to the default.
func clampPreviewListPercent(p float32) float32 {
	if math.IsNaN(float64(p)) || p <= 0 {
		return defaultPreviewListPercent
	}
	return min(max(p, minPreviewListPercent), maxPreviewListPercent)
}

// uiStateFileName holds view state the user sets by hand (the preview
// split). It is not configuration: it lives beside config.toml in a small
// file the app owns, so dragging a divider never rewrites the user's config.
const uiStateFileName = "ui-state.json"

// uiStateSaveDelay is how long the divider must rest before the file is
// written, so a drag writes once instead of on every pointer move.
const uiStateSaveDelay = 500 * time.Millisecond

type persistedUIState struct {
	PreviewListPercent     float32 `json:"previewListPercent,omitempty"`
	ClipboardSplitReversed bool    `json:"clipboardSplitReversed,omitempty"`
	// SyncRecoveryUnsaved is set when a sync recovery code has been shown and not yet
	// confirmed as saved. Unlike the dividers it is not cosmetic: see
	// AppController.syncRecoveryUnsaved.
	SyncRecoveryUnsaved bool `json:"syncRecoveryUnsaved,omitempty"`
}

type uiPersistState struct {
	loaded bool
	dirty  bool
	state  persistedUIState
	timer  *time.Timer
}

// uiStatePathLocked is ui-state.json in the config directory, or "" when
// the controller has no config store. c.mu must be held.
func (c *AppController) uiStatePathLocked() string {
	if c.ConfigStore == nil {
		return ""
	}
	dir := c.ConfigStore.Directory()
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, uiStateFileName)
}

// previewListPercent is the list's share of the split, read from
// ui-state.json the first time it is asked for.
func (c *AppController) previewListPercent() float32 {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.loadUIStateLocked()
	return clampPreviewListPercent(c.uiPersist.state.PreviewListPercent)
}

func (c *AppController) previewListPercentForTab(tab string) float32 {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.loadUIStateLocked()
	if c.uiPersist.state.PreviewListPercent <= 0 || math.IsNaN(float64(c.uiPersist.state.PreviewListPercent)) {
		if tab == "clipboard" {
			return defaultClipboardPreviewListPercent
		}
		return defaultPreviewListPercent
	}
	return clampPreviewListPercent(c.uiPersist.state.PreviewListPercent)
}

func (c *AppController) clipboardSplitReversed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.loadUIStateLocked()
	return c.uiPersist.state.ClipboardSplitReversed
}

func (c *AppController) loadUIStateLocked() {
	if c.uiPersist.loaded {
		return
	}
	c.uiPersist.loaded = true
	if path := c.uiStatePathLocked(); path != "" {
		if data, err := os.ReadFile(path); err == nil {
			var st persistedUIState
			if json.Unmarshal(data, &st) == nil {
				c.uiPersist.state = st
			}
		}
	}
}

// setPreviewListPercent records a move of the divider and schedules the
// write for when it has rested uiStateSaveDelay.
func (c *AppController) setPreviewListPercent(p float32) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.uiPersist.loaded = true
	c.uiPersist.dirty = true
	c.uiPersist.state.PreviewListPercent = clampPreviewListPercent(p)
	if c.uiPersist.timer != nil {
		c.uiPersist.timer.Stop()
	}
	c.uiPersist.timer = time.AfterFunc(uiStateSaveDelay, c.saveUIState)
}

// saveUIState writes ui-state.json atomically (unique temp file and rename).
// Writes are serialized under uiPersistSaveMu so overlapping timer/flush runs
// can never race on temp files or overwrite newer state with older state.
func (c *AppController) saveUIState() {
	c.uiPersistSaveMu.Lock()
	defer c.uiPersistSaveMu.Unlock()

	c.mu.Lock()
	dirty := c.uiPersist.dirty
	st, path := c.uiPersist.state, c.uiStatePathLocked()
	c.uiPersist.dirty = false
	c.uiPersist.timer = nil
	c.mu.Unlock()
	if !dirty || path == "" {
		return
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return
	}
	f, err := os.CreateTemp(filepath.Dir(path), uiStateFileName+".*.tmp")
	if err != nil {
		return
	}
	tmp := f.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmp)
		}
	}()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return
	}
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return
	}
	if err := f.Close(); err != nil {
		return
	}
	if err := os.Rename(tmp, path); err != nil {
		return
	}
	cleanup = false
}

// flushUIState writes a pending change now (on Close) and waits for any
// in-flight timer write to finish before the directory can be removed.
func (c *AppController) flushUIState() {
	c.mu.Lock()
	if c.uiPersist.timer != nil {
		c.uiPersist.timer.Stop()
		c.uiPersist.timer = nil
	}
	c.mu.Unlock()
	c.saveUIState()
}
