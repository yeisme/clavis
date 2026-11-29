package uiapp

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"

	"github.com/egoist/mygo/ui"
	"github.com/yeisme/clavis/internal/secrets"
	"github.com/yeisme/clavis/pkg/core/clipboard"
	"github.com/yeisme/clavis/pkg/core/config"
	"github.com/yeisme/clavis/pkg/core/host"
	"github.com/yeisme/clavis/pkg/core/i18n"
	coresync "github.com/yeisme/clavis/pkg/core/sync"
)

// ---------------------------------------------------------------------------
// Test doubles
// ---------------------------------------------------------------------------

// fakeSyncActions is a scriptable SyncActions: it records every call, returns
// canned data, can fail a named method, and can hold all calls at a gate so
// tests can prove the UI never blocks on the backend.
type fakeSyncActions struct {
	mu   sync.Mutex
	caps SyncCapabilities

	defaults      SyncDefaults
	bootstrapCode string
	join          SyncJoinRequest
	peer          SyncPeer
	offer         SyncPairingOffer
	devices       []SyncDevice
	conflicts     []SyncConflict
	run           SyncRunSummary
	regenCode     string

	errs   map[string]error // method name -> error to return
	panics map[string]bool  // method name -> panic instead of returning
	gate   chan struct{}    // when non-nil every call waits for it (or the context)

	calls     []string
	setup     SyncSetupRequest
	joinReq   SyncSetupRequest
	accept    SyncAcceptRequest
	inspected []string
	paired    []string
	verified  []string
	removed   []string
	resolved  []string

	onBootstrap func()
	onAccept    func()
	onVerify    func()
	onRemove    func()
	onResolve   func(id string)
}

func newFakeSyncActions(t *testing.T) *fakeSyncActions {
	t.Helper()
	return &fakeSyncActions{
		defaults: SyncDefaults{
			SyncDir: filepath.Join(t.TempDir(), "Clavis Sync"),
			Device:  "Alice's MacBook.local",
			SuggestedDirs: []SyncDirSuggestion{
				{Label: "iCloud Drive", Path: filepath.Join(t.TempDir(), "iCloud", "Clavis Sync")},
			},
		},
		bootstrapCode: "JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP",
		join:          SyncJoinRequest{Account: "clavis", Device: "air", Fingerprint: "0123456789abcdef", Code: "JOIN-CODE-PAYLOAD"},
		peer:          SyncPeer{Account: "clavis", Device: "air", Fingerprint: "0123456789abcdef"},
		offer: SyncPairingOffer{
			PeerDevice:            "air",
			PeerFingerprint:       "0123456789abcdef",
			AuthorizerFingerprint: "a1b2c3d4e5f60789",
			ShortCode:             "ABCDEFGH",
			Payload:               `{"ticket":"payload"}`,
		},
		devices: []SyncDevice{
			{ID: "mini", Fingerprint: "a1b2c3d4e5f60789", Self: true},
			{ID: "air", Fingerprint: "0123456789abcdef"},
		},
		regenCode: "KRSXG5CTMVRXEZLUKRSXG5CTMVRXEZLU",
		errs:      map[string]error{},
		panics:    map[string]bool{},
	}
}

func (f *fakeSyncActions) enter(ctx context.Context, name string) error {
	f.mu.Lock()
	f.calls = append(f.calls, name)
	gate, err, boom := f.gate, f.errs[name], f.panics[name]
	f.mu.Unlock()
	if boom {
		panic("backend bug leaking JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP")
	}
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return err
}

func (f *fakeSyncActions) callCount(name string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c == name {
			n++
		}
	}
	return n
}

func (f *fakeSyncActions) fail(method string, err error) {
	f.mu.Lock()
	f.errs[method] = err
	f.mu.Unlock()
}

func (f *fakeSyncActions) Capabilities() SyncCapabilities { return f.caps }

func (f *fakeSyncActions) Defaults(ctx context.Context) SyncDefaults {
	_ = f.enter(ctx, "Defaults")
	return f.defaults
}

func (f *fakeSyncActions) Bootstrap(ctx context.Context, req SyncSetupRequest) (string, error) {
	if err := f.enter(ctx, "Bootstrap"); err != nil {
		return "", err
	}
	f.mu.Lock()
	f.setup = req
	hook, code := f.onBootstrap, f.bootstrapCode
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	return code, nil
}

func (f *fakeSyncActions) LocalJoinRequest(ctx context.Context, req SyncSetupRequest) (SyncJoinRequest, error) {
	if err := f.enter(ctx, "LocalJoinRequest"); err != nil {
		return SyncJoinRequest{}, err
	}
	f.mu.Lock()
	f.joinReq = req
	f.mu.Unlock()
	return f.join, nil
}

func (f *fakeSyncActions) InspectJoinCode(ctx context.Context, code string) (SyncPeer, error) {
	if err := f.enter(ctx, "InspectJoinCode"); err != nil {
		return SyncPeer{}, err
	}
	f.mu.Lock()
	f.inspected = append(f.inspected, code)
	f.mu.Unlock()
	return f.peer, nil
}

func (f *fakeSyncActions) CreatePairing(ctx context.Context, code string) (SyncPairingOffer, error) {
	if err := f.enter(ctx, "CreatePairing"); err != nil {
		return SyncPairingOffer{}, err
	}
	f.mu.Lock()
	f.paired = append(f.paired, code)
	f.mu.Unlock()
	return f.offer, nil
}

func (f *fakeSyncActions) AcceptPairing(ctx context.Context, req SyncAcceptRequest) error {
	if err := f.enter(ctx, "AcceptPairing"); err != nil {
		return err
	}
	f.mu.Lock()
	f.accept = req
	hook := f.onAccept
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	return nil
}

func (f *fakeSyncActions) VerifyRecoveryCode(ctx context.Context, code string) error {
	if err := f.enter(ctx, "VerifyRecoveryCode"); err != nil {
		return err
	}
	f.mu.Lock()
	f.verified = append(f.verified, code)
	hook := f.onVerify
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	return nil
}

func (f *fakeSyncActions) RegenerateRecoveryCode(ctx context.Context) (string, error) {
	if err := f.enter(ctx, "RegenerateRecoveryCode"); err != nil {
		return "", err
	}
	return f.regenCode, nil
}

func (f *fakeSyncActions) Devices(ctx context.Context) ([]SyncDevice, error) {
	if err := f.enter(ctx, "Devices"); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]SyncDevice(nil), f.devices...), nil
}

func (f *fakeSyncActions) RemoveDevice(ctx context.Context, id string) error {
	if err := f.enter(ctx, "RemoveDevice"); err != nil {
		return err
	}
	f.mu.Lock()
	f.removed = append(f.removed, id)
	kept := f.devices[:0:0]
	for _, d := range f.devices {
		if d.ID != id {
			kept = append(kept, d)
		}
	}
	f.devices = kept
	hook := f.onRemove
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	return nil
}

func (f *fakeSyncActions) SyncNow(ctx context.Context) (SyncRunSummary, error) {
	if err := f.enter(ctx, "SyncNow"); err != nil {
		return SyncRunSummary{}, err
	}
	return f.run, nil
}

func (f *fakeSyncActions) Conflicts(ctx context.Context) ([]SyncConflict, error) {
	if err := f.enter(ctx, "Conflicts"); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]SyncConflict(nil), f.conflicts...), nil
}

func (f *fakeSyncActions) ResolveConflict(ctx context.Context, id string, keepLocal bool) error {
	if err := f.enter(ctx, "ResolveConflict"); err != nil {
		return err
	}
	f.mu.Lock()
	tag := id + ":remote"
	if keepLocal {
		tag = id + ":local"
	}
	f.resolved = append(f.resolved, tag)
	kept := f.conflicts[:0:0]
	for _, c := range f.conflicts {
		if c.ConflictID != id && c.ObjectID != id {
			kept = append(kept, c)
		}
	}
	f.conflicts = kept
	hook := f.onResolve
	f.mu.Unlock()
	if hook != nil {
		hook(id)
	}
	return nil
}

// fakeSyncStatus backs the (package-global) status reader with mutable state.
type fakeSyncStatus struct {
	mu   sync.Mutex
	snap coresync.StatusSnapshot
	res  host.OperationResult
}

func (s *fakeSyncStatus) set(fn func(*coresync.StatusSnapshot)) {
	s.mu.Lock()
	fn(&s.snap)
	s.mu.Unlock()
}

func (s *fakeSyncStatus) reader() SyncStatusReader {
	return func(context.Context) (coresync.StatusSnapshot, host.OperationResult, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.snap, s.res, nil
	}
}

// syncGUIEnv bundles a controller wired to the fakes, showing the Sync page.
type syncGUIEnv struct {
	t      *testing.T
	ctrl   *AppController
	fake   *fakeSyncActions
	status *fakeSyncStatus
}

func newSyncGUIEnv(t *testing.T, lang i18n.Language, configured bool) *syncGUIEnv {
	t.Helper()
	prev := i18n.Current()
	i18n.SetLanguage(lang)
	t.Cleanup(func() { i18n.SetLanguage(prev) })

	// NewAppController unconditionally starts agent-session discovery, which scans
	// the real home directory (hundreds of MB of session logs on a developer
	// machine). These tests never look at agents, so give them an empty home: the
	// scan is then instant, the tests stay hermetic (they must not read someone's
	// real session history), and they stop loading the CPU that timing-sensitive
	// neighbours such as TestSyncStatusCardCachesAcrossFramesAndNeverBlocksOnSlowReader
	// run on right after them.
	t.Setenv("HOME", t.TempDir())
	ctrl, _, _, _ := newTestController(t, nil)
	cfg := ctrl.Config()
	cfg.Main.Experimental.SyncGUI = true
	if err := ctrl.ConfigStore.SaveMain(cfg.Main); err != nil {
		t.Fatalf("enable sync_gui: %v", err)
	}
	ctrl.SetConfig(ctrl.ConfigStore.Current())
	fake := newFakeSyncActions(t)
	status := &fakeSyncStatus{res: host.OperationResult{State: host.StateReady}}
	if configured {
		status.snap = configuredSyncSnapshot()
	}
	SetSyncStatusReader(status.reader())
	t.Cleanup(func() { SetSyncStatusReader(nil) })
	ctrl.SetSyncActions(fake)
	ctrl.setSettingsPage("sync")
	return &syncGUIEnv{t: t, ctrl: ctrl, fake: fake, status: status}
}

func configuredSyncSnapshot() coresync.StatusSnapshot {
	return coresync.StatusSnapshot{
		LoggedIn:       true,
		Account:        "clavis",
		DeviceID:       "mini",
		RecoveryReady:  true,
		LocalVersion:   7,
		Devices:        2,
		AllowedClasses: coresync.Phase1SyncPlan().AllowedClasses(),
		SyncDir:        "/shared/Clavis Sync",
	}
}

// tester renders the Sync page tall enough that nothing is scrolled out of view.
func (e *syncGUIEnv) tester() *ui.Tester {
	e.t.Helper()
	tt := ui.NewTester(e.ctrl.SettingsView, 960, 2600)
	tt.Frame()
	return tt
}

// settle renders frames until cond holds, failing the test if it never does.
func settle(t *testing.T, tt *ui.Tester, cond func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		tt.Frame()
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for: %s\nvisible texts: %v", msg, tt.Texts())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func click(t *testing.T, tt *ui.Tester, label string) {
	t.Helper()
	if err := tt.Click(label); err != nil {
		t.Fatalf("click %q: %v\nvisible texts: %v", label, err, tt.Texts())
	}
	tt.Frame()
}

