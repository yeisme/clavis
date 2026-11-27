package uiapp

import (
	"strings"
	"time"

	"github.com/yeisme/clavis/pkg/core/clipboard"
	"github.com/yeisme/clavis/pkg/core/engine"
	"github.com/yeisme/clavis/pkg/core/i18n"
)

const maxPasteStackItems = 64

// PasteStackItem holds one queued entry waiting for sequential paste.
type PasteStackItem struct {
	ID      string                 `json:"id,omitempty"`
	Content string                 `json:"content,omitempty"`
	Preview string                 `json:"preview,omitempty"`
	Media   *engine.ClipboardMedia `json:"media,omitempty"`
	AddedAt time.Time              `json:"addedAt"`
}

// PasteStackSnapshot is the immutable view of the sequential Paste Stack queue.
type PasteStackSnapshot struct {
	Recording bool             `json:"recording"`
	FIFO      bool             `json:"fifo"`
	Items     []PasteStackItem `json:"items,omitempty"`
}

type pasteStackState struct {
	recording bool
	fifo      bool
	items     []PasteStackItem
}

func (c *AppController) ensurePasteStackInitLocked() {
	if !c.pasteStack.fifo && len(c.pasteStack.items) == 0 && !c.pasteStack.recording {
		c.pasteStack.fifo = true
	}
}

// TogglePasteStackRecording toggles sequential clipboard capture into Paste Stack.
func (c *AppController) TogglePasteStackRecording() bool {
	if c == nil {
		return false
	}
	c.pasteStackMu.Lock()
	c.ensurePasteStackInitLocked()
	c.pasteStack.recording = !c.pasteStack.recording
	rec := c.pasteStack.recording
	c.pasteStackMu.Unlock()
	c.triggerRepaint()
	return rec
}

// SetPasteStackFIFO chooses FIFO (true) or LIFO (false) pop order.
func (c *AppController) SetPasteStackFIFO(fifo bool) {
	if c == nil {
		return
	}
	c.pasteStackMu.Lock()
	c.pasteStack.fifo = fifo
	c.pasteStackMu.Unlock()
	c.triggerRepaint()
}

// PasteStackSnapshot returns a thread-safe snapshot of Paste Stack state.
func (c *AppController) PasteStackSnapshot() PasteStackSnapshot {
	if c == nil {
		return PasteStackSnapshot{FIFO: true}
	}
	c.pasteStackMu.Lock()
	defer c.pasteStackMu.Unlock()
	c.ensurePasteStackInitLocked()
	items := make([]PasteStackItem, len(c.pasteStack.items))
	copy(items, c.pasteStack.items)
	return PasteStackSnapshot{
		Recording: c.pasteStack.recording,
		FIFO:      c.pasteStack.fifo,
		Items:     items,
	}
}

// PushClipboardEntryToPasteStack appends an Omnibox clipboard entry to Paste Stack.
func (c *AppController) PushClipboardEntryToPasteStack(entry engine.OmniboxClipboardEntry) bool {
	if c == nil {
		return false
	}
	var media *engine.ClipboardMedia
	if entry.Media.IsMedia() {
		mCopy := entry.Media
		media = &mCopy
	}
	content := entry.Content
	if media == nil && entry.ContentTruncated && entry.ID != "" {
		content = c.ResolveClipboardContent(c.lifeCtx(), entry.ID, content)
	}
	return c.pushPasteStackItem(PasteStackItem{
		ID:      entry.ID,
		Content: content,
		Preview: collapseClipboardLine(content),
		Media:   media,
		AddedAt: time.Now(),
	})
}

