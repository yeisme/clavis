package uiapp

import (
	"fmt"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"
	"github.com/yeisme/clavis/pkg/core/agentsession"
	"github.com/yeisme/clavis/pkg/core/config"
	"github.com/yeisme/clavis/pkg/core/engine"
	"github.com/yeisme/clavis/pkg/core/i18n"
)

type rowMetaCacheKey struct {
	itemID           string
	contentLen       int
	contentHash      uint64
	queryHash        uint64
	sourceApp        string
	subtitleFallback string
	iconFallback     string
	keyHint          string
	copiedAtUnix     int64
	copiedAtZero     bool
	timeBucket       int64
	hasMedia         bool
	mediaKind        string
	lang             i18n.Language
}

type cachedClipboardRowMeta struct {
	rowKey       string
	iconName     string
	lineCount    int
	subtitle     string
	compactTitle string
	compactMeta  string
	hasSwatch    bool
	swatchColor  ui.Color
}

// rowMetaCache memoizes derived per-row clipboard metadata (row key, leading
// icon, color swatch, line count, and relative-time subtitle) across frames so
// rapid arrow/hover movement never rescans clipboard text or rebuilds strings.
type rowMetaCache struct {
	mu      sync.Mutex
	maxSize int
	entries map[rowMetaCacheKey]cachedClipboardRowMeta
	hits    uint64
	misses  uint64
}

func newRowMetaCache(maxSize int) *rowMetaCache {
	if maxSize <= 0 {
		maxSize = rowMetaCacheMaxSize
	}
	return &rowMetaCache{
		maxSize: maxSize,
		entries: make(map[rowMetaCacheKey]cachedClipboardRowMeta, min(maxSize, 64)),
	}
}

func (c *rowMetaCache) len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries)
}

func (c *rowMetaCache) stats() (hits, misses uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.hits, c.misses
}

func clipboardTimeBucket(at, nowLocal time.Time) int64 {
	if at.IsZero() {
		return 0
	}
	d := nowLocal.Sub(at)
	if d < time.Minute {
		return -1
	}
	if d < 24*time.Hour {
		return int64(d / time.Minute)
	}
	return 1_000_000 + int64(nowLocal.Year())*1000 + int64(nowLocal.YearDay())
}

func (c *rowMetaCache) getOrCompute(item engine.OmniboxItem, nowLocal time.Time, lang i18n.Language) cachedClipboardRowMeta {
	return c.getOrComputeForQuery(item, nowLocal, lang, "")
}

func (c *rowMetaCache) getOrComputeForQuery(item engine.OmniboxItem, nowLocal time.Time, lang i18n.Language, query string) cachedClipboardRowMeta {
	hasMedia := item.ClipboardMedia != nil
	mediaKind := ""
	if hasMedia {
		mediaKind = item.ClipboardMedia.Kind
	}
	var qHash uint64
	if query != "" {
		qHash = contentSampleHash(query)
	}
	key := rowMetaCacheKey{
		itemID:           item.ID,
		contentLen:       len(item.ClipboardContent),
		contentHash:      contentSampleHash(item.ClipboardContent),
		queryHash:        qHash,
		sourceApp:        item.ClipboardSourceApp,
		subtitleFallback: item.Subtitle,
		iconFallback:     item.Icon,
		keyHint:          item.KeyHint,
		copiedAtUnix:     item.ClipboardCopiedAt.Unix(),
		copiedAtZero:     item.ClipboardCopiedAt.IsZero(),
		timeBucket:       clipboardTimeBucket(item.ClipboardCopiedAt, nowLocal),
		hasMedia:         hasMedia,
		mediaKind:        mediaKind,
		lang:             lang,
	}

	c.mu.Lock()
	if meta, ok := c.entries[key]; ok {
		c.hits++
		c.mu.Unlock()
		return meta
	}
	c.mu.Unlock()

	meta := computeClipboardRowMeta(item, nowLocal, query)

	c.mu.Lock()
	if existing, ok := c.entries[key]; ok {
		c.hits++
		c.mu.Unlock()
		return existing
	}
	c.misses++
	if len(c.entries) >= c.maxSize {
		clear(c.entries)
	}
	c.entries[key] = meta
	c.mu.Unlock()
	return meta
}

func computeClipboardRowMeta(item engine.OmniboxItem, nowLocal time.Time, query string) cachedClipboardRowMeta {
	swatchColor, hasSwatch := parseHexSwatch(item.ClipboardContent)
	iconName := item.Icon
	if item.ClipboardMedia == nil || item.ClipboardMedia.Kind == "" {
		iconName = clipboardContentIcon(item.ClipboardContent, item.Icon)
	}
	lineCount := 0
	if item.ClipboardMedia == nil {
		lineCount = clipboardLineCount(item.ClipboardContent)
	}
	var partsBuf [3]string
	parts := partsBuf[:0]
	if app := strings.TrimSpace(item.ClipboardSourceApp); app != "" {
		parts = append(parts, app)
	}
	if !item.ClipboardCopiedAt.IsZero() {
		parts = append(parts, relativeCopyTime(item.ClipboardCopiedAt, nowLocal))
	}
	if item.ClipboardMedia == nil && lineCount > 1 {
		parts = append(parts, i18n.T("clipboard.row.lines", lineCount))
	}
	subtitle := item.Subtitle
	if len(parts) > 0 {
		subtitle = strings.Join(parts, " · ")
	}
	compactTitle := item.Title
	if item.ClipboardMedia == nil || !item.ClipboardMedia.IsMedia() {
		if collapsed := clipboardCompactTitle(item.ClipboardContent, query, 64); collapsed != "" {
			compactTitle = collapsed
		}
	}
	return cachedClipboardRowMeta{
		rowKey:       omniboxRowKey(item),
		iconName:     iconName,
		lineCount:    lineCount,
		subtitle:     subtitle,
		compactTitle: compactTitle,
		compactMeta:  clipboardCompactRightMeta(item, nowLocal),
		hasSwatch:    hasSwatch,
		swatchColor:  swatchColor,
	}
}

func (a *AppController) clipboardRowMetaCached(item engine.OmniboxItem, nowLocal time.Time) cachedClipboardRowMeta {
	return capsuleUI.rowMetaCacheFor(a).getOrCompute(item, nowLocal, i18n.Current())
}

func (a *AppController) clipboardRowMetaCachedForQuery(item engine.OmniboxItem, nowLocal time.Time, query string) cachedClipboardRowMeta {
	return capsuleUI.rowMetaCacheFor(a).getOrComputeForQuery(item, nowLocal, i18n.Current(), query)
}

func (a *AppController) agentHeaderLaneCounts() agentLaneCounts {
	a.agentMu.RLock()
	counts := countAgentLanes(a.agentSessions)
	a.agentMu.RUnlock()
	return counts
}

var omniboxTabs = []config.CapsuleTab{
	config.TabActions,
	config.TabClipboard,
	config.TabSnippets,
	config.TabAI,
	config.TabGlossary,
	config.TabAgent,
}

// CapsuleView renders the native MyGo Capsule UI for the current CapsulePhase.
func (a *AppController) CapsuleView(c *ui.Context) {
	cfg := a.Config()
	appearance := cfg.Main.Appearance
	SetCandidateAppearance(appearance)
	state := a.State()
	diag := a.Diagnostics()
	theme := resolveAppearanceTheme(c, appearance.Theme)
	c.SetTheme(theme)
	prefs := c.Preferences()
	radius := NormalizeCornerRadius(appearance)
	profile := appMotionProfile(c, appearance)
	DisableAnimationsFor(c, profile)
	a.uiState.lastExitHideDelay = profile.ExitHideDelay()

	if state.Phase != engine.PhaseAIStreaming {
		a.uiState.followUpQuery = ""
	}
	if state.Phase != engine.PhaseOmnibox {
		capsuleUI.setActionMenuShown(a, false)
	}

	defer func() {
		a.uiState.lastPhase = state.Phase
		a.uiState.lastTab = state.OmniboxTab
		if state.Phase != engine.PhaseOmnibox {
			a.uiState.lastSelectedIdx = state.SelectedIndex
		}
	}()

	if state.Phase == engine.PhaseHidden {
		capsuleUI.reset(a)
		a.clearHubSurfaceSilently()
		ui.Box(c).Fill()
		return
	}

	root := c.Root()
	if !prefs.ReduceTransparency {
		root.Radius(radius)
	}

	card := applyTextLocale(ui.Column(c).Fill().Radius(radius).Clip())
	if state.Phase == engine.PhaseHUD {
		card = card.Transition(profile.hudEnterTransition())
		card = applyCapsuleCardSurface(c, card, theme, appearance)
	} else {
		card = card.Transition(profile.capsuleEnterTransition())
		card = applyCapsuleShellBorder(c, card, theme, appearance)
		if state.Phase == engine.PhaseOmnibox && state.OmniboxTab == config.TabClipboard && a.clipboardFocusMode() {
			card.Background(contentSurface(theme))
		}
	}

	renderInteractivePhase := func(bodyPadX float32) {
		// Focus Mode (⇧⌘V) hides the 40pt 6-Tab header row so Clipboard opens
		// as a tight, distraction-free workbench while full Omnibox keeps tabs.
		focusMode := state.Phase == engine.PhaseOmnibox && state.OmniboxTab == config.TabClipboard && a.clipboardFocusMode()
		if !focusMode {
			headerBox := applyCapsuleHeaderGlass(c, ui.Box(c).FillWidth().Shrink(0), theme, appearance)
			headerBox.Children(func() {
				a.renderCapsuleHeader(c, theme, cfg, state, diag)
			})
			kitDivider(c, theme)
		}
		body := capsuleBody(c, theme)
		if bodyPadX > 0 {
			body.Padding(space0, bodyPadX)
		}
		body.Children(func() {
			switch state.Phase {
			case engine.PhaseLeader:
				a.renderLeaderView(c, theme, state)
			case engine.PhaseOmnibox:
				a.renderOmniboxView(c, theme, cfg, state)
			case engine.PhaseAIStreaming:
				a.renderAIStreamingView(c, theme, cfg, state)
			}
		})
	}

	card.Children(func() {
		if state.Phase == engine.PhaseHUD {
			// The 56pt HUD surface is a single compact notice row; rendering the
			// 40pt interactive header above it clipped the message below the frame.
			a.renderHUDView(c, theme, state)
			return
		}
		if isClassicPreset(appearance) {
			renderInteractivePhase(0)
			return
		}
		stageIdx, _ := capsuleStageIndex(state.Phase)
		stageCfg := effectiveSpatialAppearance(c, appearance)
		StageContainer3D(c, "capsule", stageIdx, stageCfg, func() {
			var bodyPadX float32
			if Spatial3DEnabled(c, stageCfg) && stageIdx != 0 && appearance.CapsuleWidth > 720 {
				bodyPadX = space6
			}
			ui.Column(c).Fill().Children(func() {
				renderInteractivePhase(bodyPadX)
			})
		})
	})
}

// capsuleBody is the Capsule's reading area under the glass title bar: an
// opaque contentSurface column that takes the rest of the card.
func capsuleBody(c *ui.Context, theme *ui.Theme) ui.Element {
	return ui.Column(c).FillWidth().Grow(1).MinHeight(0).Background(contentSurface(theme))
}

// clearHubSurfaceSilently clears any active hub surface without invoking
// OnRepaint, avoiding re-entrant repaint loops during PhaseHidden renders.
func (a *AppController) clearHubSurfaceSilently() {
	a.resetHubSurfaceSilent()
}

type visibleOmniboxList struct {
	items       []engine.OmniboxItem
	rawIndices  []int // non-nil when items is a filtered slice of state.OmniboxItems
	selectedRow int   // clamped to [0, len(items)-1], or -1 when empty
	filtered    bool  // true when a tab-local filter (agent lane/workspace or clipboard kind) is active
}

func (l visibleOmniboxList) rawIndex(row int) int {
	if l.rawIndices != nil {
		return l.rawIndices[row]
	}
	return row
}

