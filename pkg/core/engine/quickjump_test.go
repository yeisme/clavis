package engine_test

import (
	"os"
	"strings"
	"testing"

	"github.com/yeisme/clavis/pkg/core/config"
	"github.com/yeisme/clavis/pkg/core/engine"
)

func TestQuickJumpHashAndFullwidthRouting(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.QuickJump.Bookmarks = []config.QuickJumpBookmark{
		{ID: "clavis", Name: "Clavis Workspace", Kind: config.QuickJumpDir, Target: "/tmp/clavis", Tags: []string{"go"}},
		{ID: "gh", Name: "GitHub Search", Kind: config.QuickJumpURL, Target: "https://github.com/search?q={query}", Tags: []string{"github", "code"}},
	}

	sm := engine.NewStateMachine(cfg)
	_ = sm.Handle(engine.Event{
		Type: engine.EventSetQuickJumpTargets,
		QuickJumpTargets: []engine.QuickJumpTarget{
			{ID: "ws:w4", Title: "Workspace w4 · clavis", Subtitle: "herdr workspace", Kind: "workspace", Target: "w4"},
		},
	})
	_ = sm.Handle(engine.Event{
		Type:           engine.EventSetListeningPorts,
		ListeningPorts: []engine.PortEntry{{Port: 8080, PID: 99, Process: "vite", Command: "npm run dev"}},
	})

	// Full-width Chinese IME hash `＃` normalizes identically to `#`.
	_ = sm.Handle(engine.Event{Type: engine.EventOpenOmnibox, Tab: config.TabActions, Query: "＃w4"})
	items := sm.State().OmniboxItems
	if len(items) == 0 || items[0].Kind != engine.ItemQuickJump || items[0].QuickJump.Target != "w4" {
		t.Fatalf("expected Workspace w4 quick jump via ＃w4, got %+v", items)
	}
	effs := sm.Handle(engine.Event{Type: engine.EventConfirmSelection})
	if len(effs) == 0 || effs[0].Type != engine.EffectFocusHerdrTarget || effs[0].Text != "w4" {
		t.Fatalf("expected EffectFocusHerdrTarget w4, got %+v", effs)
	}

	// URL template parameter expansion: `#gh herdr cli` -> URL-escaped `{query}`
	_ = sm.Handle(engine.Event{Type: engine.EventOpenOmnibox, Tab: config.TabActions, Query: "#gh herdr cli"})
	urlItems := sm.State().OmniboxItems
	if len(urlItems) == 0 || urlItems[0].QuickJump == nil || urlItems[0].QuickJump.Target != "https://github.com/search?q=herdr+cli" {
		t.Fatalf("expected expanded GitHub URL target, got %+v", urlItems)
	}
	urlEffs := sm.Handle(engine.Event{Type: engine.EventConfirmSelection})
	if len(urlEffs) == 0 || urlEffs[0].Type != engine.EffectOpenExternal || urlEffs[0].Text != "https://github.com/search?q=herdr+cli" {
		t.Fatalf("expected EffectOpenExternal, got %+v", urlEffs)
	}

	// Listening port under `#`
	_ = sm.Handle(engine.Event{Type: engine.EventOpenOmnibox, Tab: config.TabActions, Query: "#8080"})
	portItems := sm.State().OmniboxItems
	if len(portItems) == 0 || portItems[0].QuickJump == nil || portItems[0].QuickJump.Target != "http://127.0.0.1:8080" {
		t.Fatalf("expected port jump item, got %+v", portItems)
	}
}

