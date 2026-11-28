package uiapp

import (
	"context"
	"fmt"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"

	"github.com/yeisme/clavis/internal/bridge"
	"github.com/yeisme/clavis/internal/secrets"
	"github.com/yeisme/clavis/pkg/core/config"
	"github.com/yeisme/clavis/pkg/core/host"
	"github.com/yeisme/clavis/pkg/core/i18n"
)

// The first-run guide. A new user starts with nothing but a tray icon; this
// one page takes them to a working Leader key: the permissions the platform
// asks for, with their live status; a check that waits for the Leader key;
// and the few shortcuts worth knowing. The host shows it in its own window
// on a machine's first launch and from the tray, and remembers per machine
// (not in config.toml, which may sync between machines) that it was done.

// OnboardingHooks are the host's side of the first-run guide.
type OnboardingHooks struct {
	// Finish closes the guide; the host remembers it was done.
	Finish func()
	// Relaunch restarts Clavis. macOS gives Input Monitoring to processes
	// started after it was granted, so the keyboard monitor may need one.
	Relaunch func()
	// LaunchAgentInstalled reports whether launch-at-login is currently enabled.
	LaunchAgentInstalled func() bool
	// SetLaunchAgent installs or uninstalls the keep-alive LaunchAgent.
	SetLaunchAgent func(enabled bool) error
}

// onboardingState is the guide's live state, under AppController.mu.
type onboardingState struct {
	hooks OnboardingHooks
	// leaderSeen is set once a Leader (or double-tap) trigger arrived.
	leaderSeen bool
	// relaunchNeeded: Accessibility and Input Monitoring are granted, yet the
	// keyboard monitor failed to start; a new process would start it.
	relaunchNeeded bool
	launchAgentErr string
	// guiding holds the permissions whose System Settings guide is open right
	// now; guided those whose guide has been open and closed at least once.
	guiding, guided permBits
}

// permBits is a set of the permissions the guide asks for.
type permBits uint8

const (
	permAccessibility permBits = 1 << iota
	permInputMonitoring
	permScreenRecording
)

// permBit maps a GuidePermission kind to its bit; an unknown kind maps to 0.
func permBit(kind string) permBits {
	switch kind {
	case "accessibility":
		return permAccessibility
	case "input_monitoring":
		return permInputMonitoring
	case "screen_recording":
		return permScreenRecording
	}
	return 0
}

// permState is how one permission reads to the user.
type permState int

const (
	permDenied      permState = iota // not granted
	permGranted                      // granted
	permUnknown                      // the system could not say (or "unsupported")
	permNotRequired                  // this platform never asks for it
)

// permissionStateOf classifies a permission from the bridge's flag and the
// optional detail it publishes ("denied", "unknown", "not_required", …).
// Granted wins over any detail. Onboarding and Settings share it so the two
// never disagree about what a permission's state is.
func permissionStateOf(granted bool, detail string) permState {
	if granted {
		return permGranted
	}
	switch strings.ToLower(strings.TrimSpace(detail)) {
	case "not_required":
		return permNotRequired
	case "unknown", "unsupported":
		return permUnknown
	}
	return permDenied
}

// onboardingGuideTimeout bounds how long a permission guide waits for the
// user in System Settings.
const onboardingGuideTimeout = 10 * time.Minute

// onboardingIconSize keeps the welcome mark comfortably larger than a toolbar icon.
const onboardingIconSize float32 = 52

// onboardingLeaderPreview is how many top-level Leader entries the guide
// shows as examples.
const onboardingLeaderPreview = 4

// onboardingKeysWidth is the column of keycaps in the shortcut list, wide
// enough for Alt Shift C.
const onboardingKeysWidth = 104

// SetOnboardingHooks installs the host's side of the first-run guide.
func (a *AppController) SetOnboardingHooks(h OnboardingHooks) {
	a.mu.Lock()
	a.onboarding.hooks = h
	a.mu.Unlock()
}

// SetRelaunchNeeded tells the guide whether the keyboard monitor needs
// Clavis restarted to start with the permissions now granted.
func (a *AppController) SetRelaunchNeeded(v bool) {
	a.mu.Lock()
	changed := a.onboarding.relaunchNeeded != v
	a.onboarding.relaunchNeeded = v
	onRepaint := a.OnRepaint
	a.mu.Unlock()
	if changed && onRepaint != nil {
		onRepaint()
	}
}

// noteOnboardingLeader passes the guide's Leader check. The Leader dispatch
// that follows repaints.
func (a *AppController) noteOnboardingLeader() {
	a.mu.Lock()
	a.onboarding.leaderSeen = true
	a.mu.Unlock()
}