func (a *AppController) currentOmniboxState(fallback engine.State) engine.State {
	if a == nil {
		return fallback
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.StateMachine == nil {
		return fallback
	}
	return a.StateMachine.State()
}

func (a *AppController) visibleOmniboxItems(state engine.State) visibleOmniboxList {
	if state.OmniboxTab == config.TabAgent {
		items := a.agentVisibleItems(state.OmniboxQuery)
		filtered := false
		if lane := agentLaneKind(capsuleUI.laneFilter(a)); lane != agentLaneAll {
			sessions, _ := a.cachedAgentData()
			items = filterAgentItemsByLane(items, sessions, lane)
			filtered = true
		}
		if ws := a.agentWorkspaceFilter(); ws != "" {
			sessions, _ := a.cachedAgentData()
			items = FilterAgentItemsByWorkspace(items, sessions, ws)
			filtered = true
		}
		a.mu.Lock()
		sel := a.uiState.agentSelected
		a.mu.Unlock()
		if len(items) == 0 {
			return visibleOmniboxList{items: items, selectedRow: -1, filtered: filtered}
		}
		sel = max(0, min(sel, len(items)-1))
		return visibleOmniboxList{items: items, selectedRow: sel, filtered: filtered}
	}

	items := state.OmniboxItems
	if state.OmniboxTab == config.TabClipboard {
		kind := a.clipboardStatsFilter()
		hasPendingDel := a.HasPendingClipboardDelete()
		if kind != "" || hasPendingDel {
			filteredItems := make([]engine.OmniboxItem, 0, len(items))
			rawIndices := make([]int, 0, len(items))
			for i, item := range items {
				if hasPendingDel && a.isClipboardIDPendingDelete(item.ClipboardID) {
					continue
				}
				if kind != "" && !clipboardItemMatchesFilter(item, kind) {
					continue
				}
				filteredItems = append(filteredItems, item)
				rawIndices = append(rawIndices, i)
			}
			if len(filteredItems) == 0 {
				return visibleOmniboxList{items: filteredItems, rawIndices: rawIndices, selectedRow: -1, filtered: true}
			}
			sel := slices.Index(rawIndices, state.SelectedIndex)
			if sel < 0 {
				sel = 0
			}
			return visibleOmniboxList{
				items:       filteredItems,
				rawIndices:  rawIndices,
				selectedRow: sel,
				filtered:    true,
			}
		}
	}

	if len(items) == 0 {
		return visibleOmniboxList{items: items, selectedRow: -1}
	}
	sel := max(0, min(state.SelectedIndex, len(items)-1))
	return visibleOmniboxList{items: items, selectedRow: sel}
}

// IMEPillView renders the floating, non-activating pill beside the caret: a
// two-segment 中|EN mode switch for input-mode changes, a layer badge for
// keymap hold layers, or an icon + sentence for other notices (see
// renderIMEPill in pill_view.go).
func IMEPillView(c *ui.Context, label string) {
	renderIMEPill(c, label)
}

// resolveAppearanceTheme picks the Clavis macOS palette (theme_macos.go) for
// the configured appearance; "system" follows the desktop, whose appearance
// the frame's default theme carries.
func resolveAppearanceTheme(c *ui.Context, mode string) *ui.Theme {
	dark := c.Theme().Dark
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "dark":
		dark = true
	case "light":
		dark = false
	}
	return macTheme(dark, c.Preferences())
}

// capsuleSegmentedTabs is the Omnibox tab strip as one macOS segmented
// control: a neutral track with a hairline, quiet labels, and the single
// accent capsule on the active tab — instead of six separate gray pills
// competing with the selection.
func capsuleSegmentedTabs(c *ui.Context, theme *ui.Theme, labels []string, active int, onPick func(int)) {
	ui.Row(c).Gap(space2).Padding(space2).Radius(radiusSegment+space2).AlignItems(ui.Center).
		Background(tileFill(theme)).Border(space1, hairline(theme)).Children(func() {
		for i, label := range labels {
			selected := i == active
			segment := ui.ButtonBase(c).Padding(space2, space10).Radius(radiusSegment).FocusRing(false)
			if selected {
				segment.Background(theme.Accent)
			} else if segment.Hovered() {
				segment.Background(tileFill(theme))
			}
			segment.Children(func() {
				text := ui.Text(c, label).FontSize(typeLabel).FontWeight(500).SingleLine()
				if selected {
					text.TextColor(theme.AccentText).FontWeight(600)
				} else {
					text.TextColor(secondaryInk(theme))
				}
			})
			if segment.Clicked() && onPick != nil {
				onPick(i)
			}
		}
	})
}

func (a *AppController) renderCapsuleHeader(
	c *ui.Context,
	theme *ui.Theme,
	cfg config.ClavisConfig,
	state engine.State,
	diag DiagnosticsSnapshot,
) {
	// No aura behind the title bar: the AI run state reads from the flat
	// status mark below (owner's anchor — no gradients, no neon glow).
	header := kitHeaderBar(c)
	header.Children(func() {
		switch state.Phase {
		case engine.PhaseLeader:
			// Keep the brand in Leader only: Omnibox's query and tabs need the
			// horizontal room, while Leader benefits from the orientation cue.
			// Neutral, like every dialog title bar: the accent is reserved for
			// the chosen row, focus and feedback.
			ui.Row(c).Padding(space2, space8).Radius(radiusChip).Gap(space4).
				AlignItems(ui.Center).Background(tileFill(theme)).Children(func() {
				renderSemanticIcon(c, "command", typeBody, secondaryInk(theme))
				ui.Text(c, "Clavis").FontSize(typeLabel).FontWeight(600).TextColor(secondaryInk(theme)).SingleLine()
			})
			a.renderLeaderTitle(c, theme, state)

		case engine.PhaseOmnibox:
			var tabBuf [8]string
			var labels []string
			if len(omniboxTabs) <= len(tabBuf) {
				labels = tabBuf[:len(omniboxTabs)]
			} else {
				labels = make([]string, len(omniboxTabs))
			}
			active := 0
			for i, tab := range omniboxTabs {
				labels[i] = omniboxTabLabel(tab)
				if tab == state.OmniboxTab {
					active = i
				}
			}
			// The capsule owns the tab hit targets so a dispatch rebuild cannot
			// retain a glass-group pane from the previous immediate-mode pass.
			capsuleSegmentedTabs(c, theme, labels, active, func(i int) {
				a.CloseHubSurface()
				a.Dispatch(engine.Event{Type: engine.EventSwitchTab, Tab: omniboxTabs[i]})
				a.uiState.searchHandle.RequestFocus(c)
			})

		case engine.PhaseAIStreaming:
			aiPhase := resolveAIInteractionPhase(state, false)
			switch aiPhase {
			case aiPhaseRunning:
				// A running AI turn is one of the four places the accent may
				// appear (spec §0): a flat, softly pulsing system-blue dot
				// beside the sparkles mark, not a shader orb.
				renderSemanticIcon(c, "sparkles", IconSize16, secondaryInk(theme))
				kitStatusDot(c, kitStateLoadingColor(theme), true)
			case aiPhaseFailed:
				renderSemanticIcon(c, "exclamationmark.circle", IconSize16, kitStateErrorColor(theme))
			default:
				renderSemanticIcon(c, "sparkles", IconSize16, secondaryInk(theme))
			}
			modeLabel := aiModeLabel(state.AIMode)
			ui.Text(c, i18n.Tf("ai.header", modeLabel)).FontSize(typeBody).FontWeight(600).
				TextColor(theme.Text).SingleLine()
			activeProf := a.ActiveAIProfile()
			profID := activeProf.ID
			if profID == "" {
				profID = activeProf.Provider
			}
			profLabel := fmt.Sprintf("%s / %s", profID, activeProf.Model)
			profile := ui.ButtonBase(c).Padding(space2, space8).Radius(radiusPill).
				Background(tileFill(theme)).Border(space1, hairline(theme)).FocusRing(false)
			profile.Children(func() {
				ui.Row(c).Gap(space4).AlignItems(ui.Center).Children(func() {
					renderSemanticIcon(c, "sparkles", typeMeta, secondaryInk(theme))
					ui.Text(c, profLabel).FontSize(typeMeta).FontWeight(600).TextColor(theme.Text).SingleLine()
				})
			})
			if profile.Clicked() {
				if nextID := nextAIProfileID(cfg.Main.AI, activeProf.ID); nextID != "" {
					_ = a.SelectAIProfile(nextID)
				}
			}
		}

		ui.Spacer(c)
		if state.Phase == engine.PhaseOmnibox {
			// Compact sensitive-TTL countdown pill (click to immediately wipe clipboard).
			if sens := a.SensitiveClipboardState(); sens.Active {
				remSec := int(sens.Remaining.Round(time.Second) / time.Second)
				if remSec < 0 {
					remSec = 0
				}
				ttlLbl := fmt.Sprintf("%ds", remSec)
				ttlBtn := ui.ButtonBase(c).Key("header-sensitive-ttl").Label(ttlLbl).
					Padding(space2, space6).Radius(radiusPill).Background(kitStateWarningColor(theme).Alpha(alphaSubtle)).
					Border(space1, kitStateWarningColor(theme).Alpha(alphaHalf)).FocusRing(false).Shrink(0)
				ttlBtn.Children(func() {
					ui.Row(c).Gap(space4).AlignItems(ui.Center).Children(func() {
						renderSemanticIcon(c, "lock.fill", typeMicro, readableOn(kitStateWarningColor(theme), theme.Text, surfaceBase(theme), minTextContrast))
						ui.Text(c, ttlLbl).FontSize(typeMicro).FontWeight(600).FontFeatures("tnum").
							TextColor(readableOn(kitStateWarningColor(theme), theme.Text, surfaceBase(theme), minTextContrast)).SingleLine()
					})
				})
				if ttlBtn.Clicked() {
					_ = a.ClearSensitiveClipboardNow()
				}
			}
			// Compact neutral Herdr/Agent status micro-chip when browsing other tabs.
			if state.OmniboxTab != config.TabAgent {
				counts := a.agentHeaderLaneCounts()
				if counts.Approval > 0 || counts.Running > 0 {
					dotColor := theme.Success
					lbl := fmt.Sprintf("%d", counts.Running)
					if counts.Approval > 0 {
						dotColor = kitStateWarningColor(theme)
						lbl = fmt.Sprintf("%d", counts.Approval)
					}
					agentBtn := ui.ButtonBase(c).Key("header-agent-pill").Label("Agent "+lbl).
						Padding(space2, space6).Radius(radiusPill).Background(tileFill(theme)).
						Border(space1, hairline(theme)).FocusRing(false).Shrink(0)
					agentBtn.Children(func() {
						ui.Row(c).Gap(space4).AlignItems(ui.Center).Children(func() {
							kitStatusDot(c, dotColor, false)
							ui.Text(c, lbl).FontSize(typeMicro).FontWeight(600).FontFeatures("tnum").TextColor(secondaryInk(theme)).SingleLine()
						})
					})
					if agentBtn.Clicked() {
						a.CloseHubSurface()
						a.Dispatch(engine.Event{Type: engine.EventSwitchTab, Tab: config.TabAgent})
					}
				}
			}
		}
		var chipBuf [2]string
		items := chipBuf[:0]
		if state.Context.AppName != "" {
			items = append(items, state.Context.AppName)
		}
		imeLabel := diag.ActiveInputSource.Name
		if imeLabel == "" {
			imeLabel = diag.ActiveInputSource.ID
		}
		if imeLabel != "" {
			items = append(items, imeLabel)
		}
		if len(items) > 0 {
			kitChipGroup(c, theme, items)
		}
		if state.Phase == engine.PhaseAIStreaming {
			statusText, tone := a.aiCenterPhaseStatus(state)
			kitStatusPill(c, theme, statusText, tone)
		}
	})
}

func nextAIProfileID(aiCfg config.AIConfig, currentID string) string {
	profiles := aiCfg.Profiles
	if len(profiles) == 0 {
		profiles = config.DefaultAIProfiles()
	}
	if len(profiles) == 0 {
		return ""
	}
	idx := 0
	for i, p := range profiles {
		if strings.EqualFold(p.ID, currentID) {
			idx = (i + 1) % len(profiles)
			return profiles[idx].ID
		}
	}
	return profiles[0].ID
}