// typeInto focuses the field named label, replaces its content with text and
// renders the result.
func typeInto(t *testing.T, tt *ui.Tester, label, text string) {
	t.Helper()
	if err := tt.Click(label); err != nil {
		t.Fatalf("focus %q: %v\nvisible texts: %v", label, err, tt.Texts())
	}
	tt.Key(primaryMod(), ui.KeyA)
	tt.Type(text)
	tt.Frame()
}

func buttonDisabled(t *testing.T, tt *ui.Tester, name string) bool {
	t.Helper()
	info, ok := tt.AccessByRole(ui.RoleButton, name)
	if !ok {
		t.Fatalf("button %q not found\nvisible texts: %v", name, tt.Texts())
	}
	return info.Disabled
}

func hasButton(tt *ui.Tester, name string) bool {
	_, ok := tt.AccessByRole(ui.RoleButton, name)
	return ok
}

func hasBothLanguages(key string) bool {
	if !i18n.HasKey(key) {
		return false
	}
	prev := i18n.Current()
	defer i18n.SetLanguage(prev)
	for _, l := range []i18n.Language{i18n.English, i18n.Chinese} {
		i18n.SetLanguage(l)
		if got := i18n.T(key); got == "" || got == key {
			return false
		}
	}
	return true
}

func containsHan(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

func anyTextContains(tt *ui.Tester, sub string) bool {
	for _, s := range tt.Texts() {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// Navigation and search
// ---------------------------------------------------------------------------

func TestSyncPageIsRegisteredAndSearchable(t *testing.T) {
	prev := i18n.Current()
	defer i18n.SetLanguage(prev)
	ctrl, _, _, _ := newTestController(t, nil)
	cfg := ctrl.Config()
	cfg.Main.Experimental.SyncGUI = true

	meta, ok := settingsPageByKey("sync")
	if !ok || meta.Group != "system" || meta.Key != "sync" {
		t.Fatalf("sync page = %+v ok=%v, want a page in the system group", meta, ok)
	}
	if SemanticIconSVG(meta.Icon) == SemanticIconSVG("missing-semantic-icon") {
		t.Fatalf("sync page icon %q has no vector of its own", meta.Icon)
	}

	pagesFor := func(q string) []string {
		var out []string
		for _, r := range settingsSearchQuery(q, cfg) {
			if r.Kind == searchKindPage {
				out = append(out, r.PageKey)
			}
		}
		return out
	}
	for _, lang := range []i18n.Language{i18n.English, i18n.Chinese} {
		i18n.SetLanguage(lang)
		for _, q := range []string{"sync", "pairing", "recovery", "conflict", "同步", "配对", "恢复码", "冲突", "共享文件夹"} {
			got := pagesFor(q)
			found := false
			for _, k := range got {
				found = found || k == "sync"
			}
			if !found {
				t.Errorf("[%s] query %q matched %v, want it to include the sync page", lang, q, got)
			}
		}
		// The status card moved off About; About must not claim to be about sync.
		for _, q := range []string{"配对", "恢复码", "pairing"} {
			for _, k := range pagesFor(q) {
				if k == "about" {
					t.Errorf("[%s] query %q must not match the About page", lang, q)
				}
			}
		}
	}
}

func TestManagementHubSyncDetailsOpensSyncPage(t *testing.T) {
	ctrl, _, _, _ := newTestController(t, nil)
	if !ctrl.OpenSettingsPage("sync") {
		t.Fatal("OpenSettingsPage(sync) must succeed")
	}
	if got := ctrl.currentSettingsPageKey(); got != "sync" {
		t.Fatalf("current settings page = %q, want sync", got)
	}
}

// ---------------------------------------------------------------------------
// Read-only fallback
// ---------------------------------------------------------------------------

func TestSyncPageWithoutBackendStaysReadOnly(t *testing.T) {
	for _, lang := range []i18n.Language{i18n.English, i18n.Chinese} {
		t.Run(string(lang), func(t *testing.T) {
			env := newSyncGUIEnv(t, lang, false)
			env.ctrl.SetSyncActions(nil)
			tt := env.tester()

			if !tt.HasText(i18n.T("settings.sync.card.readonly")) {
				t.Fatalf("read-only marker missing: %v", tt.Texts())
			}
			if !tt.HasText(i18n.T("settings.sync.setup.unavailable")) {
				t.Fatalf("explanation that set-up is unavailable missing: %v", tt.Texts())
			}
			for _, key := range []string{"settings.sync.setup.new.action", "settings.sync.setup.join.action"} {
				if hasButton(tt, i18n.T(key)) {
					t.Fatalf("button %q must not exist without a backend", i18n.T(key))
				}
			}
		})
	}
}

// ---------------------------------------------------------------------------
// Set-up wizard (first device)
// ---------------------------------------------------------------------------

func TestSyncSetupWizardEndToEnd(t *testing.T) {
	env := newSyncGUIEnv(t, i18n.English, false)
	tt := env.tester()

	// Landing: both entry points exist and the wizard is not open.
	if !tt.HasText(i18n.T("settings.sync.setup.new.title")) || !tt.HasText(i18n.T("settings.sync.setup.join.title")) {
		t.Fatalf("landing missing: %v", tt.Texts())
	}
	click(t, tt, i18n.T("settings.sync.setup.new.action"))
	settle(t, tt, func() bool { return env.ctrl.syncUI().snapshot().wizard.device != "" }, "defaults to be applied")

	// Defaults arrive sanitised: the raw host name becomes a valid identifier.
	w := env.ctrl.syncUI().snapshot().wizard
	if w.device != "Alice-s-MacBook.local" || w.account != "clavis" || w.dir != env.fake.defaults.SyncDir {
		t.Fatalf("defaults not applied/sanitised: %+v", w)
	}
	if !tt.HasText(i18n.Tf("settings.sync.wizard.step", 1, 3, i18n.T("settings.sync.wizard.step.target"))) {
		t.Fatalf("step caption missing: %v", tt.Texts())
	}
	if !hasButton(tt, "iCloud Drive") {
		t.Fatal("suggested folder chip missing")
	}

	// Next moves to the scope step without any backend call.
	click(t, tt, i18n.T("settings.sync.wizard.next"))
	for _, key := range []string{"settings.sync.class.input_method", "settings.sync.class.learning_data", "settings.sync.class.passwords", "settings.sync.class.key_manager", "settings.sync.scope.never"} {
		if !tt.HasText(i18n.T(key)) {
			t.Fatalf("scope step missing %q: %v", i18n.T(key), tt.Texts())
		}
	}
	if env.fake.callCount("Bootstrap") != 0 {
		t.Fatal("Bootstrap must not run before Create account")
	}

	// Create account: the backend flips to "configured" while the wizard is
	// still on screen — the recovery step must survive that.
	env.fake.onBootstrap = func() {
		env.status.set(func(s *coresync.StatusSnapshot) { *s = configuredSyncSnapshot() })
	}
	click(t, tt, i18n.T("settings.sync.wizard.create"))
	grouped := formatSyncCodeGroups(env.fake.bootstrapCode, 4)
	settle(t, tt, func() bool { return tt.HasText(grouped) }, "recovery code to be shown")

	env.fake.mu.Lock()
	setup := env.fake.setup
	env.fake.mu.Unlock()
	if setup.Device != "Alice-s-MacBook.local" || setup.Account != "clavis" || setup.SyncDir != env.fake.defaults.SyncDir {
		t.Fatalf("Bootstrap request = %+v", setup)
	}
	if !buttonDisabled(t, tt, i18n.T("settings.sync.wizard.finish")) {
		t.Fatal("Finish must be disabled until the code is typed back")
	}

	// A wrong and a malformed echo keep Finish disabled and explain why.
	echoLabel := i18n.T("settings.sync.reveal.echo.label")
	typeInto(t, tt, echoLabel, "ABCD")
	if !tt.HasText(i18n.Tf("settings.sync.invalid.code_len", 32, 4)) {
		t.Fatalf("length hint missing: %v", tt.Texts())
	}
	typeInto(t, tt, echoLabel, strings.Repeat("A", 32))
	if !tt.HasText(i18n.T("settings.sync.reveal.echo.mismatch")) || !buttonDisabled(t, tt, i18n.T("settings.sync.wizard.finish")) {
		t.Fatalf("wrong echo must read as a mismatch: %v", tt.Texts())
	}

	// The correct echo — typed lower-case and grouped — enables Finish.
	typeInto(t, tt, echoLabel, strings.ToLower(grouped))
	if !tt.HasText(i18n.T("settings.sync.reveal.echo.match")) || buttonDisabled(t, tt, i18n.T("settings.sync.wizard.finish")) {
		t.Fatalf("matching echo must enable Finish: %v", tt.Texts())
	}
	click(t, tt, i18n.T("settings.sync.wizard.finish"))

	// Done: wizard closed, secret gone from state and from the screen.
	snap := env.ctrl.syncUI().snapshot()
	if snap.wizard.flow != syncFlowNone || snap.wizard.recoveryCode != "" || snap.wizard.echo != "" {
		t.Fatalf("wizard state after Finish = %+v", snap.wizard)
	}
	settle(t, tt, func() bool { return tt.HasText(i18n.T("settings.sync.notice.setup_done")) }, "success notice")
	for _, s := range tt.Texts() {
		if strings.Contains(s, env.fake.bootstrapCode) || strings.Contains(s, grouped) {
			t.Fatalf("recovery code still on screen after Finish: %q", s)
		}
	}
	if !tt.HasText(i18n.T("settings.sync.recovery.title")) || !tt.HasText(i18n.T("settings.sync.devices.title")) {
		t.Fatalf("management cards missing after set-up: %v", tt.Texts())
	}
}

func TestSyncSetupWizardValidatesTargetBeforeNext(t *testing.T) {
	env := newSyncGUIEnv(t, i18n.English, false)
	tt := env.tester()
	click(t, tt, i18n.T("settings.sync.setup.new.action"))
	settle(t, tt, func() bool { return env.ctrl.syncUI().snapshot().wizard.device != "" }, "defaults")

	next := i18n.T("settings.sync.wizard.next")
	if buttonDisabled(t, tt, next) {
		t.Fatal("Next must be enabled with valid defaults")
	}

	typeInto(t, tt, i18n.T("settings.sync.field.dir"), "relative/folder")
	if !tt.HasText(i18n.T("settings.sync.invalid.relative")) || !buttonDisabled(t, tt, next) {
		t.Fatalf("relative path must be rejected: %v", tt.Texts())
	}
	typeInto(t, tt, i18n.T("settings.sync.field.dir"), env.fake.defaults.SyncDir)

	typeInto(t, tt, i18n.T("settings.sync.field.device"), "bad name!")
	if !tt.HasText(i18n.T("settings.sync.invalid.name")) || !buttonDisabled(t, tt, next) {
		t.Fatalf("invalid device name must be rejected: %v", tt.Texts())
	}
	typeInto(t, tt, i18n.T("settings.sync.field.device"), "mini")
	if buttonDisabled(t, tt, next) {
		t.Fatalf("Next must re-enable once fields are valid: %v", tt.Texts())
	}

	// Choosing a suggested folder fills the field.
	click(t, tt, "iCloud Drive")
	if got := env.ctrl.syncUI().snapshot().wizard.dir; got != env.fake.defaults.SuggestedDirs[0].Path {
		t.Fatalf("suggested folder not applied, dir = %q", got)
	}

	// Cancel closes immediately (no secret yet) and the landing returns.
	click(t, tt, i18n.T("settings.sync.wizard.cancel"))
	if env.ctrl.syncUI().snapshot().wizard.flow != syncFlowNone || !tt.HasText(i18n.T("settings.sync.setup.new.title")) {
		t.Fatalf("Cancel must return to the landing: %v", tt.Texts())
	}
}

func TestSyncWizardCancelWhileCodeShownNeedsConfirmation(t *testing.T) {
	env := newSyncGUIEnv(t, i18n.English, false)
	tt := env.tester()
	click(t, tt, i18n.T("settings.sync.setup.new.action"))
	settle(t, tt, func() bool { return env.ctrl.syncUI().snapshot().wizard.device != "" }, "defaults")
	click(t, tt, i18n.T("settings.sync.wizard.next"))
	click(t, tt, i18n.T("settings.sync.wizard.create"))
	grouped := formatSyncCodeGroups(env.fake.bootstrapCode, 4)
	settle(t, tt, func() bool { return tt.HasText(grouped) }, "recovery code")

	// First Cancel only asks; the code stays.
	click(t, tt, i18n.T("settings.sync.wizard.cancel"))
	if !tt.HasText(i18n.T("settings.sync.reveal.cancel_confirm")) || !tt.HasText(grouped) {
		t.Fatalf("cancel must ask before discarding the code: %v", tt.Texts())
	}
	// Keeping it dismisses the question, not the code.
	click(t, tt, i18n.T("settings.sync.reveal.keep"))
	if tt.HasText(i18n.T("settings.sync.reveal.cancel_confirm")) || !tt.HasText(grouped) {
		t.Fatalf("Keep editing must keep the code: %v", tt.Texts())
	}
	// Closing anyway wipes it and warns that it was never confirmed.
	click(t, tt, i18n.T("settings.sync.wizard.cancel"))
	click(t, tt, i18n.T("settings.sync.reveal.close_anyway"))
	snap := env.ctrl.syncUI().snapshot()
	if snap.wizard.flow != syncFlowNone || snap.wizard.recoveryCode != "" {
		t.Fatalf("wizard not wiped after Close anyway: %+v", snap.wizard)
	}
	if anyTextContains(tt, grouped) || !tt.HasText(i18n.T("settings.sync.notice.recovery_unsaved")) {
		t.Fatalf("code must be gone and the warning shown: %v", tt.Texts())
	}
}

func TestSyncRecoveryCodeCopyUsesSensitiveClipboard(t *testing.T) {
	env := newSyncGUIEnv(t, i18n.English, false)
	tt := env.tester()
	click(t, tt, i18n.T("settings.sync.setup.new.action"))
	settle(t, tt, func() bool { return env.ctrl.syncUI().snapshot().wizard.device != "" }, "defaults")
	click(t, tt, i18n.T("settings.sync.wizard.next"))
	click(t, tt, i18n.T("settings.sync.wizard.create"))
	settle(t, tt, func() bool { return tt.HasText(formatSyncCodeGroups(env.fake.bootstrapCode, 4)) }, "recovery code")

	if env.ctrl.SensitiveClipboardState().Active {
		t.Fatal("precondition: no sensitive copy active")
	}
	click(t, tt, i18n.T("settings.sync.reveal.copy"))
	state := env.ctrl.SensitiveClipboardState()
	if !state.Active || state.Label != i18n.T("settings.sync.reveal.secret_label") {
		t.Fatalf("recovery code must be copied through the user-only sensitive path, got %+v", state)
	}
	if !env.ctrl.ShouldSkipClipboardHistory(clipboard.CaptureCandidate{Content: formatSyncCodeGroups(env.fake.bootstrapCode, 4)}) {
		t.Fatal("the copied recovery code must be excluded from clipboard history")
	}
	// The button acknowledges the copy.
	if !tt.HasText(i18n.T("kit.prop.copied")) {
		t.Fatalf("copy feedback missing: %v", tt.Texts())
	}
	_ = env.ctrl.ClearSensitiveClipboardNow()
}

// ---------------------------------------------------------------------------
// Join wizard (new device)
// ---------------------------------------------------------------------------

func TestSyncJoinWizardEndToEnd(t *testing.T) {
	env := newSyncGUIEnv(t, i18n.English, false)
	tt := env.tester()

	click(t, tt, i18n.T("settings.sync.setup.join.action"))
	settle(t, tt, func() bool { return env.ctrl.syncUI().snapshot().wizard.device != "" }, "defaults")
	click(t, tt, i18n.T("settings.sync.wizard.next"))

	// Join code step: this device's identity is shown for the other device.
	settle(t, tt, func() bool { return tt.HasText(formatSyncFingerprint(env.fake.join.Fingerprint)) }, "own fingerprint")
	env.fake.mu.Lock()
	joinReq := env.fake.joinReq
	env.fake.mu.Unlock()
	if joinReq.Device != "Alice-s-MacBook.local" || joinReq.Account != "clavis" {
		t.Fatalf("LocalJoinRequest = %+v", joinReq)
	}
	if !tt.HasText(i18n.T("settings.sync.join.hint")) {
		t.Fatalf("instructions missing: %v", tt.Texts())
	}
	click(t, tt, i18n.T("settings.sync.join.have_code"))

	// Accept step: Join stays disabled until every required field is valid.
	joinBtn := i18n.T("settings.sync.wizard.join")
	if !buttonDisabled(t, tt, joinBtn) {
		t.Fatal("Join must start disabled")
	}
	typeInto(t, tt, i18n.T("settings.sync.accept.payload"), `{"account":"clavis"}`)
	typeInto(t, tt, i18n.T("settings.sync.accept.short_code"), "abcd-1fgh") // '1' is not base32
	if !tt.HasText(i18n.T("settings.sync.invalid.code_chars")) {
		t.Fatalf("bad short code not explained: %v", tt.Texts())
	}
	typeInto(t, tt, i18n.T("settings.sync.accept.short_code"), "abcd-efgh")
	typeInto(t, tt, i18n.T("settings.sync.accept.authorizer"), "a1b2 c3d4")
	if !tt.HasText(i18n.Tf("settings.sync.invalid.fp_len", 16)) || !buttonDisabled(t, tt, joinBtn) {
		t.Fatalf("short fingerprint must be rejected: %v", tt.Texts())
	}
	typeInto(t, tt, i18n.T("settings.sync.accept.authorizer"), "A1B2 C3D4 E5F6 0789")
	// The recovery code is optional but must be well-formed when present.
	typeInto(t, tt, i18n.T("settings.sync.accept.recovery"), "SHORT")
	if !buttonDisabled(t, tt, joinBtn) {
		t.Fatal("a malformed recovery code must block Join")
	}
	typeInto(t, tt, i18n.T("settings.sync.accept.recovery"), formatSyncCodeGroups(env.fake.bootstrapCode, 4))
	if buttonDisabled(t, tt, joinBtn) {
		t.Fatalf("Join must be enabled with valid input: %v", tt.Texts())
	}

	env.fake.onAccept = func() {
		env.status.set(func(s *coresync.StatusSnapshot) { *s = configuredSyncSnapshot() })
	}
	click(t, tt, joinBtn)
	settle(t, tt, func() bool { return env.fake.callCount("AcceptPairing") == 1 }, "AcceptPairing call")

	env.fake.mu.Lock()
	accept := env.fake.accept
	env.fake.mu.Unlock()
	want := SyncAcceptRequest{
		Payload:               `{"account":"clavis"}`,
		ShortCode:             "ABCDEFGH",
		AuthorizerFingerprint: "a1b2c3d4e5f60789",
	}
	if accept != want {
		t.Fatalf("AcceptPairing request = %+v, want %+v (values must reach the backend normalised, recovery code left for the separate verification)", accept, want)
	}
	env.fake.mu.Lock()
	verified := append([]string(nil), env.fake.verified...)
	env.fake.mu.Unlock()
	if len(verified) != 1 || verified[0] != env.fake.bootstrapCode {
		t.Fatalf("the recovery code must be verified after pairing, got %v", verified)
	}
	settle(t, tt, func() bool { return tt.HasText(i18n.T("settings.sync.notice.joined")) }, "joined notice")
	snap := env.ctrl.syncUI().snapshot()
	if snap.wizard.flow != syncFlowNone || snap.wizard.recoveryIn != "" || snap.wizard.payload != "" {
		t.Fatalf("wizard must be wiped after joining: %+v", snap.wizard)
	}
}

func TestSyncJoinFailureShowsClassifiedMessage(t *testing.T) {
	for _, lang := range []i18n.Language{i18n.English, i18n.Chinese} {
		t.Run(string(lang), func(t *testing.T) {
			env := newSyncGUIEnv(t, lang, false)
			env.fake.fail("AcceptPairing", coresync.ErrPairingFingerprint)
			tt := env.tester()
			click(t, tt, i18n.T("settings.sync.setup.join.action"))
			settle(t, tt, func() bool { return env.ctrl.syncUI().snapshot().wizard.device != "" }, "defaults")
			click(t, tt, i18n.T("settings.sync.wizard.next"))
			settle(t, tt, func() bool { return tt.HasText(i18n.T("settings.sync.join.have_code")) }, "join code step")
			click(t, tt, i18n.T("settings.sync.join.have_code"))
			typeInto(t, tt, i18n.T("settings.sync.accept.payload"), "{}")
			typeInto(t, tt, i18n.T("settings.sync.accept.short_code"), "ABCDEFGH")
			typeInto(t, tt, i18n.T("settings.sync.accept.authorizer"), "a1b2c3d4e5f60789")
			click(t, tt, i18n.T("settings.sync.wizard.join"))
			want := i18n.T("settings.sync.err.fingerprint_mismatch")
			settle(t, tt, func() bool { return tt.HasText(want) }, "classified error")
			// The raw sentinel text must never be shown.
			if anyTextContains(tt, "sync: device fingerprint") {
				t.Fatalf("raw error text leaked: %v", tt.Texts())
			}
			if env.ctrl.syncUI().snapshot().wizard.flow != syncFlowJoin {
				t.Fatal("a failed join must leave the wizard open for another try")
			}
		})
	}
}

// ---------------------------------------------------------------------------
// Pairing (authorizing device)
// ---------------------------------------------------------------------------

func TestSyncPairingAuthorizerFlow(t *testing.T) {
	env := newSyncGUIEnv(t, i18n.English, true)
	tt := env.tester()
	env.fake.offer.ExpiresAt = tt.Now().Add(120 * time.Second)
	settle(t, tt, func() bool { return tt.HasText("air") }, "devices to load")

	click(t, tt, i18n.T("settings.sync.devices.add"))
	if !tt.HasText(i18n.T("settings.sync.pair.step1")) {
		t.Fatalf("pairing instructions missing: %v", tt.Texts())
	}
	if !buttonDisabled(t, tt, i18n.T("settings.sync.pair.review")) {
		t.Fatal("Review must be disabled without a join code")
	}
	typeInto(t, tt, i18n.T("settings.sync.pair.code"), "JOIN-CODE-PAYLOAD")
	click(t, tt, i18n.T("settings.sync.pair.review"))
	settle(t, tt, func() bool { return tt.HasText(formatSyncFingerprint(env.fake.peer.Fingerprint)) }, "peer fingerprint")
	if !tt.HasText(i18n.T("settings.sync.pair.compare")) {
		t.Fatalf("comparison instruction missing: %v", tt.Texts())
	}
	if got := env.fake.callCount("CreatePairing"); got != 0 {
		t.Fatalf("CreatePairing ran before the person reviewed the fingerprint (%d calls)", got)
	}

	click(t, tt, i18n.T("settings.sync.pair.generate"))
	settle(t, tt, func() bool { return tt.HasText(formatSyncCodeGroups("ABCDEFGH", 4)) }, "pairing code")
	env.fake.mu.Lock()
	inspected, paired := append([]string(nil), env.fake.inspected...), append([]string(nil), env.fake.paired...)
	env.fake.mu.Unlock()
	if len(inspected) != 1 || inspected[0] != "JOIN-CODE-PAYLOAD" || len(paired) != 1 || paired[0] != "JOIN-CODE-PAYLOAD" {
		t.Fatalf("join code not forwarded intact: inspected=%v paired=%v", inspected, paired)
	}
	for _, want := range []string{
		formatSyncFingerprint("a1b2c3d4e5f60789"),
		i18n.Tf("settings.sync.pair.offer.expires", "2:00"),
		i18n.T("settings.sync.pair.offer.hint"),
	} {
		if !tt.HasText(want) {
			t.Fatalf("offer missing %q: %v", want, tt.Texts())
		}
	}

	// The countdown ticks with the clock.
	tt.Advance(30 * time.Second)
	tt.Frame()
	if !tt.HasText(i18n.Tf("settings.sync.pair.offer.expires", "1:30")) {
		t.Fatalf("countdown did not advance: %v", tt.Texts())
	}
	// At expiry the code is withdrawn and a new one can be requested.
	tt.Advance(91 * time.Second)
	tt.Frame()
	if !tt.HasText(i18n.T("settings.sync.pair.offer.expired")) || tt.HasText(formatSyncCodeGroups("ABCDEFGH", 4)) {
		t.Fatalf("expired offer must hide the code: %v", tt.Texts())
	}
	if !hasButton(tt, i18n.T("settings.sync.pair.regenerate")) {
		t.Fatal("expired offer must offer to generate a new code")
	}
}

func TestSyncPairingEditingJoinCodeForgetsReviewedPeer(t *testing.T) {
	env := newSyncGUIEnv(t, i18n.English, true)
	tt := env.tester()
	env.fake.offer.ExpiresAt = tt.Now().Add(120 * time.Second)
	settle(t, tt, func() bool { return tt.HasText("air") }, "devices to load")
	click(t, tt, i18n.T("settings.sync.devices.add"))
	typeInto(t, tt, i18n.T("settings.sync.pair.code"), "FIRST")
	click(t, tt, i18n.T("settings.sync.pair.review"))
	settle(t, tt, func() bool { return env.ctrl.syncUI().snapshot().pair.peer != nil }, "peer review")

	typeInto(t, tt, i18n.T("settings.sync.pair.code"), "SECOND")
	snap := env.ctrl.syncUI().snapshot()
	if snap.pair.peer != nil || snap.pair.offer != nil {
		t.Fatalf("changing the join code must drop the reviewed peer and any offer: %+v", snap.pair)
	}
	env.ctrl.syncPairGenerate(ui.Services{})
	time.Sleep(30 * time.Millisecond)
	if env.fake.callCount("CreatePairing") != 0 {
		t.Fatal("generating must be impossible until the new code is reviewed")
	}
}

func TestSyncPairingErrorsAreClassified(t *testing.T) {
	env := newSyncGUIEnv(t, i18n.English, true)
	env.fake.fail("InspectJoinCode", ErrSyncAccountMismatch)
	tt := env.tester()
	settle(t, tt, func() bool { return tt.HasText("air") }, "devices to load")
	click(t, tt, i18n.T("settings.sync.devices.add"))
	typeInto(t, tt, i18n.T("settings.sync.pair.code"), "WRONG-ACCOUNT")
	click(t, tt, i18n.T("settings.sync.pair.review"))
	settle(t, tt, func() bool { return tt.HasText(i18n.T("settings.sync.err.account_mismatch")) }, "account mismatch message")
	if env.ctrl.syncUI().snapshot().pair.peer != nil {
		t.Fatal("a failed review must not produce a reviewed peer")
	}
}

// ---------------------------------------------------------------------------
// Devices
// ---------------------------------------------------------------------------

func TestSyncDevicesListAndRemoveRequiresConfirmation(t *testing.T) {
	env := newSyncGUIEnv(t, i18n.English, true)
	tt := env.tester()
	settle(t, tt, func() bool { return tt.HasText("air") }, "devices to load")

	if !tt.HasText(i18n.T("settings.sync.devices.self")) {
		t.Fatalf("this device must be marked: %v", tt.Texts())
	}
	if !tt.HasText(i18n.Tf("settings.sync.devices.fingerprint", "a1b2 c3d4 e5f6 0789")) {
		t.Fatalf("fingerprints must be shown grouped: %v", tt.Texts())
	}
	// Exactly one Remove button: this device cannot remove itself from here.
	removes := 0
	for _, info := range tt.AccessAll() {
		if info.Role == ui.RoleButton && info.Name == i18n.T("settings.sync.devices.remove") {
			removes++
		}
	}
	if removes != 1 {
		t.Fatalf("found %d Remove buttons, want exactly 1 (for the other device)", removes)
	}

	click(t, tt, i18n.T("settings.sync.devices.remove"))
	if !tt.HasText(i18n.Tf("settings.sync.devices.remove_confirm", "air")) {
		t.Fatalf("removal must be confirmed: %v", tt.Texts())
	}
	if env.fake.callCount("RemoveDevice") != 0 {
		t.Fatal("RemoveDevice ran before confirmation")
	}
	click(t, tt, i18n.T("settings.sync.devices.keep"))
	if tt.HasText(i18n.Tf("settings.sync.devices.remove_confirm", "air")) || env.fake.callCount("RemoveDevice") != 0 {
		t.Fatalf("Keep must dismiss the confirmation without removing: %v", tt.Texts())
	}

	click(t, tt, i18n.T("settings.sync.devices.remove"))
	click(t, tt, i18n.T("settings.sync.devices.remove_action"))
	settle(t, tt, func() bool { return env.fake.callCount("RemoveDevice") == 1 && !tt.HasText("air") }, "device removed and list refreshed")
	env.fake.mu.Lock()
	removed := append([]string(nil), env.fake.removed...)
	env.fake.mu.Unlock()
	if len(removed) != 1 || removed[0] != "air" {
		t.Fatalf("removed = %v, want [air]", removed)
	}
	settle(t, tt, func() bool { return tt.HasText(i18n.T("settings.sync.notice.device_removed")) }, "removal notice")
}

func TestSyncSelfRemovalIsRefusedByController(t *testing.T) {
	env := newSyncGUIEnv(t, i18n.English, true)
	tt := env.tester()
	settle(t, tt, func() bool { return tt.HasText("air") }, "devices to load")
	env.ctrl.syncRemoveDevice(ui.Services{}, "mini")
	time.Sleep(30 * time.Millisecond)
	if env.fake.callCount("RemoveDevice") != 0 {
		t.Fatal("the controller must refuse to remove this device")
	}
}

// ---------------------------------------------------------------------------
// Conflicts
// ---------------------------------------------------------------------------

func newConflict(id string, class coresync.DataClass, local, remote string) SyncConflict {
	return SyncConflict{
		ObjectID: id, ConflictID: id + "@air.v4", Class: class,
		LocalVersion: 3, RemoteVersion: 4,
		LocalPayload: []byte(local), RemotePayload: []byte(remote),
	}
}

func TestSyncConflictsListPreviewsAndPrivacy(t *testing.T) {
	env := newSyncGUIEnv(t, i18n.English, true)
	env.fake.conflicts = []SyncConflict{
		newConflict("snippets/personal/sig", coresync.Snippets, "Regards, Alice", "Cheers, A."),
		newConflict("clipboard_text/personal/1", coresync.ClipboardText, "hunter2-private-text", "other-private-text"),
	}
	tt := env.tester()
	settle(t, tt, func() bool { return tt.HasText("snippets/personal/sig") }, "conflicts to load")

	if !tt.HasText(i18n.Tf("settings.sync.conflicts.count", 2)) {
		t.Fatalf("conflict count missing: %v", tt.Texts())
	}
	for _, want := range []string{"Regards, Alice", "Cheers, A.", i18n.T("settings.sync.class.snippets"), "v3", "v4"} {
		if !anyTextContains(tt, want) {
			t.Fatalf("conflict list missing %q: %v", want, tt.Texts())
		}
	}
	// Clipboard text shows metadata only, never an excerpt.
	if anyTextContains(tt, "hunter2") || anyTextContains(tt, "other-private") {
		t.Fatalf("clipboard payload leaked into the conflict list: %v", tt.Texts())
	}
	if !tt.HasText(i18n.T("settings.sync.conflicts.hidden")) {
		t.Fatalf("hidden-content notice missing: %v", tt.Texts())
	}
}

func TestSyncConflictResolveBothWaysWithConfirmation(t *testing.T) {
	for _, tc := range []struct {
		name      string
		button    string
		confirm   string
		prompt    string
		wantTag   string
		keepLocal bool
	}{
		{"keep mine", "settings.sync.conflicts.keep_mine", "settings.sync.conflicts.keep_mine", "settings.sync.conflicts.confirm_mine", "snippets/personal/sig@air.v4:local", true},
		{"use other", "settings.sync.conflicts.use_other", "settings.sync.conflicts.use_other", "settings.sync.conflicts.confirm_other", "snippets/personal/sig@air.v4:remote", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newSyncGUIEnv(t, i18n.English, true)
			env.fake.conflicts = []SyncConflict{newConflict("snippets/personal/sig", coresync.Snippets, "mine", "theirs")}
			tt := env.tester()
			settle(t, tt, func() bool { return tt.HasText("snippets/personal/sig") }, "conflict list")

			click(t, tt, i18n.T(tc.button))
			if !tt.HasText(i18n.T(tc.prompt)) {
				t.Fatalf("destructive choice must be confirmed first: %v", tt.Texts())
			}
			if env.fake.callCount("ResolveConflict") != 0 {
				t.Fatal("ResolveConflict ran before confirmation")
			}
			// Escape-equivalent: the safe button backs out.
			click(t, tt, i18n.T("settings.sync.devices.keep"))
			if tt.HasText(i18n.T(tc.prompt)) || env.fake.callCount("ResolveConflict") != 0 {
				t.Fatalf("backing out must not resolve: %v", tt.Texts())
			}

			click(t, tt, i18n.T(tc.button))
			click(t, tt, i18n.T(tc.confirm))
			settle(t, tt, func() bool { return env.fake.callCount("ResolveConflict") == 1 }, "ResolveConflict call")
			env.fake.mu.Lock()
			resolved := append([]string(nil), env.fake.resolved...)
			env.fake.mu.Unlock()
			if len(resolved) != 1 || resolved[0] != tc.wantTag {
				t.Fatalf("resolved = %v, want [%s]", resolved, tc.wantTag)
			}
			settle(t, tt, func() bool { return tt.HasText(i18n.T("settings.sync.conflicts.empty")) }, "list to empty after resolution")
			if !tt.HasText(i18n.T("settings.sync.notice.conflict_resolved")) {
				t.Fatalf("resolution notice missing: %v", tt.Texts())
			}
		})
	}
}

func TestSyncConflictResolveFailureKeepsRowAndExplains(t *testing.T) {
	env := newSyncGUIEnv(t, i18n.English, true)
	env.fake.conflicts = []SyncConflict{newConflict("snippets/personal/sig", coresync.Snippets, "mine", "theirs")}
	env.fake.fail("ResolveConflict", coresync.ErrConflictNotFound)
	tt := env.tester()
	settle(t, tt, func() bool { return tt.HasText("snippets/personal/sig") }, "conflict list")
	click(t, tt, i18n.T("settings.sync.conflicts.keep_mine"))
	click(t, tt, i18n.T("settings.sync.conflicts.keep_mine"))
	settle(t, tt, func() bool { return tt.HasText(i18n.T("settings.sync.err.conflict_gone")) }, "failure message")
	if env.ctrl.syncUI().snapshot().conflicts.resolving != "" {
		t.Fatal("a failed resolution must release the row")
	}
}

// ---------------------------------------------------------------------------
// Recovery code card
// ---------------------------------------------------------------------------

func TestSyncRecoveryCardVerifiesUnconfirmedCode(t *testing.T) {
	env := newSyncGUIEnv(t, i18n.English, true)
	env.status.set(func(s *coresync.StatusSnapshot) { s.RecoveryReady = false })
	tt := env.tester()
	settle(t, tt, func() bool { return tt.HasText(i18n.T("settings.sync.recovery.unconfirmed")) }, "unconfirmed state")
	if !tt.HasText(i18n.T("settings.sync.recovery.paused")) {
		t.Fatalf("paused-sync warning missing: %v", tt.Texts())
	}
	// Sync now cannot run while the code is unconfirmed.
	if !buttonDisabled(t, tt, i18n.T("settings.sync.action.sync_now")) {
		t.Fatal("Sync now must be disabled until the recovery code is confirmed")
	}

	verify := i18n.T("settings.sync.recovery.verify.action")
	if !buttonDisabled(t, tt, verify) {
		t.Fatal("Verify must be disabled for an empty field")
	}
	field := i18n.T("settings.sync.recovery.verify.label")
	typeInto(t, tt, field, "SHORT")
	if !tt.HasText(i18n.Tf("settings.sync.invalid.code_len", 32, 5)) || !buttonDisabled(t, tt, verify) {
		t.Fatalf("a malformed code must be explained and blocked: %v", tt.Texts())
	}

	env.fake.onVerify = func() { env.status.set(func(s *coresync.StatusSnapshot) { s.RecoveryReady = true }) }
	typeInto(t, tt, field, formatSyncCodeGroups(env.fake.bootstrapCode, 4))
	click(t, tt, verify)
	settle(t, tt, func() bool { return tt.HasText(i18n.T("settings.sync.recovery.confirmed")) }, "confirmed state")
	env.fake.mu.Lock()
	verified := append([]string(nil), env.fake.verified...)
	env.fake.mu.Unlock()
	if len(verified) != 1 || verified[0] != env.fake.bootstrapCode {
		t.Fatalf("VerifyRecoveryCode got %v, want the normalised code", verified)
	}
	if env.ctrl.syncUI().snapshot().recovery.verify != "" {
		t.Fatal("the typed code must be cleared after a successful verification")
	}
	if tt.HasText(i18n.T("settings.sync.recovery.paused")) {
		t.Fatalf("paused warning must disappear once confirmed: %v", tt.Texts())
	}
}

func TestSyncRecoveryVerifyMismatchIsClassified(t *testing.T) {
	env := newSyncGUIEnv(t, i18n.English, true)
	env.fake.fail("VerifyRecoveryCode", ErrSyncRecoveryMismatch)
	tt := env.tester()
	settle(t, tt, func() bool { return tt.HasText(i18n.T("settings.sync.recovery.title")) }, "recovery card")
	typeInto(t, tt, i18n.T("settings.sync.recovery.verify.label"), strings.Repeat("ABCD", 8))
	click(t, tt, i18n.T("settings.sync.recovery.verify.action"))
	settle(t, tt, func() bool { return tt.HasText(i18n.T("settings.sync.err.recovery_mismatch")) }, "mismatch message")
}

func TestSyncRegenerateRecoveryIsCapabilityGated(t *testing.T) {
	env := newSyncGUIEnv(t, i18n.English, true)
	tt := env.tester()
	settle(t, tt, func() bool { return tt.HasText(i18n.T("settings.sync.recovery.title")) }, "recovery card")
	if hasButton(tt, i18n.T("settings.sync.recovery.regen")) {
		t.Fatal("regenerate must be hidden when the backend does not support it")
	}
	env.ctrl.syncRecoveryRegenerate(ui.Services{})
	time.Sleep(30 * time.Millisecond)
	if env.fake.callCount("RegenerateRecoveryCode") != 0 {
		t.Fatal("the controller must not call an unsupported capability")
	}
}

func TestSyncRegenerateRecoveryFlow(t *testing.T) {
	env := newSyncGUIEnv(t, i18n.English, true)
	env.fake.caps = SyncCapabilities{RegenerateRecovery: true}
	env.ctrl.SetSyncActions(env.fake) // re-read capabilities
	tt := env.tester()
	settle(t, tt, func() bool { return hasButton(tt, i18n.T("settings.sync.recovery.regen")) }, "regenerate button")

	click(t, tt, i18n.T("settings.sync.recovery.regen"))
	if !tt.HasText(i18n.T("settings.sync.recovery.regen.warning")) || env.fake.callCount("RegenerateRecoveryCode") != 0 {
		t.Fatalf("regeneration must warn before acting: %v", tt.Texts())
	}
	click(t, tt, i18n.T("settings.sync.recovery.regen.confirm"))
	grouped := formatSyncCodeGroups(env.fake.regenCode, 4)
	settle(t, tt, func() bool { return tt.HasText(grouped) }, "new recovery code")

	confirm := i18n.T("settings.sync.recovery.new.confirm")
	if !buttonDisabled(t, tt, confirm) {
		t.Fatal("confirming the new code must require typing it back")
	}
	typeInto(t, tt, i18n.T("settings.sync.reveal.echo.label"), grouped)
	if buttonDisabled(t, tt, confirm) {
		t.Fatalf("matching echo must enable confirmation: %v", tt.Texts())
	}
	click(t, tt, confirm)
	settle(t, tt, func() bool { return env.fake.callCount("VerifyRecoveryCode") == 1 }, "verification of the new code")
	env.fake.mu.Lock()
	verified := append([]string(nil), env.fake.verified...)
	env.fake.mu.Unlock()
	if len(verified) != 1 || verified[0] != env.fake.regenCode {
		t.Fatalf("verified %v, want the regenerated code", verified)
	}
	settle(t, tt, func() bool { return env.ctrl.syncUI().snapshot().recovery.newCode == "" }, "new code to be wiped")
	if anyTextContains(tt, grouped) {
		t.Fatalf("the new code must leave the screen once confirmed: %v", tt.Texts())
	}
}

// ---------------------------------------------------------------------------
// Sync now
// ---------------------------------------------------------------------------

func TestSyncNowRunsAndSummarises(t *testing.T) {
	env := newSyncGUIEnv(t, i18n.English, true)
	env.fake.run = SyncRunSummary{Pulled: 3, Ingested: 5, Conflicts: 1, Diagnostics: 2}
	tt := env.tester()
	settle(t, tt, func() bool { return !buttonDisabled(t, tt, i18n.T("settings.sync.action.sync_now")) }, "Sync now to be enabled")
	click(t, tt, i18n.T("settings.sync.action.sync_now"))
	settle(t, tt, func() bool { return tt.HasText(i18n.Tf("settings.sync.run.summary", 3, 5, 1)) }, "run summary")
	if !tt.HasText(i18n.Tf("settings.sync.run.diagnostics", 2)) {
		t.Fatalf("skipped-items note missing: %v", tt.Texts())
	}
}

func TestSyncNowFailureIsExplained(t *testing.T) {
	env := newSyncGUIEnv(t, i18n.English, true)
	env.fake.fail("SyncNow", coresync.ErrStoreDeviceRevoked)
	tt := env.tester()
	settle(t, tt, func() bool { return !buttonDisabled(t, tt, i18n.T("settings.sync.action.sync_now")) }, "Sync now to be enabled")
	click(t, tt, i18n.T("settings.sync.action.sync_now"))
	settle(t, tt, func() bool { return tt.HasText(i18n.T("settings.sync.err.device_revoked")) }, "revocation message")
}

// ---------------------------------------------------------------------------
// Non-blocking rendering, lanes, lifecycle
// ---------------------------------------------------------------------------

func TestSyncSlowBackendNeverBlocksRendering(t *testing.T) {
	env := newSyncGUIEnv(t, i18n.English, false)
	tt := env.tester()
	click(t, tt, i18n.T("settings.sync.setup.new.action"))
	settle(t, tt, func() bool { return env.ctrl.syncUI().snapshot().wizard.device != "" }, "defaults")
	click(t, tt, i18n.T("settings.sync.wizard.next"))

	gate := make(chan struct{})
	env.fake.mu.Lock()
	env.fake.gate = gate
	env.fake.mu.Unlock()
	click(t, tt, i18n.T("settings.sync.wizard.create"))
	settle(t, tt, func() bool { return env.fake.callCount("Bootstrap") == 1 }, "Bootstrap to start")

	for i := range 5 {
		start := time.Now()
		tt.Frame()
		if d := time.Since(start); d > 150*time.Millisecond {
			t.Fatalf("frame %d took %v while the backend was blocked", i, d)
		}
	}
	if !tt.HasText(i18n.T("settings.sync.wizard.creating")) {
		t.Fatalf("busy label missing: %v", tt.Texts())
	}
	if !buttonDisabled(t, tt, i18n.T("settings.sync.wizard.creating")) || !buttonDisabled(t, tt, i18n.T("settings.sync.wizard.back")) {
		t.Fatal("buttons must be disabled while the setup call is in flight")
	}
	// A second click must not start a second Bootstrap.
	env.ctrl.syncWizardBootstrap(ui.Services{})
	if env.fake.callCount("Bootstrap") != 1 {
		t.Fatalf("Bootstrap ran %d times, want 1 (lane is single-flight)", env.fake.callCount("Bootstrap"))
	}
	// Cancel is refused mid-flight: its result would have nowhere to go.
	if env.ctrl.syncWizardCancel(true) {
		t.Fatal("wizard must not close while setup is running")
	}

	close(gate)
	grouped := formatSyncCodeGroups(env.fake.bootstrapCode, 4)
	settle(t, tt, func() bool { return tt.HasText(grouped) }, "code to appear after the backend returns")
}

func TestSyncStaleResultsAreDroppedWhenBackendChanges(t *testing.T) {
	env := newSyncGUIEnv(t, i18n.English, false)
	tt := env.tester()
	click(t, tt, i18n.T("settings.sync.setup.new.action"))
	settle(t, tt, func() bool { return env.ctrl.syncUI().snapshot().wizard.device != "" }, "defaults")
	click(t, tt, i18n.T("settings.sync.wizard.next"))

	gate := make(chan struct{})
	env.fake.mu.Lock()
	env.fake.gate = gate
	env.fake.mu.Unlock()
	click(t, tt, i18n.T("settings.sync.wizard.create"))
	settle(t, tt, func() bool { return env.fake.callCount("Bootstrap") == 1 }, "Bootstrap to start")

	// The host swaps the backend while the old call is still running.
	env.ctrl.SetSyncActions(nil)
	close(gate)
	time.Sleep(60 * time.Millisecond)
	snap := env.ctrl.syncUI().snapshot()
	if snap.wizard.recoveryCode != "" || snap.wizard.flow != syncFlowNone {
		t.Fatalf("a result from a replaced backend must be discarded, got %+v", snap.wizard)
	}
}

func TestSyncStartRefusesWithoutBackendOrWhenBusy(t *testing.T) {
	ctrl := &AppController{}
	defer ctrl.Close()
	if ctrl.syncStart(ui.Services{}, syncJob{lane: laneRun, timeout: time.Second, work: func(context.Context, SyncActions) (syncApply, error) { return nil, nil }}) {
		t.Fatal("syncStart must refuse when no backend is installed")
	}
}

func TestSyncCloseWipesSecrets(t *testing.T) {
	env := newSyncGUIEnv(t, i18n.English, false)
	tt := env.tester()
	click(t, tt, i18n.T("settings.sync.setup.new.action"))
	settle(t, tt, func() bool { return env.ctrl.syncUI().snapshot().wizard.device != "" }, "defaults")
	click(t, tt, i18n.T("settings.sync.wizard.next"))
	click(t, tt, i18n.T("settings.sync.wizard.create"))
	settle(t, tt, func() bool { return env.ctrl.syncUI().snapshot().wizard.recoveryCode != "" }, "code in state")
	st := env.ctrl.syncUI()
	st.mu.Lock()
	st.recovery.newCode = "SOMETHINGELSE"
	st.recovery.verify = "TYPEDCODE"
	st.mu.Unlock()

	env.ctrl.Close()

	st.mu.Lock()
	defer st.mu.Unlock()
	if st.wizard.recoveryCode != "" || st.wizard.echo != "" || st.wizard.recoveryIn != "" ||
		st.recovery.newCode != "" || st.recovery.newEcho != "" || st.recovery.verify != "" {
		t.Fatalf("Close left secrets in memory: wizard=%+v recovery=%+v", st.wizard, st.recovery)
	}
	if st.actions != nil {
		t.Fatal("Close must detach the backend")
	}
}

func TestSyncControllersDoNotShareState(t *testing.T) {
	a, b := &AppController{}, &AppController{}
	defer a.Close()
	defer b.Close()
	a.SetSyncActions(&fakeSyncActions{errs: map[string]error{}})
	a.syncUI().mu.Lock()
	a.syncUI().wizard.recoveryCode = "SECRET"
	a.syncUI().mu.Unlock()
	if b.syncUI().snapshot().hasActions || b.syncUI().snapshot().wizard.recoveryCode != "" {
		t.Fatal("sync UI state leaked between controllers")
	}
}

func TestSetSyncActionsResetsPendingState(t *testing.T) {
	env := newSyncGUIEnv(t, i18n.English, false)
	st := env.ctrl.syncUI()
	st.mu.Lock()
	st.wizard = syncWizardState{flow: syncFlowNew, step: syncStepRecovery, recoveryCode: "SECRET", echo: "SEC"}
	st.recovery.newCode = "ANOTHER"
	st.mu.Unlock()
	env.ctrl.SetSyncActions(newFakeSyncActions(t))
	snap := st.snapshot()
	if snap.wizard.flow != syncFlowNone || snap.wizard.recoveryCode != "" || snap.recovery.newCode != "" {
		t.Fatalf("installing a backend must drop pending secrets: %+v %+v", snap.wizard, snap.recovery)
	}
}

// ---------------------------------------------------------------------------
// Language and rendering sweeps
// ---------------------------------------------------------------------------

// syncPageStates drives the page into each of its distinct states.
func syncPageStates(t *testing.T, lang i18n.Language) map[string]func(env *syncGUIEnv, tt *ui.Tester) {
	return map[string]func(env *syncGUIEnv, tt *ui.Tester){
		"landing": func(env *syncGUIEnv, tt *ui.Tester) {},
		"wizard target": func(env *syncGUIEnv, tt *ui.Tester) {
			click(t, tt, i18n.T("settings.sync.setup.new.action"))
			settle(t, tt, func() bool { return env.ctrl.syncUI().snapshot().wizard.device != "" }, "defaults")
		},
		"wizard scope": func(env *syncGUIEnv, tt *ui.Tester) {
			click(t, tt, i18n.T("settings.sync.setup.new.action"))
			settle(t, tt, func() bool { return env.ctrl.syncUI().snapshot().wizard.device != "" }, "defaults")
			click(t, tt, i18n.T("settings.sync.wizard.next"))
		},
		"wizard recovery": func(env *syncGUIEnv, tt *ui.Tester) {
			click(t, tt, i18n.T("settings.sync.setup.new.action"))
			settle(t, tt, func() bool { return env.ctrl.syncUI().snapshot().wizard.device != "" }, "defaults")
			click(t, tt, i18n.T("settings.sync.wizard.next"))
			click(t, tt, i18n.T("settings.sync.wizard.create"))
			settle(t, tt, func() bool { return tt.HasText(formatSyncCodeGroups(env.fake.bootstrapCode, 4)) }, "code")
		},
		"join code": func(env *syncGUIEnv, tt *ui.Tester) {
			click(t, tt, i18n.T("settings.sync.setup.join.action"))
			settle(t, tt, func() bool { return env.ctrl.syncUI().snapshot().wizard.device != "" }, "defaults")
			click(t, tt, i18n.T("settings.sync.wizard.next"))
			settle(t, tt, func() bool { return tt.HasText(i18n.T("settings.sync.join.have_code")) }, "join code step")
		},
		"join accept": func(env *syncGUIEnv, tt *ui.Tester) {
			click(t, tt, i18n.T("settings.sync.setup.join.action"))
			settle(t, tt, func() bool { return env.ctrl.syncUI().snapshot().wizard.device != "" }, "defaults")
			click(t, tt, i18n.T("settings.sync.wizard.next"))
			settle(t, tt, func() bool { return tt.HasText(i18n.T("settings.sync.join.have_code")) }, "join code step")
			click(t, tt, i18n.T("settings.sync.join.have_code"))
		},
	}
}

func TestSyncWizardScreensAreFullyTranslated(t *testing.T) {
	for _, lang := range []i18n.Language{i18n.English, i18n.Chinese} {
		for name := range syncPageStates(t, lang) {
			t.Run(string(lang)+"/"+name, func(t *testing.T) {
				env := newSyncGUIEnv(t, lang, false)
				tt := env.tester()
				syncPageStates(t, lang)[name](env, tt)
				tt.Frame()
				assertSyncScreenClean(t, tt, lang)
			})
		}
	}
}

func TestSyncConfiguredScreenIsFullyTranslated(t *testing.T) {
	for _, lang := range []i18n.Language{i18n.English, i18n.Chinese} {
		t.Run(string(lang), func(t *testing.T) {
			env := newSyncGUIEnv(t, lang, true)
			env.fake.caps = SyncCapabilities{RegenerateRecovery: true}
			env.ctrl.SetSyncActions(env.fake)
			env.fake.conflicts = []SyncConflict{newConflict("snippets/personal/sig", coresync.Snippets, "mine", "theirs")}
			env.fake.run = SyncRunSummary{Pulled: 1, Diagnostics: 1}
			tt := env.tester()
			env.fake.offer.ExpiresAt = tt.Now().Add(time.Minute)
			settle(t, tt, func() bool { return tt.HasText("snippets/personal/sig") && tt.HasText("air") }, "lists to load")
			click(t, tt, i18n.T("settings.sync.devices.add"))
			typeInto(t, tt, i18n.T("settings.sync.pair.code"), "JOIN")
			click(t, tt, i18n.T("settings.sync.pair.review"))
			settle(t, tt, func() bool { return tt.HasText(i18n.T("settings.sync.pair.compare")) }, "review")
			click(t, tt, i18n.T("settings.sync.pair.generate"))
			settle(t, tt, func() bool { return tt.HasText(i18n.T("settings.sync.pair.offer.hint")) }, "offer")
			click(t, tt, i18n.T("settings.sync.conflicts.keep_mine"))
			click(t, tt, i18n.T("settings.sync.recovery.regen"))
			assertSyncScreenClean(t, tt, lang)
		})
	}
}

// assertSyncScreenClean fails on text that is a raw i18n key, and — in English —
// on any Han character, which would be an untranslated string.
func assertSyncScreenClean(t *testing.T, tt *ui.Tester, lang i18n.Language) {
	t.Helper()
	for _, s := range tt.Texts() {
		if strings.Contains(s, "settings.sync.") || strings.Contains(s, "kit.prop.") {
			t.Fatalf("[%s] raw i18n key on screen: %q", lang, s)
		}
		if lang == i18n.English && containsHan(s) {
			t.Fatalf("[English] Chinese text on screen: %q", s)
		}
	}
	if len(tt.Texts()) == 0 {
		t.Fatalf("[%s] nothing rendered", lang)
	}
}

func TestSyncPageRendersAtMinimumSize(t *testing.T) {
	for _, configured := range []bool{false, true} {
		for _, dark := range []bool{false, true} {
			env := newSyncGUIEnv(t, i18n.English, configured)
			env.fake.conflicts = []SyncConflict{newConflict("snippets/personal/sig", coresync.Snippets, "mine", "theirs")}
			tt := ui.NewTester(env.ctrl.SettingsView, 760, 500)
			tt.SetDark(dark)
			settle(t, tt, func() bool {
				return tt.HasText(i18n.T("settings.section.sync.hint")) &&
					(!configured || tt.HasText(i18n.T("settings.sync.devices.title")))
			}, "sync page at minimum size")
			img := tt.Image()
			if img == nil || img.Bounds().Empty() || distinctShades(img) < 8 {
				t.Fatalf("configured=%v dark=%v: page looks empty", configured, dark)
			}
		}
	}
}

// TestSyncSourceKeyLiteralsAreRegistered catches typos in keys that reach the UI
// through struct fields (job notices, error rules) where the AST guard in
// i18n_guard_test.go cannot see them.
func TestSyncSourceKeyLiteralsAreRegistered(t *testing.T) {
	files := []string{"controller_sync.go", "settings_sync.go", "settings_sync_setup.go", "settings_sync_conflicts.go", "settings_sync_codes.go"}
	seen := map[string]bool{}
	for _, name := range files {
		src := readSourceFile(t, name)
		for _, key := range syncKeyLiteral.FindAllString(src, -1) {
			key = strings.Trim(key, `"`)
			if seen[key] {
				continue
			}
			seen[key] = true
			if !hasBothLanguages(key) {
				t.Errorf("%s references i18n key %q that is not registered in both languages", name, key)
			}
		}
	}
	if len(seen) < 100 {
		t.Fatalf("only %d sync keys found in sources; the scan is not working", len(seen))
	}
}

var syncKeyLiteral = regexp.MustCompile(`"settings\.(sync|section\.sync)[a-z0-9_.]*"`)

func readSourceFile(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(b)
}

// A mistyped recovery code must not strand the person in the wizard: pairing is
// already done by then, so the wizard closes and the Recovery card takes over.
func TestSyncJoinWithWrongRecoveryCodeStillJoinsAndAsksToVerify(t *testing.T) {
	env := newSyncGUIEnv(t, i18n.English, false)
	env.fake.fail("VerifyRecoveryCode", ErrSyncRecoveryMismatch)
	env.fake.onAccept = func() {
		env.status.set(func(s *coresync.StatusSnapshot) {
			*s = configuredSyncSnapshot()
			s.RecoveryReady = false
		})
	}
	tt := env.tester()
	click(t, tt, i18n.T("settings.sync.setup.join.action"))
	settle(t, tt, func() bool { return env.ctrl.syncUI().snapshot().wizard.device != "" }, "defaults")
	click(t, tt, i18n.T("settings.sync.wizard.next"))
	settle(t, tt, func() bool { return tt.HasText(i18n.T("settings.sync.join.have_code")) }, "join code step")
	click(t, tt, i18n.T("settings.sync.join.have_code"))
	typeInto(t, tt, i18n.T("settings.sync.accept.payload"), "{}")
	typeInto(t, tt, i18n.T("settings.sync.accept.short_code"), "ABCDEFGH")
	typeInto(t, tt, i18n.T("settings.sync.accept.authorizer"), "a1b2c3d4e5f60789")
	typeInto(t, tt, i18n.T("settings.sync.accept.recovery"), strings.Repeat("ABCD", 8))
	click(t, tt, i18n.T("settings.sync.wizard.join"))

	settle(t, tt, func() bool { return tt.HasText(i18n.T("settings.sync.notice.joined_unverified")) }, "warning that the code did not match")
	if env.ctrl.syncUI().snapshot().wizard.flow != syncFlowNone {
		t.Fatal("the wizard must close: the device has already joined")
	}
	settle(t, tt, func() bool { return tt.HasText(i18n.T("settings.sync.recovery.unconfirmed")) }, "recovery card in the unconfirmed state")
	if !tt.HasText(i18n.T("settings.sync.recovery.paused")) {
		t.Fatalf("the person must be told sync is paused and where to fix it: %v", tt.Texts())
	}
}

func TestSyncBackendPanicBecomesAnErrorAndReleasesTheLane(t *testing.T) {
	env := newSyncGUIEnv(t, i18n.English, true)
	env.fake.panics["SyncNow"] = true
	tt := env.tester()
	settle(t, tt, func() bool { return !buttonDisabled(t, tt, i18n.T("settings.sync.action.sync_now")) }, "Sync now to be enabled")
	click(t, tt, i18n.T("settings.sync.action.sync_now"))
	settle(t, tt, func() bool { return tt.HasText(i18n.T("settings.sync.err.generic")) }, "generic error after the panic")

	// The panic value (which here "leaks" a secret) must never reach the screen.
	if anyTextContains(tt, "JBSWY3DP") || anyTextContains(tt, "backend bug") {
		t.Fatalf("panic text leaked: %v", tt.Texts())
	}
	// The lane is usable again.
	env.fake.mu.Lock()
	env.fake.panics["SyncNow"] = false
	env.fake.mu.Unlock()
	settle(t, tt, func() bool { return !buttonDisabled(t, tt, i18n.T("settings.sync.action.sync_now")) }, "Sync now to be enabled again")
	click(t, tt, i18n.T("settings.sync.action.sync_now"))
	settle(t, tt, func() bool {
		return env.fake.callCount("SyncNow") == 2 && !tt.HasText(i18n.T("settings.sync.err.generic"))
	}, "a clean second run")
}

func TestSyncRecoveryEchoFieldTakesFocusWhenCodeAppears(t *testing.T) {
	env := newSyncGUIEnv(t, i18n.English, false)
	tt := env.tester()
	click(t, tt, i18n.T("settings.sync.setup.new.action"))
	settle(t, tt, func() bool { return env.ctrl.syncUI().snapshot().wizard.device != "" }, "defaults")
	click(t, tt, i18n.T("settings.sync.wizard.next"))
	click(t, tt, i18n.T("settings.sync.wizard.create"))
	settle(t, tt, func() bool { return tt.HasText(formatSyncCodeGroups(env.fake.bootstrapCode, 4)) }, "code")
	tt.Frame()
	if !tt.Focused(i18n.T("settings.sync.reveal.echo.label")) {
		t.Fatalf("the echo field should hold the focus so the person can type at once: %v", tt.Texts())
	}
}

// ---------------------------------------------------------------------------
// Findings from the independent review
// ---------------------------------------------------------------------------

// The status reader reports LoggedIn (with the invented account "local-dir") for an
// install that merely has a shared folder or a confirmed-recovery flag. Such a
// device is in no account: the page must offer set-up, not account management.
func TestSyncPageTreatsAFolderWithoutADeviceAsNotSetUp(t *testing.T) {
	for _, tc := range []struct {
		name string
		snap coresync.StatusSnapshot
	}{
		{"only a default folder exists", coresync.StatusSnapshot{LoggedIn: true, Account: "local-di…", SyncDir: "/some/folder", AllowedClasses: coresync.Phase1SyncPlan().AllowedClasses()}},
		{"a failed bootstrap left the recovery flag", coresync.StatusSnapshot{LoggedIn: true, RecoveryReady: true, Account: "local-di…", AllowedClasses: coresync.Phase1SyncPlan().AllowedClasses()}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newSyncGUIEnv(t, i18n.English, false)
			env.status.set(func(s *coresync.StatusSnapshot) { *s = tc.snap })
			tt := env.tester()
			settle(t, tt, func() bool { return tt.HasText(i18n.T("settings.sync.setup.title")) }, "the set-up screen")
			if !hasButton(tt, i18n.T("settings.sync.setup.new.action")) || !hasButton(tt, i18n.T("settings.sync.setup.join.action")) {
				t.Fatalf("set-up and join must be offered: %v", tt.Texts())
			}
			for _, key := range []string{"settings.sync.recovery.title", "settings.sync.devices.title", "settings.sync.conflicts.title"} {
				if tt.HasText(i18n.T(key)) {
					t.Fatalf("management card %q shown for a device that is in no account: %v", i18n.T(key), tt.Texts())
				}
			}
			// The status card must agree with the screen: not "Signed in".
			if tt.HasText(i18n.T("settings.sync.status.signed_in")) || !tt.HasText(i18n.T("settings.sync.status.not_configured")) {
				t.Fatalf("status card contradicts the set-up screen: %v", tt.Texts())
			}
			if env.fake.callCount("Devices") != 0 || env.fake.callCount("Conflicts") != 0 {
				t.Fatal("no account calls may be made for a device that is in no account")
			}
		})
	}
}

func TestSyncEffectiveSnapshot(t *testing.T) {
	if got := syncEffectiveSnapshot(coresync.StatusSnapshot{LoggedIn: true, Account: "x", DeviceID: "mini"}); !got.LoggedIn {
		t.Error("a device with an id is in an account")
	}
	if got := syncEffectiveSnapshot(coresync.StatusSnapshot{LoggedIn: true, Account: "x"}); got.LoggedIn {
		t.Error("an install without a device id is in no account")
	}
	if got := syncEffectiveSnapshot(coresync.StatusSnapshot{LoggedIn: true, DeviceID: "  "}); got.LoggedIn {
		t.Error("a blank device id is no device id")
	}
	if got := syncEffectiveSnapshot(coresync.StatusSnapshot{}); got.LoggedIn {
		t.Error("an empty snapshot stays signed out")
	}
}

// The recovery code is shown once and the backend already counts it as confirmed
// before it is shown, so "confirmed" cannot mean "saved". The UI keeps its own,
// persisted, answer: it survives closing the window and restarting the app.
func TestSyncRecoveryUnsavedFlagSurvivesCloseAndRestart(t *testing.T) {
	env := newSyncGUIEnv(t, i18n.English, false)
	tt := env.tester()
	click(t, tt, i18n.T("settings.sync.setup.new.action"))
	settle(t, tt, func() bool { return env.ctrl.syncUI().snapshot().wizard.device != "" }, "defaults")
	click(t, tt, i18n.T("settings.sync.wizard.next"))
	if env.ctrl.syncRecoveryUnsaved() {
		t.Fatal("nothing is unsaved before a code exists")
	}
	env.fake.onBootstrap = func() { env.status.set(func(s *coresync.StatusSnapshot) { *s = configuredSyncSnapshot() }) }
	click(t, tt, i18n.T("settings.sync.wizard.create"))
	settle(t, tt, func() bool { return tt.HasText(formatSyncCodeGroups(env.fake.bootstrapCode, 4)) }, "recovery code")

	// 1. The moment the code is on screen, the flag is already on disk.
	if !env.ctrl.syncRecoveryUnsaved() {
		t.Fatal("the unsaved flag must be set as soon as the code is shown")
	}
	statePath := filepath.Join(env.ctrl.ConfigStore.Directory(), uiStateFileName)
	raw, err := os.ReadFile(statePath)
	if err != nil || !strings.Contains(string(raw), `"syncRecoveryUnsaved": true`) {
		t.Fatalf("the flag must be durable immediately (ui-state.json = %q, err %v)", raw, err)
	}
	if strings.Contains(string(raw), env.fake.bootstrapCode) {
		t.Fatal("the code itself must never be written to disk")
	}

	// 2. While it is on screen the page counts as having unsaved changes.
	if !env.ctrl.settingsPageDirty("sync") || !env.ctrl.anySettingsPageDirty() {
		t.Fatal("a recovery code on screen must mark the Sync page (and the window) as edited")
	}
	if !hasDirtyDot(tt, "sync") {
		t.Fatalf("the rail must show the unsaved dot on the Sync page: %v", tt.Texts())
	}

	// 3. Closing without confirming (Close anyway) keeps the flag and says so.
	click(t, tt, i18n.T("settings.sync.wizard.cancel"))
	click(t, tt, i18n.T("settings.sync.reveal.close_anyway"))
	if env.ctrl.settingsPageDirty("sync") {
		t.Fatal("once the code is gone nothing is left to lose")
	}
	tt.Frame()
	if hasDirtyDot(tt, "sync") {
		t.Fatal("the unsaved dot must disappear once the code is gone")
	}
	settle(t, tt, func() bool { return tt.HasText(i18n.T("settings.sync.recovery.unsaved")) }, "the card must say the code was never confirmed as saved")
	if tt.HasText(i18n.T("settings.sync.recovery.confirmed")) {
		t.Fatalf("the card must not claim 'Confirmed' for a code nobody confirmed: %v", tt.Texts())
	}
	if !tt.HasText(i18n.T("settings.sync.recovery.unsaved_hint")) || !tt.HasText(i18n.T("settings.sync.notice.recovery_unsaved")) {
		t.Fatalf("warning and notice must agree: %v", tt.Texts())
	}

	// 4. A restart: a new controller on the same config directory still knows.
	dir := env.ctrl.ConfigStore.Directory()
	env.ctrl.Close()
	restarted := newSyncGUIEnvAt(t, i18n.English, dir)
	if !restarted.ctrl.syncRecoveryUnsaved() {
		t.Fatal("the flag must survive an app restart")
	}
	tt2 := restarted.tester()
	settle(t, tt2, func() bool { return tt2.HasText(i18n.T("settings.sync.recovery.unsaved")) }, "the warning after a restart")

	// 5. Typing the code correctly proves it is saved and clears the flag.
	restarted.fake.onVerify = func() {}
	typeInto(t, tt2, i18n.T("settings.sync.recovery.verify.label"), formatSyncCodeGroups(env.fake.bootstrapCode, 4))
	click(t, tt2, i18n.T("settings.sync.recovery.verify.action"))
	settle(t, tt2, func() bool { return !restarted.ctrl.syncRecoveryUnsaved() }, "the flag to clear after a successful verification")
	settle(t, tt2, func() bool { return tt2.HasText(i18n.T("settings.sync.recovery.confirmed")) }, "'Confirmed' once the code was typed")
	raw, _ = os.ReadFile(statePath)
	if strings.Contains(string(raw), "syncRecoveryUnsaved") {
		t.Fatalf("a cleared flag must leave the file: %s", raw)
	}
}

func TestSyncRecoveryUnsavedCanBeDismissedByTheirWord(t *testing.T) {
	env := newSyncGUIEnv(t, i18n.English, true)
	env.ctrl.setSyncRecoveryUnsaved(true)
	tt := env.tester()
	settle(t, tt, func() bool { return tt.HasText(i18n.T("settings.sync.recovery.unsaved_hint")) }, "the warning")
	click(t, tt, i18n.T("settings.sync.recovery.unsaved_dismiss"))
	settle(t, tt, func() bool { return tt.HasText(i18n.T("settings.sync.recovery.confirmed")) }, "'Confirmed' after \"I've saved it\"")
	if env.ctrl.syncRecoveryUnsaved() {
		t.Fatal("the flag must clear")
	}
}

// Finishing the wizard (typing the code back) clears the flag.
func TestSyncFinishingTheWizardClearsTheUnsavedFlag(t *testing.T) {
	env := newSyncGUIEnv(t, i18n.English, false)
	tt := env.tester()
	click(t, tt, i18n.T("settings.sync.setup.new.action"))
	settle(t, tt, func() bool { return env.ctrl.syncUI().snapshot().wizard.device != "" }, "defaults")
	click(t, tt, i18n.T("settings.sync.wizard.next"))
	click(t, tt, i18n.T("settings.sync.wizard.create"))
	grouped := formatSyncCodeGroups(env.fake.bootstrapCode, 4)
	settle(t, tt, func() bool { return tt.HasText(grouped) }, "code")
	if !env.ctrl.syncRecoveryUnsaved() {
		t.Fatal("precondition: unsaved while the code is shown")
	}
	typeInto(t, tt, i18n.T("settings.sync.reveal.echo.label"), grouped)
	click(t, tt, i18n.T("settings.sync.wizard.finish"))
	if env.ctrl.syncRecoveryUnsaved() || env.ctrl.settingsPageDirty("sync") {
		t.Fatal("typing the code back must clear both the flag and the edited mark")
	}
}

// The code must not be selectable: selected text is copied with a plain Cmd+C,
// which bypasses the user-only, auto-clearing, history-excluding path of the Copy
// button.
func TestSyncRecoveryCodeCannotBeSelectedAndCopiedAsPlainText(t *testing.T) {
	env := newSyncGUIEnv(t, i18n.English, false)
	tt := env.tester()
	click(t, tt, i18n.T("settings.sync.setup.new.action"))
	settle(t, tt, func() bool { return env.ctrl.syncUI().snapshot().wizard.device != "" }, "defaults")
	click(t, tt, i18n.T("settings.sync.wizard.next"))
	click(t, tt, i18n.T("settings.sync.wizard.create"))
	grouped := formatSyncCodeGroups(env.fake.bootstrapCode, 4)
	settle(t, tt, func() bool { return tt.HasText(grouped) }, "code")

	tt.SetClipboard("")
	// Click the code, select everything, copy.
	if err := tt.Click(grouped); err != nil {
		t.Fatalf("click the code: %v", err)
	}
	tt.Key(primaryMod(), ui.KeyA)
	tt.Key(primaryMod(), ui.KeyC)
	tt.Frame()
	if got := tt.Clipboard(); strings.Contains(got, env.fake.bootstrapCode) || strings.Contains(got, grouped) {
		t.Fatalf("select-all + copy put the recovery code on the plain clipboard: %q", got)
	}
	// The sanctioned path still works.
	click(t, tt, i18n.T("settings.sync.reveal.copy"))
	if !env.ctrl.SensitiveClipboardState().Active {
		t.Fatal("the Copy button must still copy through the sensitive path")
	}
	_ = env.ctrl.ClearSensitiveClipboardNow()
}

// Wording of the errors on the pairing panel refers to the device being added.
func TestSyncPairingErrorWordingNamesThePeerNotThisDevice(t *testing.T) {
	env := newSyncGUIEnv(t, i18n.English, true)
	env.fake.fail("InspectJoinCode", coresync.ErrStoreDeviceRevoked)
	tt := env.tester()
	settle(t, tt, func() bool { return tt.HasText("air") }, "devices")
	click(t, tt, i18n.T("settings.sync.devices.add"))
	typeInto(t, tt, i18n.T("settings.sync.pair.code"), "CODE")
	click(t, tt, i18n.T("settings.sync.pair.review"))
	settle(t, tt, func() bool { return tt.HasText(i18n.T("settings.sync.err.peer_revoked")) }, "peer wording")
	if tt.HasText(i18n.T("settings.sync.err.device_revoked")) {
		t.Fatalf("'This device was removed' would be false here: %v", tt.Texts())
	}
	// Elsewhere the same error is about this device.
	if got := laneSyncError(laneRun, syncErrorInfo{Key: "settings.sync.err.device_revoked"}); got.Key != "settings.sync.err.device_revoked" {
		t.Fatalf("outside pairing the wording must stay about this device, got %q", got.Key)
	}
}

// A timeout while checking the code says nothing about the code; only a real
// mismatch may be reported as one.
func TestSyncJoinReportsAMismatchOnlyWhenTheCodeDidNotMatch(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"wrong code", ErrSyncRecoveryMismatch, "settings.sync.notice.joined_unverified"},
		{"timeout", context.DeadlineExceeded, "settings.sync.notice.joined_verify_failed"},
		{"backend closed", errors.New("sync actions: closed"), "settings.sync.notice.joined_verify_failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newSyncGUIEnv(t, i18n.English, false)
			env.fake.fail("VerifyRecoveryCode", tc.err)
			env.fake.onAccept = func() {
				env.status.set(func(s *coresync.StatusSnapshot) { *s = configuredSyncSnapshot(); s.RecoveryReady = false })
			}
			tt := env.tester()
			click(t, tt, i18n.T("settings.sync.setup.join.action"))
			settle(t, tt, func() bool { return env.ctrl.syncUI().snapshot().wizard.device != "" }, "defaults")
			click(t, tt, i18n.T("settings.sync.wizard.next"))
			settle(t, tt, func() bool { return tt.HasText(i18n.T("settings.sync.join.have_code")) }, "join code step")
			click(t, tt, i18n.T("settings.sync.join.have_code"))
			typeInto(t, tt, i18n.T("settings.sync.accept.payload"), "{}")
			typeInto(t, tt, i18n.T("settings.sync.accept.short_code"), "ABCDEFGH")
			typeInto(t, tt, i18n.T("settings.sync.accept.authorizer"), "a1b2c3d4e5f60789")
			typeInto(t, tt, i18n.T("settings.sync.accept.recovery"), strings.Repeat("ABCD", 8))
			click(t, tt, i18n.T("settings.sync.wizard.join"))
			settle(t, tt, func() bool { return tt.HasText(i18n.T(tc.want)) }, "the right notice")
		})
	}
}

