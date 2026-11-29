package uiapp

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"
	"github.com/yeisme/clavis/pkg/core/config"
	"github.com/yeisme/clavis/pkg/core/host"
	"github.com/yeisme/clavis/pkg/core/i18n"
	coresync "github.com/yeisme/clavis/pkg/core/sync"
)

// SyncStatusReader is the UI's read-only sync status seam. The host may wire
// it to Client.StatusSnapshot; the settings page never performs sync writes.
type SyncStatusReader func(context.Context) (coresync.StatusSnapshot, host.OperationResult, error)

const (
	syncStatusCacheTTL        = 5 * time.Second
	syncFirstFramePrimeBudget = 15 * time.Millisecond
)

var syncStatusReaderState struct {
	sync.RWMutex
	reader SyncStatusReader
	gen    uint64
}

type syncStatusCacheEntry struct {
	mu        sync.Mutex
	hasValue  bool
	cachedGen uint64
	snapshot  coresync.StatusSnapshot
	result    host.OperationResult
	err       error
	fetchedAt time.Time
	inFlight  bool
	done      chan struct{}
	// invalidations counts invalidateSyncStatus calls. A read that started
	// before the latest call is stored but immediately stale, so a mutation
	// that lands while a read is in flight is still reflected on the next frame.
	invalidations uint64
}

func (a *AppController) syncStatusCache() *syncStatusCacheEntry {
	return a.syncStatusCacheStateFor()
}

// SetSyncStatusReader installs the local-only reader used by Settings and
// Management Hub. Passing nil restores the normal unconfigured display.
func (a *AppController) SetSyncStatusReader(reader SyncStatusReader) {
	SetSyncStatusReader(reader)
}

// SetSyncStatusReader installs the local-only reader used by the settings
// card. Passing nil restores the normal unconfigured display.
func SetSyncStatusReader(reader SyncStatusReader) {
	syncStatusReaderState.Lock()
	syncStatusReaderState.reader = reader
	syncStatusReaderState.gen++
	syncStatusReaderState.Unlock()
}

// SetSyncStatusClient wires a sync client's local-only snapshot reader into
// Settings. It does not start sync, pair a device, or perform network I/O.
func SetSyncStatusClient(client *coresync.Client) {
	if client == nil {
		SetSyncStatusReader(nil)
		return
	}
	SetSyncStatusReader(client.StatusSnapshot)
}

func currentSyncStatusReader() (SyncStatusReader, uint64) {
	syncStatusReaderState.RLock()
	reader := syncStatusReaderState.reader
	gen := syncStatusReaderState.gen
	syncStatusReaderState.RUnlock()
	return reader, gen
}

func readSyncStatus(ctx context.Context) (coresync.StatusSnapshot, host.OperationResult, error) {
	reader, _ := currentSyncStatusReader()
	if reader == nil {
		return coresync.StatusSnapshot{}, host.OperationResult{State: host.StateReady}, nil
	}
	return reader(ctx)
}

func (a *AppController) startSyncStatusRefreshAsync(entry *syncStatusCacheEntry, reader SyncStatusReader, gen uint64, svc ui.Services) chan struct{} {
	done := make(chan struct{})
	entry.inFlight = true
	entry.done = done
	startedInvalidations := entry.invalidations
	lifeCtx := a.lifeCtx()
	go func() {
		ctx, cancel := context.WithTimeout(lifeCtx, 2*time.Second)
		defer cancel()
		snap, res, err := reader(ctx)

		entry.mu.Lock()
		_, latestGen := currentSyncStatusReader()
		if lifeCtx.Err() == nil && latestGen == gen {
			entry.hasValue = true
			entry.cachedGen = gen
			entry.snapshot = snap
			entry.result = res
			entry.err = err
			entry.fetchedAt = time.Now()
			if entry.invalidations != startedInvalidations {
				entry.fetchedAt = time.Time{}
			}
		}
		entry.inFlight = false
		if entry.done == done {
			entry.done = nil
		}
		close(done)
		entry.mu.Unlock()

		if lifeCtx.Err() != nil || a.isClosed() {
			return
		}
		svc.Invalidate()
		if a != nil {
			a.mu.Lock()
			repaint := a.OnRepaint
			a.mu.Unlock()
			if repaint != nil {
				repaint()
			}
		}
	}()
	return done
}

func (a *AppController) cachedSyncStatus(svc ui.Services) (coresync.StatusSnapshot, host.OperationResult, error, bool) {
	reader, gen := currentSyncStatusReader()
	if reader == nil {
		return coresync.StatusSnapshot{}, host.OperationResult{State: host.StateReady}, nil, false
	}
	if a.isClosed() {
		return coresync.StatusSnapshot{}, host.OperationResult{State: host.StateReady}, nil, false
	}
	entry := a.syncStatusCache()
	entry.mu.Lock()
	if entry.hasValue && entry.cachedGen == gen {
		snap, res, err := entry.snapshot, entry.result, entry.err
		stale := time.Since(entry.fetchedAt) >= syncStatusCacheTTL
		if stale && !entry.inFlight {
			a.startSyncStatusRefreshAsync(entry, reader, gen, svc)
		}
		loading := entry.inFlight
		entry.mu.Unlock()
		return snap, res, err, loading
	}
	// Cold cache for this reader generation: start background fetch.
	// If a refresh is already running, return immediately without waiting.
	if entry.inFlight {
		entry.mu.Unlock()
		return coresync.StatusSnapshot{}, host.OperationResult{State: host.StateRefreshing}, nil, true
	}
	done := a.startSyncStatusRefreshAsync(entry, reader, gen, svc)
	entry.mu.Unlock()

	// Bounded non-janky prime budget: fast local/fake readers finish in microseconds
	// so first-frame callers see populated status immediately, while slow I/O never
	// stalls rendering and updates asynchronously via repaint.
	timer := time.NewTimer(syncFirstFramePrimeBudget)
	select {
	case <-done:
		timer.Stop()
	case <-timer.C:
	}

	entry.mu.Lock()
	defer entry.mu.Unlock()
	if entry.hasValue && entry.cachedGen == gen {
		return entry.snapshot, entry.result, entry.err, entry.inFlight
	}
	return coresync.StatusSnapshot{}, host.OperationResult{State: host.StateRefreshing}, nil, true
}

