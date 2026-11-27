package uiapp

import (
	"fmt"
	"strings"

	"github.com/yeisme/clavis/pkg/core/config"
	"github.com/yeisme/clavis/pkg/core/engine"
	"github.com/yeisme/clavis/pkg/core/i18n"
)

type clipBatchState struct {
	selectedOrder []string
	selectedSet   map[string]bool
	diffActive    bool
	diffTitleA    string
	diffTitleB    string
	diffResult    engine.TextDiff
	diffTooLarge  bool
}

type batchDiffSnapshot struct {
	active   bool
	titleA   string
	titleB   string
	result   engine.TextDiff
	tooLarge bool
}

// ToggleClipboardBatchSelect toggles id in the Clipboard multi-select set and returns its new state.
func (c *AppController) ToggleClipboardBatchSelect(id string) bool {
	id = strings.TrimSpace(id)
	if c == nil || id == "" {
		return false
	}
	c.clipBatchMu.Lock()
	if c.clipBatch.selectedSet == nil {
		c.clipBatch.selectedSet = make(map[string]bool)
	}
	nowSelected := !c.clipBatch.selectedSet[id]
	if nowSelected {
		c.clipBatch.selectedSet[id] = true
		c.clipBatch.selectedOrder = append(c.clipBatch.selectedOrder, id)
	} else {
		delete(c.clipBatch.selectedSet, id)
		filtered := c.clipBatch.selectedOrder[:0]
		for _, cur := range c.clipBatch.selectedOrder {
			if cur != id {
				filtered = append(filtered, cur)
			}
		}
		c.clipBatch.selectedOrder = filtered
	}
	c.clipBatchMu.Unlock()
	c.triggerRepaint()
	return nowSelected
}

// SetClipboardBatchSelected explicitly sets whether id is included in batch selection.
func (c *AppController) SetClipboardBatchSelected(id string, selected bool) {
	id = strings.TrimSpace(id)
	if c == nil || id == "" {
		return
	}
	c.clipBatchMu.Lock()
	if c.clipBatch.selectedSet == nil {
		c.clipBatch.selectedSet = make(map[string]bool)
	}
	cur := c.clipBatch.selectedSet[id]
	if cur == selected {
		c.clipBatchMu.Unlock()
		return
	}
	if selected {
		c.clipBatch.selectedSet[id] = true
		c.clipBatch.selectedOrder = append(c.clipBatch.selectedOrder, id)
	} else {
		delete(c.clipBatch.selectedSet, id)
		filtered := c.clipBatch.selectedOrder[:0]
		for _, itemID := range c.clipBatch.selectedOrder {
			if itemID != id {
				filtered = append(filtered, itemID)
			}
		}
		c.clipBatch.selectedOrder = filtered
	}
	c.clipBatchMu.Unlock()
	c.triggerRepaint()
}

// IsClipboardBatchSelected reports whether id is currently multi-selected.
func (c *AppController) IsClipboardBatchSelected(id string) bool {
	if c == nil || id == "" {
		return false
	}
	c.clipBatchMu.Lock()
	defer c.clipBatchMu.Unlock()
	return c.clipBatch.selectedSet[id]
}

// ClipboardBatchSelection returns selected clipboard IDs in selection order.
func (c *AppController) ClipboardBatchSelection() []string {
	if c == nil {
		return nil
	}
	c.clipBatchMu.Lock()
	defer c.clipBatchMu.Unlock()
	if len(c.clipBatch.selectedOrder) == 0 {
		return nil
	}
	return append([]string(nil), c.clipBatch.selectedOrder...)
}

// ClearClipboardBatchSelection clears active multi-select items and closes any inline diff.
func (c *AppController) ClearClipboardBatchSelection() {
	if c == nil {
		return
	}
	c.clipBatchMu.Lock()
	c.clipBatch.selectedOrder = nil
	clear(c.clipBatch.selectedSet)
	c.clipBatch.diffActive = false
	c.clipBatch.diffResult = engine.TextDiff{}
	c.clipBatch.diffTooLarge = false
	c.clipBatchMu.Unlock()
	c.triggerRepaint()
}

func (c *AppController) clipboardEntriesByID() map[string]engine.OmniboxClipboardEntry {
	st := c.State()
	out := make(map[string]engine.OmniboxClipboardEntry, len(st.ClipboardEntries)+len(st.ClipboardSearchEntries))
	for _, e := range st.ClipboardEntries {
		out[e.ID] = e
	}
	for _, e := range st.ClipboardSearchEntries {
		out[e.ID] = e
	}
	return out
}

func (c *AppController) selectedBatchTexts() ([]engine.OmniboxClipboardEntry, []string) {
	ids := c.ClipboardBatchSelection()
	if len(ids) == 0 {
		return nil, nil
	}
	byID := c.clipboardEntriesByID()
	ctx := c.lifeCtx()
	entries := make([]engine.OmniboxClipboardEntry, 0, len(ids))
	texts := make([]string, 0, len(ids))
	for _, id := range ids {
		entry, ok := byID[id]
		if !ok {
			continue
		}
		entries = append(entries, entry)
		if !entry.Media.IsMedia() {
			full := c.ResolveClipboardContent(ctx, entry.ID, entry.Content)
			if full != "" {
				texts = append(texts, full)
			}
		}
	}
	return entries, texts
}