// The backend registers the new device as soon as the pairing code exists, so it
// must appear in the list at once rather than after the periodic refresh.
func TestSyncDeviceListRefreshesWhenAPairingCodeIsGenerated(t *testing.T) {
	env := newSyncGUIEnv(t, i18n.English, true)
	env.fake.devices = []SyncDevice{{ID: "mini", Fingerprint: "a1b2c3d4e5f60789", Self: true}}
	tt := env.tester()
	env.fake.offer.ExpiresAt = tt.Now().Add(120 * time.Second)
	settle(t, tt, func() bool { return env.fake.callCount("Devices") >= 1 && !tt.HasText("air") }, "initial list without the new device")
	before := env.fake.callCount("Devices")
	click(t, tt, i18n.T("settings.sync.devices.add"))
	typeInto(t, tt, i18n.T("settings.sync.pair.code"), "CODE")
	click(t, tt, i18n.T("settings.sync.pair.review"))
	settle(t, tt, func() bool { return tt.HasText(i18n.T("settings.sync.pair.compare")) }, "review")
	// The backend adds the device when the offer is made.
	env.fake.mu.Lock()
	env.fake.devices = append(env.fake.devices, SyncDevice{ID: "air", Fingerprint: "0123456789abcdef"})
	env.fake.mu.Unlock()
	click(t, tt, i18n.T("settings.sync.pair.generate"))
	settle(t, tt, func() bool { return env.fake.callCount("Devices") > before && tt.HasText("air") }, "the new device to appear in the list immediately")
	if !tt.HasText(i18n.T("settings.sync.pair.offer.cleanup")) {
		t.Fatalf("the clean-up hint for an unfinished pairing is missing: %v", tt.Texts())
	}
}

