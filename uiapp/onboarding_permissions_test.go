package uiapp

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/yeisme/clavis/pkg/core/host"
	"github.com/yeisme/clavis/pkg/core/i18n"
)

// guideBridge is a mock bridge with a permission guide that waits until the
// test lets it go, the way the macOS guide waits for the user in System Settings.
type guideBridge struct {
	*mockBridge
	release chan struct{}
	once    sync.Once

	guideMu sync.Mutex
	started []string
}

func newGuideBridge(br *mockBridge) *guideBridge {
	return &guideBridge{mockBridge: br, release: make(chan struct{})}
}

func (g *guideBridge) GuidePermission(ctx context.Context, kind string) (host.PermissionStatus, error) {
	g.guideMu.Lock()
	g.started = append(g.started, kind)
	g.guideMu.Unlock()
	select {
	case <-g.release:
	case <-ctx.Done():
	}
	return host.PermissionStatus{}, nil
}

func (g *guideBridge) letGo() { g.once.Do(func() { close(g.release) }) }

func (g *guideBridge) guides() []string {
	g.guideMu.Lock()
	defer g.guideMu.Unlock()
	return slices.Clone(g.started)
}

// installGuideBridge makes ctrl's bridge one whose guide waits for the test.
func installGuideBridge(t *testing.T, ctrl *AppController, br *mockBridge) *guideBridge {
	t.Helper()
	gb := newGuideBridge(br)
	ctrl.mu.Lock()
	ctrl.Bridge = gb
	ctrl.mu.Unlock()
	t.Cleanup(gb.letGo) // never leave the guide goroutine waiting past the test
	return gb
}

func screenStateWord(granted bool) string {
	if granted {
		return "granted"
	}
	return "denied"
}

// TestOnboardingPermissionMatrix walks every combination of the three
// permissions, with the keyboard monitor stopped and (where the keyboard
// permissions are in) running, and checks what the guide shows for each: a row
// per permission with what it is for, a "Granted" pill or a Grant button, what
// the Leader step waits for, what the monitor is doing, and whether Get
// Started is available.
func TestOnboardingPermissionMatrix(t *testing.T) {
	for combo := 0; combo < 8; combo++ {
		ax, im, sr := combo&1 != 0, combo&2 != 0, combo&4 != 0
		for _, running := range []bool{false, true} {
			if running && !(ax && im) {
				continue // the monitor cannot be running without the keyboard permissions
			}
			name := fmt.Sprintf("ax=%t/im=%t/sr=%t/monitor=%t", ax, im, sr, running)
			t.Run(name, func(t *testing.T) {
				ctrl, br, _, _ := newTestController(t, nil)
				finished := 0
				ctrl.SetOnboardingHooks(OnboardingHooks{Finish: func() { finished++ }})
				setMockPermissionState(t, ctrl, br, ax, im, sr, screenStateWord(sr))
				if running {
					if err := ctrl.Start(context.Background()); err != nil {
						t.Fatalf("Start: %v", err)
					}
				}
				tt := onboardingTester(ctrl, "darwin")

				for _, want := range []string{
					i18n.T("settings.perm.accessibility"), i18n.T("onboarding.perm.why_accessibility"),
					i18n.T("settings.perm.input_monitoring"), i18n.T("onboarding.perm.why_input_monitoring"),
					i18n.T("settings.perm.screen_recording"), i18n.T("onboarding.perm.why_screen_recording"),
				} {
					if !tt.HasText(want) {
						t.Errorf("missing %q", want)
					}
				}

				granted := 0
				for _, g := range []bool{ax, im, sr} {
					if g {
						granted++
					}
				}
				if got := countText(tt, i18n.T("settings.perm.granted")); got != granted {
					t.Errorf("%d Granted pills, want %d", got, granted)
				}
				if got := countText(tt, i18n.T("onboarding.perm.grant")); got != 3-granted {
					t.Errorf("%d Grant buttons, want %d", got, 3-granted)
				}
				// Page-wide counts cannot tell one row's state from another's, so
				// ask each row: the texts drawn from its name up to the next row's
				// (or the Leader step's) show "Granted" or a Grant button, matching it.
				rows := []struct {
					name, label, next string
					granted           bool
				}{
					{"accessibility", i18n.T("settings.perm.accessibility"), i18n.T("settings.perm.input_monitoring"), ax},
					{"input_monitoring", i18n.T("settings.perm.input_monitoring"), i18n.T("settings.perm.screen_recording"), im},
					{"screen_recording", i18n.T("settings.perm.screen_recording"), i18n.T("onboarding.step.leader"), sr},
				}
				texts := tt.Texts()
				for _, row := range rows {
					start, end := slices.Index(texts, row.label), slices.Index(texts, row.next)
					if start < 0 || end <= start {
						t.Fatalf("%s row not found in draw order (start=%d end=%d): %v", row.name, start, end, texts)
					}
					seg := texts[start:end]
					showsGranted := slices.Contains(seg, i18n.T("settings.perm.granted"))
					showsGrant := slices.Contains(seg, i18n.T("onboarding.perm.grant"))
					if showsGranted != row.granted || showsGrant == row.granted {
						t.Errorf("%s row: granted=%t but it shows Granted=%t, Grant=%t: %v", row.name, row.granted, showsGranted, showsGrant, seg)
					}
				}

				// The Leader step needs the keyboard permissions and the monitor,
				// and nothing else: Screen Recording is not one of them.
				leader := i18n.T("onboarding.leader.waiting")
				switch {
				case !(ax && im):
					leader = i18n.T("onboarding.leader.blocked")
				case !running:
					leader = i18n.T("onboarding.leader.blocked_monitor")
				}
				if !tt.HasText(leader) {
					t.Errorf("Leader step should say %q: %v", leader, tt.Texts())
				}

				starting := ax && im && !running
				if got := tt.HasText(i18n.T("onboarding.perm.starting")); got != starting {
					t.Errorf("starting note shown = %t, want %t", got, starting)
				}
				if tt.HasText(i18n.T("onboarding.perm.relaunch")) {
					t.Error("restart offered with no failed start and no Screen Recording guide")
				}

				// Get Started wants all three permissions and a running monitor.
				if err := tt.Click(i18n.T("onboarding.footer.start")); err != nil {
					t.Fatalf("click Get Started: %v", err)
				}
				wantFinished := 0
				if ax && im && sr && running {
					wantFinished = 1
				}
				if finished != wantFinished {
					t.Errorf("Get Started finished the guide %d times, want %d", finished, wantFinished)
				}
			})
		}
	}
}