func (a *AppController) forceRefreshSyncStatus(svc ui.Services) {
	if a.isClosed() {
		return
	}
	reader, gen := currentSyncStatusReader()
	if reader == nil {
		return
	}
	entry := a.syncStatusCache()
	entry.mu.Lock()
	if !entry.inFlight {
		a.startSyncStatusRefreshAsync(entry, reader, gen, svc)
	}
	entry.mu.Unlock()
}

func formatSyncAllowlist(classes []coresync.DataClass) string {
	if len(classes) == 0 {
		classes = coresync.Phase1SyncPlan().AllowedClasses()
	}
	parts := make([]string, 0, len(classes))
	for _, c := range classes {
		if c == coresync.Passwords || c == coresync.KeyManager {
			continue
		}
		if s := strings.TrimSpace(string(c)); s != "" {
			parts = append(parts, s)
		}
	}
	if len(parts) == 0 {
		return "input_method, learning_data"
	}
	return strings.Join(parts, ", ")
}

// ---------------------------------------------------------------------------
// Presentation helpers
// ---------------------------------------------------------------------------

// syncMonoFamily is the font stack for codes, fingerprints and identifiers, so
// characters that look alike (0/O, 1/l) can be told apart when copied by eye.
const syncMonoFamily = "ui-monospace, SF Mono, Menlo, Consolas, monospace"

func formatSyncRelativeTime(at, now time.Time) string {
	if at.IsZero() {
		return i18n.T("settings.sync.time.never")
	}
	if now.Before(at) || now.Sub(at) < time.Minute {
		return i18n.T("settings.sync.time.just_now")
	}
	d := now.Sub(at)
	switch {
	case d < time.Hour:
		return i18n.Tf("settings.sync.time.minutes", int(d/time.Minute))
	case d < 24*time.Hour:
		return i18n.Tf("settings.sync.time.hours", int(d/time.Hour))
	default:
		return i18n.Tf("settings.sync.time.days", int(d/(24*time.Hour)))
	}
}

// syncClassLabel names a data class for people; the raw identifier stays in the
// technical status rows.
func syncClassLabel(class coresync.DataClass) string {
	switch class {
	case coresync.InputMethod:
		return i18n.T("settings.sync.class.input_method")
	case coresync.LearningData:
		return i18n.T("settings.sync.class.learning_data")
	case coresync.ClipboardText:
		return i18n.T("settings.sync.class.clipboard_text")
	case coresync.Media:
		return i18n.T("settings.sync.class.media")
	case coresync.ApplicationCtx:
		return i18n.T("settings.sync.class.application_context")
	case coresync.Templates:
		return i18n.T("settings.sync.class.templates")
	case coresync.Snippets:
		return i18n.T("settings.sync.class.snippets")
	case coresync.Glossary:
		return i18n.T("settings.sync.class.glossary")
	case coresync.ConfigBaseline:
		return i18n.T("settings.sync.class.config_baseline")
	case coresync.SensitiveVault:
		return i18n.T("settings.sync.class.sensitive_vault")
	case coresync.Passwords:
		return i18n.T("settings.sync.class.passwords")
	case coresync.KeyManager:
		return i18n.T("settings.sync.class.key_manager")
	}
	return i18n.T("settings.sync.class.other")
}

// The *IssueText helpers turn a validation result into the line shown under a
// field. They return "" for an empty field: "required" is conveyed by the
// disabled primary button, not by shouting at someone who has not typed yet.

func syncCodeIssueText(typed string, issue syncInputIssue, want int) string {
	if normalizeSyncCode(typed) == "" {
		return ""
	}
	switch issue {
	case syncInputBadChars:
		return i18n.T("settings.sync.invalid.code_chars")
	case syncInputTooShort, syncInputTooLong:
		return i18n.Tf("settings.sync.invalid.code_len", want, utf8.RuneCountInString(normalizeSyncCode(typed)))
	}
	return ""
}

func syncFingerprintIssueText(typed string, issue syncInputIssue) string {
	if normalizeSyncFingerprint(typed) == "" {
		return ""
	}
	switch issue {
	case syncInputBadChars:
		return i18n.T("settings.sync.invalid.fp_chars")
	case syncInputTooShort, syncInputTooLong:
		return i18n.Tf("settings.sync.invalid.fp_len", syncFingerprintLen)
	}
	return ""
}

func syncNameIssueText(typed string, issue syncInputIssue) string {
	if strings.TrimSpace(typed) == "" {
		return ""
	}
	if issue == syncInputTooLong || issue == syncInputBadChars {
		return i18n.T("settings.sync.invalid.name")
	}
	return ""
}

func syncDirIssueText(typed string, issue syncInputIssue) string {
	if strings.TrimSpace(typed) == "" {
		return ""
	}
	switch issue {
	case syncInputRelative:
		return i18n.T("settings.sync.invalid.relative")
	case syncInputTooLong:
		return i18n.T("settings.sync.invalid.too_long")
	case syncInputBadChars:
		return i18n.T("settings.sync.invalid.bad_chars")
	}
	return ""
}

// syncTextField is a labelled single-line field bound to controller-owned
// state: it takes the current value and reports the edited one, so the widget
// never holds a pointer into state that background jobs also write.
func syncTextField(c *ui.Context, theme *ui.Theme, key, label, placeholder, value string, maxLen int, mono bool, issue, hint string) (string, bool) {
	return syncTextFieldFocus(c, theme, key, label, placeholder, value, maxLen, mono, issue, hint, false)
}