// A refused start (lane busy) must not clear the "resolving" mark of a resolution
// that is genuinely in flight.
func TestSyncResolvingMarkSurvivesARefusedSecondStart(t *testing.T) {
	env := newSyncGUIEnv(t, i18n.English, true)
	env.fake.conflicts = []SyncConflict{
		newConflict("snippets/a", coresync.Snippets, "a1", "a2"),
		newConflict("snippets/b", coresync.Snippets, "b1", "b2"),
	}
	tt := env.tester()
	settle(t, tt, func() bool { return tt.HasText("snippets/a") && tt.HasText("snippets/b") }, "conflicts")
	gate := make(chan struct{})
	env.fake.mu.Lock()
	env.fake.gate = gate
	env.fake.mu.Unlock()

	idA := env.fake.conflicts[0].ConflictID
	idB := env.fake.conflicts[1].ConflictID
	env.ctrl.syncResolveConflict(ui.Services{}, idA, true)
	settle(t, tt, func() bool { return env.fake.callCount("ResolveConflict") == 1 }, "the first resolution to start")
	if got := env.ctrl.syncUI().snapshot().conflicts.resolving; got != idA {
		t.Fatalf("resolving = %q, want %q", got, idA)
	}
	// A second click while the lane is busy is refused...
	env.ctrl.syncResolveConflict(ui.Services{}, idB, true)
	// ...and must leave the first row's mark alone.
	if got := env.ctrl.syncUI().snapshot().conflicts.resolving; got != idA {
		t.Fatalf("a refused start changed the in-flight mark to %q, want %q", got, idA)
	}
	if env.fake.callCount("ResolveConflict") != 1 {
		t.Fatal("the refused click must not start a second resolution")
	}
	close(gate)
	settle(t, tt, func() bool { return env.ctrl.syncUI().snapshot().conflicts.resolving == "" }, "the mark to clear when it finishes")
}

