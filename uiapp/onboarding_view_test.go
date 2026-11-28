package uiapp

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/yeisme/clavis/pkg/core/host"
	"github.com/yeisme/clavis/pkg/core/i18n"
)

// onboardingTester renders the guide as goos shows it.
func onboardingTester(ctrl *AppController, goos string) *ui.Tester {
	tt := ui.NewTester(func(c *ui.Context) { ctrl.renderOnboarding(c, goos) }, 600, 720)
	tt.Frame()
	return tt
}

func setMockPerms(t *testing.T, ctrl *AppController, br *mockBridge, ax, im bool) {
	t.Helper()
	// Let the controller's startup work settle before changing the bridge state
	// that the onboarding guide reads.
	waitAgentRefreshSettled(t, ctrl)
	br.mu.Lock()
	screen := ax && im
	br.perms = host.PermissionStatus{Accessibility: ax, InputMonitoring: im, ScreenRecording: screen, Granted: screen, Details: map[string]string{"screenRecording": map[bool]string{true: "granted", false: "denied"}[screen]}}
	br.mu.Unlock()
	if _, err := ctrl.RefreshPermissions(context.Background()); err != nil {
		t.Fatalf("RefreshPermissions: %v", err)
	}
}

func setMockPermissionState(t *testing.T, ctrl *AppController, br *mockBridge, ax, im, screen bool, screenState string) {
	t.Helper()
	// Let the controller's startup work settle before changing the bridge state
	// that the onboarding guide reads.
	waitAgentRefreshSettled(t, ctrl)
	br.mu.Lock()
	br.perms = host.PermissionStatus{
		Accessibility:   ax,
		InputMonitoring: im,
		ScreenRecording: screen,
		Granted:         ax && im && screen,
		Details:         map[string]string{"screenRecording": screenState},
	}
	br.mu.Unlock()
	if _, err := ctrl.RefreshPermissions(context.Background()); err != nil {
		t.Fatalf("RefreshPermissions: %v", err)
	}
}

func TestOnboardingScreenRecordingPermissionStates(t *testing.T) {
	cases := []struct {
		name        string
		access      bool
		input       bool
		screen      bool
		screenState string
		wantUnknown bool
	}{
		{name: "none", screenState: "denied"},
		{name: "keyboard-only", access: true, input: true, screenState: "denied"},
		{name: "screen-only", screen: true, screenState: "granted"},
		{name: "all-granted", access: true, input: true, screen: true, screenState: "granted"},
		{name: "screen-unknown", access: true, input: true, screenState: "unknown", wantUnknown: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctrl, br, _, _ := newTestController(t, nil)
			setMockPermissionState(t, ctrl, br, tc.access, tc.input, tc.screen, tc.screenState)
			tt := onboardingTester(ctrl, "darwin")
			if !tt.HasText(i18n.T("settings.perm.screen_recording")) || !tt.HasText(i18n.T("onboarding.perm.why_screen_recording")) {
				t.Fatalf("screen permission row missing: %v", tt.Texts())
			}
			if tc.wantUnknown && !tt.HasText(i18n.T("settings.perm.unknown")) {
				t.Fatalf("unknown screen status missing: %v", tt.Texts())
			}
			if tc.name == "all-granted" && tt.HasText(i18n.T("onboarding.perm.grant")) {
				t.Fatalf("grant action remained visible for all-granted state: %v", tt.Texts())
			}
		})
	}
}