// renderLeaderTitle names where the Leader is. At the top level that is
// "Leader"; inside a group it is a back button naming the level above —
// the way a macOS navigation bar does — and the group's own name. The button
// does what ⌫ does.
func (a *AppController) renderLeaderTitle(c *ui.Context, theme *ui.Theme, state engine.State) {
	crumbs := state.LeaderBreadcrumbs
	if len(crumbs) == 0 || len(state.LeaderPath) == 0 {
		ui.Text(c, i18n.T("leader.root")).FontSize(typeBody).FontWeight(600).TextColor(theme.Text).SingleLine()
		return
	}
	parent := i18n.T("leader.root")
	if len(crumbs) > 1 {
		parent = i18n.DisplayLabel(crumbs[len(crumbs)-2])
	}
	// The pair is labelled with the whole path ("Leader › Window"), so a
	// screen reader still hears where it is, not just the last level.
	path := append([]string{i18n.T("leader.root")}, crumbs...)
	ui.Row(c).Label(strings.Join(path, " › ")).Gap(space4).AlignItems(ui.Center).Shrink(1).Children(func() {
		back := ui.ButtonBase(c).Key("leader-back").Padding(space2, space6).Radius(radiusChip).FocusRing(false).
			Label(i18n.T("leader.hint.back") + " " + parent)
		if back.Hovered() {
			back.Background(tileFill(theme))
		}
		back.Children(func() {
			ui.Row(c).Gap(space2).AlignItems(ui.Center).Children(func() {
				renderSemanticIcon(c, "chevron.left", typeMeta, secondaryInk(theme))
				ui.Text(c, parent).FontSize(typeLabel).TextColor(secondaryInk(theme)).SingleLine()
			})
		})
		if back.Clicked() {
			a.Dispatch(engine.Event{Type: engine.EventBackspace})
			a.uiState.leaderHandle.RequestFocus(c)
		}
		ui.Text(c, i18n.DisplayLabel(crumbs[len(crumbs)-1])).FontSize(typeBody).FontWeight(600).TextColor(theme.Text).SingleLine().Shrink(1)
	})
}

// renderLeaderView and handleLeaderInput live in leader_dashboard_view.go.

// leaderKeycap renders the letter that triggers a leader node. Neutral on purpose: a 24px
// square carrying an accent fill, an accent border, an accent shadow and accent text stacked
// four layers of the same hue, which read as "washed out blue" and out-shouted the label it was
// annotating. The accent belongs to the selected row, not to every keycap in the grid. This now
// matches kitKeycap's quiet tone, which is the established neutral keycap in the design kit.
func leaderKeycap(c *ui.Context, theme *ui.Theme, key string) {
	kitKeycap(c, theme, key, keyToneQuiet)
}