func TestQuickJumpDeduplicatesLivePortsAndExpandsHome(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.QuickJump.Bookmarks = []config.QuickJumpBookmark{
		{ID: "docs", Name: "Docs", Kind: config.QuickJumpDir, Target: "~/workspace/clavis", Favorite: true},
		{ID: "search", Name: "Search", Kind: config.QuickJumpURL, Target: "https://example.com/?q={query}"},
	}
	state := engine.State{
		QuickJumpTargets: []engine.QuickJumpTarget{
			{ID: "pane-a", Kind: "agent", Title: "Coder", Target: "w4:p1"},
			{ID: "pane-a-refresh", Kind: "agent", Title: "Coder refreshed", Target: "w4:p1"},
		},
		ListeningPorts: []engine.PortEntry{
			{Port: 8080, PID: 1, Process: "go"},
			{Port: 8080, PID: 2, Process: "vite", Command: "npm run dev"},
		},
	}
	items := engine.BuildQuickJumpItems(state, cfg, "")
	if len(items) != 4 {
		t.Fatalf("expected duplicate live/port rows collapsed, got %d items: %+v", len(items), items)
	}
	if items[0].QuickJump == nil || !strings.HasPrefix(items[0].QuickJump.Target, os.Getenv("HOME")) {
		t.Fatalf("favorite tilde bookmark should rank first and expand home: %+v", items[0])
	}
	for _, item := range items {
		if item.Port == 8080 && (item.PortProcess != "vite" || item.Subtitle != "http://127.0.0.1:8080 · npm run dev") {
			t.Fatalf("expected richer duplicate port row, got %+v", item)
		}
	}

	queryItems := engine.BuildQuickJumpItems(state, cfg, "search hello world")
	if len(queryItems) == 0 || queryItems[0].QuickJump == nil || queryItems[0].QuickJump.Target != "https://example.com/?q=hello+world" {
		t.Fatalf("template query expansion failed: %+v", queryItems)
	}
}

func TestQuickJumpNonMatchingBookmarkIsFilteredOut(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.QuickJump.Bookmarks = []config.QuickJumpBookmark{
		{ID: "gh", Name: "GitHub Search", Kind: config.QuickJumpURL, Target: "https://github.com/search?q={query}"},
	}
	items := engine.BuildQuickJumpItems(engine.State{}, cfg, "other")
	if len(items) != 0 {
		t.Fatalf("non-matching template bookmark leaked into results: %+v", items)
	}
}

func TestQuickJumpAliasStillExpandsAndExcludesOthers(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.QuickJump.Bookmarks = []config.QuickJumpBookmark{
		{ID: "gh", Name: "GitHub Search", Kind: config.QuickJumpURL, Target: "https://github.com/search?q={query}"},
		{ID: "docs", Name: "Docs", Kind: config.QuickJumpURL, Target: "https://example.com/docs"},
	}
	items := engine.BuildQuickJumpItems(engine.State{}, cfg, "gh herdr cli")
	if len(items) != 1 || items[0].QuickJump == nil || items[0].QuickJump.ID != "bm:gh" {
		t.Fatalf("alias query returned unrelated bookmarks: %+v", items)
	}
	if got, want := items[0].QuickJump.Target, "https://github.com/search?q=herdr+cli"; got != want {
		t.Fatalf("alias query target = %q, want %q", got, want)
	}
	for _, keyword := range items[0].Keywords {
		if strings.Contains(keyword, "herdr") || strings.Contains(keyword, "cli") || strings.Contains(keyword, "https://github.com/search?q=herdr+cli") {
			t.Fatalf("expanded query leaked into bookmark keywords: %v", items[0].Keywords)
		}
	}
}

func TestQuickJumpLiveRowOnly(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.QuickJump.Bookmarks = []config.QuickJumpBookmark{
		{ID: "gh", Name: "GitHub Search", Kind: config.QuickJumpURL, Target: "https://github.com/search?q={query}"},
	}
	state := engine.State{QuickJumpTargets: []engine.QuickJumpTarget{{ID: "pane-1", Title: "Live Pane", Kind: "agent", Target: "w4:p1"}}}
	items := engine.BuildQuickJumpItems(state, cfg, "live")
	if len(items) != 1 || items[0].QuickJump == nil || items[0].QuickJump.ID != "pane-1" {
		t.Fatalf("query should keep only the matching live row: %+v", items)
	}
}

func TestQuickJumpEmptyQueryKeepsLiveOrder(t *testing.T) {
	state := engine.State{QuickJumpTargets: []engine.QuickJumpTarget{
		{ID: "urgent-first", Title: "Zulu", Kind: "agent", Target: "w4:p1"},
		{ID: "urgent-second", Title: "Alpha", Kind: "agent", Target: "w4:p2"},
	}}
	items := engine.BuildQuickJumpItems(state, config.DefaultConfig(), "")
	if len(items) != 2 || items[0].QuickJump == nil || items[1].QuickJump == nil {
		t.Fatalf("unexpected empty quick jump rows: %+v", items)
	}
	if got := items[0].QuickJump.ID; got != "urgent-first" {
		t.Fatalf("empty query reordered live rows: first=%q items=%+v", got, items)
	}
}