// TestOnboardingRestartHintDoesNotWaitForScreenRecording: the host asks for a
// restart when Accessibility and Input Monitoring are granted but the keyboard
// monitor still failed to start. The guide used to hide that restart until
// Screen Recording was granted too, leaving the Leader key dead with no way to
// bring it back from the guide.
func TestOnboardingRestartHintDoesNotWaitForScreenRecording(t *testing.T) {
	ctrl, br, _, _ := newTestController(t, nil)
	relaunched := 0
	ctrl.SetOnboardingHooks(OnboardingHooks{Relaunch: func() { relaunched++ }})
	setMockPermissionState(t, ctrl, br, true, true, false, "denied")
	ctrl.SetRelaunchNeeded(true)

	tt := onboardingTester(ctrl, "darwin")
	if !tt.HasText(i18n.T("onboarding.perm.relaunch_hint")) {
		t.Fatalf("no restart hint with the keyboard permissions granted: %v", tt.Texts())
	}
	if !tt.HasText(i18n.T("onboarding.leader.blocked_monitor")) || tt.HasText(i18n.T("onboarding.leader.blocked")) {
		t.Errorf("Leader step should wait for the monitor, not for permissions: %v", tt.Texts())
	}
	if err := tt.Click(i18n.T("onboarding.perm.relaunch")); err != nil || relaunched != 1 {
		t.Fatalf("click Restart: err=%v relaunched=%d", err, relaunched)
	}
}

// TestOnboardingHasOneAccentButton: the accent marks the one thing to do next.
// With Screen Recording outstanding and a restart needed, that is granting it:
// one restart then covers both, whereas restarting first needs a second restart
// once Screen Recording is granted. With everything granted, the restart is the
// only thing left and takes the accent.
func TestOnboardingHasOneAccentButton(t *testing.T) {
	accentOf := func(t *testing.T, tt *ui.Tester, text string) int {
		t.Helper()
		r, ok := tt.Find(text)
		if !ok {
			t.Fatalf("%q not drawn: %v", text, tt.Texts())
		}
		return accentPixels(tt, int(r.X), int(r.Y), int(r.X+r.W), int(r.Y+r.H), macAccent)
	}
	for _, dark := range []bool{false, true} {
		ctrl, br, _, _ := newTestController(t, nil)
		setMockPermissionState(t, ctrl, br, true, true, false, "denied")
		ctrl.SetRelaunchNeeded(true)
		tt := ui.NewTester(func(c *ui.Context) { ctrl.renderOnboarding(c, "darwin") }, 600, 1200)
		tt.SetDark(dark)
		tt.Frame()

		grant, restart := i18n.T("onboarding.perm.grant"), i18n.T("onboarding.perm.relaunch")
		if g, r := accentOf(t, tt, grant), accentOf(t, tt, restart); g == 0 || r != 0 {
			t.Errorf("dark=%v, Screen Recording outstanding: accent pixels Grant=%d Restart=%d; want the accent on Grant only", dark, g, r)
		}

		setMockPermissionState(t, ctrl, br, true, true, true, "granted")
		tt.Frame()
		if r := accentOf(t, tt, restart); r == 0 {
			t.Errorf("dark=%v, everything granted: Restart has no accent although it is the only thing left", dark)
		}
	}
}