func (a *AppController) renderOmniboxView(
	c *ui.Context,
	theme *ui.Theme,
	cfg config.ClavisConfig,
	state engine.State,
) {
	profile := appMotionProfile(c, cfg.Main.Appearance)
	if x, y, over := c.Root().PointerPosition(); over {
		a.notePointerPosition(ui.Point{X: x, Y: y})
	}
	if state.OmniboxTab == config.TabAI {
		a.ensureAIUsageRefresh()
	}
	if state.OmniboxTab == config.TabGlossary {
		a.ensureLexiconHitsRefresh()
	}
	if a.uiState.lastPhase != engine.PhaseOmnibox || a.uiState.lastTab != state.OmniboxTab {
		a.uiState.searchHandle.RequestFocus(c)
	}
	vis := a.visibleOmniboxItems(state)
	items := vis.items
	itemIndices := vis.rawIndices
	selectedIdx := max(0, vis.selectedRow)
	defer func() { a.uiState.lastSelectedIdx = selectedIdx }()
	itemIndex := func(row int) int {
		return vis.rawIndex(row)
	}

	escape := func() {
		if a.uiState.isComposing {
			return
		}
		current := a.currentOmniboxState(state)
		if current.Phase == engine.PhaseOmnibox && a.clipboardClearConfirm() {
			a.setClipboardClearConfirm(false)
			a.uiState.searchHandle.RequestFocus(c)
			return
		}
		if current.Phase != engine.PhaseOmnibox || a.handleActionMenuKey(ui.KeyEscape, 0, current) {
			a.uiState.searchHandle.RequestFocus(c)
			return
		}
		if a.ActiveHubSurface() != HubSurfaceNone {
			if a.HasConsoleConfirm() {
				a.CancelConsoleConfirm() // the first Esc cancels the confirmation, the next one leaves the hub
				return
			}
			a.CloseHubSurface()
			a.uiState.searchHandle.RequestFocus(c)
			return
		}
		if current.OmniboxTab == config.TabAgent && a.disarmAgentConfirms() {
			a.uiState.searchHandle.RequestFocus(c)
			return
		}
		if current.OmniboxQuery != "" {
			a.Dispatch(engine.Event{Type: engine.EventUpdateQuery, Query: ""})
			a.uiState.searchHandle.RequestFocus(c)
			return
		}
		if current.OmniboxTab == config.TabClipboard && a.clipboardStatsFilter() != "" {
			a.clipboardStatsMu.Lock()
			a.clipboardStats.filter = ""
			a.clipboardStatsMu.Unlock()
			a.Dispatch(engine.Event{Type: engine.EventUpdateQuery, Query: ""})
			a.uiState.searchHandle.RequestFocus(c)
			return
		}
		if current.OmniboxTab == config.TabAgent && capsuleUI.laneFilter(a) != "" {
			capsuleUI.setLaneFilter(a, "")
			a.uiState.searchHandle.RequestFocus(c)
			return
		}
		if current.OmniboxTab == config.TabAgent && a.agentWorkspaceFilter() != "" {
			a.SetAgentWorkspaceFilter("")
			a.uiState.searchHandle.RequestFocus(c)
			return
		}
		a.Dispatch(engine.Event{Type: engine.EventEscape})
	}
	page := func(key ui.Key, mods ui.Modifiers) bool {
		if a.uiState.isComposing && imeOwnsKey(key, mods) {
			return false
		}
		current := a.currentOmniboxState(state)
		curVis := a.visibleOmniboxItems(current)
		row, ok := a.omniboxPagingTarget(key, mods, max(0, curVis.selectedRow), len(curVis.items))
		if !ok || len(curVis.items) == 0 {
			return ok
		}
		a.mu.Lock()
		a.uiState.armKeyboardSelection()
		if current.OmniboxTab == config.TabAgent {
			a.uiState.agentSelected = row
		}
		a.mu.Unlock()
		a.uiState.listState.ScrollIntoView(row)
		if current.OmniboxTab != config.TabAgent {
			a.Dispatch(engine.Event{Type: engine.EventSelectIndex, Index: curVis.rawIndex(row)})
		}
		return true
	}
	handleKey := func(key ui.Key, mods ui.Modifiers) bool {
		if a.uiState.isComposing && imeOwnsKey(key, mods) {
			return false
		}
		if key == ui.KeyEscape && mods == 0 {
			escape()
			return true
		}
		return page(key, mods) || a.handleOmniboxKey(key, mods, a.currentOmniboxState(state))
	}

	rootCol := ui.Column(c).FillWidth().Grow(1).Padding(space10, space14).Gap(8)
	rootCol.HandleInput(func(ev ui.InputEvent) bool {
		// IME owns unmodified Enter/Tab/arrows/Escape during preedit, and the
		// arbitrated Shift+Tab and Cmd+←/→; other Cmd/Ctrl chords are
		// application shortcuts and must still work.
		return ev.Kind == ui.InputKeyDown && handleKey(ev.Key, ev.Mods)
	})
	if a.ActiveHubSurface() != HubSurfaceNone {
		// Hub views replace the Omnibox search field, so no search IME preedit
		// can be active while a hub surface is shown.
		a.uiState.isComposing = false
	}
	if state.OmniboxTab == config.TabAgent {
		c.OnWindowShortcut(primaryMod(), ui.KeyR, func() { a.AgentRefresh() })
	}

	// Keep the important Omnibox chords alive after a footer/list click moves
	// focus away from the search field. Unmodified navigation remains in the
	// focused editor so the IME can claim it during preedit.
	mods := primaryMod()
	for _, shortcut := range []struct {
		mods ui.Modifiers
		key  ui.Key
	}{
		{mods, ui.KeyEnter},
		{mods, ui.KeyK},
		{mods, ui.KeyI},
		{mods, ui.KeyP},
		{mods, ui.KeyZ},
		{mods, ui.KeyBackspace},
		{mods, ui.KeyDelete},
		{mods | ui.Alt | ui.Shift, ui.KeyBackspace},
		{mods | ui.Alt | ui.Shift, ui.KeyDelete},
		{ui.Shift, ui.KeyEnter},
		{ui.Alt, ui.KeyEnter},
		{mods, ui.Key7},
		{mods, ui.Key8},
	} {
		shortcut := shortcut
		c.OnWindowShortcut(shortcut.mods, shortcut.key, func() {
			// Modified chords remain application-owned during IME preedit.
			a.handleOmniboxKey(shortcut.key, shortcut.mods, a.currentOmniboxState(state))
		})
	}
	// Register window-level ⌘1..9 shortcuts (⌘1..6 tabs or Focus Mode ⌘1..9 rows).
	if !a.uiState.isComposing {
		for _, key := range []ui.Key{ui.Key1, ui.Key2, ui.Key3, ui.Key4, ui.Key5, ui.Key6, ui.Key7, ui.Key8, ui.Key9} {
			key := key
			c.OnWindowShortcut(mods, key, func() {
				if a.uiState.isComposing {
					return
				}
				a.handleOmniboxKey(key, mods, a.currentOmniboxState(state))
			})
		}
	}
	if a.ActiveHubSurface() != HubSurfaceNone {
		c.OnWindowShortcut(mods, ui.KeyR, func() {
			a.refreshActiveHubSources()
		})
	}
	if a.ActiveHubSurface() == HubSurfaceManage {
		// The Console's tab chords: the hub replaces the search field, so no
		// focused field receives ⇧Tab or ⌥1–5 and they are window shortcuts.
		c.OnWindowShortcut(ui.Shift, ui.KeyTab, func() {
			a.handleOmniboxKey(ui.KeyTab, ui.Shift, a.currentOmniboxState(state))
		})
		for _, key := range []ui.Key{ui.Key1, ui.Key2, ui.Key3, ui.Key4, ui.Key5} {
			key := key
			c.OnWindowShortcut(ui.Alt, key, func() {
				a.handleOmniboxKey(key, ui.Alt, a.currentOmniboxState(state))
			})
		}
	}
	// Cmd+←/→ switch tabs from anywhere in the panel (spec §3.1). The
	// focused search field takes them first, as the arrows edit; here they
	// reach a list or footer that has the focus. An IME preedit keeps them.
	for _, key := range []ui.Key{ui.KeyLeft, ui.KeyRight} {
		key := key
		c.OnWindowShortcut(mods, key, func() {
			if a.uiState.isComposing {
				return
			}
			a.handleOmniboxKey(key, mods, a.currentOmniboxState(state))
		})
	}
	// Do not claim Escape while an IME preedit is active: the focused text
	// editor must be able to cancel the candidate composition first.
	if !a.uiState.isComposing {
		c.OnWindowShortcut(0, ui.KeyEscape, escape)
		for _, key := range []ui.Key{ui.KeyHome, ui.KeyEnd, ui.KeyPageUp, ui.KeyPageDown} {
			c.OnWindowShortcut(0, key, func() { page(key, 0) })
		}
	}
	for _, key := range []ui.Key{ui.KeyD, ui.KeyU} {
		c.OnWindowShortcut(ui.Ctrl, key, func() { page(key, ui.Ctrl) })
	}

	rootCol.Children(func() {
		if hub := a.ActiveHubSurface(); hub != HubSurfaceNone {
			switch hub {
			case HubSurfaceStats:
				a.renderStatsHubView(c, theme, cfg)
			case HubSurfaceManage:
				a.renderManagementHubView(c, theme, cfg)
			}
			ui.Divider(c)
			ui.Row(c).FillWidth().Gap(space8).AlignItems(ui.Center).Children(func() {
				hints := []footerHint{
					{keys: modPrefix() + "R", caption: pickLang(i18n.IsChinese(), "刷新", "Refresh")},
					{keys: "esc", caption: pickLang(i18n.IsChinese(), "返回列表", "Back"), drop: 1},
				}
				if hub == HubSurfaceManage {
					// The chords that drive the Console tab strip (consoleChordTab).
					hints = append(hints,
						footerHint{keys: shiftTabLabel(), caption: i18n.T("omnibox.footer.switch_tab"), drop: 2},
						footerHint{keys: altPrefix() + "1–5", caption: i18n.T("console.hint.jump"), drop: 3})
				}
				renderFooterHints(c, theme, fitFooterHints(c, hints, omniboxFooterRoom(c)))
				ui.Spacer(c)
				a.renderOmniboxHubToggles(c, theme)
			})
			return
		}
		query := state.OmniboxQuery
		if state.OmniboxTab == config.TabAI {
			a.renderAIUsageBand(c, theme)
		}
		if state.OmniboxTab == config.TabGlossary {
			a.ensureLexiconHitsRefresh()
			a.ensureLexiconTopWordsRefresh()
			days, err, loaded, _ := a.lexiconHitsSnapshot()
			renderLexiconStatsBandWithRetry(c, theme, days, loaded, err, len(cfg.Glossary.Terms), a.retryLexiconHits)
		}
		searchRow := ui.Row(c).FillWidth().Gap(space8).AlignItems(ui.Center)
		searchRow.Children(func() {
			in := ui.TextInput(c, &query).
				Bind(&a.uiState.searchHandle).
				AutoFocus().
				Search().
				Placeholder(omniboxPlaceholder(state.OmniboxTab)).
				Label(i18n.T("omnibox.search_label")).
				FontSize(typeSearch).
				Grow(1)

			if a.uiState.search.caretEnd {
				// After the completion Tab accepted, typing goes on at its end.
				a.uiState.search.caretEnd = false
				n := utf8.RuneCountInString(query)
				in.SetTextSelection(n, n)
			}

			if query != "" {
				in.TextRanges(ui.TextRange{
					Start:  0,
					End:    utf8.RuneCountInString(query),
					Color:  theme.Text,
					Weight: 500,
				})
			}
			if full, ok := omniboxCompletion(state); ok && query == state.OmniboxQuery {
				drawCompletionGhost(in, theme, query, full[len(query):], typeSearch)
			}

			in.ObserveInput(func(ev ui.InputEvent) {
				switch ev.Kind {
				case ui.InputCompose:
					a.uiState.isComposing = ev.Text != ""
				case ui.InputText, ui.InputCommand:
					a.uiState.isComposing = false
				}
			})

			if !in.Focused() {
				a.uiState.isComposing = false
			} else {
				a.uiState.isComposing = in.Composing()
			}

			// Quick chords (⌥1..⌥9 / Alt+1..9) must be taken before the text
			// editor types the Option+digit character. Also capture ⌘C when no
			// search text is highlighted on Clipboard tab.
			in.HandleInput(func(ev ui.InputEvent) bool {
				if ev.Kind != ui.InputKeyDown {
					return false
				}
				// Tab goes on to OnTextKey: accepting a completion replaces the
				// text the editor holds, which only a TextKey can do.
				if ev.Key == ui.KeyTab && ev.Mods == 0 {
					return false
				}
				if state.OmniboxTab == config.TabClipboard && isPrimaryMod(ev.Mods) && ev.Key == ui.KeyC {
					start, end := in.TextSelection()
					if start == end {
						return a.handleOmniboxKey(ev.Key, ev.Mods, a.currentOmniboxState(state))
					}
					return false
				}
				return handleKey(ev.Key, ev.Mods)
			})

			in.OnTextKey(func(k ui.TextKey) bool {
				if a.uiState.isComposing && imeOwnsKey(k.Key, k.Mods) {
					// The preedit's keys are its own. Taking Enter, the vertical
					// arrows, Tab and Escape keeps them from submitting, moving
					// the focus or closing; the rest go on to the editor.
					switch k.Key {
					case ui.KeyEnter, ui.KeyUp, ui.KeyDown, ui.KeyTab, ui.KeyEscape:
						return true
					}
					return false
				}
				if k.Key == ui.KeyTab && k.Mods == 0 && !a.omniboxActionMenuOpen(state) {
					// The completion follows what the editor holds, which may be
					// ahead of the query the last frame showed.
					if title, ok := omniboxCompletionTitle(state); ok {
						if full, ok := inlineCompletion(k.Text(), title); ok {
							k.SetText(full)
							a.uiState.search.caretEnd = true
							a.Dispatch(engine.Event{Type: engine.EventUpdateQuery, Query: full})
							return true
						}
					}
				}
				return handleKey(k.Key, k.Mods)
			})

			if in.Changed() && query != state.OmniboxQuery {
				a.Dispatch(engine.Event{Type: engine.EventUpdateQuery, Query: query})
			}

			// A quick-route prefix (> ; @ ? : = /) switches what the box
			// searches; the chip names the mode so the prefix isn't magic.
			if icon, label, ok := omniboxRouteMode(state.OmniboxQuery); ok {
				chip(c, theme, icon, label, chipAccent)
			}
			if state.OmniboxTab == config.TabClipboard && strings.TrimSpace(state.OmniboxQuery) != "" {
				if pq := engine.ParseClipboardQuery(state.OmniboxQuery, time.Now()); pq.RegexErr != "" {
					kitStatusPill(c, theme, i18n.T("clipboard.query.invalid_regex"), chipWarning)
				}
			}
			if state.OmniboxTab == config.TabClipboard && a.clipboardFocusMode() {
				if sens := a.SensitiveClipboardState(); sens.Active {
					remSec := max(0, int(sens.Remaining.Round(time.Second)/time.Second))
					kitStatusPill(c, theme, fmt.Sprintf("%ds", remSec), chipWarning)
				}
			}
			a.renderOmniboxHubToggles(c, theme)
		})

		renderClipboardStats := func() {
			if state.OmniboxTab == config.TabAgent {
				a.renderAgentWorkbenchBand(c, theme)
				return
			}
			if state.OmniboxTab != config.TabClipboard {
				return
			}
			a.ensureClipboardStatsRefresh()
			stats, _ := a.clipboardStatsSnapshot()
			renderClipboardStatsBandWithRetry(c, theme, stats, func(kind string) {
				a.clipboardStatsMu.Lock()
				if a.clipboardStats.filter == kind {
					a.clipboardStats.filter = ""
				} else {
					a.clipboardStats.filter = kind
				}
				a.clipboardStatsMu.Unlock()
				a.Dispatch(engine.Event{Type: engine.EventUpdateQuery, Query: state.OmniboxQuery})
			}, a.retryClipboardStats)
		}
		if !a.omniboxActionMenuOpen(state) && capsuleUI.actionMenuShown(a) {
			capsuleUI.setActionMenuShown(a, false)
		}

		if len(items) == 0 {
			renderClipboardStats()
			hasClipboardFilter := state.OmniboxTab == config.TabClipboard && a.clipboardStatsFilter() != ""
			hasAgentLaneFilter := state.OmniboxTab == config.TabAgent && capsuleUI.laneFilter(a) != ""
			hasAgentWSFilter := state.OmniboxTab == config.TabAgent && a.agentWorkspaceFilter() != ""
			hasAgentFilter := hasAgentLaneFilter || hasAgentWSFilter
			hasQuery := strings.TrimSpace(state.OmniboxQuery) != ""
			if state.OmniboxTab == config.TabAgent && a.agentRefreshing() && !hasQuery && !hasAgentFilter {
				kitStateView(c, theme, kitStateLoading, "arrow.clockwise", "正在加载 Agent 会话…", "", nil)
			} else if hasQuery || hasClipboardFilter || hasAgentFilter {
				kitSearchEmptyState(c, theme, omniboxEmptyText(state.OmniboxTab), state.OmniboxQuery, hasClipboardFilter || hasAgentFilter, func() {
					if hasClipboardFilter {
						a.clipboardStatsMu.Lock()
						a.clipboardStats.filter = ""
						a.clipboardStatsMu.Unlock()
					}
					if hasAgentLaneFilter {
						capsuleUI.setLaneFilter(a, "")
					}
					if hasAgentWSFilter {
						a.SetAgentWorkspaceFilter("")
					}
					a.Dispatch(engine.Event{Type: engine.EventUpdateQuery, Query: ""})
					a.uiState.searchHandle.RequestFocus(c)
				})
			} else {
				kitStateView(c, theme, kitStateEmpty, omniboxTabIcon(state.OmniboxTab), omniboxEmptyText(state.OmniboxTab), "", nil)
			}
		} else {
			// Only scroll when the selection left the viewport. Pointer hover
			// and arrow keys inside the visible rows must not move the list:
			// scrolling under a resting pointer makes rows slide beneath it and
			// re-trigger hover, which reads as jitter.
			if a.uiState.lastSelectedIdx != selectedIdx || a.uiState.lastTab != state.OmniboxTab {
				first, last := a.uiState.listState.Visible()
				if first > last || selectedIdx < first || selectedIdx > last {
					a.uiState.listState.ScrollIntoView(selectedIdx)
				}
			}
			a.uiState.listState.Selected = &selectedIdx
			a.uiState.listState.Label = func(row int) string {
				if row >= 0 && row < len(items) {
					return items[row].Title
				}
				return ""
			}

			renderList := func() {
				// ⌥1..⌥9 badges appear while Option (Alt) is held; in Focus Mode
				// ⌘1..⌘9 badges appear while Cmd/Ctrl is held.
				modsHeld := c.Modifiers()
				focusMode := state.OmniboxTab == config.TabClipboard && a.clipboardFocusMode()
				altHeld := cfg.Main.Appearance.ShowKeyHints && modsHeld&ui.Alt != 0
				cmdQuickHeld := cfg.Main.Appearance.ShowKeyHints && focusMode && modsHeld&primaryMod() != 0
				compactClip := state.OmniboxTab == config.TabClipboard &&
					config.NormalizeClipboardRowDensity(cfg.Main.Clipboard.RowDensity) == "compact"
				solidClipSel := state.OmniboxTab == config.TabClipboard &&
					config.NormalizeClipboardSelectionStyle(cfg.Main.Clipboard.SelectionStyle) == "maccy_solid"
				pinPlacement := config.NormalizeClipboardPinPlacement(cfg.Main.Clipboard.PinPlacement)
				pinnedCount, recentCount := 0, 0
				if state.OmniboxTab == config.TabClipboard && (pinPlacement == "top" || pinPlacement == "bottom") {
					for _, it := range items {
						if it.KeyHint == engine.KeyHintPinned {
							pinnedCount++
						} else {
							recentCount++
						}
					}
				}
				showSections := pinnedCount > 0 && recentCount > 0

				prefs := c.Preferences()
				plan := resolveStagePlan(stageInputs{
					Phase:      state.Phase,
					Preset:     cfg.Main.Appearance.VisualPreset,
					Animations: cfg.Main.Appearance.Animations,
					Intensity:  cfg.Main.Appearance.StageIntensity,
					// Clipboard history is a high-frequency list. Keep its rows
					// planar even when the user enables the stage-wide oblique fan so
					// changing the selection cannot re-rasterize resting rows.
					ObliqueRows:        cfg.Main.Appearance.ObliqueRows && state.OmniboxTab != config.TabClipboard,
					Composing:          a.uiState.isComposing,
					ReducedMotion:      prefs.ReduceMotion,
					ReduceTransparency: prefs.ReduceTransparency,
					HighContrast:       prefs.HighContrast,
					// Row fan geometry is renderer-independent. Shader capability is
					// queried inside Draw callbacks, never used to shape rows.
				})
				// The list paints its chosen row in the theme accent. A
				// transparent accent in a scoped theme hands that job to the
				// row, which animates a soft tint instead: a solid accent fill
				// swallowed the accent-colored icon and match highlights.
				ui.Themed(c, rowSelectionTheme(theme)).Background(ui.Transparent).FillWidth().Grow(1).Children(func() {
					previousRow := selectedIdx
					frameNow := clipboardClock().In(time.Local)
					list := stageRowList(c, &a.uiState.listState, plan, len(items), selectedIdx, func(i int) ui.Element {
						if state.OmniboxTab == config.TabClipboard && strings.TrimSpace(state.OmniboxQuery) == "" && a.HasMoreClipboardPages() && len(items) > 0 && i >= len(items)-8 {
							a.LoadNextClipboardPage()
						}
						item := items[i]
						isSelected := i == selectedIdx
						var clipMeta cachedClipboardRowMeta
						var hasClipMeta bool
						rowKey := ""
						if item.Kind == engine.ItemClipboardEntry {
							clipMeta = a.clipboardRowMetaCachedForQuery(item, frameNow, state.OmniboxQuery)
							hasClipMeta = true
							rowKey = clipMeta.rowKey
						} else {
							rowKey = omniboxRowKey(item)
						}

						var sectionHeader string
						if showSections {
							isPinned := item.KeyHint == engine.KeyHintPinned
							prevPinned := i > 0 && items[i-1].KeyHint == engine.KeyHintPinned
							if i == 0 || isPinned != prevPinned {
								if isPinned {
									sectionHeader = i18n.Tf("clipboard.section.pinned", pinnedCount)
								} else {
									sectionHeader = i18n.Tf("clipboard.section.recent", recentCount)
								}
							}
						}

						buildInnerRow := func() ui.Element {
							isClipMedia := item.Kind == engine.ItemClipboardEntry && item.ClipboardMedia != nil && item.ClipboardMedia.IsMedia()
							row := ui.Row(c).Key(rowKey).FillWidth().Radius(radiusRow).AlignItems(ui.Center)
							if compactClip {
								if isClipMedia {
									row.MinHeight(clipboardCompactImageRowHeight).Padding(space4, space8).Gap(space8)
								} else {
									row.MinHeight(clipboardCompactTextRowHeight).Padding(space4, space8).Gap(space8)
								}
							} else if state.OmniboxTab == config.TabClipboard {
								row.MinHeight(clipboardComfortableRowHeight).Padding(space6, space8).Gap(space10)
							} else {
								row.Padding(space6, space8).Gap(space10)
							}

							fill, bar := ui.Transparent, ui.Transparent
							titleInk := theme.Text
							metaInk := secondaryInk(theme)
							pinInk := secondaryInk(theme)
							if isSelected {
								if solidClipSel {
									fill = ui.RGB(10, 132, 255)
									titleInk = ui.RGB(255, 255, 255)
									metaInk = ui.RGBA(255, 255, 255, 0.82)
									pinInk = ui.RGB(255, 255, 255)
								} else {
									fill, bar = rowSelectionFill(theme), rowSelectionBar(theme)
								}
							}
							if state.OmniboxTab != config.TabClipboard {
								if selAnim := profile.selectionAnimation(); selAnim.Duration > 0 {
									fill = row.AnimateColor("row-sel", fill, selAnim)
									bar = row.AnimateColor("row-bar", bar, selAnim)
								}
							}
							row.Background(fill).Border(space1, ui.Transparent)
							if bar.A > 0 {
								row.Draw(func(p *ui.Painter, r ui.Rect) {
									p.Fill(rowSelectionBarRect(r), bar, rowSelectionBarWidth/2)
								})
							}

							row.Children(func() {
								if hasClipMeta && a.IsClipboardBatchSelected(item.ClipboardID) {
									ui.Box(c).Size(16, 16).Radius(radiusChip).Background(theme.Accent).Center().Shrink(0).Children(func() {
										renderSemanticIcon(c, "checkmark", 10, ui.RGB(255, 255, 255))
									})
								}
								if state.OmniboxTab == config.TabAgent {
									sessions, _ := a.cachedAgentData()
									renderAgentRowLeading(c, theme, item, sessions)
								} else if hasClipMeta {
									a.renderClipboardRowLeadingIconStyled(c, theme, item, clipMeta, compactClip, isClipMedia, isSelected && solidClipSel)
								} else {
									a.renderOmniboxRowLeadingIcon(c, theme, item)
								}

								if compactClip && !isClipMedia && hasClipMeta {
									titleStr := clipMeta.compactTitle
									if titleStr == "" {
										titleStr = item.Title
									}
									ui.Row(c).Grow(1).Shrink(1).MinWidth(0).AlignItems(ui.Center).Children(func() {
										if len(item.MatchedIndices) == 0 {
											ui.Text(c, titleStr).FontSize(typeBody).FontWeight(500).TextColor(titleInk).SingleLine().Shrink(1)
										} else {
											spans := buildHighlightedSpans(titleStr, item.MatchedIndices, matchMark(theme), titleInk)
											ui.RichText(c, spans...).FontSize(typeBody).FontWeight(500).SingleLine().Shrink(1)
										}
									})
									ui.Row(c).Gap(space4).AlignItems(ui.Center).Shrink(0).Children(func() {
										if item.KeyHint == engine.KeyHintPinned {
											renderSemanticIcon(c, "pin.fill", typeMicro, pinInk)
										}
										if clipMeta.compactMeta != "" {
											ui.Text(c, clipMeta.compactMeta).FontSize(typeMicro).TextColor(metaInk).SingleLine()
										}
									})
								} else {
									ui.Column(c).Grow(1).Shrink(1).MinWidth(0).Gap(1).Children(func() {
										ui.Row(c).FillWidth().Gap(space6).AlignItems(ui.Center).Children(func() {
											// One weight whether chosen or not: a bolder chosen title
											// re-measures and shifts its ellipsis as hover moves.
											if len(item.MatchedIndices) == 0 {
												ui.Text(c, item.Title).FontSize(typeBody).FontWeight(500).TextColor(titleInk).SingleLine().Shrink(1)
											} else {
												spans := buildHighlightedSpans(item.Title, item.MatchedIndices, matchMark(theme), titleInk)
												ui.RichText(c, spans...).FontSize(typeBody).FontWeight(500).SingleLine().Shrink(1)
											}
											if item.Kind == engine.ItemClipboardEntry && item.KeyHint == engine.KeyHintPinned {
												renderSemanticIcon(c, "pin.fill", typeMeta, pinInk)
											}
										})
										subtitle := item.Subtitle
										if hasClipMeta {
											subtitle = clipMeta.subtitle
										}
										if subtitle != "" {
											ui.Text(c, subtitle).FontSize(typeMeta).TextColor(metaInk).SingleLine()
										}
									})
								}

								if cfg.Main.Appearance.ShowKeyHints && item.KeyHint != "" && item.KeyHint != engine.KeyHintPinned {
									keyHint(c, theme, item.KeyHint, "", keyToneNeutral)
								}
								if state.OmniboxTab == config.TabGlossary && item.Kind == engine.ItemGlossaryTerm {
									words, _, _ := a.lexiconTopWordsSnapshot()
									uses, maxUse := lexiconTopWordMap(words)
									if use := uses[item.Title]; maxUse > 0 && use > 0 {
										width := lexiconMicrobarWidth(use, maxUse)
										color := lexiconMicrobarColor(use, maxUse)
										ui.Box(c).Width(width).Height(4).Radius(radius2).Background(color).Shrink(0)
									}
								}
								if cmdQuickHeld && i < 9 {
									keyHint(c, theme, modPrefix()+strconv.Itoa(i+1), "", keyToneAccent)
								} else if altHeld && i < 9 {
									keyHint(c, theme, quickIndexLabel(i), "", keyToneAccent)
								}
							})

							// Pointer hover selects the row so the preview follows the
							// mouse immediately; the row is confirmed only by a click,
							// Enter or an explicit action.
							if row.Hovered() {
								x, y, _ := c.Root().PointerPosition()
								if state.OmniboxTab == config.TabAgent {
									a.mu.Lock()
									a.uiState.agentSelected = i
									a.mu.Unlock()
								}
								a.hoverSelect(itemIndex(i), ui.Point{X: x, Y: y})
							}

							if item.Kind == engine.ItemClipboardEntry {
								capturedItem := item
								capturedRawIdx := itemIndex(i)
								row.ContextMenu(func(m *ui.Menu) {
									for _, spec := range engine.AvailableItemActionsWithConfig(capturedItem, a.Config()) {
										actionID := spec.ID
										if m.Item(spec.Label).Chosen() {
											a.SelectIndex(capturedRawIdx)
											a.triggerOmniboxActionSpec(capturedItem, actionID)
										}
									}
								})
							}
							if row.RowDoubleClicked() {
								a.SelectIndex(itemIndex(i))
								if state.OmniboxTab == config.TabAgent {
									_ = a.agentItemAction(item)
								} else {
									a.Dispatch(engine.Event{Type: engine.EventConfirmSelection})
								}
							} else if row.RowClicked() {
								a.SelectIndex(itemIndex(i))
								if state.OmniboxTab == config.TabAgent {
									a.mu.Lock()
									a.uiState.agentSelected = i
									a.mu.Unlock()
									_ = a.agentItemAction(item)
									return row
								}
								// Clipboard rows use Maccy semantics: a click pastes; pinning is
								// available only through the explicit action menu.
								if item.Kind == engine.ItemClipboardEntry {
									a.Dispatch(engine.Event{Type: engine.EventActivateClipboardItem})
								} else {
									a.uiState.searchHandle.RequestFocus(c)
								}
							}
							return row
						}
						if sectionHeader != "" {
							return ui.Column(c).FillWidth().Gap(space2).Children(func() {
								ui.Text(c, sectionHeader).Height(18).FontSize(typeMicro).FontWeight(600).
									TextColor(theme.TextMuted).Padding(space2, space6).SingleLine()
								_ = buildInnerRow()
							})
						}
						return buildInnerRow()
					}).FillWidth().Grow(1)

					if list.Changed() && selectedIdx >= 0 && selectedIdx < len(items) && selectedIdx != previousRow {
						if state.OmniboxTab == config.TabAgent {
							a.mu.Lock()
							a.uiState.agentSelected = selectedIdx
							a.mu.Unlock()
						}
						a.SelectIndex(itemIndex(selectedIdx))
					}
					if list.Submitted() {
						if state.OmniboxTab == config.TabAgent && selectedIdx >= 0 && selectedIdx < len(items) {
							_ = a.agentItemAction(items[selectedIdx])
						} else if itemIndices != nil {
							if selectedIdx >= 0 && selectedIdx < len(items) {
								a.Dispatch(engine.Event{Type: engine.EventSelectAndConfirmIndex, Index: itemIndex(selectedIdx)})
							}
						} else {
							a.Dispatch(engine.Event{Type: engine.EventConfirmSelection})
						}
					}
				})
			}

			// Side-by-side split: results list on the left, rich preview on the right.
			// Derive preview from the visible list (which includes Agent rows and
			// kind-filtered Clipboard rows) rather than raw state.OmniboxItems.
			var previewItem engine.OmniboxItem
			var hasPreview bool
			if selectedIdx >= 0 && selectedIdx < len(items) {
				previewItem, hasPreview = previewableOmniboxItem(items[selectedIdx])
			}
			if !hasPreview || previewItem.ClipboardMedia == nil || !previewItem.ClipboardMedia.IsMedia() {
				// Media zoom/pan is scoped to the selected media candidate; never
				// leak it through a text candidate or a later selection.
				a.uiState.mediaPreview = mediaPreviewState{}
			}
			if hasPreview && a.previewPaneVisible(cfg) {
				// The list and the preview share the body at a divider the
				// user drags (or moves with the arrows once focused); a double
				// click restores the default. Each pane keeps a little air
				// from the 1px line between them.
				pct := a.previewListPercentForTab(string(state.OmniboxTab))
				defaultReset := defaultPreviewListPercent
				if state.OmniboxTab == config.TabClipboard {
					defaultReset = defaultClipboardPreviewListPercent
				}
				reversed := state.OmniboxTab == config.TabClipboard && a.clipboardSplitReversed()
				ui.Box(c).FillWidth().Grow(1).MinHeight(0).Children(func() {
					listPane := func() {
						ui.Column(c).Fill().Padding(space0, space8, space0, space0).Gap(space4).Children(func() {
							renderClipboardStats()
							renderList()
						})
					}
					previewPane := func() {
						ui.Column(c).Fill().Padding(space0, space4, space4, space10).Children(func() {
							a.renderOmniboxPreviewCard(c, theme, state, previewItem)
						})
					}
					var split ui.Element
					if reversed {
						split = ui.SplitPercent(c, &pct, previewPane, listPane).Fill().SplitReset(100 - defaultReset)
					} else {
						split = ui.SplitPercent(c, &pct, listPane, previewPane).Fill().SplitReset(defaultReset)
					}
					a.renderPreviewDividerState(c, theme, &pct)
					if split.Changed() {
						a.setPreviewListPercent(pct)
					}
				})
			} else {
				renderClipboardStats()
				renderList()
			}
		}

		a.renderClipboardBatchDiffOverlay(c, theme)
		a.renderPasteStackBar(c, theme)

		ui.Divider(c)
		ui.Row(c).FillWidth().Gap(space12).AlignItems(ui.Center).Children(func() {
			if state.OmniboxTab == config.TabClipboard {
				if batchIDs := a.ClipboardBatchSelection(); len(batchIDs) > 0 {
					a.renderClipboardBatchFooter(c, theme, batchIDs)
					return
				}
			}
			if a.clipboardClearConfirm() && state.OmniboxTab == config.TabClipboard {
				unpinnedCount, pinnedCount := 0, 0
				for _, entry := range state.ClipboardEntries {
					if entry.IsPinned {
						pinnedCount++
					} else {
						unpinnedCount++
					}
				}
				ui.Text(c, i18n.Tf("clipboard.clear.confirm_prompt", unpinnedCount, pinnedCount)).
					Key("clipboard-clear-confirm-msg").FontSize(typeMeta).FontWeight(600).TextColor(theme.Text).SingleLine().Grow(1)
				cancelBtn := ui.Button(c, i18n.T("clipboard.clear.cancel_btn")).Key("clipboard-clear-cancel").Padding(space2, space8)
				cancelBtn.AutoFocus()
				if cancelBtn.Clicked() {
					a.setClipboardClearConfirm(false)
					a.uiState.searchHandle.RequestFocus(c)
				}
				confirmBtn := ui.ButtonBase(c).Key("clipboard-clear-confirm").Label(i18n.T("clipboard.clear.confirm_btn")).
					Padding(space2, space8).Radius(radiusChip).Background(kitStateErrorColor(theme)).FocusRing(false)
				confirmBtn.Children(func() {
					ui.Text(c, i18n.T("clipboard.clear.confirm_btn")).FontSize(typeMeta).FontWeight(600).
						TextColor(ui.RGB(255, 255, 255)).SingleLine()
				})
				if confirmBtn.Clicked() {
					_ = a.ClearUnpinnedClipboardHistory()
					a.uiState.searchHandle.RequestFocus(c)
				}
				return
			}
			if _, delTitle, hasUndo := a.PendingClipboardDelete(); hasUndo && state.OmniboxTab == config.TabClipboard {
				ui.Text(c, i18n.Tf("clipboard.undo.deleted", delTitle)).
					Key("clipboard-undo-msg").FontSize(typeMeta).TextColor(theme.Text).SingleLine().Grow(1)
				if ui.Button(c, i18n.T("clipboard.undo.action")).Key("clipboard-undo-btn").Padding(space2, space8).Clicked() {
					a.UndoSoftDeleteClipboardItem()
					a.uiState.searchHandle.RequestFocus(c)
				}
				return
			}

			prefix := modPrefix()
			a.renderOmniboxFooterHints(c, theme, cfg, state, items, selectedIdx)
			ui.Spacer(c)

			a.renderOmniboxFooterFrameToggle(c, theme, "eye", prefix+i18n.T("omnibox.footer.preview"),
				a.previewPaneVisible(cfg), func() {
					capsuleUI.togglePreview(a, cfg.Main.Appearance.ShowPreviewPane)
					a.uiState.searchHandle.RequestFocus(c)
				})
			// The label already carries the shortcut (⌘K); the icon names
			// the function — a "more actions" ellipsis, not the ⌘ key again.
			a.renderOmniboxFooterFrameToggle(c, theme, "ellipsis", prefix+i18n.T("omnibox.footer.actions"),
				a.omniboxActionMenuOpen(state), func() {
					a.toggleOmniboxActionMenu()
					a.uiState.searchHandle.RequestFocus(c)
				})
		})

		if a.omniboxActionMenuOpen(state) {
			a.renderOmniboxActionMenu(c, theme, state)
		}
	})
}