// GuidePermission takes the user to the system settings page that grants
// kind ("accessibility", "input_monitoring" or "screen_recording"). A bridge
// with a guide (macOS: a panel under System Settings with the app to drag into
// the list) waits there until the permission is granted or the user leaves;
// others only open the page. The permission status is refreshed afterwards.
func (a *AppController) GuidePermission(ctx context.Context, kind string) (host.PermissionStatus, error) {
	a.mu.Lock()
	br := a.Bridge
	a.mu.Unlock()
	var err error
	switch g := br.(type) {
	case nil:
		return host.PermissionStatus{}, nil
	case bridge.PermissionGuide:
		_, err = g.GuidePermission(ctx, kind)
	default:
		err = br.OpenPermissionSettings(kind)
	}
	if a.closing() {
		// Close cancelled the guide: nobody is left to refresh or repaint for.
		return host.PermissionStatus{}, ctx.Err()
	}
	st, refreshErr := a.RefreshPermissions(context.Background())
	if err == nil || ctx.Err() != nil {
		err = refreshErr
	}
	return st, err
}

// closing reports whether Close has begun: it cancels the life context before
// it sets the closed flag, and either means the controller is going away.
func (a *AppController) closing() bool { return a.lifeCtx().Err() != nil || a.isClosed() }

// beginPermissionGuide opens kind's System Settings guide in the background.
// The guide can wait minutes for the user, so the row shows it as in progress
// and a second request while it is open starts nothing: it used to start
// another guide on top of the first. Close cancels the guide. When it closes
// the permission is marked guided, which is what lets the guide suggest a
// restart if the status still has not changed. It reports whether it started
// a guide.
func (a *AppController) beginPermissionGuide(kind string) bool {
	bit := permBit(kind)
	a.mu.Lock()
	if bit == 0 || a.onboarding.guiding&bit != 0 {
		a.mu.Unlock()
		return false
	}
	a.onboarding.guiding |= bit
	a.mu.Unlock()
	go func() {
		ctx, cancel := context.WithTimeout(a.lifeCtx(), onboardingGuideTimeout)
		defer cancel()
		_, _ = a.GuidePermission(ctx, kind)
		a.mu.Lock()
		a.onboarding.guiding &^= bit
		a.onboarding.guided |= bit
		onRepaint := a.OnRepaint
		a.mu.Unlock()
		if onRepaint != nil && !a.closing() {
			onRepaint()
		}
	}()
	return true
}

// onboardingAsksPermissions reports whether goos makes the user grant
// Clavis permissions: macOS asks for Accessibility and Input Monitoring;
// Windows gives a desktop app its keyboard hook without asking.
func onboardingAsksPermissions(goos string) bool { return goos == "darwin" }

// screenRecordingGranted keeps older host bridges compatible while preserving
// explicit Screen Recording states. New bridges report the state in Details,
// so unknown or denied values never inherit the aggregate Granted flag.
func screenRecordingGranted(perms host.PermissionStatus) bool {
	if perms.ScreenRecording {
		return true
	}
	if state, ok := perms.Details["screenRecording"]; ok && strings.TrimSpace(state) != "" {
		return strings.EqualFold(strings.TrimSpace(state), "granted")
	}
	return perms.Granted
}

// OnboardingView renders the first-run guide.
func (a *AppController) OnboardingView(c *ui.Context) {
	a.renderOnboarding(c, runtime.GOOS)
}

func (a *AppController) renderOnboarding(c *ui.Context, goos string) {
	cfg := a.Config()
	theme := resolveAppearanceTheme(c, cfg.Main.Appearance.Theme)
	c.SetTheme(theme)
	diag := a.Diagnostics()
	a.mu.Lock()
	st := a.onboarding
	apiKeySource := a.apiKeySource
	aiTestStatus := a.aiTestStatus
	aiTestMsg := a.aiTestMessage
	a.mu.Unlock()

	perms := diag.Permissions
	asks := onboardingAsksPermissions(goos)
	// The Leader key and the keyboard monitor need only Accessibility and
	// Input Monitoring; Screen Recording gates screenshots, OCR and Ask AI. Keep
	// the two apart, so a missing Screen Recording grant does not mark a working
	// Leader key as blocked. The guide as a whole (rail, Get Started) still
	// wants all three, as the host does (permissionsRequiredMissing).
	keyboardGranted := !asks || perms.Accessibility && perms.InputMonitoring
	granted := keyboardGranted && (!asks || screenRecordingGranted(perms))
	ready := granted && diag.MonitorRunning
	_, aiConfigured, _ := aiKeySourceSummary(cfg.Main.AI.ActiveProfile(), apiKeySource)
	launchInstalled := goos == "darwin" && st.hooks.LaunchAgentInstalled != nil && st.hooks.LaunchAgentInstalled()
	step4Done := aiConfigured || launchInstalled

	applyTextLocale(ui.Column(c).Fill().Background(theme.Background)).Children(func() {
		ui.Scroll(c).FillWidth().Grow(1).Children(func() {
			ui.Column(c).FillWidth().Padding(dialogPadY, dialogPadX).Gap(space12).Children(func() {
				renderOnboardingHeader(c, theme)
				ui.Row(c).FillWidth().Gap(space10).AlignItems(ui.Start).Children(func() {
					renderOnboardingRail(c, theme, granted, st.leaderSeen, ready, step4Done)
					ui.Column(c).FillWidth().Grow(1).Gap(space12).Children(func() {
						a.renderOnboardingPermissions(c, theme, goos, diag, st, ready)
						a.renderOnboardingLeader(c, theme, cfg, goos, st.leaderSeen, keyboardGranted, diag.MonitorRunning)
						renderOnboardingShortcuts(c, theme, cfg, goos)
						a.renderOnboardingReadyStep(c, theme, cfg, goos, st, apiKeySource, aiTestStatus, aiTestMsg, step4Done)
					})
				})
			})
		})
		renderOnboardingFooter(c, theme, a, st.hooks, ready)
	})
}