// TestOnboardingPermissionsStep walks step 1 on macOS: a Grant button per
// missing permission that opens its settings, a "starting" note once both
// are granted, a restart button when only a new process would start the
// keyboard monitor, and a check once it runs.
func TestOnboardingPermissionsStep(t *testing.T) {
	ctrl, br, _, _ := newTestController(t, nil)
	relaunched := 0
	ctrl.SetOnboardingHooks(OnboardingHooks{Relaunch: func() { relaunched++ }})
	setMockPerms(t, ctrl, br, false, false)

	tt := onboardingTester(ctrl, "darwin")
	for _, want := range []string{
		i18n.T("settings.perm.accessibility"), i18n.T("onboarding.perm.why_accessibility"),
		i18n.T("settings.perm.input_monitoring"), i18n.T("onboarding.perm.why_input_monitoring"),
		i18n.T("onboarding.leader.blocked"),
	} {
		if !tt.HasText(want) {
			t.Errorf("fresh guide misses %q", want)
		}
	}
	if err := tt.Click(i18n.T("onboarding.perm.grant")); err != nil {
		t.Fatalf("click Grant: %v", err)
	}
	waitUntil(t, 2*time.Second, func() bool {
		br.mu.Lock()
		defer br.mu.Unlock()
		return slices.Contains(br.openedPerms, "accessibility")
	}, "Grant opens the Accessibility settings (the mock bridge has no guide)")

	setMockPerms(t, ctrl, br, true, true)
	tt.Frame()
	if tt.HasText(i18n.T("onboarding.perm.grant")) {
		t.Error("Grant still offered with both permissions granted")
	}
	if !tt.HasText(i18n.T("onboarding.perm.starting")) {
		t.Error("granted but not listening: want the starting note")
	}
	if tt.HasText(i18n.T("onboarding.perm.relaunch")) {
		t.Error("restart offered before a start attempt failed")
	}

	ctrl.SetRelaunchNeeded(true)
	tt.Frame()
	if !tt.HasText(i18n.T("onboarding.perm.relaunch_hint")) {
		t.Fatal("start failed with every permission granted: want the restart hint")
	}
	if err := tt.Click(i18n.T("onboarding.perm.relaunch")); err != nil || relaunched != 1 {
		t.Fatalf("click Restart: err=%v relaunched=%d", err, relaunched)
	}

	if err := ctrl.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	tt.Frame()
	if tt.HasText(i18n.T("onboarding.perm.relaunch")) || tt.HasText(i18n.T("onboarding.perm.starting")) {
		t.Error("the monitor runs: no restart or starting note")
	}
	if !tt.HasText(i18n.T("onboarding.leader.waiting")) {
		t.Error("the monitor runs: the Leader step should wait for the key")
	}
}

// TestOnboardingPermissionsOnWindows: Windows asks for nothing; the step
// says so, or that the keyboard monitor is not running.
func TestOnboardingPermissionsOnWindows(t *testing.T) {
	ctrl, _, _, _ := newTestController(t, nil)
	tt := onboardingTester(ctrl, "windows")
	if !tt.HasText(i18n.T("onboarding.perm.monitor_stopped")) || tt.HasText(i18n.T("onboarding.perm.grant")) {
		t.Error("Windows, monitor stopped: want the stopped note and no Grant button")
	}
	if err := ctrl.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	tt.Frame()
	if !tt.HasText(i18n.T("onboarding.perm.none_needed")) || tt.HasText(i18n.T("settings.perm.accessibility")) {
		t.Error("Windows, monitor running: want 'no permissions needed' and no permission rows")
	}
}