// renderPreviewDividerState overlays the SplitPercent divider with the
// specification's 8pt hit target and delayed hover treatment. The underlying
// MyGo split remains the source of drag/reset behavior and pointer capture.
func (a *AppController) renderPreviewDividerState(c *ui.Context, theme *ui.Theme, pct *float32) {
	width, _ := c.Size()
	splitWidth := width - 2*space14
	if splitWidth <= 0 {
		return
	}
	dividerX := splitWidth * *pct / 100
	if dividerX < 0 || dividerX > splitWidth {
		return
	}
	hit := ui.Box(c).Absolute().Left(dividerX - space4).Top(0).Width(space8).FillHeight()
	hovered := hit.Hovered()
	_, _, dragging := hit.Dragged()
	dragging = dragging || a.uiState.previewDividerDragging
	now := c.Now()
	if hovered {
		if a.uiState.previewDividerHoverSince.IsZero() {
			a.uiState.previewDividerHoverSince = now
		}
		if now.Sub(a.uiState.previewDividerHoverSince) >= 150*time.Millisecond {
			a.uiState.previewDividerHot = true
		}
	} else if !dragging {
		a.uiState.previewDividerHoverSince = time.Time{}
		a.uiState.previewDividerHot = false
	}
	if dragging {
		a.uiState.previewDividerHot = true
	}
	if a.uiState.previewDividerHot != a.uiState.previewDividerLastHot {
		a.uiState.previewDividerRun++
		a.uiState.previewDividerLastHot = a.uiState.previewDividerHot
	}
	normal := ui.RGBA(0, 0, 0, 0.09)
	if theme.Dark {
		normal = ui.RGBA(255, 255, 255, 0.11)
	}
	progress := float32(0)
	if a.uiState.previewDividerRun > 0 {
		frames := []ui.Keyframe{{At: 0, Value: 1}, {At: 100 * time.Millisecond, Value: 0, Ease: ui.EaseOut}}
		if a.uiState.previewDividerHot {
			frames = []ui.Keyframe{{At: 0, Value: 0}, {At: 100 * time.Millisecond, Value: 1, Ease: ui.EaseOut}}
		}
		progress = hit.Keyframes("preview-divider-hover", frames, ui.KeyframeOptions{Run: a.uiState.previewDividerRun})
	}
	lineWidth := float32(1) + progress
	lineColor := mixColor(normal, previewDividerAccent(0.55), progress)
	if dragging {
		lineWidth = 2
		lineColor = previewDividerAccent(1)
	}
	cursor := ui.CursorResizeEW
	if *pct <= minPreviewListPercent {
		cursor = ui.CursorResizeE
	} else if *pct >= maxPreviewListPercent {
		cursor = ui.CursorResizeW
	}
	hit.Cursor(cursor).PassThrough()
	if hit.Pressed() {
		a.uiState.previewDividerDragging = true
	}
	if a.uiState.previewDividerDragging && !hit.Pressed() {
		a.uiState.previewDividerDragging = false
	}
	hit.DrawOver(func(p *ui.Painter, r ui.Rect) {
		if progress <= 0 && !dragging {
			return
		}
		p.Fill(ui.Rect{X: r.X + space4 - lineWidth/2, Y: r.Y, W: lineWidth, H: r.H}, lineColor, 0)
	})
}