func renderOnboardingHeader(c *ui.Context, theme *ui.Theme) {
	ui.Row(c).FillWidth().Gap(space14).AlignItems(ui.Center).Children(func() {
		// The guide greets with the same neutral ⌘ mark as the Leader's title
		// bar, not the Dock icon: its indigo-to-cobalt gradient and amber
		// sparks break the in-app anchor (grays + one system blue, no
		// gradients), and the accent here is left to the primary button.
		ui.Box(c).Size(onboardingIconSize, onboardingIconSize).Radius(radius12).Shrink(0).Center().
			Background(theme.Surface).Border(space1, hairline(theme)).Children(func() {
			renderSemanticIcon(c, "command", onboardingIconSize/2, theme.Text)
		})
		ui.Column(c).Grow(1).Shrink(1).Gap(space4).Children(func() {
			ui.Text(c, i18n.T("onboarding.title")).FontSize(typeHero).FontWeight(700).TextColor(theme.Text).SingleLine()
			applyProseLineHeight(ui.Text(c, i18n.T("onboarding.subtitle"))).FontSize(typeBody).TextColor(theme.TextMuted)
		})
	})
}

// renderOnboardingRail is a compact progress guide that keeps the steps legible
// even when the body is scrolled. Completion uses the existing success semantic.
func renderOnboardingRail(c *ui.Context, theme *ui.Theme, permissionsDone, leaderDone, ready, step4Done bool) {
	ui.Column(c).Width(space20).Gap(space8).AlignItems(ui.Center).Padding(space8, space0).Children(func() {
		for i, done := range []bool{permissionsDone, leaderDone, ready, step4Done} {
			if i > 0 {
				ui.Box(c).Width(space1).Height(space12).Background(hairline(theme))
			}
			// Pending steps are neutral; only completion has a color (the
			// success semantic). The accent stays for the one action to take.
			color := secondaryInk(theme)
			if done {
				color = theme.Success
			}
			kitStatusDot(c, color, false)
		}
	})
}

// onboardingStep frames one numbered step: its number, or a check once it
// is done, beside the title and the body.
func onboardingStep(c *ui.Context, theme *ui.Theme, n int, title string, done bool, body func()) {
	kitCard(c, theme, cardElevated, func() {
		ui.Row(c).Key(fmt.Sprintf("onboarding-step:%d", n)).FillWidth().Gap(space12).AlignItems(ui.Start).Children(func() {
			badge := ui.Box(c).Size(space24, space24).Radius(radiusPill).Center().Shrink(0)
			badge.Background(tileFill(theme)).Children(func() {
				if done {
					renderSemanticIcon(c, "checkmark", typeLabel, theme.Success)
				} else {
					ui.Text(c, strconv.Itoa(n)).FontSize(typeLabel).FontWeight(700).TextColor(secondaryInk(theme)).SingleLine()
				}
			})
			ui.Column(c).Grow(1).Shrink(1).Gap(space8).Children(func() {
				ui.Text(c, title).FontSize(typeTitle).FontWeight(600).TextColor(theme.Text).SingleLine()
				body()
			})
		})
	})
}

// onboardingNote is a status line: one semantic icon and a sentence in one color.
func onboardingNote(c *ui.Context, theme *ui.Theme, icon string, color ui.Color, text string) {
	ui.Row(c).FillWidth().Gap(space6).AlignItems(ui.Center).Children(func() {
		renderSemanticIcon(c, icon, typeBody, color)
		applyProseLineHeight(ui.Text(c, text)).FontSize(typeLabel).TextColor(color).Grow(1).Shrink(1)
	})
}