// syncTextFieldFocus is syncTextField that can take the keyboard focus when it
// first appears, for the one field a screen is waiting on.
func syncTextFieldFocus(c *ui.Context, theme *ui.Theme, key, label, placeholder, value string, maxLen int, mono bool, issue, hint string, autoFocus bool) (string, bool) {
	return syncTextFieldFocusMode(c, theme, key, label, placeholder, value, maxLen, mono, issue, hint, autoFocus, false)
}

func syncPasswordField(c *ui.Context, theme *ui.Theme, key, label, placeholder, value string, maxLen int, mono bool, issue, hint string) (string, bool) {
	return syncTextFieldFocusMode(c, theme, key, label, placeholder, value, maxLen, mono, issue, hint, false, true)
}

func syncTextFieldFocusMode(c *ui.Context, theme *ui.Theme, key, label, placeholder, value string, maxLen int, mono bool, issue, hint string, autoFocus, password bool) (string, bool) {
	changed := false
	ui.Column(c).Key("sync-field:" + key).FillWidth().Gap(space2).Children(func() {
		name := ui.Text(c, label).FontSize(typeMeta).FontWeight(500).TextColor(theme.Text).SingleLine()
		in := ui.TextInput(c.Key("sync-input:"+key), &value).Label(label).Placeholder(placeholder).MaxLength(maxLen).FillWidth()
		if password {
			in.Password()
		}
		if mono {
			in.Font(syncMonoFamily)
		}
		if autoFocus {
			in.AutoFocus()
		}
		in.LabelledBy(name)
		changed = in.Changed()
		switch {
		case issue != "":
			ui.Text(c, issue).FontSize(typeMeta).TextColor(theme.Danger).Wrap()
		case hint != "":
			settingsHint(c, theme, hint)
		}
	})
	return value, changed
}

// syncTextAreaField is syncTextField for multi-line pasted values.
func syncTextAreaField(c *ui.Context, theme *ui.Theme, key, label, placeholder, value string, maxLen int, issue, hint string) (string, bool) {
	changed := false
	ui.Column(c).Key("sync-field:" + key).FillWidth().Gap(space2).Children(func() {
		name := ui.Text(c, label).FontSize(typeMeta).FontWeight(500).TextColor(theme.Text).SingleLine()
		in := ui.TextArea(c.Key("sync-input:"+key), &value).Label(label).Placeholder(placeholder).MaxLength(maxLen).Lines(3, 6).FillWidth().Font(syncMonoFamily)
		in.LabelledBy(name)
		changed = in.Changed()
		switch {
		case issue != "":
			ui.Text(c, issue).FontSize(typeMeta).TextColor(theme.Danger).Wrap()
		case hint != "":
			settingsHint(c, theme, hint)
		}
	})
	return value, changed
}

// syncReadOnlyBlock shows a long value the person copies to another device. It
// stays selectable so a blocked clipboard is not a dead end.
func syncReadOnlyBlock(c *ui.Context, theme *ui.Theme, key, label, value string) {
	ui.Column(c).Key("sync-block:" + key).FillWidth().Gap(space2).Children(func() {
		ui.Text(c, label).FontSize(typeMeta).FontWeight(500).TextColor(theme.Text).SingleLine()
		shown := value
		ui.TextArea(c.Key("sync-ro:"+key), &shown).Label(label).ReadOnly(true).Lines(2, 4).FillWidth().Font(syncMonoFamily)
	})
}

// renderSyncError shows a classified lane error as a banner.
func renderSyncError(c *ui.Context, theme *ui.Theme, key string, info syncErrorInfo) {
	if info.Key == "" {
		return
	}
	text := i18n.T(info.Key)
	if info.Detail != "" {
		text += " " + i18n.Tf("settings.sync.err.detail", info.Detail)
	}
	ui.Column(c).Key(key).FillWidth().Children(func() {
		kitErrorBanner(c, theme, text)
	})
}

// syncOptionRow is one choice on the first-run screen: a title, a sentence and
// an action button. It reports whether the button was clicked.
func syncOptionRow(c *ui.Context, theme *ui.Theme, key, icon, title, body, action string, enabled bool) bool {
	clicked := false
	ui.Row(c).Key(key).FillWidth().Gap(space10).AlignItems(ui.Center).Padding(space4, 0).Children(func() {
		kitIconTile(c, theme, icon, false)
		ui.Column(c).Grow(1).MinWidth(0).Gap(space2).Children(func() {
			ui.Text(c, title).FontSize(typeBody).FontWeight(600).TextColor(theme.Text).Wrap()
			ui.Text(c, body).FontSize(typeMeta).TextColor(theme.TextMuted).Wrap()
		})
		if ui.PrimaryButton(c, action).Key(key+"-action").Disabled(!enabled).Padding(space2, space10).Shrink(0).Clicked() {
			clicked = true
		}
	})
	return clicked
}

// ---------------------------------------------------------------------------
// Copy feedback
// ---------------------------------------------------------------------------

const syncCopiedFeedback = 2 * time.Second

func (st *syncUIState) markCopied(key string, until time.Time) {
	st.mu.Lock()
	if st.copied == nil {
		st.copied = make(map[string]time.Time)
	}
	st.copied[key] = until
	st.mu.Unlock()
}

func (st *syncUIState) copiedUntil(key string) time.Time {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.copied[key]
}

// renderSyncCopyButton draws a copy button whose label flips to "Copied" for a
// moment. copy runs on click; sensitive values go through the user-only,
// auto-clearing clipboard path and never into history.
func (a *AppController) renderSyncCopyButton(c *ui.Context, key, label string, copy func()) {
	st := a.syncUI()
	now := c.Now()
	shown := label
	if until := st.copiedUntil(key); now.Before(until) {
		shown = i18n.T("kit.prop.copied")
		c.After(until.Sub(now))
	}
	if ui.Button(c, shown).Key(key).Label(label).Padding(space2, space8).Shrink(0).Clicked() {
		copy()
		st.markCopied(key, now.Add(syncCopiedFeedback))
		c.After(syncCopiedFeedback)
	}
}