func previewDividerAccent(alpha float32) ui.Color {
	return ui.RGBA(10, 132, 255, alpha)
}

func renderAgentRowBadge(c *ui.Context, theme *ui.Theme, item engine.OmniboxItem, sessions []agentsession.Session) {
	label := ""
	paneLabel := ""
	if session, ok := agentSessionForItem(item, sessions); ok {
		label = agentProviderLabel(session.Provider)
		paneLabel = strings.TrimSpace(session.PaneID)
	} else if strings.HasPrefix(item.UtilityValue, "agent-command:") {
		label = "命令"
	} else if strings.HasPrefix(item.UtilityValue, "agent-diagnostic") {
		label = "诊断"
	}
	if label == "" {
		return
	}
	ui.Box(c).Padding(space1, space4).Radius(radius4).Background(tileFill(theme)).Border(space1, hairline(theme)).Shrink(0).Children(func() {
		ui.Text(c, label).FontSize(typeMicro).FontWeight(600).TextColor(secondaryInk(theme)).SingleLine()
	})
	if paneLabel != "" {
		ui.Box(c).Padding(space1, space4).Radius(radius4).Background(tileFill(theme)).Border(space1, hairline(theme)).Shrink(0).Children(func() {
			ui.Text(c, paneLabel).Font("monospace").FontSize(typeMicro).TextColor(theme.TextMuted).SingleLine()
		})
	}
}

// renderOmniboxFooterHints names what the keys do to the chosen row rather
// than listing every shortcut: its primary (↵) and secondary (⌘↵) actions,
// then the ⌥-number quick select. The rest lives in the ⌘K action menu.
// Last comes what the Tab arbitration leaves the field: "Tab Complete"
// while the query shows a completion, "⇧Tab Switch tab" otherwise. When the
// row would not fit beside the footer toggles, the quick select gives way
// first, then the secondary action; a truncated caption helps no one.
func (a *AppController) renderOmniboxFooterHints(c *ui.Context, theme *ui.Theme, cfg config.ClavisConfig, state engine.State, items []engine.OmniboxItem, selectedIdx int) {
	_, completing := omniboxCompletion(state)
	tab := searchTabHint(completing)
	tab.drop = 1
	if state.OmniboxTab == config.TabAgent {
		var hints []footerHint
		if selectedIdx >= 0 && selectedIdx < len(items) {
			hints = append(hints, agentItemFooterHints(items[selectedIdx], a.agentRefreshRetryable())...)
		} else {
			refreshCaption := "Refresh"
			if i18n.IsChinese() {
				refreshCaption = "刷新"
			}
			hints = append(hints, footerHint{keys: modPrefix() + "R", caption: refreshCaption, drop: 0})
		}
		if cfg.Main.Appearance.ShowKeyHints && len(items) > 1 {
			tone := keyToneNeutral
			if c.Modifiers()&ui.Alt != 0 {
				tone = keyToneAccent
			}
			hints = append(hints, footerHint{keys: altPrefix() + "1–9", caption: i18n.T("omnibox.footer.quick_select"), tone: tone, drop: 3})
		}
		hints = append(hints, tab)
		if len(items) == 0 {
			hints = append(hints, footerHint{keys: "esc", caption: i18n.T("omnibox.footer.close"), drop: 2})
		}
		renderFooterHints(c, theme, fitFooterHints(c, hints, omniboxFooterRoom(c)))
		return
	}
	selected, ok := selectedOmniboxItem(state)
	if selectedIdx >= 0 && selectedIdx < len(items) {
		selected, ok = items[selectedIdx], true
	}
	if !ok {
		renderFooterHints(c, theme, []footerHint{tab, {keys: "esc", caption: i18n.T("omnibox.footer.close")}})
		return
	}
	var hints []footerHint
	for i, spec := range engine.AvailableItemActionsWithConfig(selected, cfg) {
		if i >= 2 {
			break
		}
		hints = append(hints, footerHint{keys: adaptActionShortcut(spec.Shortcut), caption: spec.Label, drop: 2 * i})
	}
	if cfg.Main.Appearance.ShowKeyHints && len(items) > 1 {
		tone := keyToneNeutral
		if c.Modifiers()&ui.Alt != 0 {
			tone = keyToneAccent
		}
		hints = append(hints, footerHint{keys: altPrefix() + "1–9", caption: i18n.T("omnibox.footer.quick_select"), tone: tone, drop: 3})
	}
	hints = append(hints, tab)
	renderFooterHints(c, theme, fitFooterHints(c, hints, omniboxFooterRoom(c)))
}

// omniboxFooterRoom is the width the footer leaves its hints: the window
// less the panel's side padding (space14), the preview and actions toggles
// (kitIconButton: space8 padding, a 16pt icon, space4, the label, 1px
// border) and the space12 gaps around the spacer between them.
func omniboxFooterRoom(c *ui.Context) float32 {
	w, _ := c.Size()
	room := w - 2*space14 - 3*space12
	for _, label := range []string{i18n.T("omnibox.footer.preview"), i18n.T("omnibox.footer.actions")} {
		lw, _ := c.MeasureText(0, ui.Span{Text: modPrefix() + label, Size: typeMeta})
		room -= 2*space8 + IconSize16 + space4 + lw + 2*space1
	}
	return room
}

// omniboxRouteMode names the search mode a quick-route prefix selects, for
// the chip beside the search field.
func omniboxRouteMode(query string) (icon, label string, ok bool) {
	prefix, _, routed := engine.ParseOmniboxPrefix(query)
	if !routed {
		return "", "", false
	}
	switch prefix {
	case '>':
		return "command", i18n.T("omnibox.mode.command"), true
	case ';':
		return "text.badge.plus", i18n.T("omnibox.mode.snippets"), true
	case '@':
		return "doc.on.clipboard", i18n.T("omnibox.mode.clipboard"), true
	case '?':
		return "sparkles", i18n.T("omnibox.mode.ai"), true
	case ':':
		return "face.smiling", i18n.T("omnibox.mode.emoji"), true
	case '=':
		return "calculator", i18n.T("omnibox.mode.calc"), true
	case '/':
		return "wand.and.stars", i18n.T("omnibox.mode.prompts"), true
	case '#':
		return "bolt", pickLang(i18n.IsChinese(), "快速跳转", "Quick Jump"), true
	}
	return "", "", false
}

// renderOmniboxFooterFrameToggle renders a small footer toggle button.
func (a *AppController) renderOmniboxFooterFrameToggle(
	c *ui.Context,
	theme *ui.Theme,
	icon string,
	label string,
	active bool,
	onClick func(),
) {
	kitIconButton(c, theme, icon, active, label, onClick)
}