// renderOnboardingPermissions is step 1: each permission with what it is
// for and its live status; once the keyboard permissions are granted, whether
// the keyboard monitor runs.
func (a *AppController) renderOnboardingPermissions(c *ui.Context, theme *ui.Theme, goos string, diag DiagnosticsSnapshot, st onboardingState, done bool) {
	onboardingStep(c, theme, 1, i18n.T("onboarding.step.permissions"), done, func() {
		if !onboardingAsksPermissions(goos) {
			if diag.MonitorRunning {
				onboardingNote(c, theme, "checkmark", theme.Success, i18n.T("onboarding.perm.none_needed"))
			} else {
				onboardingNote(c, theme, "exclamationmark.triangle", theme.Warning, i18n.T("onboarding.perm.monitor_stopped"))
			}
			return
		}
		perms := diag.Permissions
		screenGranted := screenRecordingGranted(perms)
		// The one accent button is the next permission to grant.
		next := ""
		switch {
		case !perms.Accessibility:
			next = "accessibility"
		case !perms.InputMonitoring:
			next = "input_monitoring"
		case !screenGranted:
			next = "screen_recording"
		}
		rows := []onboardingPerm{
			{kind: "accessibility", label: i18n.T("settings.perm.accessibility"),
				purpose: i18n.T("onboarding.perm.why_accessibility"), granted: perms.Accessibility},
			{kind: "input_monitoring", label: i18n.T("settings.perm.input_monitoring"),
				purpose: i18n.T("onboarding.perm.why_input_monitoring"), granted: perms.InputMonitoring},
			{kind: "screen_recording", label: i18n.T("settings.perm.screen_recording"),
				purpose: i18n.T("onboarding.perm.why_screen_recording"), granted: screenGranted, state: perms.Details["screenRecording"]},
		}
		for i, row := range rows {
			if i > 0 {
				kitDivider(c, theme)
			}
			row.primary = next == row.kind
			row.guiding = st.guiding&permBit(row.kind) != 0
			kitCard(c, theme, cardInset, func() { a.onboardingPermRow(c, theme, row) })
		}

		// The keyboard monitor starts from Accessibility and Input Monitoring
		// alone, so what it is doing is told regardless of Screen Recording.
		keyboardGranted := perms.Accessibility && perms.InputMonitoring
		// macOS applies Input Monitoring to a process started after it was
		// granted; the host reports that as relaunchNeeded. One restart also
		// covers a Screen Recording grant that is waiting for one, so while a
		// permission is still outstanding the accent stays on its Grant button
		// and the restart waits for it: restarting first would need a second
		// restart after granting.
		keyboardRestart := keyboardGranted && !diag.MonitorRunning && st.relaunchNeeded
		// Screen Recording is the other grant macOS ties to a new process. If its
		// guide came and went and it still reads "not granted", the switch may
		// already be on: say so and offer the restart.
		screenRestart := st.guided&permScreenRecording != 0 && st.guiding&permScreenRecording == 0 && !screenGranted
		switch {
		case keyboardRestart:
			onboardingRelaunchRow(c, theme, st.hooks.Relaunch, "onboarding-relaunch", i18n.T("onboarding.perm.relaunch_hint"), next == "")
		case keyboardGranted && !diag.MonitorRunning:
			onboardingNote(c, theme, "clock", theme.TextMuted, i18n.T("onboarding.perm.starting"))
		case screenRestart:
			onboardingRelaunchRow(c, theme, st.hooks.Relaunch, "onboarding-relaunch-screen", i18n.T("onboarding.perm.screen_restart_hint"), false)
		}
	})
}

// onboardingRelaunchRow is a hint with a "Restart Clavis" button beside it.
// primary gives the button the accent: it is the one thing left to do.
func onboardingRelaunchRow(c *ui.Context, theme *ui.Theme, relaunch func(), key, hint string, primary bool) {
	ui.Row(c).FillWidth().Gap(space10).AlignItems(ui.Center).Children(func() {
		ui.Box(c).Grow(1).Shrink(1).Children(func() {
			onboardingNote(c, theme, "arrow.clockwise", theme.Warning, hint)
		})
		btn := ui.Button
		if primary {
			btn = ui.PrimaryButton
		}
		if btn(c, i18n.T("onboarding.perm.relaunch")).Key(key).Clicked() && relaunch != nil {
			relaunch()
		}
	})
}

// onboardingPerm is one permission row of step 1.
type onboardingPerm struct {
	kind, label, purpose string
	granted              bool
	// state is the bridge's detail for it ("denied", "unknown", "not_required",
	// …); empty when the bridge publishes none.
	state string
	// primary marks the next permission to grant: its button takes the accent.
	primary bool
	// guiding: its System Settings guide is open right now.
	guiding bool
}

