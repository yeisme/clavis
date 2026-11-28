package uiapp

import (
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/yeisme/clavis/pkg/core/agentsession"
	"github.com/yeisme/clavis/pkg/core/config"
	"github.com/yeisme/clavis/pkg/core/engine"
	"github.com/yeisme/clavis/pkg/core/host"
	"github.com/yeisme/clavis/pkg/core/i18n"
)

// waitConsoleLoaded blocks until the first asynchronous Console snapshot has
// landed, so rendering tests never race the initial refresh.
func waitConsoleLoaded(t *testing.T, ctrl *AppController) {
	t.Helper()
	ctrl.RefreshConsoleAsync()
	waitUntil(t, 3*time.Second, func() bool { return ctrl.ConsoleSnapshot().Loaded }, "console snapshot loaded")
}

// installAgentFixturesForTest publishes sessions and workspaces as the Agent
// data the controller holds. The controller discovers agents in the background
// from the moment it is built, and a discovery that finishes after a fixture
// was installed replaces it — so wait for that first discovery to settle, and
// only then install. Nothing in a Console page refreshes agents by itself.
func installAgentFixturesForTest(t *testing.T, ctrl *AppController, sessions []agentsession.Session, workspaces []agentsession.HerdrWorkspace) {
	t.Helper()
	waitAgentStartupSettled(t, ctrl)
	ctrl.agentMu.Lock()
	ctrl.agentSessions = append([]agentsession.Session(nil), sessions...)
	ctrl.agentWorkspaces = append([]agentsession.HerdrWorkspace(nil), workspaces...)
	ctrl.agentMu.Unlock()
}

// openManageHub puts the Capsule on the ⌘8 Manage hub at the Overview tab.
func openManageHub(ctrl *AppController) {
	ctrl.Dispatch(engine.Event{Type: engine.EventOpenOmnibox, Tab: config.TabActions})
	ctrl.SetHubSurface(HubSurfaceManage)
	ctrl.SetConsoleTab(ConsoleTabOverview)
}

// consoleHeaderLabels are the visible texts of every ⌘8 header control.
func consoleHeaderLabels() []string {
	zh := i18n.IsChinese()
	return []string{
		pickLang(zh, "返回", "Back"),
		i18n.T("console.tab.overview"),
		i18n.T("console.tab.perf_db"),
		i18n.T("console.tab.tasks"),
		i18n.T("console.tab.agents"),
		i18n.T("console.tab.logs_ops"),
		i18n.T("console.pop_out"),
		pickLang(zh, "完整设置", "Settings"),
	}
}

// The Capsule width is user-configurable down to minCapsuleWidth. The header
// used to be one non-wrapping row of Shrink(0) chips, so at the narrow end
// Pop Out and Settings were squeezed to zero width and could not be clicked.
func TestConsoleHeaderControlsReachableAtEveryCapsuleWidth(t *testing.T) {
	prev := i18n.Current()
	defer i18n.SetLanguage(prev)

	const minControlWidth = 20 // the icon-only Refresh chip is the narrowest control
	for _, lang := range []i18n.Language{i18n.English, i18n.Chinese} {
		i18n.SetLanguage(lang)
		ctrl, _, _, _ := newConsoleTestController(t)
		waitConsoleLoaded(t, ctrl)
		for _, w := range []int{minCapsuleWidth, 480, 520, 680, 720, 960} {
			openManageHub(ctrl)
			_, h := PreferredCapsuleSize(engine.PhaseOmnibox, ctrl.Config().Main.Appearance)
			tt := ui.NewTester(ctrl.CapsuleView, w, h)
			tt.Frame()
			for _, label := range consoleHeaderLabels() {
				r, ok := tt.Find(label)
				if !ok {
					t.Errorf("lang=%v w=%d: %q is not rendered", lang, w, label)
					continue
				}
				if r.W < minControlWidth || r.X < 0 || r.X+r.W > float32(w) {
					t.Errorf("lang=%v w=%d: %q squeezed or off-screen: x=%.0f..%.0f", lang, w, label, r.X, r.X+r.W)
				}
				if err := tt.Click(label); err != nil {
					t.Errorf("lang=%v w=%d: %q is not clickable: %v", lang, w, label, err)
				}
				// A click may navigate away (Back, Settings, Pop Out): restore.
				openManageHub(ctrl)
				tt.Frame()
			}
		}
	}
}

