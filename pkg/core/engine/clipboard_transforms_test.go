package engine

import (
	"testing"

	"github.com/yeisme/clavis/pkg/core/clipboard"
	"github.com/yeisme/clavis/pkg/core/config"
)

func TestClipboardTransformActionsAndAppendEntries(t *testing.T) {
	// 1. JSON item surfaces JSON Pretty / Minify and Paste Stack, not URL/ANSI.
	jsonItem := OmniboxItem{
		Kind:             ItemClipboardEntry,
		ClipboardID:      "j1",
		ClipboardContent: `{"hello":"world"}`,
	}
	specs := AvailableItemActionsWithConfig(jsonItem, config.DefaultConfig())
	found := map[string]bool{}
	for _, s := range specs {
		found[s.ID] = true
	}
	if !found["transform_json_pretty"] || !found["transform_json_minify"] || !found["add_to_paste_stack"] {
		t.Fatalf("missing expected transform/stack actions in %+v", specs)
	}
	if found["transform_strip_url"] || found["transform_strip_ansi"] {
		t.Fatalf("unexpected non-matching transform actions in %+v", specs)
	}

	// 2. Execute transform action emits EffectPasteClipboardItem with TransformID.
	sm := NewStateMachine(config.DefaultConfig())
	_ = sm.Handle(Event{
		Type: EventSetClipboardEntries,
		ClipboardEntries: []OmniboxClipboardEntry{
			{ID: "c1", Content: "https://example.com?utm_source=x"},
		},
	})
	_ = sm.Handle(Event{Type: EventOpenOmnibox, Tab: config.TabClipboard})
	effs := sm.Handle(Event{Type: EventExecuteItemAction, ActionID: "transform_strip_url"})
	if len(effs) != 1 || effs[0].Type != EffectPasteClipboardItem || effs[0].TransformID != string(clipboard.TransformStripTrackingURL) {
		t.Fatalf("unexpected transform effects: %+v", effs)
	}

	// 3. Append deduplicates existing IDs and preserves order.
	_ = sm.Handle(Event{
		Type: EventAppendClipboardEntries,
		ClipboardEntries: []OmniboxClipboardEntry{
			{ID: "c1", Content: "dup"},
			{ID: "c2", Content: "second"},
		},
	})
	st := sm.State()
	if len(st.ClipboardEntries) != 2 || st.ClipboardEntries[1].ID != "c2" {
		t.Fatalf("unexpected appended entries: %+v", st.ClipboardEntries)
	}
}