func (a *AppController) onboardingPermRow(c *ui.Context, theme *ui.Theme, p onboardingPerm) {
	ui.Row(c).Key("onboarding-perm:" + p.kind).FillWidth().Gap(space10).AlignItems(ui.Center).Children(func() {
		icon := "lock.fill"
		if p.kind == "input_monitoring" {
			icon = "keyboard"
		} else if p.kind == "screen_recording" {
			icon = "rectangle.center.inset.filled"
		}
		// A neutral tile: the primary "Grant…" button already marks the
		// permission to take next.
		kitIconTile(c, theme, icon, false)
		ui.Column(c).Grow(1).Shrink(1).Gap(space2).Children(func() {
			ui.Text(c, p.label).FontSize(typeBody).FontWeight(600).TextColor(theme.Text).SingleLine()
			applyProseLineHeight(ui.Text(c, p.purpose)).FontSize(typeMeta).TextColor(theme.TextMuted)
		})
		state := permissionStateOf(p.granted, p.state)
		color := theme.TextMuted
		switch state {
		case permGranted, permNotRequired:
			color = theme.Success
		case permUnknown:
			color = theme.Warning
		}
		ui.Row(c).Gap(space4).AlignItems(ui.Center).Shrink(0).Children(func() {
			needsAction := state == permDenied || state == permUnknown
			kitStatusDot(c, color, needsAction && (p.primary || p.guiding))
			switch state {
			case permGranted:
				kitStatusPill(c, theme, i18n.T("settings.perm.granted"), chipSuccess)
				return
			case permNotRequired:
				kitStatusPill(c, theme, i18n.T("settings.perm.not_required"), chipNeutral)
				return
			case permUnknown:
				// The system cannot say whether it is granted. Say so, and keep the
				// way to grant it: a dead-end pill left the user nothing to do.
				kitStatusPill(c, theme, i18n.T("settings.perm.unknown"), chipWarning)
			}
			// Not granted: the button is both the state and the action. A status
			// pill beside it used to repeat "Grant…" word for word.
			label := i18n.T("onboarding.perm.grant")
			if p.guiding {
				label = i18n.T("onboarding.perm.guiding")
			}
			btn := ui.Button
			if p.primary {
				btn = ui.PrimaryButton
			}
			if btn(c, label).Key("onboarding-grant:" + p.kind).Clicked() {
				if p.guiding {
					// Its guide is already open and can wait for minutes: a click
					// brings System Settings back, as a second click always did,
					// instead of leaving a dead button or stacking a second guide.
					_ = a.OpenPermissionSettings(p.kind)
				} else {
					a.beginPermissionGuide(p.kind)
				}
			}
		})
	})
}

// renderOnboardingLeader is step 2: double-tap the Leader key (both trigger
// keys fire on a double tap, see bridge.DoubleTapDetector). It shows the key
// as configured and the first entries of the user's own Leader menu, and
// turns green when the trigger arrives. Until the keyboard monitor runs it
// says what it waits for: the keyboard permissions (Accessibility and Input
// Monitoring — Screen Recording is not one), or the monitor itself.
func (a *AppController) renderOnboardingLeader(c *ui.Context, theme *ui.Theme, cfg config.ClavisConfig, goos string, seen, keyboardGranted, listening bool) {
	trig := cfg.Main.Trigger
	onboardingStep(c, theme, 2, i18n.T("onboarding.step.leader"), seen, func() {
		kitInsetWell(c, theme, func() {
			ui.Column(c).FillWidth().Gap(space6).Children(func() {
				ui.Row(c).FillWidth().Wrap().Gap(space6).AlignItems(ui.Center).Children(func() {
					ui.Text(c, i18n.T("onboarding.leader.press_before")).FontSize(typeBody).TextColor(theme.Text).SingleLine()
					onboardingKeycap(c, theme, triggerKeyLabel(trig.LeaderKey, goos))
				})
				after := formatOnboardingLeaderAfter(i18n.T("onboarding.leader.press_after"))
				applyProseLineHeight(ui.Text(c, after)).FontSize(typeLabel).TextColor(theme.TextMuted).Wrap()
			})
		})
		if nodes := cfg.Leader.Nodes; len(nodes) > 0 {
			ui.Grid(c).Columns(2).GapX(space12).GapY(space6).FillWidth().Children(func() {
				for i, n := range nodes {
					if i == onboardingLeaderPreview {
						break
					}
					ui.Row(c).Key("onboarding-leader:" + n.Key).Gap(space8).AlignItems(ui.Center).Children(func() {
						leaderKeycap(c, theme, n.Key)
						ui.Text(c, i18n.DisplayLabel(n.Label)).FontSize(typeLabel).TextColor(theme.Text).SingleLine().Shrink(1)
					})
				}
			})
		}
		if dt := trig.DoubleTapKey; dt != "" && dt != trig.LeaderKey {
			ui.Row(c).FillWidth().Wrap().Gap(space6).AlignItems(ui.Center).Children(func() {
				ui.Text(c, i18n.T("onboarding.leader.double_tap_before")).FontSize(typeLabel).TextColor(theme.TextMuted).SingleLine()
				keycap(c, theme, triggerKeyLabel(dt, goos), keyToneNeutral)
				ui.Text(c, i18n.T("onboarding.leader.double_tap_after")).FontSize(typeLabel).TextColor(theme.TextMuted).SingleLine()
			})
		}
		switch {
		case seen:
			onboardingNote(c, theme, "checkmark", theme.Success, i18n.T("onboarding.leader.seen"))
		case !keyboardGranted:
			onboardingNote(c, theme, "lock.fill", theme.TextMuted, i18n.T("onboarding.leader.blocked"))
		case !listening:
			onboardingNote(c, theme, "clock", theme.TextMuted, i18n.T("onboarding.leader.blocked_monitor"))
		default:
			onboardingNote(c, theme, "keyboard", accentInk(theme, theme.Surface), i18n.T("onboarding.leader.waiting"))
		}
		a.renderOnboardingLeaderPicker(c, theme, trig.LeaderKey, goos)
	})
}