// Close wipes everything credential-like, not only the recovery strings.
func TestSyncCloseWipesPairingMaterialToo(t *testing.T) {
	env := newSyncGUIEnv(t, i18n.English, true)
	st := env.ctrl.syncUI()
	st.mu.Lock()
	st.pair = syncPairState{open: true, code: "JOINCODE", peer: &SyncPeer{Device: "air"}, offer: &SyncPairingOffer{ShortCode: "ABCDEFGH", Payload: "TICKET", AuthorizerFingerprint: "a1b2c3d4e5f60789"}}
	st.wizard = syncWizardState{flow: syncFlowJoin, step: syncStepAccept, payload: "TICKET", shortCode: "ABCDEFGH", authorizer: "a1b2c3d4e5f60789", recoveryIn: "RECOVERY"}
	st.mu.Unlock()

	env.ctrl.Close()

	st.mu.Lock()
	defer st.mu.Unlock()
	if st.pair.offer != nil || st.pair.code != "" || st.pair.peer != nil ||
		st.wizard.payload != "" || st.wizard.shortCode != "" || st.wizard.authorizer != "" || st.wizard.recoveryIn != "" {
		t.Fatalf("Close left pairing material behind: pair=%+v wizard=%+v", st.pair, st.wizard)
	}
}

// newSyncGUIEnvAt builds a controller on an existing config directory: a restart.
func newSyncGUIEnvAt(t *testing.T, lang i18n.Language, configDir string) *syncGUIEnv {
	t.Helper()
	prev := i18n.Current()
	i18n.SetLanguage(lang)
	t.Cleanup(func() { i18n.SetLanguage(prev) })
	t.Setenv("HOME", t.TempDir())
	cfgStore := config.NewConfigStore(configDir)
	if _, err := cfgStore.LoadOrInitialize(); err != nil {
		t.Fatalf("LoadOrInitialize: %v", err)
	}
	cfg := cfgStore.Current()
	cfg.Main.Experimental.SyncGUI = true
	if err := cfgStore.SaveMain(cfg.Main); err != nil {
		t.Fatalf("enable sync_gui after restart: %v", err)
	}
	ctrl := NewAppController(Options{
		ConfigStore:     cfgStore,
		ClipboardStore:  clipboard.NewMemoryStore(clipboard.NewPrivacyFilter()),
		SecretStore:     secrets.NewMemoryAPIKeyStore(),
		Bridge:          newMockBridge(),
		HerdrExecutor:   disabledHerdrExecutor{},
		ClipboardWriter: func(string) {},
	})
	t.Cleanup(ctrl.Close)
	fake := newFakeSyncActions(t)
	status := &fakeSyncStatus{res: host.OperationResult{State: host.StateReady}, snap: configuredSyncSnapshot()}
	SetSyncStatusReader(status.reader())
	t.Cleanup(func() { SetSyncStatusReader(nil) })
	ctrl.SetSyncActions(fake)
	ctrl.setSettingsPage("sync")
	return &syncGUIEnv{t: t, ctrl: ctrl, fake: fake, status: status}
}

// hasDirtyDot reports whether the settings rail shows the unsaved dot for page.
func hasDirtyDot(tt *ui.Tester, page string) bool {
	_, ok := tt.Find("settings-rail-dirty-dot:" + page)
	return ok
}