// A pending destructive confirmation is armed intent. It must not outlive the
// surface that asked for it: closing the hub, or pressing Esc, cancels it, and
// ⌘8 never reopens on a stale "Confirm" button.
func TestConsolePendingConfirmDoesNotSurviveLeavingTheHub(t *testing.T) {
	prev := i18n.Current()
	defer i18n.SetLanguage(prev)
	i18n.SetLanguage(i18n.English)

	ctrl, _, _, _ := newConsoleTestController(t)
	waitConsoleLoaded(t, ctrl)

	openManageHub(ctrl)
	ctrl.SetConsoleTab(ConsoleTabPerfDB)
	ctrl.RequestConsoleConfirm("vacuum")
	ctrl.CloseHubSurface()
	if got := ctrl.ConsoleSnapshot().PendingConfirm; got != "" {
		t.Fatalf("pending confirm %q survived closing the hub", got)
	}
	ctrl.ToggleHubSurface(HubSurfaceManage)
	if got := ctrl.ConsoleSnapshot().PendingConfirm; got != "" {
		t.Fatalf("⌘8 reopened on a stale confirm %q", got)
	}

	// Esc: the first press only cancels the confirmation, the second leaves.
	_, h := PreferredCapsuleSize(engine.PhaseOmnibox, ctrl.Config().Main.Appearance)
	tt := ui.NewTester(ctrl.CapsuleView, 680, h)
	ctrl.RequestConsoleConfirm("orphan_gc")
	tt.Frame()
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if got := ctrl.ConsoleSnapshot().PendingConfirm; got != "" {
		t.Fatalf("Esc left the confirm armed: %q", got)
	}
	if ctrl.ActiveHubSurface() != HubSurfaceManage {
		t.Fatalf("first Esc must only cancel the confirm; hub = %q", ctrl.ActiveHubSurface())
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if ctrl.ActiveHubSurface() != HubSurfaceNone {
		t.Fatalf("second Esc must leave the hub; hub = %q", ctrl.ActiveHubSurface())
	}
}

// While the ⌘8 Manage hub covers the Omnibox, the horizontal tab chords drive
// the tabs the user can see (Console), not the Omnibox tab hidden underneath.
func TestConsoleHubTabChordsDriveConsoleTabsNotHiddenOmniboxTab(t *testing.T) {
	prev := i18n.Current()
	defer i18n.SetLanguage(prev)
	i18n.SetLanguage(i18n.English)

	ctrl, _, _, _ := newConsoleTestController(t)
	waitConsoleLoaded(t, ctrl)
	openManageHub(ctrl)
	_, h := PreferredCapsuleSize(engine.PhaseOmnibox, ctrl.Config().Main.Appearance)
	tt := ui.NewTester(ctrl.CapsuleView, 680, h)
	tt.Frame()
	omnibox := ctrl.State().OmniboxTab

	steps := []struct {
		name string
		mods ui.Modifiers
		key  ui.Key
		want ConsoleTab
	}{
		{"shift+tab next", ui.Shift, ui.KeyTab, ConsoleTabPerfDB},
		{"cmd+right next", primaryMod(), ui.KeyRight, ConsoleTabTasks},
		{"cmd+left prev", primaryMod(), ui.KeyLeft, ConsoleTabPerfDB},
		{"alt+5 direct", ui.Alt, ui.Key5, ConsoleTabLogsOps},
		{"alt+1 direct", ui.Alt, ui.Key1, ConsoleTabOverview},
		{"cmd+left wraps", primaryMod(), ui.KeyLeft, ConsoleTabLogsOps},
		{"shift+tab wraps", ui.Shift, ui.KeyTab, ConsoleTabOverview},
	}
	for _, s := range steps {
		tt.Key(s.mods, s.key)
		tt.Frame()
		if got := ctrl.ConsoleTab(); got != s.want {
			t.Fatalf("%s: console tab = %q, want %q", s.name, got, s.want)
		}
		if got := ctrl.State().OmniboxTab; got != omnibox {
			t.Fatalf("%s: hidden Omnibox tab changed to %q", s.name, got)
		}
		if ctrl.ActiveHubSurface() != HubSurfaceManage {
			t.Fatalf("%s: hub closed unexpectedly", s.name)
		}
	}
}

// While a hub covers the Omnibox, the list underneath is still there. A chord
// must never act on something the user cannot see: with the Manage hub open
// over the Agent tab, ⌘↵ used to copy the hidden row's session ID, focus its
// pane and close the Capsule.
func TestHubCoversListSoListBoundChordsAreInert(t *testing.T) {
	for _, hub := range []CapsuleHubSurface{HubSurfaceManage, HubSurfaceStats} {
		ctrl, _, _, _ := newTestController(t, nil)
		fake := &fakeAgentFocuser{available: true, result: host.OperationResult{State: host.StateReady}}
		t.Cleanup(setAgentFocuserForTest(fake))
		now := time.Now()
		settleAgentTabForTest(t, ctrl, []agentsession.Session{
			{ID: "s-1", Provider: "codex", Title: "Coder", Status: agentsession.StatusRunning, LastActivityAt: now},
			{ID: "s-2", Provider: "claude", Title: "Reviewer", Status: agentsession.StatusWaiting, LastActivityAt: now},
		}, nil, host.OperationResult{State: host.StateReady, ObservedAt: now})
		w, h := PreferredCapsuleSize(engine.PhaseOmnibox, ctrl.Config().Main.Appearance)
		tt := ui.NewTester(ctrl.CapsuleView, w, h)
		tt.Frame()
		ctrl.SetHubSurface(hub)
		tt.Frame()

		for _, chord := range []struct {
			name string
			mods ui.Modifiers
			key  ui.Key
		}{
			{"cmd+enter", primaryMod(), ui.KeyEnter},
			{"enter", 0, ui.KeyEnter},
			{"shift+enter", ui.Shift, ui.KeyEnter},
			{"alt+enter", ui.Alt, ui.KeyEnter},
			{"cmd+k (action menu of the hidden row)", primaryMod(), ui.KeyK},
			{"cmd+backspace (delete the hidden row)", primaryMod(), ui.KeyBackspace},
			{"cmd+p (pin the hidden row)", primaryMod(), ui.KeyP},
		} {
			tt.Key(chord.mods, chord.key)
			tt.Frame()
			time.Sleep(40 * time.Millisecond)
			fake.mu.Lock()
			calls := fake.focusCalls
			fake.mu.Unlock()
			if calls != 0 {
				t.Fatalf("hub=%s %s acted on the hidden Agent row (%d focus calls)", hub, chord.name, calls)
			}
			if ctrl.ActiveHubSurface() != hub {
				t.Fatalf("hub=%s %s closed or switched the hub: now %q", hub, chord.name, ctrl.ActiveHubSurface())
			}
			if ctrl.State().Phase != engine.PhaseOmnibox {
				t.Fatalf("hub=%s %s closed the Capsule", hub, chord.name)
			}
		}
	}
}

// The pop-out window has no Omnibox tabs, so ⌘1–5 jump to a Console tab, ⇧Tab
// and ⌘←/→ step along the strip, and Esc cancels a confirmation before it
// closes the window.
func TestConsoleWindowChordsAndEscape(t *testing.T) {
	useEnglish(t)
	freezeConsole(t)
	ctrl, _, _, _ := newConsoleTestController(t)
	waitConsoleLoaded(t, ctrl)
	closed := 0
	ctrl.mu.Lock()
	ctrl.OnCloseConsoleWindow = func() { closed++ }
	ctrl.mu.Unlock()
	tt := ui.NewTester(ctrl.ConsoleView, 960, 660)
	tt.Frame()

	for _, s := range []struct {
		name string
		mods ui.Modifiers
		key  ui.Key
		want ConsoleTab
	}{
		{"shift+tab", ui.Shift, ui.KeyTab, ConsoleTabPerfDB},
		{"cmd+3", primaryMod(), ui.Key3, ConsoleTabTasks},
		{"cmd+left", primaryMod(), ui.KeyLeft, ConsoleTabPerfDB},
		{"cmd+right", primaryMod(), ui.KeyRight, ConsoleTabTasks},
		{"cmd+5", primaryMod(), ui.Key5, ConsoleTabLogsOps},
		{"cmd+1", primaryMod(), ui.Key1, ConsoleTabOverview},
	} {
		tt.Key(s.mods, s.key)
		tt.Frame()
		if got := ctrl.ConsoleTab(); got != s.want {
			t.Fatalf("%s: tab = %q, want %q", s.name, got, s.want)
		}
	}

	ctrl.SetConsoleTab(ConsoleTabPerfDB)
	ctrl.RequestConsoleConfirm("vacuum")
	tt.Frame()
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if ctrl.HasConsoleConfirm() {
		t.Fatal("Esc left the confirmation armed")
	}
	if closed != 0 {
		t.Fatal("the first Esc must only cancel the confirmation, not close the window")
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if closed != 1 {
		t.Fatalf("the second Esc must close the window; closed=%d", closed)
	}
}

// Closing the window forgets the visit: reopening never shows last time's
// result or a stale confirmation.
func TestClosingTheConsoleWindowForgetsTheVisit(t *testing.T) {
	useEnglish(t)
	freezeConsole(t)
	ctrl, _, _, _ := newConsoleTestController(t)
	ctrl.RequestConsoleConfirm("orphan_gc")
	ctrl.console.mu.Lock()
	ctrl.console.lastOpMsg, ctrl.console.lastOpErr = "vacuum ok", "boom"
	ctrl.console.mu.Unlock()
	ctrl.CloseConsoleWindow()
	s := ctrl.ConsoleSnapshot()
	if s.PendingConfirm != "" || s.LastOpMessage != "" || s.LastOpErr != "" {
		t.Fatalf("the window closed but the visit lingers: %+v", s)
	}
}

func TestOpeningTheConsoleStartsFreshTransientState(t *testing.T) {
	useEnglish(t)
	freezeConsole(t)
	ctrl, _, _, _ := newConsoleTestController(t)
	ctrl.RequestConsoleConfirm("orphan_gc")
	ctrl.console.mu.Lock()
	ctrl.console.lastOpMsg, ctrl.console.lastOpErr = "vacuum ok", "boom"
	ctrl.console.mu.Unlock()

	ctrl.OpenConsole()
	s := ctrl.ConsoleSnapshot()
	if s.PendingConfirm != "" || s.LastOpMessage != "" || s.LastOpErr != "" {
		t.Fatalf("opening the Console reused the previous visit: %+v", s)
	}
}

func TestConsoleAgentsTabLeadsWithWhatNeedsTheUser(t *testing.T) {
	useEnglish(t)
	freezeConsole(t)
	ctrl, _, _, _ := newConsoleTestController(t)
	waitConsoleLoaded(t, ctrl)
	installAgentFixturesForTest(t, ctrl, herdrFixtureSessions(), herdrFixtureWorkspaces())
	ctrl.SetConsoleTab(ConsoleTabAgents)
	tt := ui.NewTester(ctrl.ConsoleView, 960, 560)
	tt.Frame()

	for _, want := range []string{
		"4 sessions · 1 running · 1 awaiting approval · 1 done",
		"Review 1 pending",
		"▲ 1 awaiting approval · ● 1 running · 2 panes · focused", // workspace line
		"Codex · clavis › herdr-console",                          // where, with the worktree
		"Open Agent tab",
	} {
		if !tt.HasText(want) {
			t.Errorf("Agents page is missing %q; texts=%v", want, tt.Texts())
		}
	}
	// What needs the user first, then running, idle, done.
	y := func(name string) float32 {
		r, ok := tt.Find(name)
		if !ok {
			t.Fatalf("%q not rendered", name)
		}
		return r.Y
	}
	if !(y("Reviewer") < y("Coder") && y("Coder") < y("Idle one") && y("Idle one") < y("Novelist")) {
		t.Errorf("sessions are not ordered approval > running > waiting > done: Reviewer=%.0f Coder=%.0f Idle=%.0f Novelist=%.0f",
			y("Reviewer"), y("Coder"), y("Idle one"), y("Novelist"))
	}

	// The shortcut to the work: filter the Agent tab to approvals and open it.
	if err := tt.Click("Review 1 pending"); err != nil {
		t.Fatal(err)
	}
	if got := capsuleUI.laneFilter(ctrl); got != string(agentLaneApproval) {
		t.Fatalf("lane filter = %q, want %q", got, agentLaneApproval)
	}
	if st := ctrl.State(); st.Phase != engine.PhaseOmnibox || st.OmniboxTab != config.TabAgent {
		t.Fatalf("the Capsule must open on the Agent tab; phase=%q tab=%q", st.Phase, st.OmniboxTab)
	}
}

func TestConsoleAgentOrder(t *testing.T) {
	var ids []string
	for _, s := range consoleAgentOrder(herdrFixtureSessions()) {
		ids = append(ids, s.ID)
	}
	if got, want := strings.Join(ids, " "), "s-2 s-1 s-4 s-3"; got != want {
		t.Fatalf("order = %s, want %s", got, want)
	}
	in := herdrFixtureSessions()
	consoleAgentOrder(in)
	if in[0].ID != "s-1" {
		t.Fatal("consoleAgentOrder reordered its input")
	}
}