// syncCopyRecoveryCode copies a recovery code as a user-only sensitive copy: it
// is excluded from clipboard history and cleared automatically.
func (a *AppController) syncCopyRecoveryCode(code string) {
	_, _ = a.copySensitiveUserOnly(ClipboardCopyRequest{
		Origin:      ClipboardCopyOriginUser,
		Action:      config.ClipboardActionCopySensitive,
		Sensitive:   true,
		SecretLabel: i18n.T("settings.sync.reveal.secret_label"),
	}, formatSyncCodeGroups(code, 4))
}

// ---------------------------------------------------------------------------
// Page
// ---------------------------------------------------------------------------

// renderSyncStatusCard draws the sync status card from the cached local
// snapshot. It never performs I/O in the render pass.
func (a *AppController) renderSyncStatusCard(c *ui.Context, theme *ui.Theme) {
	svc := c.Services()
	snapshot, result, err, loading := a.cachedSyncStatus(svc)
	a.renderSyncStatusCardFor(c, theme, svc, snapshot, result, err, loading, a.syncUI().snapshot())
}

func (a *AppController) renderSyncStatusCardFor(
	c *ui.Context, theme *ui.Theme, svc ui.Services,
	snapshot coresync.StatusSnapshot, result host.OperationResult, err error, loading bool,
	view syncViewSnapshot,
) {
	reader, _ := currentSyncStatusReader()
	source := ""
	if !view.hasActions {
		source = i18n.T("settings.sync.card.readonly")
	}
	allowlistSummary := formatSyncAllowlist(snapshot.AllowedClasses)
	settingsSourceCard(c, theme, i18n.T("settings.sync.card.title"), source, func() {
		switch {
		case result.State == host.StateRefreshing && !snapshot.LoggedIn:
			ui.Row(c).FillWidth().Gap(space8).AlignItems(ui.Center).Children(func() {
				kitStatusDot(c, kitStateLoadingColor(theme), true)
				kitStatusPill(c, theme, i18n.T("settings.sync.status.reading"), chipAccent)
			})
		case result.State == host.StateUnknown:
			kitWarningBanner(c, theme, i18n.T("settings.sync.status.unavailable"))
		case !snapshot.LoggedIn:
			ui.Row(c).FillWidth().Gap(space8).AlignItems(ui.Center).Children(func() {
				kitStatusDot(c, kitStateEmptyColor(theme), false)
				kitStatusPill(c, theme, i18n.T("settings.sync.status.not_configured"), chipNeutral)
			})
			settingsHint(c, theme, i18n.T("settings.sync.status.not_configured_hint"))
			settingsKeyValueRow(c, theme, i18n.T("settings.sync.status.allowlist"), allowlistSummary)
		default:
			ui.Row(c).FillWidth().Gap(space8).AlignItems(ui.Center).Children(func() {
				ui.Text(c, i18n.T("settings.sync.status.signin")).FontSize(typeMeta).TextColor(theme.TextMuted).SingleLine()
				ui.Spacer(c)
				kitStatusPill(c, theme, i18n.T("settings.sync.status.signed_in"), chipSuccess)
			})
			settingsKeyValueRow(c, theme, i18n.T("settings.sync.status.account"), snapshot.Account)
			settingsKeyValueRow(c, theme, i18n.T("settings.sync.status.device_id"), snapshot.DeviceID)
			if dir := strings.TrimSpace(snapshot.SyncDir); dir != "" {
				settingsKeyValueRow(c, theme, i18n.T("settings.sync.status.sync_dir"), abbreviateSyncPath(dir, view.home))
			}
			settingsKeyValueRow(c, theme, i18n.T("settings.sync.status.local_version"), fmt.Sprintf("%d", snapshot.LocalVersion))
			settingsKeyValueRow(c, theme, i18n.T("settings.sync.status.pending_uploads"), fmt.Sprintf("%d", snapshot.PendingUploads))
			settingsKeyValueRow(c, theme, i18n.T("settings.sync.status.pending_tombstones"), fmt.Sprintf("%d", snapshot.PendingTombstones))
			settingsKeyValueRow(c, theme, i18n.T("settings.sync.status.conflicts"), fmt.Sprintf("%d", snapshot.Conflicts))
			settingsKeyValueRow(c, theme, i18n.T("settings.sync.status.allowlist"), allowlistSummary)
			settingsKeyValueRow(c, theme, i18n.T("settings.sync.status.last_sync"), formatSyncRelativeTime(snapshot.LastSyncAt, time.Now()))
			settingsKeyValueRow(c, theme, i18n.T("settings.sync.status.known_devices"), fmt.Sprintf("%d", snapshot.Devices))
		}
		if err != nil && result.State != host.StateUnknown {
			// Keep diagnostics neutral and avoid rendering raw implementation errors.
			kitWarningBanner(c, theme, i18n.T("settings.sync.status.unavailable_short"))
		}
		if run := view.lastRun; run != nil && snapshot.LoggedIn {
			settingsHint(c, theme, i18n.Tf("settings.sync.run.summary", run.Pulled, run.Ingested, run.Conflicts))
			if run.Diagnostics > 0 {
				settingsHint(c, theme, i18n.Tf("settings.sync.run.diagnostics", run.Diagnostics))
			}
		}
		renderSyncError(c, theme, "sync-run-error", view.lanes[laneRun].err)
		showRun := view.hasActions && snapshot.LoggedIn
		if reader != nil || showRun {
			ui.Row(c).FillWidth().Gap(space8).AlignItems(ui.Center).Children(func() {
				ui.Spacer(c)
				if showRun {
					busy := view.lanes[laneRun].busy
					label := i18n.T("settings.sync.action.sync_now")
					if busy {
						label = i18n.T("settings.sync.action.syncing")
					}
					if ui.PrimaryButton(c, label).Key("sync-run-now").Disabled(busy || !snapshot.RecoveryReady).Padding(space2, space10).Shrink(0).Clicked() {
						a.syncRunNow(svc)
					}
				}
				if reader != nil {
					label := i18n.T("settings.diag.refresh")
					if loading {
						label = i18n.T("stats.status.refreshing")
					}
					if ui.Button(c, label).Key("sync-status-refresh").Disabled(loading).Padding(space2, space8).Shrink(0).Clicked() {
						a.forceRefreshSyncStatus(svc)
					}
				}
			})
		}
	})
}