// TestOnboardingLeaderWorksWithoutScreenRecording: with the keyboard monitor
// running, the Leader key can be tried even though Screen Recording is not
// granted. The step used to read "available once the permissions are granted".
func TestOnboardingLeaderWorksWithoutScreenRecording(t *testing.T) {
	ctrl, br, _, _ := newTestController(t, nil)
	setMockPermissionState(t, ctrl, br, true, true, false, "denied")
	if err := ctrl.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	tt := onboardingTester(ctrl, "darwin")
	if !tt.HasText(i18n.T("onboarding.leader.waiting")) || tt.HasText(i18n.T("onboarding.leader.blocked")) {
		t.Fatalf("Leader step should be ready: %v", tt.Texts())
	}
	ctrl.HandleTriggerEvent(host.TriggerEvent{Kind: host.TriggerLeaderKey})
	tt.Frame()
	if !tt.HasText(i18n.T("onboarding.leader.seen")) {
		t.Errorf("the Leader check did not pass: %v", tt.Texts())
	}
	// The permissions step is still unfinished: Screen Recording is outstanding.
	if got := countText(tt, i18n.T("onboarding.perm.grant")); got != 1 {
		t.Errorf("%d Grant buttons, want exactly the Screen Recording one", got)
	}
}

// TestOnboardingUnknownScreenRecordingOffersGrant: when the system cannot say
// whether Screen Recording is granted, the row says so and still offers the
// action (Settings already did); a bare "Unknown" pill left nothing to do.
func TestOnboardingUnknownScreenRecordingOffersGrant(t *testing.T) {
	ctrl, br, _, _ := newTestController(t, nil)
	setMockPermissionState(t, ctrl, br, true, true, false, "unknown")
	tt := onboardingTester(ctrl, "darwin")
	if !tt.HasText(i18n.T("settings.perm.unknown")) {
		t.Fatalf("unknown state not shown: %v", tt.Texts())
	}
	if err := tt.Click(i18n.T("onboarding.perm.grant")); err != nil {
		t.Fatalf("click Grant: %v", err)
	}
	waitUntil(t, 5*time.Second, func() bool {
		br.mu.Lock()
		defer br.mu.Unlock()
		return slices.Contains(br.openedPerms, "screen_recording")
	}, "Grant opens the Screen Recording settings")
}