func (a *AppController) renderClipboardRowLeadingIconStyled(
	c *ui.Context,
	theme *ui.Theme,
	item engine.OmniboxItem,
	meta cachedClipboardRowMeta,
	compact bool,
	isMedia bool,
	solidSel bool,
) {
	if m := item.ClipboardMedia; m != nil && m.ThumbPath != "" {
		if bmp := a.ThumbBitmap(m.ThumbPath); bmp != nil {
			h := rowLeadingSlot
			if compact && isMedia {
				h = 30
			}
			ui.Image(c, bmp).Size(rowLeadingSlot, h).Fit(ui.Cover).Radius(radiusTile).Shrink(0)
			return
		}
	}
	if meta.hasSwatch {
		sz := rowLeadingSlot
		if compact && !isMedia {
			sz = clipboardCompactIconSize
		}
		ui.Box(c).Size(rowLeadingSlot, sz).Center().Shrink(0).Children(func() {
			ColorSwatch3D(c, item.ClipboardContent, sz, effectiveSpatialAppearance(c, a.Config().Main.Appearance)).Border(1, hairline(theme))
		})
		return
	}
	if compact && !isMedia {
		ink := secondaryInk(theme)
		if solidSel {
			ink = ui.RGB(255, 255, 255)
		}
		ui.Box(c).Size(rowLeadingSlot, clipboardCompactIconSize).Center().Shrink(0).Children(func() {
			renderSemanticIcon(c, meta.iconName, 14, ink)
		})
		return
	}
	ui.Box(c).Size(rowLeadingSlot, rowLeadingSlot).Center().Shrink(0).Children(func() {
		iconTile(c, theme, meta.iconName, false)
	})
}

func clipboardItemMatchesFilter(item engine.OmniboxItem, filter string) bool {
	f := strings.ToLower(strings.TrimSpace(filter))
	if f == "" || f == "all" {
		return true
	}
	if f == "pinned" {
		return item.KeyHint == engine.KeyHintPinned
	}
	return engine.ClipboardCategoryMatches(
		engine.ClipboardItemCategory(item),
		item.ClipboardMedia != nil && item.ClipboardMedia.IsMedia(),
		f,
	)
}

// renderOmniboxRowLeadingIcon draws a row's leading glyph at one fixed tile
// size, so titles align whatever the item: media thumbnails and app icons
// show as they are, a hex color shows as its own swatch, clipboard text gets
// a content-type icon, everything else its semantic icon in a neutral tile.
// Tiles stay neutral on the chosen row too: the selection bar carries it.
func (a *AppController) renderOmniboxRowLeadingIcon(c *ui.Context, theme *ui.Theme, item engine.OmniboxItem) {
	slot := func(body func()) {
		ui.Box(c).Size(rowLeadingSlot, rowLeadingSlot).Center().Shrink(0).Children(body)
	}
	switch item.Kind {
	case engine.ItemClipboardEntry:
		// Images are the content: a thumbnail filling the whole slot tells
		// them apart at a glance (it was the 26px icon tile's size).
		if m := item.ClipboardMedia; m != nil && m.ThumbPath != "" {
			if bmp := a.ThumbBitmap(m.ThumbPath); bmp != nil {
				ui.Image(c, bmp).Size(rowLeadingSlot, rowLeadingSlot).Fit(ui.Cover).Radius(radiusTile).Shrink(0)
				return
			}
		}
		if _, ok := parseHexSwatch(item.ClipboardContent); ok {
			ColorSwatch3D(c, item.ClipboardContent, rowLeadingSlot, effectiveSpatialAppearance(c, a.Config().Main.Appearance)).Border(1, hairline(theme))
			return
		}
		icon := item.Icon
		if item.ClipboardMedia == nil || item.ClipboardMedia.Kind == "" {
			icon = clipboardContentIcon(item.ClipboardContent, item.Icon)
		}
		slot(func() { iconTile(c, theme, icon, false) })

	case engine.ItemInstalledApp:
		if bmp := a.AppIconBitmapAsync(item.AppPath); bmp != nil {
			slot(func() { ui.Image(c, bmp).Size(24, 24).Radius(radiusChip) })
			return
		}
		iconName := item.Icon
		if iconName == "" {
			iconName = "app.badge"
		}
		slot(func() { iconTile(c, theme, iconName, false) })

	case engine.ItemEmoji:
		glyph := strings.TrimSpace(item.UtilityValue)
		if glyph != "" {
			slot(func() {
				ui.Box(c).Size(rowIconTile, rowIconTile).Radius(radiusTile).Center().Background(tileFill(theme)).Children(func() {
					ui.Text(c, glyph).FontSize(typeGlyph).SingleLine()
				})
			})
			return
		}
		slot(func() { iconTile(c, theme, "face.smiling", false) })

	default:
		iconName := fallbackActionIcon(item.Icon, item.Title, item.Subtitle)
		slot(func() { iconTile(c, theme, iconName, false) })
	}
}

func omniboxRowKey(item engine.OmniboxItem) string {
	return "omnibox-row:" + item.ID
}

// rowSelectionTheme is the theme the Omnibox list builds with: the accent
// the list would paint its chosen row with is made transparent so the row
// draws its own soft, animated tint (see renderOmniboxView), and text on the
// chosen row keeps the regular text color.
func rowSelectionTheme(theme *ui.Theme) *ui.Theme {
	t := *theme
	t.Accent = ui.Transparent
	t.InactiveAccent = ui.Transparent
	t.AccentText = theme.Text
	return &t
}

func (a *AppController) omniboxPagingTarget(key ui.Key, mods ui.Modifiers, selected, count int) (int, bool) {
	direction := 1
	halfPage := mods == ui.Ctrl
	switch {
	case key == ui.KeyHome && mods == 0:
		return 0, true
	case key == ui.KeyEnd && mods == 0:
		return max(0, count-1), true
	case key == ui.KeyPageUp && mods == 0, key == ui.KeyU && halfPage:
		direction = -1
	case key == ui.KeyPageDown && mods == 0, key == ui.KeyD && halfPage:
	default:
		return 0, false
	}
	first, last := a.uiState.listState.Visible()
	step := last - first + 1
	if halfPage {
		step /= 2
	}
	return max(0, min(selected+direction*max(1, step), count-1)), true
}

func (a *AppController) handleOmniboxKey(key ui.Key, mods ui.Modifiers, state engine.State) bool {
	if hub := a.ActiveHubSurface(); hub != HubSurfaceNone {
		if handled, pass := a.handleHubKey(hub, key, mods); !pass {
			return handled
		}
	}
	vis := a.visibleOmniboxItems(state)

	if state.OmniboxTab == config.TabAgent {
		switch {
		case (key == ui.KeyDown && mods == 0) || (key == ui.KeyN && mods == ui.Ctrl):
			if len(vis.items) == 0 {
				return true
			}
			idx := (vis.selectedRow + 1) % len(vis.items)
			a.mu.Lock()
			a.uiState.armKeyboardSelection()
			a.uiState.agentSelected = idx
			a.mu.Unlock()
			a.uiState.listState.ScrollIntoView(idx)
			a.SelectIndex(idx)
			return true
		case (key == ui.KeyUp && mods == 0) || (key == ui.KeyP && mods == ui.Ctrl):
			if len(vis.items) == 0 {
				return true
			}
			idx := (vis.selectedRow - 1 + len(vis.items)) % len(vis.items)
			a.mu.Lock()
			a.uiState.armKeyboardSelection()
			a.uiState.agentSelected = idx
			a.mu.Unlock()
			a.uiState.listState.ScrollIntoView(idx)
			a.SelectIndex(idx)
			return true
		case (key == ui.KeyEnter && mods == 0) || (key == ui.KeyEnter && isPrimaryMod(mods)):
			if vis.selectedRow >= 0 && vis.selectedRow < len(vis.items) {
				return a.agentItemAction(vis.items[vis.selectedRow])
			}
			return true
		}
	}
	// The contextual action menu takes navigation keys while it is open.
	if a.handleActionMenuKey(key, mods, state) {
		return true
	}

	// Direct row quick-select: ⌥1..⌥9 copies the row, ⌥⌘1..⌥⌘9 runs the secondary action.
	if mods == ui.Alt {
		if idx, ok := rowQuickKeyIndex(key); ok {
			if state.OmniboxTab == config.TabAgent {
				if idx < len(vis.items) {
					a.mu.Lock()
					a.uiState.agentSelected = idx
					a.mu.Unlock()
					return a.agentItemAction(vis.items[idx])
				}
				return true
			}
			if idx < len(vis.items) {
				a.Dispatch(engine.Event{Type: engine.EventSelectAndConfirmIndex, Index: vis.rawIndex(idx)})
				return true
			}
			if vis.filtered {
				return true
			}
		}
	}
	if mods == (ui.Alt|primaryMod()) || mods == (ui.Alt|ui.Cmd) || mods == (ui.Alt|ui.Ctrl) {
		if idx, ok := rowQuickKeyIndex(key); ok {
			if state.OmniboxTab == config.TabAgent {
				if idx < len(vis.items) {
					a.mu.Lock()
					a.uiState.agentSelected = idx
					a.mu.Unlock()
					return a.agentItemAction(vis.items[idx])
				}
				return true
			}
			if idx < len(vis.items) {
				a.Dispatch(engine.Event{
					Type:      engine.EventSelectAndConfirmIndex,
					Index:     vis.rawIndex(idx),
					Secondary: true,
				})
				return true
			}
			if vis.filtered {
				return true
			}
		}
	}

	// Tab, Shift+Tab and Cmd+←/→: IME preedit > inline completion > tab
	// navigation. The focused search field accepts a completion itself
	// (OnTextKey); this path serves the field after a footer or list click.
	full, completing := omniboxCompletion(state)
	switch arbitrateSearchKey(key, mods, a.uiState.isComposing, completing) {
	case searchKeyIME:
		return false
	case searchKeyAccept:
		a.Dispatch(engine.Event{Type: engine.EventUpdateQuery, Query: full})
		return true
	case searchKeyInert:
		return true
	case searchKeyNextTab:
		a.setClipboardFocusMode(false)
		a.switchOmniboxTab(cycleOmniboxTab(state.OmniboxTab, false))
		return true
	case searchKeyPrevTab:
		a.setClipboardFocusMode(false)
		a.switchOmniboxTab(cycleOmniboxTab(state.OmniboxTab, true))
		return true
	}

	// Clipboard actions work wherever a clipboard entry is selected
	// (Clipboard tab, or '@' prefix routing in Actions tab).
	selected, hasSelected := selectedOmniboxItem(state)
	if vis.selectedRow >= 0 && vis.selectedRow < len(vis.items) {
		selected, hasSelected = vis.items[vis.selectedRow], true
	} else if vis.filtered {
		hasSelected = false
	}

	if state.OmniboxTab == config.TabClipboard && isPrimaryMod(mods) && key == ui.KeyZ && a.HasPendingClipboardDelete() {
		return a.UndoSoftDeleteClipboardItem()
	}
	if state.OmniboxTab == config.TabClipboard {
		if mods == 0 && key == ui.KeySpace && strings.TrimSpace(state.OmniboxQuery) == "" && !a.uiState.isComposing &&
			hasSelected && selected.Kind == engine.ItemClipboardEntry {
			a.ToggleClipboardBatchSelect(selected.ClipboardID)
			return true
		}
		if mods == ui.Shift && (key == ui.KeyDown || key == ui.KeyUp) &&
			hasSelected && selected.Kind == engine.ItemClipboardEntry {
			a.ToggleClipboardBatchSelect(selected.ClipboardID)
			if key == ui.KeyDown {
				a.Dispatch(engine.Event{Type: engine.EventSelectNext})
			} else {
				a.Dispatch(engine.Event{Type: engine.EventSelectPrevious})
			}
			return true
		}
	}
	if state.OmniboxTab == config.TabClipboard &&
		(mods == (primaryMod()|ui.Alt|ui.Shift) || mods == (ui.Cmd|ui.Alt|ui.Shift) || mods == (ui.Ctrl|ui.Alt|ui.Shift)) &&
		(key == ui.KeyBackspace || key == ui.KeyDelete) {
		a.setClipboardClearConfirm(true)
		return true
	}

	syncVisSelection := func() {
		if vis.filtered && vis.selectedRow >= 0 && vis.selectedRow < len(vis.items) {
			if rawIdx := vis.rawIndex(vis.selectedRow); rawIdx != state.SelectedIndex {
				a.Dispatch(engine.Event{Type: engine.EventSelectIndex, Index: rawIdx})
			}
		}
	}

	if hasSelected && selected.Kind == engine.ItemClipboardEntry {
		if mods == ui.Alt && key == ui.KeyEnter {
			syncVisSelection()
			a.Dispatch(engine.Event{Type: engine.EventExecuteItemAction, ActionID: "paste_plain"})
			return true
		}
		if mods == ui.Shift && key == ui.KeyEnter {
			syncVisSelection()
			a.Dispatch(engine.Event{Type: engine.EventExecuteItemAction, ActionID: "copy"})
			return true
		}
		if state.OmniboxTab == config.TabClipboard && isPrimaryMod(mods) && key == ui.KeyC {
			syncVisSelection()
			a.Dispatch(engine.Event{Type: engine.EventExecuteItemAction, ActionID: "copy"})
			return true
		}
		if isPrimaryMod(mods) && key == ui.KeyP {
			syncVisSelection()
			a.Dispatch(engine.Event{Type: engine.EventTogglePinSelectedClipboardItem})
			return true
		}
		if isPrimaryMod(mods) && (key == ui.KeyBackspace || key == ui.KeyDelete) {
			a.RequestSoftDeleteClipboardItem(selected)
			return true
		}
	}

	if hasSelected && selected.Kind == engine.ItemFile &&
		(mods == (primaryMod()|ui.Shift) || mods == (ui.Cmd|ui.Shift)) &&
		key == ui.KeyP {
		syncVisSelection()
		a.Dispatch(engine.Event{Type: engine.EventExecuteItemAction, ActionID: "copy_path"})
		return true
	}

	if isPrimaryMod(mods) {
		switch {
		case key == ui.KeyEnter:
			if vis.filtered {
				if vis.selectedRow >= 0 && vis.selectedRow < len(vis.items) {
					a.Dispatch(engine.Event{
						Type:      engine.EventSelectAndConfirmIndex,
						Index:     vis.rawIndex(vis.selectedRow),
						Secondary: true,
					})
				}
				return true
			}
			a.Dispatch(engine.Event{Type: engine.EventConfirmSecondarySelection})
			return true
		case key == ui.KeyK:
			if vis.filtered {
				if vis.selectedRow >= 0 && vis.selectedRow < len(vis.items) {
					if rawIdx := vis.rawIndex(vis.selectedRow); rawIdx != state.SelectedIndex {
						a.Dispatch(engine.Event{Type: engine.EventSelectIndex, Index: rawIdx})
					}
					a.toggleOmniboxActionMenu()
				}
				return true
			}
			if len(state.OmniboxItems) > 0 {
				a.toggleOmniboxActionMenu()
			}
			return true
		case key == ui.KeyI:
			cfg := a.Config()
			capsuleUI.togglePreview(a, cfg.Main.Appearance.ShowPreviewPane)
			return true
		}
		if a.handleHubShortcutKey(key, mods) {
			return true
		}
		// Focus Mode (⇧⌘V): ⌘1..⌘9 execute rows 1..9 directly (6-tab bar is hidden).
		if state.OmniboxTab == config.TabClipboard && a.clipboardFocusMode() {
			if idx, ok := rowQuickKeyIndex(key); ok {
				if a.uiState.isComposing {
					return false
				}
				if idx < len(vis.items) {
					a.Dispatch(engine.Event{Type: engine.EventSelectAndConfirmIndex, Index: vis.rawIndex(idx)})
					return true
				}
				return true
			}
		}
		if idx, ok := numberKeyIndex(key); ok && idx < len(omniboxTabs) {
			if a.uiState.isComposing {
				return false
			}
			a.CloseHubSurface()
			capsuleUI.setActionMenuShown(a, false)
			a.setClipboardFocusMode(false)
			a.Dispatch(engine.Event{Type: engine.EventSwitchTab, Tab: omniboxTabs[idx]})
			return true
		}
	}

	switch {
	case key == ui.KeyDown && mods == 0, key == ui.KeyN && mods == ui.Ctrl:
		if vis.filtered {
			if len(vis.items) == 0 {
				return true
			}
			nextRow := (vis.selectedRow + 1) % len(vis.items)
			a.Dispatch(engine.Event{Type: engine.EventSelectIndex, Index: vis.rawIndex(nextRow)})
			a.uiState.listState.ScrollIntoView(nextRow)
			return true
		}
		a.Dispatch(engine.Event{Type: engine.EventSelectNext})
		return true
	case key == ui.KeyUp && mods == 0, key == ui.KeyP && mods == ui.Ctrl:
		if vis.filtered {
			if len(vis.items) == 0 {
				return true
			}
			prevRow := (vis.selectedRow - 1 + len(vis.items)) % len(vis.items)
			a.Dispatch(engine.Event{Type: engine.EventSelectIndex, Index: vis.rawIndex(prevRow)})
			a.uiState.listState.ScrollIntoView(prevRow)
			return true
		}
		a.Dispatch(engine.Event{Type: engine.EventSelectPrevious})
		return true
	case key == ui.KeyEnter && mods == 0:
		if vis.filtered {
			if vis.selectedRow >= 0 && vis.selectedRow < len(vis.items) {
				a.Dispatch(engine.Event{Type: engine.EventSelectAndConfirmIndex, Index: vis.rawIndex(vis.selectedRow)})
			}
			return true
		}
		a.Dispatch(engine.Event{Type: engine.EventConfirmSelection})
		return true
	case key == ui.KeyEscape && mods == 0:
		if state.OmniboxTab == config.TabClipboard {
			if a.batchDiffState().active {
				a.CloseBatchDiff()
				return true
			}
			if len(a.ClipboardBatchSelection()) > 0 {
				a.ClearClipboardBatchSelection()
				return true
			}
		}
		a.Dispatch(engine.Event{Type: engine.EventEscape})
		return true
	}
	return false
}