// renderOnboardingLeaderPicker lets the user pick a Leader key their
// keyboard has: many compact keyboards have no right Option. The choice is
// saved and applied at once, and the check waits for the new key. Caps
// Lock is left to Settings: the default keymap gives it Esc and the
// navigation layer.
func (a *AppController) renderOnboardingLeaderPicker(c *ui.Context, theme *ui.Theme, current, goos string) {
	var options []settingOption
	for _, o := range triggerKeyOptions(goos) {
		if o.value != "caps_lock" || current == "caps_lock" {
			options = append(options, o)
		}
	}
	labels := make([]string, 0, len(options))
	chosen := ""
	for _, o := range options {
		labels = append(labels, o.label)
		if o.value == current {
			chosen = o.label
		}
	}
	if chosen == "" { // a key the list doesn't name stays selectable
		chosen = current
		labels = append(labels, current)
	}
	ui.Column(c).FillWidth().Gap(space6).Children(func() {
		ui.Text(c, i18n.T("onboarding.leader.no_key")).FontSize(typeLabel).TextColor(theme.TextMuted).SingleLine().Shrink(1)
		picked := chosen
		changed := false
		if len(options) <= 4 {
			values := make([]string, 0, len(options))
			for _, o := range options {
				values = append(values, o.label)
			}
			control, pickedLabel, selected := kitSegmentedPicker(c, theme, values, chosen)
			_ = control // already placed in this column by the kit's own parent
			if selected {
				picked, changed = pickedLabel, pickedLabel != chosen
			}
		} else {
			sel := ui.Select(c.Key("onboarding-leader-key"), &picked, labels).
				Label(i18n.T("settings.trigger.leader_key")).Width(160).Shrink(0)
			changed = sel.Changed() && picked != chosen
		}
		if !changed {
			return
		}
		for _, o := range options {
			if o.label != picked {
				continue
			}
			if err := a.UpdateMainConfig(func(m *config.MainConfig) { m.Trigger.LeaderKey = o.value }); err == nil {
				a.mu.Lock()
				a.onboarding.leaderSeen = false
				a.mu.Unlock()
			}
		}
	})
}

// formatOnboardingLeaderAfter trims any leading comma/whitespace when the
// continuation sentence sits on its own line below the keycap, so neither
// Chinese nor English starts a line with an orphan comma.
func formatOnboardingLeaderAfter(s string) string {
	trimmed := strings.TrimSpace(strings.TrimLeft(s, ",， "))
	if len(trimmed) > 0 && trimmed[0] >= 'a' && trimmed[0] <= 'z' {
		return strings.ToUpper(trimmed[:1]) + trimmed[1:]
	}
	return trimmed
}

// onboardingKeycap is the Leader key in the sentence that asks for it:
// a keycap at body size.
func onboardingKeycap(c *ui.Context, theme *ui.Theme, label string) {
	x, y, blur, spread, shadow := elevationShadow(theme, elev1)
	ui.Box(c).Padding(space4, space10).Radius(radiusChip).Shrink(0).
		Background(keycapFill(theme)).Border(space1, keycapEdge(theme)).Shadow(x, y, blur, spread, shadow).
		Children(func() {
			ui.Text(c, label).FontSize(typeBody).FontWeight(600).TextColor(theme.Text).SingleLine()
		})
}