// TestOnboardingLeaderCheck: step 2 names the configured Leader key, shows
// the first entries of the user's Leader menu, and passes when a Leader
// trigger arrives.
func TestOnboardingLeaderCheck(t *testing.T) {
	ctrl, _, _, _ := newTestController(t, nil)
	if err := ctrl.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	cfg := ctrl.Config()
	tt := onboardingTester(ctrl, "darwin")
	if !tt.HasText(triggerKeyLabel(cfg.Main.Trigger.LeaderKey, "darwin")) {
		t.Errorf("Leader key %q is not named", triggerKeyLabel(cfg.Main.Trigger.LeaderKey, "darwin"))
	}
	nodes := cfg.Leader.Nodes
	if len(nodes) <= onboardingLeaderPreview {
		t.Fatalf("default Leader menu has %d entries; the test needs more than %d", len(nodes), onboardingLeaderPreview)
	}
	for _, n := range nodes[:onboardingLeaderPreview] {
		if !tt.HasText(i18n.DisplayLabel(n.Label)) {
			t.Errorf("Leader entry %q missing", i18n.DisplayLabel(n.Label))
		}
	}
	if tt.HasText(i18n.DisplayLabel(nodes[onboardingLeaderPreview].Label)) {
		t.Errorf("shows more than %d Leader entries", onboardingLeaderPreview)
	}
	if !tt.HasText(i18n.T("onboarding.leader.waiting")) || tt.HasText(i18n.T("onboarding.leader.seen")) {
		t.Fatal("before the key: want the waiting note")
	}

	ctrl.HandleTriggerEvent(host.TriggerEvent{Kind: host.TriggerLeaderKey})
	tt.Frame()
	if !tt.HasText(i18n.T("onboarding.leader.seen")) {
		t.Error("a Leader trigger did not pass the check")
	}
}

// TestOnboardingFinish: Get Started hands over to the host.
func TestOnboardingFinish(t *testing.T) {
	ctrl, br, _, _ := newTestController(t, nil)
	finished := 0
	ctrl.SetOnboardingHooks(OnboardingHooks{Finish: func() { finished++ }})
	setMockPerms(t, ctrl, br, true, true)
	if err := ctrl.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	tt := onboardingTester(ctrl, "darwin")
	if err := tt.Click(i18n.T("onboarding.footer.start")); err != nil || finished != 1 {
		t.Fatalf("click Get Started: err=%v finished=%d", err, finished)
	}
}

func TestShortcutKeyLabels(t *testing.T) {
	cases := []struct {
		shortcut, goos string
		want           []string
	}{
		{"option+space", "darwin", []string{"⌥", "Space"}},
		{"option+space", "windows", []string{"Alt", "Space"}},
		{"alt+shift+c", "darwin", []string{"⌥", "⇧", "C"}},
		{"alt+shift+c", "windows", []string{"Alt", "Shift", "C"}},
		{"command+shift+k", "darwin", []string{"⇧", "⌘", "K"}},
		{"command+shift+k", "windows", []string{"Win", "Shift", "K"}},
		{"ctrl+alt+return", "darwin", []string{"⌃", "⌥", "↵"}},
		{"ctrl+f12", "windows", []string{"Ctrl", "F12"}},
		{"", "darwin", nil},
		{"option+", "darwin", nil},
	}
	for _, c := range cases {
		if got := shortcutKeyLabels(c.shortcut, c.goos); !slices.Equal(got, c.want) {
			t.Errorf("shortcutKeyLabels(%q, %s) = %q, want %q", c.shortcut, c.goos, got, c.want)
		}
	}
}

// TestOnboardingLeaderPicker: a keyboard without the default Leader key
// picks another in the guide. It is saved and handed to the host at once
// (OnConfigSaved: the config watcher skips Clavis's own writes), and the
// check waits for the new key. Caps Lock is not offered: the default keymap
// uses it.
func TestOnboardingLeaderPicker(t *testing.T) {
	ctrl, _, _, _ := newTestController(t, nil)
	saved := 0
	ctrl.OnConfigSaved = func() { saved++ }
	if err := ctrl.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	ctrl.HandleTriggerEvent(host.TriggerEvent{Kind: host.TriggerLeaderKey})
	tt := onboardingTester(ctrl, "darwin")
	if !tt.HasText(i18n.T("onboarding.leader.seen")) {
		t.Fatal("precondition: the Leader check passed")
	}

	if err := tt.Click(i18n.T("settings.trigger.leader_key")); err != nil {
		t.Fatalf("open the Leader key picker: %v", err)
	}
	tt.Frame()
	if tt.HasText(i18n.T("settings.key.caps_lock")) {
		t.Error("the guide offers Caps Lock, which the default keymap uses")
	}
	if err := tt.Click(triggerKeyLabel("left_option", "darwin")); err != nil {
		t.Fatalf("pick left Option: %v", err)
	}
	tt.Frame()
	if got := ctrl.Config().Main.Trigger.LeaderKey; got != "left_option" {
		t.Fatalf("leader_key = %q after picking left Option", got)
	}
	if saved == 0 {
		t.Error("the new key was not handed to the host (OnConfigSaved)")
	}
	if !tt.HasText(i18n.T("onboarding.leader.waiting")) || !tt.HasText(triggerKeyLabel("left_option", "darwin")) {
		t.Error("after a new key the check should wait for it, naming it")
	}
}