// OnExternalClipboardCaptured records a newly captured host clipboard candidate into Paste Stack
// when recording mode is active, strictly enforcing PrivacyFilter protections.
func (c *AppController) OnExternalClipboardCaptured(cand clipboard.CaptureCandidate) bool {
	if c == nil {
		return false
	}
	c.pasteStackMu.Lock()
	rec := c.pasteStack.recording
	c.pasteStackMu.Unlock()
	if !rec {
		return false
	}
	if c.ShouldSkipClipboardHistory(cand) {
		return false
	}
	if c.ConfigStore != nil {
		filter := clipboard.NewPrivacyFilterFromConfig(c.ConfigStore.Current().Main.Clipboard)
		if !filter.ShouldRecord(cand) {
			return false
		}
	}
	var media *engine.ClipboardMedia
	if cand.IsMedia() {
		em := engineClipboardMedia(cand.Media)
		media = &em
	}
	if !cand.IsMedia() && strings.TrimSpace(cand.Content) == "" {
		return false
	}
	return c.pushPasteStackItem(PasteStackItem{
		ID:      cand.DedupeHash(),
		Content: cand.Content,
		Preview: collapseClipboardLine(cand.Content),
		Media:   media,
		AddedAt: time.Now(),
	})
}

func (c *AppController) pushPasteStackItem(item PasteStackItem) bool {
	if item.Preview == "" && item.Media != nil {
		item.Preview = engine.ClipboardMediaTitle(*item.Media, item.Content)
	}
	if runes := []rune(item.Preview); len(runes) > 48 {
		item.Preview = string(runes[:47]) + "…"
	}
	c.pasteStackMu.Lock()
	c.ensurePasteStackInitLocked()
	if len(c.pasteStack.items) > 0 {
		last := c.pasteStack.items[len(c.pasteStack.items)-1]
		if last.Content == item.Content && (last.Media == nil) == (item.Media == nil) {
			if last.Media == nil || last.Media.Path == item.Media.Path {
				c.pasteStackMu.Unlock()
				return false
			}
		}
	}
	if len(c.pasteStack.items) >= maxPasteStackItems {
		copy(c.pasteStack.items, c.pasteStack.items[1:])
		c.pasteStack.items[len(c.pasteStack.items)-1] = item
	} else {
		c.pasteStack.items = append(c.pasteStack.items, item)
	}
	c.pasteStackMu.Unlock()
	c.triggerRepaint()
	return true
}

// PopAndPasteFromStack pops the next item (FIFO or LIFO), writes it using ignoreSelfClipboardWrite
// so Clavis's own poller does not re-capture it, pastes it into the foreground app, and updates state.
func (c *AppController) PopAndPasteFromStack() bool {
	if c == nil {
		return false
	}
	c.pasteStackMu.Lock()
	c.ensurePasteStackInitLocked()
	if len(c.pasteStack.items) == 0 {
		c.pasteStackMu.Unlock()
		return false
	}
	var next PasteStackItem
	if c.pasteStack.fifo {
		next = c.pasteStack.items[0]
		c.pasteStack.items = append([]PasteStackItem(nil), c.pasteStack.items[1:]...)
	} else {
		idx := len(c.pasteStack.items) - 1
		next = c.pasteStack.items[idx]
		c.pasteStack.items = append([]PasteStackItem(nil), c.pasteStack.items[:idx]...)
	}
	remaining := len(c.pasteStack.items)
	if remaining == 0 {
		c.pasteStack.recording = false
	}
	c.pasteStackMu.Unlock()

	pOpts := pasteOptions{keepOpen: remaining > 0, ignoreSelf: true}
	if next.Media != nil && next.Media.IsMedia() {
		c.pasteClipboardMediaAsyncWithOptions(*next.Media, pOpts, nil)
	} else {
		content := next.Content
		if next.ID != "" {
			content = c.ResolveClipboardContent(c.lifeCtx(), next.ID, content)
		}
		c.pasteClipboardTextAsyncWithOptions(content, pOpts, nil)
	}
	c.notifyInPlace(i18n.Tf("clipboard.stack.pasted_left", remaining))
	c.triggerRepaint()
	return true
}

// ClearPasteStack empties the queue and turns off recording.
func (c *AppController) ClearPasteStack() {
	if c == nil {
		return
	}
	c.pasteStackMu.Lock()
	c.pasteStack.items = nil
	c.pasteStack.recording = false
	c.pasteStackMu.Unlock()
	c.triggerRepaint()
}