// renderOnboardingShortcuts is step 3: the shortcuts that open Clavis
// without the Leader key, and a snippet to type, all as configured.
func renderOnboardingShortcuts(c *ui.Context, theme *ui.Theme, cfg config.ClavisConfig, goos string) {
	trig := cfg.Main.Trigger
	onboardingStep(c, theme, 3, i18n.T("onboarding.step.shortcuts"), false, func() {
		kitInsetWell(c, theme, func() {
			shortcut := func(key, keys, caption string) {
				labels := shortcutKeyLabels(keys, goos)
				if len(labels) == 0 {
					return
				}
				kitControlRow(c, theme, caption, func() {
					ui.Row(c).Width(onboardingKeysWidth).Shrink(0).Gap(space2).AlignItems(ui.Center).Children(func() {
						for _, l := range labels {
							keycap(c, theme, l, keyToneNeutral)
						}
					})
				})
			}
			shortcut("capsule", trig.CapsuleShortcut, i18n.T("onboarding.shortcut.capsule"))
			shortcut("clipboard", trig.ClipboardShortcut, i18n.T("onboarding.shortcut.clipboard"))
			if trigger := firstSnippetTrigger(cfg); trig.SnippetExpansionEnabled && trigger != "" {
				kitControlRow(c, theme, i18n.T("onboarding.shortcut.snippet"), func() {
					ui.Row(c).Width(onboardingKeysWidth).Shrink(0).Children(func() {
						chip(c, theme, "", trigger, chipNeutral)
					})
				})
			}
		})
	})
}

// renderOnboardingReadyStep is optional step 4: launch-at-login toggle (macOS)
// and non-blocking AI provider quick-check/setup.
func (a *AppController) renderOnboardingReadyStep(
	c *ui.Context,
	theme *ui.Theme,
	cfg config.ClavisConfig,
	goos string,
	st onboardingState,
	apiKeySource secrets.APIKeySource,
	aiTestStatus AITestStatus,
	aiTestMsg string,
	done bool,
) {
	onboardingStep(c, theme, 4, i18n.T("onboarding.step.ready"), done, func() {
		applyProseLineHeight(ui.Text(c, i18n.T("onboarding.ready.optional_hint"))).FontSize(typeMeta).TextColor(theme.TextMuted)

		if goos == "darwin" && st.hooks.LaunchAgentInstalled != nil {
			installed := st.hooks.LaunchAgentInstalled()
			kitInsetWell(c, theme, func() {
				ui.Row(c).FillWidth().Gap(space10).AlignItems(ui.Center).Children(func() {
					var labelEl ui.Element
					ui.Column(c).Grow(1).MinWidth(0).Gap(space2).Children(func() {
						labelEl = ui.Text(c, i18n.T("onboarding.ready.launch_agent")).FontSize(typeBody).FontWeight(600).TextColor(theme.Text).SingleLine()
						applyProseLineHeight(ui.Text(c, i18n.T("onboarding.ready.launch_agent_hint"))).FontSize(typeMeta).TextColor(theme.TextMuted)
					})
					statusLabel := i18n.T("onboarding.ready.launch_off")
					statusTone := chipNeutral
					if installed {
						statusLabel = i18n.T("onboarding.ready.launch_on")
						statusTone = chipSuccess
					}
					kitStatusPill(c, theme, statusLabel, statusTone)
					toggle := installed
					sw := ui.Switch(c.Key("onboarding-launch-agent"), &toggle)
					sw.LabelledBy(labelEl)
					if sw.Changed() && st.hooks.SetLaunchAgent != nil {
						err := st.hooks.SetLaunchAgent(toggle)
						a.mu.Lock()
						if err != nil {
							a.onboarding.launchAgentErr = err.Error()
						} else {
							a.onboarding.launchAgentErr = ""
						}
						a.mu.Unlock()
					}
				})
				if st.launchAgentErr != "" {
					kitErrorBanner(c, theme, st.launchAgentErr)
				}
			})
		}

		activeProfile := cfg.Main.AI.ActiveProfile()
		keyLabel, _, keyTone := aiKeySourceSummary(activeProfile, apiKeySource)
		kitInsetWell(c, theme, func() {
			ui.Column(c).FillWidth().Gap(space8).Children(func() {
				ui.Row(c).FillWidth().Gap(space8).AlignItems(ui.Center).Children(func() {
					ui.Column(c).Grow(1).MinWidth(0).Gap(space2).Children(func() {
						ui.Text(c, i18n.T("onboarding.ready.ai_title")).FontSize(typeBody).FontWeight(600).TextColor(theme.Text).SingleLine()
						profSummary := strings.TrimSpace(activeProfile.ID)
						if activeProfile.Model != "" {
							profSummary = profSummary + " · " + activeProfile.Model
						}
						ui.Text(c, profSummary).FontSize(typeMeta).TextColor(theme.TextMuted).SingleLine()
					})
					kitStatusPill(c, theme, keyLabel, keyTone)
				})
				ui.Row(c).FillWidth().Wrap().Gap(space8).AlignItems(ui.Center).Children(func() {
					if ui.Button(c, i18n.T("onboarding.ready.ai_configure")).Key("onboarding-ai-configure").Clicked() {
						a.OpenSettings(SettingsTabAI)
					}
					svc := c.Services()
					profID := activeProfile.ID
					if ui.Button(c, i18n.T("onboarding.ready.ai_test")).Key("onboarding-ai-test").Disabled(aiTestStatus == AITestLoading).Clicked() {
						go func() {
							_ = a.TestAIConnectionForProfile(context.Background(), profID)
							svc.Invalidate()
						}()
					}
					if aiTestStatus == AITestLoading {
						kitStatusDot(c, kitStateLoadingColor(theme), true)
					}
				})
				if aiTestMsg != "" {
					if aiTestStatus == AITestError {
						kitErrorBanner(c, theme, aiTestMsg)
					} else {
						tone := chipNeutral
						if aiTestStatus == AITestSuccess {
							tone = chipSuccess
						} else if aiTestStatus == AITestLoading {
							tone = chipAccent
						}
						kitStatusPill(c, theme, aiTestMsg, tone)
					}
				}
			})
		})
	})
}