func TestOnboardingStep4OptionalLaunchAgentAndAI(t *testing.T) {
	prevLang := i18n.Current()
	defer i18n.SetLanguage(prevLang)

	for _, lang := range []i18n.Language{i18n.English, i18n.Chinese} {
		i18n.SetLanguage(lang)
		ctrl, br, _, _ := newTestController(t, nil)
		setMockPerms(t, ctrl, br, true, true)
		if err := ctrl.Start(context.Background()); err != nil {
			t.Fatalf("Start: %v", err)
		}

		launchOn := false
		finished := 0
		var setCalls []bool
		var openedTabs []SettingsTab
		ctrl.OnOpenSettings = func(tab SettingsTab) { openedTabs = append(openedTabs, tab) }
		ctrl.SetOnboardingHooks(OnboardingHooks{
			Finish:               func() { finished++ },
			LaunchAgentInstalled: func() bool { return launchOn },
			SetLaunchAgent: func(enabled bool) error {
				setCalls = append(setCalls, enabled)
				launchOn = enabled
				return nil
			},
		})

		tt := onboardingTester(ctrl, "darwin")
		if !tt.HasText(i18n.T("onboarding.step.ready")) {
			t.Fatalf("lang=%s missing Step 4 title: %v", lang, tt.Texts())
		}
		if !tt.HasText(i18n.T("onboarding.ready.launch_off")) {
			t.Fatalf("lang=%s missing Launch Off pill: %v", lang, tt.Texts())
		}

		// Step 4 stays non-blocking even without API key or LaunchAgent.
		if err := tt.Click(i18n.T("onboarding.footer.start")); err != nil || finished != 1 {
			t.Fatalf("lang=%s Get Started blocked or failed: err=%v finished=%d", lang, err, finished)
		}

		// Scroll down to Step 4 and toggle Launch at Login.
		tt.Move(300, 360)
		tt.Scroll(300, 360, 0, 500)
		tt.Frame()
		if err := tt.Click(i18n.T("onboarding.ready.launch_agent")); err != nil {
			t.Fatalf("lang=%s toggle LaunchAgent: %v (texts=%v)", lang, err, tt.Texts())
		}
		tt.Frame()
		if len(setCalls) != 1 || !setCalls[0] || !launchOn {
			t.Fatalf("lang=%s SetLaunchAgent calls=%v launchOn=%v", lang, setCalls, launchOn)
		}
		if !tt.HasText(i18n.T("onboarding.ready.launch_on")) {
			t.Fatalf("lang=%s missing Launch On pill after toggle", lang)
		}

		// Configure AI Key opens Settings directly on AI page.
		if err := tt.Click(i18n.T("onboarding.ready.ai_configure")); err != nil {
			t.Fatalf("lang=%s click Configure AI Key: %v", lang, err)
		}
		tt.Frame()
		if ctrl.currentSettingsPageKey() != "ai" || len(openedTabs) == 0 || openedTabs[len(openedTabs)-1] != SettingsTabAI {
			t.Fatalf("lang=%s Configure AI Key routed to page=%q tabs=%v", lang, ctrl.currentSettingsPageKey(), openedTabs)
		}
	}
}