// renderSettingsSyncSection draws the Sync page. While a wizard is open it is
// the only thing on the page, so a recovery code on screen is never buried.
func (a *AppController) renderSettingsSyncSection(c *ui.Context, theme *ui.Theme) {
	svc := c.Services()
	snapshot, result, err, loading := a.cachedSyncStatus(svc)
	snapshot = syncEffectiveSnapshot(snapshot)
	view := a.syncUI().snapshot()
	view.recoveryUnsaved = a.syncRecoveryUnsaved()

	if view.wizard.flow != syncFlowNone {
		a.renderSyncWizard(c, theme, svc, view)
		return
	}
	a.renderSyncStatusCardFor(c, theme, svc, snapshot, result, err, loading, view)

	if result.State == host.StateUnknown || (result.State == host.StateRefreshing && !snapshot.LoggedIn) {
		return
	}
	if !snapshot.LoggedIn {
		a.renderSyncLanding(c, theme, svc, view)
		return
	}
	if !view.hasActions {
		return
	}
	a.syncEnsureLists(svc)
	// Ordered by urgency: an unconfirmed recovery code pauses sync, conflicts need
	// a decision, device management is occasional, the scope is reference.
	a.renderSyncRecoveryCard(c, theme, svc, snapshot, view)
	a.renderSyncConflictsCard(c, theme, svc, view)
	a.renderSyncDevicesCard(c, theme, svc, view)
	a.renderSyncDataCard(c, theme, snapshot)
}

// renderSyncLanding is the first-run screen: set up a new account or join one.
func (a *AppController) renderSyncLanding(c *ui.Context, theme *ui.Theme, svc ui.Services, view syncViewSnapshot) {
	settingsSourceCard(c, theme, i18n.T("settings.sync.setup.title"), "", func() {
		settingsHint(c, theme, i18n.T("settings.sync.setup.intro"))
		if !view.hasActions {
			kitWarningBanner(c, theme, i18n.T("settings.sync.setup.unavailable"))
			return
		}
		if syncOptionRow(c, theme, "sync-start-new", "folder", i18n.T("settings.sync.setup.new.title"), i18n.T("settings.sync.setup.new.body"), i18n.T("settings.sync.setup.new.action"), true) {
			a.syncWizardOpen(svc, syncFlowNew)
		}
		settingsCardDivider(c, theme)
		if syncOptionRow(c, theme, "sync-start-join", "link", i18n.T("settings.sync.setup.join.title"), i18n.T("settings.sync.setup.join.body"), i18n.T("settings.sync.setup.join.action"), true) {
			a.syncWizardOpen(svc, syncFlowJoin)
		}
	})
}

// ---------------------------------------------------------------------------
// Recovery code
// ---------------------------------------------------------------------------

// renderSyncReveal draws a one-time recovery code with its copy button and the
// type-it-back field, and returns the edited echo text. It is shared by the
// set-up wizard and by "new recovery code".
func (a *AppController) renderSyncReveal(c *ui.Context, theme *ui.Theme, keyPrefix, code, echo string) (string, bool) {
	kitWarningBanner(c, theme, i18n.T("settings.sync.reveal.warning"))
	kitInsetWell(c, theme, func() {
		ui.Column(c).FillWidth().Gap(space6).Children(func() {
			ui.Text(c, i18n.T("settings.sync.reveal.title")).FontSize(typeMeta).TextColor(theme.TextMuted).SingleLine()
			// Deliberately not Selectable: selected text is copied with a plain Cmd+C,
			// which skips the user-only, auto-clearing, history-excluding path the Copy
			// button takes. The code is monospaced and grouped so it can be read off by
			// eye and typed back.
			ui.Text(c.Key(keyPrefix+"-code"), formatSyncCodeGroups(code, 4)).
				FontSize(typeTitle).FontWeight(600).TextColor(theme.Text).Font(syncMonoFamily).Wrap()
			ui.Row(c).FillWidth().Gap(space8).AlignItems(ui.Center).Children(func() {
				a.renderSyncCopyButton(c, keyPrefix+"-copy", i18n.T("settings.sync.reveal.copy"), func() { a.syncCopyRecoveryCode(code) })
				ui.Text(c, i18n.T("settings.sync.reveal.copy_hint")).FontSize(typeMeta).TextColor(theme.TextMuted).Wrap().Grow(1).MinWidth(0)
			})
		})
	})
	issue := syncCodeIssueText(echo, validateSyncRecoveryCode(echo), syncRecoveryCodeLen)
	matches := syncRecoveryCodesMatch(code, echo)
	if issue == "" && normalizeSyncCode(echo) != "" && !matches {
		issue = i18n.T("settings.sync.reveal.echo.mismatch")
	}
	next, changed := syncTextFieldFocus(c, theme, keyPrefix+"-echo", i18n.T("settings.sync.reveal.echo.label"), "XXXX-XXXX-XXXX-XXXX-XXXX-XXXX-XXXX-XXXX", echo, syncRecoveryCodeLen*2, true, issue, "", true)
	if matches {
		ui.Row(c).Key(keyPrefix + "-match").FillWidth().Gap(space6).AlignItems(ui.Center).Children(func() {
			renderSemanticIcon(c, "checkmark", IconSize16, theme.Success)
			ui.Text(c, i18n.T("settings.sync.reveal.echo.match")).FontSize(typeMeta).TextColor(theme.Success).SingleLine()
		})
	}
	return next, changed
}