// renderAIStreamingView lives in ai_center_view.go.

// hudIconForMessage picks the semantic icon for a HUD notice: a checkmark
// for copy/success notices, a keyboard for IME switches, an xmark for
// failures, and the plain accent dot for everything else.
func hudIconForMessage(msg string) string {
	switch {
	case strings.Contains(msg, i18n.T("hud.copied")),
		strings.Contains(msg, i18n.T("hud.normalized_glossary")),
		strings.Contains(msg, i18n.T("hud.normalized_clipboard")),
		strings.Contains(msg, i18n.T("common.done")):
		return "checkmark"
	case strings.Contains(msg, i18n.T("hud.ime_switched")),
		strings.Contains(msg, i18n.T("hud.ime_bound")),
		strings.Contains(msg, i18n.T("hud.ime_unbound")):
		return "keyboard"
	case strings.Contains(msg, i18n.T("common.error")),
		strings.Contains(msg, i18n.T("hud.config_reload_failed")),
		strings.Contains(msg, i18n.T("hud.command_failed")):
		return "xmark"
	default:
		return ""
	}
}

func (a *AppController) renderHUDView(c *ui.Context, theme *ui.Theme, state engine.State) {
	ui.Row(c).Fill().Padding(space0, space14).Center().Gap(space8).Children(func() {
		// Same vocabulary as the floating pill: success, failure, input
		// method or info, each in its readable semantic color.
		icon, color := pillMessageIcon(theme, state.HUDMessage)
		renderSemanticIcon(c, icon, typeBody, color)
		ui.Text(c, state.HUDMessage).FontSize(typeBody).FontWeight(600).TextColor(theme.Text).SingleLine().Shrink(1)
	})
}

func omniboxTabLabel(tab config.CapsuleTab) string {
	if spec, ok := omniboxTabSpecFor(tab); ok {
		return spec.LabelFunc()
	}
	return string(tab)
}

// omniboxTabIcon maps a tab to its semantic icon for tab bars, empty
// states and switch items.
func omniboxTabIcon(tab config.CapsuleTab) string {
	if spec, ok := omniboxTabSpecFor(tab); ok {
		return spec.Icon
	}
	return "command"
}

func omniboxPlaceholder(tab config.CapsuleTab) string {
	switch tab {
	case config.TabAgent:
		if i18n.IsChinese() {
			return "搜索 Agent 会话，输入 / 补全命令"
		}
		return "Search Agent sessions, type / for commands"
	case config.TabClipboard:
		return i18n.T("omnibox.placeholder.clipboard")
	case config.TabSnippets:
		return i18n.T("omnibox.placeholder.snippets")
	case config.TabAI:
		return i18n.T("omnibox.placeholder.ai")
	case config.TabGlossary:
		return i18n.T("omnibox.placeholder.glossary")
	default:
		return i18n.T("omnibox.placeholder.default")
	}
}

func omniboxEmptyText(tab config.CapsuleTab) string {
	switch tab {
	case config.TabAgent:
		return i18n.T("omnibox.empty.agent")
	case config.TabClipboard:
		return i18n.T("omnibox.empty.clipboard")
	case config.TabSnippets:
		return i18n.T("omnibox.empty.snippets")
	case config.TabAI:
		return i18n.T("omnibox.empty.ai")
	case config.TabGlossary:
		return i18n.T("omnibox.empty.glossary")
	default:
		return i18n.T("omnibox.empty.default")
	}
}

func cycleOmniboxTab(current config.CapsuleTab, backward bool) config.CapsuleTab {
	idx := 0
	cycleTabs := make([]config.CapsuleTab, 0, len(omniboxTabs))
	for _, t := range omniboxTabs {
		cycleTabs = append(cycleTabs, t)
	}
	for i, t := range cycleTabs {
		if t == current {
			idx = i
			break
		}
	}
	if backward {
		idx = (idx - 1 + len(cycleTabs)) % len(cycleTabs)
	} else {
		idx = (idx + 1) % len(cycleTabs)
	}
	return cycleTabs[idx]
}

func numberKeyIndex(key ui.Key) (int, bool) {
	switch key {
	case ui.Key1:
		return 0, true
	case ui.Key2:
		return 1, true
	case ui.Key3:
		return 2, true
	case ui.Key4:
		return 3, true
	case ui.Key5:
		return 4, true
	case ui.Key6:
		return 5, true
	default:
		return 0, false
	}
}

func leaderKeyString(key ui.Key, mods ui.Modifiers) (string, bool) {
	if mods&^ui.Shift != 0 {
		return "", false
	}
	if key >= ui.KeyA && key <= ui.KeyZ {
		base := 'a' + rune(key-ui.KeyA)
		if mods&ui.Shift != 0 {
			base = 'A' + rune(key-ui.KeyA)
		}
		return string(base), true
	}
	if key >= ui.Key0 && key <= ui.Key9 && mods == 0 {
		return string(rune('0' + (key - ui.Key0))), true
	}
	// '/' jumps straight to a clean Actions Omnibox search bar.
	if key == ui.KeySlash && mods == 0 {
		return "/", true
	}
	return "", false
}

// primaryMod returns the platform's primary shortcut modifier.
func primaryMod() ui.Modifiers {
	if runtime.GOOS == "darwin" {
		return ui.Cmd
	}
	return ui.Ctrl
}

// isPrimaryMod reports whether mods holds the platform primary modifier.
// ui.Cmd is always accepted so headless tests work on any OS.
func isPrimaryMod(mods ui.Modifiers) bool {
	return mods == primaryMod() || mods == ui.Cmd
}

// modPrefix is the printable label of the primary modifier.
func modPrefix() string {
	if runtime.GOOS == "darwin" {
		return "\u2318"
	}
	return "Ctrl+"
}

// altPrefix is the printable label of the option/alt modifier.
func altPrefix() string {
	if runtime.GOOS == "darwin" {
		return "\u2325"
	}
	return "Alt+"
}

// rowQuickKeyIndex maps digits 1..9 to Omnibox row indices 0..8.
func rowQuickKeyIndex(key ui.Key) (int, bool) {
	if key < ui.Key1 || key > ui.Key9 {
		return 0, false
	}
	return int(key - ui.Key1), true
}

// quickIndexLabel renders the direct quick-select badge for row i.
func quickIndexLabel(i int) string {
	return altPrefix() + strconv.Itoa(i+1)
}

// buildHighlightedSpans splits title into spans, marking the fuzzy/pinyin
// matched runes with a marker-pen background (mark) and a heavier weight.
// The glyphs keep the readable text color, so a match stays legible on any
// row tint and with any system accent.
func buildHighlightedSpans(title string, matchedIndices []int, mark, normal ui.Color) []ui.Span {
	if title == "" {
		return nil
	}
	if len(matchedIndices) == 0 {
		return []ui.Span{{Text: title, Color: normal}}
	}
	hit := make(map[int]bool, len(matchedIndices))
	for _, idx := range matchedIndices {
		hit[idx] = true
	}

	runes := []rune(title)
	var spans []ui.Span
	var buf strings.Builder
	curMatched := hit[0]

	flush := func() {
		if buf.Len() == 0 {
			return
		}
		if curMatched {
			spans = append(spans, ui.Span{
				Text:       buf.String(),
				Color:      normal,
				Weight:     700,
				Background: mark,
				Radius:     3,
			})
		} else {
			spans = append(spans, ui.Span{
				Text:  buf.String(),
				Color: normal,
			})
		}
		buf.Reset()
	}

	for i, r := range runes {
		m := hit[i]
		if i > 0 && m != curMatched {
			flush()
			curMatched = m
		}
		buf.WriteRune(r)
	}
	flush()
	return spans
}

func withAlpha(c ui.Color, alpha float32) ui.Color {
	return c.Alpha(alpha)
}