// firstSnippetTrigger is a snippet trigger to show as an example.
func firstSnippetTrigger(cfg config.ClavisConfig) string {
	for _, s := range cfg.Snippets.Items {
		if t := strings.TrimSpace(s.Trigger); t != "" {
			return t
		}
	}
	return ""
}

func renderOnboardingFooter(c *ui.Context, theme *ui.Theme, a *AppController, hooks OnboardingHooks, ready bool) {
	// The shared dialog footer: hint leading, buttons trailing, the primary
	// last. Until the permissions and keyboard monitor are ready, the primary
	// is visibly disabled rather than merely looking secondary.
	kitDialogFooter(c, theme, i18n.T("onboarding.footer.reopen"),
		dialogAction{Label: i18n.T("onboarding.footer.settings"), Key: "onboarding-settings", OnClick: func() { a.OpenSettings(SettingsTabGeneral) }},
		dialogAction{Label: i18n.T("onboarding.footer.start"), Key: "onboarding-start", Primary: true, Disabled: !ready, OnClick: func() {
			if hooks.Finish != nil {
				hooks.Finish()
			}
		}},
	)
}

// shortcutKeyLabels names the keys of a shortcut as the keyboard in front of
// the user labels them: "option+space" is ⌥ Space on a Mac, Alt Space on a
// PC. Modifiers come in the platform's order (⌃⌥⇧⌘ on a Mac, Win Ctrl Alt
// Shift on a PC). An unparsable shortcut has no labels.
func shortcutKeyLabels(shortcut, goos string) []string {
	hk, err := bridge.ParseHotkey(shortcut)
	if err != nil {
		return nil
	}
	mac := goos == "darwin"
	order := []string{"command", "control", "option", "shift", "fn"}
	if mac {
		order = []string{"control", "option", "shift", "command", "fn"}
	}
	names := map[string][2]string{ // mod → {mac, pc}
		"control": {"⌃", "Ctrl"},
		"option":  {"⌥", "Alt"},
		"shift":   {"⇧", "Shift"},
		"command": {"⌘", "Win"},
		"fn":      {"fn", "Fn"},
	}
	var labels []string
	for _, mod := range order {
		if slices.Contains(hk.Modifiers, mod) {
			labels = append(labels, byPlatform(mac, names[mod][0], names[mod][1]))
		}
	}
	return append(labels, hotkeyKeyLabel(hk.Key, mac))
}

// hotkeyKeyLabel names a normalized key (bridge.NormalizeShortcutKey).
func hotkeyKeyLabel(key string, mac bool) string {
	switch key {
	case "space":
		return "Space"
	case "return":
		return byPlatform(mac, "↵", "Enter")
	case "escape":
		return "Esc"
	case "tab":
		return "Tab"
	case "delete", "backspace":
		return byPlatform(mac, "⌫", "Backspace")
	case "up":
		return "↑"
	case "down":
		return "↓"
	case "left":
		return "←"
	case "right":
		return "→"
	case "grave":
		return "`"
	case "minus":
		return "-"
	case "equal":
		return "="
	case "leftbracket":
		return "["
	case "rightbracket":
		return "]"
	case "semicolon":
		return ";"
	case "quote":
		return "'"
	case "comma":
		return ","
	case "period":
		return "."
	case "slash":
		return "/"
	case "backslash":
		return "\\"
	}
	if utf8.RuneCountInString(key) == 1 {
		return strings.ToUpper(key)
	}
	return strings.ToUpper(key[:1]) + key[1:]
}