func (a *AppController) renderSyncRecoveryCard(c *ui.Context, theme *ui.Theme, svc ui.Services, snapshot coresync.StatusSnapshot, view syncViewSnapshot) {
	lane := view.lanes[laneRecovery]
	settingsSourceCard(c, theme, i18n.T("settings.sync.recovery.title"), "", func() {
		unsaved := view.recoveryUnsaved && view.recovery.newCode == "" && view.wizard.recoveryCode == ""
		ui.Row(c).FillWidth().Gap(space8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, i18n.T("settings.sync.recovery.state")).FontSize(typeMeta).TextColor(theme.TextMuted).SingleLine()
			ui.Spacer(c)
			switch {
			case !snapshot.RecoveryReady:
				kitStatusPill(c, theme, i18n.T("settings.sync.recovery.unconfirmed"), chipWarning)
			case unsaved:
				// The backend counts the code as confirmed from the moment it was made;
				// that says nothing about whether anyone saved it.
				kitStatusPill(c, theme, i18n.T("settings.sync.recovery.unsaved"), chipWarning)
			default:
				kitStatusPill(c, theme, i18n.T("settings.sync.recovery.confirmed"), chipSuccess)
			}
		})

		if view.recovery.newCode != "" {
			echo, changed := a.renderSyncReveal(c, theme, "sync-regen", view.recovery.newCode, view.recovery.newEcho)
			if changed {
				a.syncRecoverySetField("new_echo", echo)
			}
			renderSyncError(c, theme, "sync-recovery-error", lane.err)
			ui.Row(c).FillWidth().Gap(space8).AlignItems(ui.Center).Children(func() {
				ui.Spacer(c)
				ready := syncRecoveryCodesMatch(view.recovery.newCode, view.recovery.newEcho) && !lane.busy
				if ui.PrimaryButton(c, i18n.T("settings.sync.recovery.new.confirm")).Key("sync-regen-confirm").Disabled(!ready).Padding(space2, space10).Shrink(0).Clicked() {
					a.syncRecoveryConfirmNew(svc)
				}
			})
			return
		}

		switch {
		case !snapshot.RecoveryReady:
			kitWarningBanner(c, theme, i18n.T("settings.sync.recovery.paused"))
		case unsaved:
			kitWarningBanner(c, theme, i18n.T("settings.sync.recovery.unsaved_hint"))
			ui.Row(c).FillWidth().Gap(space8).AlignItems(ui.Center).Children(func() {
				ui.Spacer(c)
				if ui.Button(c, i18n.T("settings.sync.recovery.unsaved_dismiss")).Key("sync-recovery-saved").Padding(space2, space8).Shrink(0).Clicked() {
					a.syncDismissRecoveryUnsaved()
				}
			})
		default:
			settingsHint(c, theme, i18n.T("settings.sync.recovery.ok_hint"))
		}
		typed := view.recovery.verify
		issue := syncCodeIssueText(typed, validateSyncRecoveryCode(typed), syncRecoveryCodeLen)
		if v, changed := syncPasswordField(c, theme, "recovery-verify", i18n.T("settings.sync.recovery.verify.label"), "XXXX-XXXX-XXXX-XXXX-XXXX-XXXX-XXXX-XXXX", typed, syncRecoveryCodeLen*2, true, issue, ""); changed {
			a.syncRecoverySetField("verify", v)
		}
		renderSyncError(c, theme, "sync-recovery-error", lane.err)
		ui.Row(c).FillWidth().Gap(space8).AlignItems(ui.Center).Children(func() {
			if view.caps.RegenerateRecovery && !view.recovery.regenAsk {
				if ui.Button(c, i18n.T("settings.sync.recovery.regen")).Key("sync-regen-ask").Disabled(lane.busy).Padding(space2, space8).Shrink(0).Clicked() {
					a.syncRecoveryAskRegenerate(true)
				}
			}
			ui.Spacer(c)
			label := i18n.T("settings.sync.recovery.verify.action")
			if lane.busy {
				label = i18n.T("settings.sync.recovery.verifying")
			}
			if ui.PrimaryButton(c, label).Key("sync-recovery-verify").Disabled(lane.busy || validateSyncRecoveryCode(typed) != syncInputOK).Padding(space2, space10).Shrink(0).Clicked() {
				a.syncRecoveryVerify(svc)
			}
		})
		if view.recovery.regenAsk {
			kitDeleteConfirmRow(c, theme, "sync-regen-confirm-row", i18n.T("settings.sync.recovery.regen.warning"),
				i18n.T("settings.sync.recovery.regen.confirm"), i18n.T("settings.sync.wizard.cancel"),
				func() { a.syncRecoveryAskRegenerate(false) },
				func() { a.syncRecoveryRegenerate(svc) })
		}
	})
}

// ---------------------------------------------------------------------------
// Devices and pairing
// ---------------------------------------------------------------------------

func (a *AppController) renderSyncDevicesCard(c *ui.Context, theme *ui.Theme, svc ui.Services, view syncViewSnapshot) {
	lane := view.lanes[laneDevices]
	settingsSourceCard(c, theme, i18n.T("settings.sync.devices.title"), "", func() {
		ui.Row(c).FillWidth().Gap(space8).AlignItems(ui.Center).Children(func() {
			ui.Spacer(c)
			if ui.Button(c, i18n.T("settings.diag.refresh")).Key("sync-devices-refresh").Disabled(lane.busy).Padding(space2, space8).Shrink(0).Clicked() {
				a.syncRefreshLists()
			}
			if ui.PrimaryButton(c, i18n.T("settings.sync.devices.add")).Key("sync-pair-open").Disabled(view.pair.open).Padding(space2, space10).Shrink(0).Clicked() {
				a.syncPairOpen()
			}
		})
		switch {
		case !view.devices.loaded && lane.busy:
			kitInlineLoading(c, theme, "sync-devices-loading", i18n.T("settings.sync.devices.loading"))
		case lane.err.Key != "" && !view.devices.loaded:
			renderSyncError(c, theme, "sync-devices-error", lane.err)
		case len(view.devices.items) == 0:
			settingsHint(c, theme, i18n.T("settings.sync.devices.empty"))
		default:
			ui.Column(c).FillWidth().Gap(space6).Children(func() {
				for _, d := range view.devices.items {
					a.renderSyncDeviceRow(c, theme, svc, view, d)
				}
			})
		}
		if lane.err.Key != "" && view.devices.loaded {
			renderSyncError(c, theme, "sync-devices-error", lane.err)
		}
		if view.pair.open {
			settingsCardDivider(c, theme)
			a.renderSyncPairPanel(c, theme, svc, view)
		}
	})
}