// TestOnboardingGuideInProgressReopensSettingsWithoutStacking: the guide can
// wait minutes for the user in System Settings. While it does, the row says so;
// a click there brings System Settings back (as a second click always did) but
// does not start another guide, and the button is never dead. Once the guide
// closes with Screen Recording still not detected, the guide offers a restart:
// macOS applies that grant to a process started after it.
func TestOnboardingGuideInProgressReopensSettingsWithoutStacking(t *testing.T) {
	ctrl, br, _, _ := newTestController(t, nil)
	relaunched := 0
	ctrl.SetOnboardingHooks(OnboardingHooks{Relaunch: func() { relaunched++ }})
	gb := installGuideBridge(t, ctrl, br)
	setMockPermissionState(t, ctrl, br, true, true, false, "denied")
	// The keyboard monitor is running, as it is when someone gets to Screen
	// Recording: until it runs the guide says it is starting it instead.
	if err := ctrl.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	tt := onboardingTester(ctrl, "darwin")

	if tt.HasText(i18n.T("onboarding.perm.screen_restart_hint")) {
		t.Fatal("restart suggested before any guide ran")
	}
	if err := tt.Click(i18n.T("onboarding.perm.grant")); err != nil {
		t.Fatalf("click Grant: %v", err)
	}
	waitUntil(t, 5*time.Second, func() bool { return len(gb.guides()) == 1 }, "the guide starts")
	tt.Frame()
	if !tt.HasText(i18n.T("onboarding.perm.guiding")) || tt.HasText(i18n.T("onboarding.perm.grant")) {
		t.Fatalf("an open guide should read as in progress: %v", tt.Texts())
	}
	if tt.HasText(i18n.T("onboarding.perm.screen_restart_hint")) {
		t.Error("restart suggested while the guide is still open")
	}

	// A click while the guide is open brings System Settings back: the button is
	// not a dead end. It starts no second guide. The request says so itself;
	// checking the bridge instead would pass before a stray second guide had even
	// begun.
	br.mu.Lock()
	reopenedBefore := len(br.openedPerms)
	br.mu.Unlock()
	if err := tt.Click(i18n.T("onboarding.perm.guiding")); err != nil {
		t.Fatalf("click the in-progress button: %v", err)
	}
	br.mu.Lock()
	reopened := slices.Clone(br.openedPerms[reopenedBefore:])
	br.mu.Unlock()
	if !slices.Equal(reopened, []string{"screen_recording"}) {
		t.Fatalf("clicking an in-progress row opened %v, want System Settings' Screen Recording page once", reopened)
	}
	if ctrl.beginPermissionGuide("screen_recording") {
		t.Fatal("a second guide was started while the first is still open")
	}
	if got := gb.guides(); len(got) != 1 || got[0] != "screen_recording" {
		t.Fatalf("guides started = %v, want one for screen_recording", got)
	}

	gb.letGo()
	waitUntil(t, 5*time.Second, func() bool {
		ctrl.mu.Lock()
		defer ctrl.mu.Unlock()
		return ctrl.onboarding.guiding == 0 && ctrl.onboarding.guided&permScreenRecording != 0
	}, "the guide closes and is remembered")
	if got := gb.guides(); len(got) != 1 {
		t.Errorf("guides started = %v, want exactly one", got)
	}
	tt.Frame()
	if !tt.HasText(i18n.T("onboarding.perm.grant")) || tt.HasText(i18n.T("onboarding.perm.guiding")) {
		t.Errorf("Grant should be available again: %v", tt.Texts())
	}
	if !tt.HasText(i18n.T("onboarding.perm.screen_restart_hint")) {
		t.Fatalf("Screen Recording still not detected after the guide: want the restart hint: %v", tt.Texts())
	}
	if err := tt.Click(i18n.T("onboarding.perm.relaunch")); err != nil || relaunched != 1 {
		t.Fatalf("click Restart: err=%v relaunched=%d", err, relaunched)
	}

	// Once the grant is seen, the hint goes away.
	setMockPermissionState(t, ctrl, br, true, true, true, "granted")
	tt.Frame()
	if tt.HasText(i18n.T("onboarding.perm.screen_restart_hint")) {
		t.Errorf("restart still suggested with Screen Recording granted: %v", tt.Texts())
	}
}

// TestCloseCancelsAnOpenPermissionGuide: the guide can wait ten minutes; closing
// the controller ends it at once and nothing repaints the closed controller.
func TestCloseCancelsAnOpenPermissionGuide(t *testing.T) {
	ctrl, br, _, _ := newTestController(t, nil)
	var repaints atomic.Int32
	ctrl.mu.Lock()
	ctrl.OnRepaint = func() { repaints.Add(1) }
	ctrl.mu.Unlock()
	gb := installGuideBridge(t, ctrl, br)
	setMockPermissionState(t, ctrl, br, true, true, false, "denied")

	if !ctrl.beginPermissionGuide("screen_recording") {
		t.Fatal("the guide did not start")
	}
	waitUntil(t, 5*time.Second, func() bool { return len(gb.guides()) == 1 }, "the guide starts")

	repaintsBeforeClose := repaints.Load()
	ctrl.Close() // not gb.letGo(): the guide is still waiting for the user
	waitUntil(t, 5*time.Second, func() bool {
		ctrl.mu.Lock()
		defer ctrl.mu.Unlock()
		return ctrl.onboarding.guiding == 0
	}, "Close ends the open guide")
	if got := repaints.Load() - repaintsBeforeClose; got != 0 {
		t.Errorf("the closed controller was repainted %d times", got)
	}
}