// BatchMergePasteSelected joins selected text items with blank lines and pastes the combined text.
func (c *AppController) BatchMergePasteSelected() error {
	if c == nil {
		return nil
	}
	_, texts := c.selectedBatchTexts()
	if len(texts) == 0 {
		return nil
	}
	merged := strings.Join(texts, "\n\n")
	c.ClearClipboardBatchSelection()
	c.pasteClipboardTextAsyncWithOptions(merged, pasteOptions{ignoreSelf: true}, func() {
		c.notifyInPlace(i18n.Tf("clipboard.batch.merged_pasted", len(texts)))
	})
	return nil
}

// BatchAddSelectedToPasteStack appends selected clipboard items to the sequential Paste Stack.
func (c *AppController) BatchAddSelectedToPasteStack() int {
	if c == nil {
		return 0
	}
	entries, _ := c.selectedBatchTexts()
	added := 0
	for _, e := range entries {
		if c.PushClipboardEntryToPasteStack(e) {
			added++
		}
	}
	if added > 0 {
		c.ClearClipboardBatchSelection()
		c.ShowToastOrHUD(i18n.Tf("clipboard.batch.queued_stack", added))
	}
	return added
}

// BatchDeleteSelected soft-deletes all selected items with a 5-second Cmd+Z Undo banner.
func (c *AppController) BatchDeleteSelected() int {
	if c == nil {
		return 0
	}
	ids := c.ClipboardBatchSelection()
	if len(ids) == 0 {
		return 0
	}
	label := i18n.Tf("clipboard.batch.selected_count", len(ids))
	c.ClearClipboardBatchSelection()
	c.RequestSoftDeleteClipboardItems(ids, label)
	return len(ids)
}

// BatchDiffSelected compares two selected text clipboard entries inline via engine.DiffText.
func (c *AppController) BatchDiffSelected() bool {
	if c == nil {
		return false
	}
	entries, texts := c.selectedBatchTexts()
	if len(entries) != 2 || len(texts) != 2 {
		c.ShowToastOrHUD(i18n.T("clipboard.batch.diff_need_two"))
		return false
	}
	diff, ok := engine.DiffText(texts[0], texts[1])
	titleA := collapseClipboardLine(entries[0].Content)
	if titleA == "" {
		titleA = entries[0].ID
	}
	titleB := collapseClipboardLine(entries[1].Content)
	if titleB == "" {
		titleB = entries[1].ID
	}
	c.clipBatchMu.Lock()
	c.clipBatch.diffActive = true
	c.clipBatch.diffTitleA = titleA
	c.clipBatch.diffTitleB = titleB
	c.clipBatch.diffResult = diff
	c.clipBatch.diffTooLarge = !ok
	c.clipBatchMu.Unlock()
	c.triggerRepaint()
	return true
}

// CloseBatchDiff closes the inline 2-item diff view while keeping selection if desired.
func (c *AppController) CloseBatchDiff() {
	if c == nil {
		return
	}
	c.clipBatchMu.Lock()
	c.clipBatch.diffActive = false
	c.clipBatchMu.Unlock()
	c.triggerRepaint()
}

func (c *AppController) batchDiffState() batchDiffSnapshot {
	if c == nil {
		return batchDiffSnapshot{}
	}
	c.clipBatchMu.Lock()
	defer c.clipBatchMu.Unlock()
	return batchDiffSnapshot{
		active:   c.clipBatch.diffActive,
		titleA:   c.clipBatch.diffTitleA,
		titleB:   c.clipBatch.diffTitleB,
		result:   c.clipBatch.diffResult,
		tooLarge: c.clipBatch.diffTooLarge,
	}
}

// CopyBatchDiffText copies the current inline diff result as plain -/+ text.
func (c *AppController) CopyBatchDiffText() {
	snap := c.batchDiffState()
	if !snap.active || snap.tooLarge {
		return
	}
	var b strings.Builder
	for _, sp := range snap.result.Spans {
		switch sp.Op {
		case engine.DiffDelete:
			b.WriteString("[-")
			b.WriteString(sp.Text)
			b.WriteString("]")
		case engine.DiffInsert:
			b.WriteString("[+")
			b.WriteString(sp.Text)
			b.WriteString("]")
		default:
			b.WriteString(sp.Text)
		}
	}
	if err := c.writeClipboardText(b.String()); err != nil {
		c.ShowToastOrHUD(err.Error())
		return
	}
	c.notifyInPlace(i18n.T("hud.copied"))
}

// BatchSendSelectedToAI opens the AI tab pre-seeded with the combined selected clipboard items.
func (c *AppController) BatchSendSelectedToAI() bool {
	if c == nil {
		return false
	}
	_, texts := c.selectedBatchTexts()
	if len(texts) == 0 {
		return false
	}
	var b strings.Builder
	for i, txt := range texts {
		if i > 0 {
			b.WriteString("\n\n")
		}
		fmt.Fprintf(&b, "--- [%d] ---\n%s", i+1, txt)
	}
	c.ClearClipboardBatchSelection()
	c.OpenOmnibox(config.TabAI, b.String())
	return true
}