func (a *AppController) renderSyncDeviceRow(c *ui.Context, theme *ui.Theme, svc ui.Services, view syncViewSnapshot, d SyncDevice) {
	ui.Column(c).Key("sync-device:" + d.ID).FillWidth().Gap(space4).Children(func() {
		ui.Row(c).FillWidth().Gap(space8).AlignItems(ui.Center).Children(func() {
			renderSemanticIcon(c, "macwindow", IconSize16, theme.TextMuted)
			ui.Column(c).Grow(1).MinWidth(0).Gap(space2).Children(func() {
				ui.Text(c, d.ID).FontSize(typeBody).FontWeight(500).TextColor(theme.Text).SingleLine()
				ui.Text(c, i18n.Tf("settings.sync.devices.fingerprint", formatSyncFingerprint(d.Fingerprint))).
					FontSize(typeMeta).TextColor(theme.TextMuted).Font(syncMonoFamily).SingleLine()
			})
			if d.Self {
				kitStatusPill(c, theme, i18n.T("settings.sync.devices.self"), chipAccent)
				return
			}
			if ui.Button(c, i18n.T("settings.sync.devices.remove")).Key("sync-device-remove:"+d.ID).
				Disabled(view.lanes[laneDevices].busy).Padding(space2, space8).Shrink(0).Clicked() {
				a.syncAskRemoveDevice(d.ID)
			}
		})
		if !d.Self && view.devices.confirmRemove == d.ID {
			id := d.ID
			kitDeleteConfirmRow(c, theme, "sync-device-confirm:"+id, i18n.Tf("settings.sync.devices.remove_confirm", id),
				i18n.T("settings.sync.devices.remove_action"), i18n.T("settings.sync.devices.keep"),
				func() { a.syncAskRemoveDevice("") },
				func() { a.syncRemoveDevice(svc, id) })
		}
	})
}

// renderSyncPairPanel is the authorizing side of pairing: paste the new device's
// join code, compare its fingerprint, then hand over a short-lived pairing code.
func (a *AppController) renderSyncPairPanel(c *ui.Context, theme *ui.Theme, svc ui.Services, view syncViewSnapshot) {
	pair, lane := view.pair, view.lanes[lanePair]
	kitCard(c, theme, cardInset, func() {
		ui.Row(c).FillWidth().Gap(space8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, i18n.T("settings.sync.pair.title")).FontSize(typeLabel).FontWeight(600).TextColor(theme.Text).SingleLine().Grow(1)
			if ui.Button(c, i18n.T("settings.sync.pair.close")).Key("sync-pair-close").Disabled(lane.busy).Padding(space2, space8).Shrink(0).Clicked() {
				a.syncPairClose()
			}
		})
		settingsHint(c, theme, i18n.T("settings.sync.pair.step1"))
		if v, changed := syncTextAreaField(c, theme, "pair-code", i18n.T("settings.sync.pair.code"), i18n.T("settings.sync.pair.code.placeholder"), pair.code, syncJoinCodeMax, "", ""); changed {
			a.syncPairSetCode(v)
		}
		if pair.peer == nil {
			ui.Row(c).FillWidth().Gap(space8).AlignItems(ui.Center).Children(func() {
				ui.Spacer(c)
				label := i18n.T("settings.sync.pair.review")
				if lane.busy {
					label = i18n.T("settings.sync.pair.reviewing")
				}
				if ui.PrimaryButton(c, label).Key("sync-pair-review").Disabled(lane.busy || strings.TrimSpace(pair.code) == "").Padding(space2, space10).Shrink(0).Clicked() {
					a.syncPairInspect(svc)
				}
			})
			renderSyncError(c, theme, "sync-pair-error", lane.err)
			return
		}
		settingsKeyValueRow(c, theme, i18n.T("settings.sync.pair.peer"), pair.peer.Device)
		ui.Row(c).FillWidth().Gap(space12).AlignItems(ui.Center).Children(func() {
			ui.Text(c, i18n.T("settings.sync.pair.peer_fp")).FontSize(typeMeta).TextColor(theme.TextMuted).SingleLine()
			ui.Spacer(c)
			ui.Text(c.Key("sync-pair-peer-fp"), formatSyncFingerprint(pair.peer.Fingerprint)).FontSize(typeBody).FontWeight(600).TextColor(theme.Text).Font(syncMonoFamily).SingleLine().Selectable()
		})
		if pair.offer == nil {
			kitWarningBanner(c, theme, i18n.T("settings.sync.pair.compare"))
			renderSyncError(c, theme, "sync-pair-error", lane.err)
			ui.Row(c).FillWidth().Gap(space8).AlignItems(ui.Center).Children(func() {
				ui.Spacer(c)
				label := i18n.T("settings.sync.pair.generate")
				if lane.busy {
					label = i18n.T("settings.sync.pair.generating")
				}
				if ui.PrimaryButton(c, label).Key("sync-pair-generate").Disabled(lane.busy).Padding(space2, space10).Shrink(0).Clicked() {
					a.syncPairGenerate(svc)
				}
			})
			return
		}
		a.renderSyncOffer(c, theme, svc, view, *pair.offer)
	})
}