// TestSettingsPermissionRowsExplainAndOfferActionsOnlyWhenNeeded: Settings
// names what each permission is for (as the guide does) and offers Prompt /
// Open Settings only while it is not granted. A granted permission has nothing
// to prompt for. Screen Recording reads the same way as in the guide, so an
// older bridge that only reports the aggregate Granted flag shows it granted.
func TestSettingsPermissionRowsExplainAndOfferActionsOnlyWhenNeeded(t *testing.T) {
	render := func(t *testing.T, ctrl *AppController) *ui.Tester {
		t.Helper()
		ctrl.setSettingsPage("permissions")
		tt := ui.NewTester(ctrl.SettingsView, 960, 760)
		tt.Frame()
		return tt
	}
	ctrl, br, _, _ := newTestController(t, nil)

	setMockPermissionState(t, ctrl, br, true, false, false, "denied")
	tt := render(t, ctrl)
	for _, want := range []string{
		i18n.T("onboarding.perm.why_accessibility"),
		i18n.T("onboarding.perm.why_input_monitoring"),
		i18n.T("onboarding.perm.why_screen_recording"),
	} {
		if !tt.HasText(want) {
			t.Errorf("Settings does not say what a permission is for: missing %q", want)
		}
	}
	if got := countText(tt, i18n.T("settings.perm.open_settings")); got != 2 {
		t.Errorf("%d Open Settings buttons with two permissions missing, want 2", got)
	}
	if got := countText(tt, i18n.T("settings.perm.prompt")); got != 2 {
		t.Errorf("%d Prompt buttons with two permissions missing, want 2", got)
	}

	setMockPermissionState(t, ctrl, br, true, true, true, "granted")
	tt = render(t, ctrl)
	if countText(tt, i18n.T("settings.perm.open_settings")) != 0 || countText(tt, i18n.T("settings.perm.prompt")) != 0 {
		t.Errorf("granted permissions still offer actions: %v", tt.Texts())
	}

	// An older bridge: no Screen Recording flag or detail, only the aggregate.
	br.mu.Lock()
	br.perms = host.PermissionStatus{Accessibility: true, InputMonitoring: true, Granted: true}
	br.mu.Unlock()
	if _, err := ctrl.RefreshPermissions(context.Background()); err != nil {
		t.Fatalf("RefreshPermissions: %v", err)
	}
	tt = render(t, ctrl)
	if countText(tt, i18n.T("settings.perm.open_settings")) != 0 {
		t.Errorf("older bridge with everything granted still offers Open Settings: %v", tt.Texts())
	}
}

// TestSettingsPermissionPurposeUsesTheFullRowWidth: beside the buttons the
// purpose line got a sliver of the narrowest Settings window (about 200pt of
// 760) and wrapped to three lines; under the row it spans the content width.
func TestSettingsPermissionPurposeUsesTheFullRowWidth(t *testing.T) {
	prev := i18n.Current()
	defer i18n.SetLanguage(prev)
	for _, lang := range []i18n.Language{i18n.English, i18n.Chinese} {
		i18n.SetLanguage(lang)
		ctrl, br, _, _ := newTestController(t, nil)
		setMockPermissionState(t, ctrl, br, false, false, false, "denied") // every row shows its buttons
		ctrl.setSettingsPage("permissions")
		tt := ui.NewTester(ctrl.SettingsView, 760, 760)
		tt.Frame()
		for _, key := range []string{
			"onboarding.perm.why_accessibility",
			"onboarding.perm.why_input_monitoring",
			"onboarding.perm.why_screen_recording",
		} {
			r, ok := tt.Find(i18n.T(key))
			if !ok {
				t.Fatalf("lang=%s: %s not drawn", lang, key)
			}
			if r.W < 400 {
				t.Errorf("lang=%s: %s is %.0fpt wide at a 760pt window; want the full row (>= 400pt)", lang, key, r.W)
			}
		}
	}
}

// TestPermissionStateOf pins the shared classification.
func TestPermissionStateOf(t *testing.T) {
	cases := []struct {
		granted bool
		detail  string
		want    permState
	}{
		{true, "", permGranted},
		{true, "denied", permGranted}, // granted wins over a stale detail
		{false, "", permDenied},
		{false, "denied", permDenied},
		{false, "  Unknown ", permUnknown},
		{false, "unsupported", permUnknown},
		{false, "not_required", permNotRequired},
		{true, "not_required", permGranted},
	}
	for _, tc := range cases {
		if got := permissionStateOf(tc.granted, tc.detail); got != tc.want {
			t.Errorf("permissionStateOf(%t, %q) = %v, want %v", tc.granted, tc.detail, got, tc.want)
		}
	}
}