func (a *AppController) renderSyncOffer(c *ui.Context, theme *ui.Theme, svc ui.Services, view syncViewSnapshot, offer SyncPairingOffer) {
	lane := view.lanes[lanePair]
	remaining := syncOfferRemaining(offer.ExpiresAt, c.Now())
	if remaining <= 0 {
		kitWarningBanner(c, theme, i18n.T("settings.sync.pair.offer.expired"))
		renderSyncError(c, theme, "sync-pair-error", lane.err)
		ui.Row(c).FillWidth().Gap(space8).AlignItems(ui.Center).Children(func() {
			ui.Spacer(c)
			if ui.PrimaryButton(c, i18n.T("settings.sync.pair.regenerate")).Key("sync-pair-regenerate").Disabled(lane.busy).Padding(space2, space10).Shrink(0).Clicked() {
				a.syncPairGenerate(svc)
			}
		})
		return
	}
	c.After(min(remaining, time.Second))
	settingsHint(c, theme, i18n.T("settings.sync.pair.offer.hint"))
	kitInsetWell(c, theme, func() {
		ui.Column(c).FillWidth().Gap(space6).Children(func() {
			ui.Text(c, i18n.T("settings.sync.pair.offer.title")).FontSize(typeMeta).TextColor(theme.TextMuted).SingleLine()
			ui.Text(c.Key("sync-pair-short-code"), formatSyncCodeGroups(offer.ShortCode, 4)).
				FontSize(typeTitle).FontWeight(600).TextColor(theme.Text).Font(syncMonoFamily).SingleLine().Selectable()
			ui.Row(c).FillWidth().Gap(space12).AlignItems(ui.Center).Children(func() {
				ui.Text(c, i18n.T("settings.sync.pair.offer.my_fp")).FontSize(typeMeta).TextColor(theme.TextMuted).SingleLine()
				ui.Spacer(c)
				ui.Text(c.Key("sync-pair-my-fp"), formatSyncFingerprint(offer.AuthorizerFingerprint)).
					FontSize(typeBody).FontWeight(600).TextColor(theme.Text).Font(syncMonoFamily).SingleLine().Selectable()
			})
			ui.Row(c).Gap(space6).AlignItems(ui.Center).Children(func() {
				kitStatusPill(c, theme, i18n.Tf("settings.sync.pair.offer.expires", formatSyncCountdown(remaining)), chipWarning)
			})
		})
	})
	settingsHint(c, theme, i18n.T("settings.sync.pair.offer.cleanup"))
	syncReadOnlyBlock(c, theme, "pair-payload", i18n.T("settings.sync.pair.offer.payload"), offer.Payload)
	ui.Row(c).FillWidth().Gap(space8).AlignItems(ui.Center).Children(func() {
		a.renderSyncCopyButton(c, "sync-pair-copy-payload", i18n.T("settings.sync.pair.offer.copy_payload"), func() { _ = a.writeClipboardText(offer.Payload) })
		ui.Spacer(c)
		if ui.Button(c, i18n.T("settings.sync.pair.offer.done")).Key("sync-pair-done").Padding(space2, space10).Shrink(0).Clicked() {
			a.syncPairClose()
		}
	})
}

// ---------------------------------------------------------------------------
// What syncs
// ---------------------------------------------------------------------------

// syncScopeClasses is the classes shown as syncing: those the backend reports,
// else the Phase 1 default. Never-synced classes are excluded either way.
func syncScopeClasses(allowed []coresync.DataClass) []coresync.DataClass {
	if len(allowed) == 0 {
		allowed = coresync.Phase1SyncPlan().AllowedClasses()
	}
	out := make([]coresync.DataClass, 0, len(allowed))
	for _, class := range allowed {
		if class != coresync.Passwords && class != coresync.KeyManager {
			out = append(out, class)
		}
	}
	return out
}

// renderSyncScopeRows lists what syncs, what never syncs and what is not
// available yet. It is shared by the wizard's scope step and the Data card.
func renderSyncScopeRows(c *ui.Context, theme *ui.Theme, allowed []coresync.DataClass) {
	ui.Column(c).FillWidth().Gap(space4).Children(func() {
		for _, class := range syncScopeClasses(allowed) {
			ui.Row(c).Key("sync-scope:" + string(class)).FillWidth().Gap(space8).AlignItems(ui.Center).Children(func() {
				renderSemanticIcon(c, "checkmark", IconSize16, theme.Success)
				ui.Text(c, syncClassLabel(class)).FontSize(typeBody).TextColor(theme.Text).SingleLine().Grow(1)
				kitStatusPill(c, theme, i18n.T("settings.sync.scope.available"), chipNeutral)
			})
		}
		for _, class := range []coresync.DataClass{coresync.Passwords, coresync.KeyManager} {
			ui.Row(c).Key("sync-scope-never:" + string(class)).FillWidth().Gap(space8).AlignItems(ui.Center).Children(func() {
				renderSemanticIcon(c, "lock.fill", IconSize16, theme.TextMuted)
				ui.Text(c, syncClassLabel(class)).FontSize(typeBody).TextColor(theme.TextMuted).SingleLine().Grow(1)
				kitStatusPill(c, theme, i18n.T("settings.sync.scope.never"), chipNeutral)
			})
		}
	})
	settingsHint(c, theme, i18n.T("settings.sync.scope.never_reason"))
	settingsHint(c, theme, i18n.T("settings.sync.scope.later"))
}

func (a *AppController) renderSyncDataCard(c *ui.Context, theme *ui.Theme, snapshot coresync.StatusSnapshot) {
	settingsSourceCard(c, theme, i18n.T("settings.sync.data.title"), "", func() {
		settingsHint(c, theme, i18n.T("settings.sync.scope.encrypt_note"))
		renderSyncScopeRows(c, theme, snapshot.AllowedClasses)
	})
}
