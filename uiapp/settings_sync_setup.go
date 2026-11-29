package uiapp

import (
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/yeisme/clavis/pkg/core/i18n"
	coresync "github.com/yeisme/clavis/pkg/core/sync"
)

// This file draws the Sync page's wizards: setting up the first device, and
// joining an existing account from a new one. The state machine lives in
// controller_sync.go; these functions only render a step and wire its buttons.

const syncWizardSteps = 3

// syncWizardStepLabel is the "Step 2 of 3 · What syncs" caption of the card.
func syncWizardStepLabel(w syncWizardState) string {
	var idx int
	var name string
	switch w.step {
	case syncStepTarget:
		idx, name = 1, i18n.T("settings.sync.wizard.step.target")
	case syncStepScope:
		idx, name = 2, i18n.T("settings.sync.wizard.step.scope")
	case syncStepRecovery:
		idx, name = 3, i18n.T("settings.sync.wizard.step.recovery")
	case syncStepJoinCode:
		idx, name = 2, i18n.T("settings.sync.wizard.step.join_code")
	case syncStepAccept:
		idx, name = 3, i18n.T("settings.sync.wizard.step.accept")
	}
	return i18n.Tf("settings.sync.wizard.step", idx, syncWizardSteps, name)
}

// syncWizardFooter lays out the button row of a step: left and right actions
// pushed to the card's edges.
func syncWizardFooter(c *ui.Context, left, right func()) {
	ui.Row(c).FillWidth().Gap(space8).AlignItems(ui.Center).Children(func() {
		left()
		ui.Spacer(c)
		right()
	})
}

func syncWizardButton(c *ui.Context, key, label string, disabled bool) bool {
	return ui.Button(c, label).Key(key).Disabled(disabled).Padding(space2, space10).Shrink(0).Clicked()
}

func syncWizardPrimary(c *ui.Context, key, label string, disabled bool) bool {
	return ui.PrimaryButton(c, label).Key(key).Disabled(disabled).Padding(space2, space10).Shrink(0).Clicked()
}

func (a *AppController) renderSyncWizard(c *ui.Context, theme *ui.Theme, svc ui.Services, view syncViewSnapshot) {
	w := view.wizard
	title := i18n.T("settings.sync.wizard.title.new")
	if w.flow == syncFlowJoin {
		title = i18n.T("settings.sync.wizard.title.join")
	}
	settingsSourceCard(c, theme, title, syncWizardStepLabel(w), func() {
		switch w.step {
		case syncStepTarget:
			a.renderSyncStepTarget(c, theme, svc, view)
		case syncStepScope:
			a.renderSyncStepScope(c, theme, svc, view)
		case syncStepRecovery:
			a.renderSyncStepRecovery(c, theme, svc, view)
		case syncStepJoinCode:
			a.renderSyncStepJoinCode(c, theme, view)
		case syncStepAccept:
			a.renderSyncStepAccept(c, theme, svc, view)
		}
	})
}

func (a *AppController) renderSyncStepTarget(c *ui.Context, theme *ui.Theme, svc ui.Services, view syncViewSnapshot) {
	w, lane := view.wizard, view.lanes[laneSetup]
	dirIssue, accountIssue, deviceIssue := syncWizardTargetIssues(w)

	hint := i18n.T("settings.sync.target.hint.new")
	if w.flow == syncFlowJoin {
		hint = i18n.T("settings.sync.target.hint.join")
	}
	settingsHint(c, theme, hint)

	if v, changed := syncTextField(c, theme, "dir", i18n.T("settings.sync.field.dir"), i18n.T("settings.sync.field.dir.placeholder"),
		w.dir, syncPathMaxLen, true, syncDirIssueText(w.dir, dirIssue), i18n.T("settings.sync.field.dir.hint")); changed {
		a.syncWizardSetField("dir", v)
	}
	if len(w.suggestions) > 0 {
		ui.Row(c).FillWidth().Gap(space6).AlignItems(ui.Center).Wrap().Children(func() {
			ui.Text(c, i18n.T("settings.sync.field.dir.suggestions")).FontSize(typeMeta).TextColor(theme.TextMuted).SingleLine().Shrink(0)
			for _, s := range w.suggestions {
				if ui.Button(c, s.Label).Key("sync-dir-suggest:"+s.Label).Tooltip(abbreviateSyncPath(s.Path, view.home)).Padding(space2, space8).Shrink(0).Clicked() {
					a.syncWizardSetField("dir", s.Path)
				}
			}
		})
	}
	if v, changed := syncTextField(c, theme, "account", i18n.T("settings.sync.field.account"), "clavis",
		w.account, syncNameMaxLen, true, syncNameIssueText(w.account, accountIssue), i18n.T("settings.sync.field.account.hint")); changed {
		a.syncWizardSetField("account", v)
	}
	if v, changed := syncTextField(c, theme, "device", i18n.T("settings.sync.field.device"), "",
		w.device, syncNameMaxLen, true, syncNameIssueText(w.device, deviceIssue), i18n.T("settings.sync.field.device.hint")); changed {
		a.syncWizardSetField("device", v)
	}
	renderSyncError(c, theme, "sync-setup-error", lane.err)

	valid := dirIssue == syncInputOK && accountIssue == syncInputOK && deviceIssue == syncInputOK
	syncWizardFooter(c,
		func() {
			if syncWizardButton(c, "sync-wizard-cancel", i18n.T("settings.sync.wizard.cancel"), lane.busy) {
				a.syncWizardCancel(true)
			}
		},
		func() {
			label := i18n.T("settings.sync.wizard.next")
			if lane.busy {
				label = i18n.T("settings.sync.wizard.preparing")
			}
			if syncWizardPrimary(c, "sync-wizard-next", label, !valid || lane.busy) {
				a.syncWizardSubmitTarget(svc)
			}
		})
}

func (a *AppController) renderSyncStepScope(c *ui.Context, theme *ui.Theme, svc ui.Services, view syncViewSnapshot) {
	lane := view.lanes[laneSetup]
	settingsHint(c, theme, i18n.T("settings.sync.scope.intro"))
	renderSyncScopeRows(c, theme, coresync.Phase1SyncPlan().AllowedClasses())
	settingsHint(c, theme, i18n.T("settings.sync.scope.encrypt_note"))
	renderSyncError(c, theme, "sync-setup-error", lane.err)
	syncWizardFooter(c,
		func() {
			if syncWizardButton(c, "sync-wizard-back", i18n.T("settings.sync.wizard.back"), lane.busy) {
				a.syncWizardBack()
			}
		},
		func() {
			label := i18n.T("settings.sync.wizard.create")
			if lane.busy {
				label = i18n.T("settings.sync.wizard.creating")
			}
			if syncWizardPrimary(c, "sync-wizard-create", label, lane.busy) {
				a.syncWizardBootstrap(svc)
			}
		})
}

func (a *AppController) renderSyncStepRecovery(c *ui.Context, theme *ui.Theme, svc ui.Services, view syncViewSnapshot) {
	w := view.wizard
	echo, changed := a.renderSyncReveal(c, theme, "sync-wizard", w.recoveryCode, w.echo)
	if changed {
		a.syncWizardSetField("echo", echo)
	}
	if w.cancelConfirm {
		kitDeleteConfirmRow(c, theme, "sync-wizard-cancel-row", i18n.T("settings.sync.reveal.cancel_confirm"),
			i18n.T("settings.sync.reveal.close_anyway"), i18n.T("settings.sync.reveal.keep"),
			func() { a.syncWizardKeepEditing() },
			func() {
				if a.syncWizardCancel(true) {
					a.setPageNotice("sync", i18n.T("settings.sync.notice.recovery_unsaved"), chipWarning)
					a.invalidateSyncStatus(svc)
				}
			})
	}
	syncWizardFooter(c,
		func() {
			if syncWizardButton(c, "sync-wizard-cancel", i18n.T("settings.sync.wizard.cancel"), w.cancelConfirm) {
				a.syncWizardCancel(false)
			}
		},
		func() {
			if syncWizardPrimary(c, "sync-wizard-finish", i18n.T("settings.sync.wizard.finish"), !syncWizardEchoMatches(w)) {
				a.syncWizardFinishNew(svc)
			}
		})
}

func (a *AppController) renderSyncStepJoinCode(c *ui.Context, theme *ui.Theme, view syncViewSnapshot) {
	w := view.wizard
	settingsHint(c, theme, i18n.T("settings.sync.join.hint"))
	settingsKeyValueRow(c, theme, i18n.T("settings.sync.join.device"), w.join.Device)
	ui.Row(c).FillWidth().Gap(space12).AlignItems(ui.Center).Children(func() {
		ui.Text(c, i18n.T("settings.sync.join.fingerprint")).FontSize(typeMeta).TextColor(theme.TextMuted).SingleLine()
		ui.Spacer(c)
		ui.Text(c.Key("sync-join-fp"), formatSyncFingerprint(w.join.Fingerprint)).
			FontSize(typeBody).FontWeight(600).TextColor(theme.Text).Font(syncMonoFamily).SingleLine().Selectable()
	})
	syncReadOnlyBlock(c, theme, "join-code", i18n.T("settings.sync.join.code"), w.join.Code)
	ui.Row(c).FillWidth().Gap(space8).AlignItems(ui.Center).Children(func() {
		a.renderSyncCopyButton(c, "sync-join-copy", i18n.T("settings.sync.join.copy"), func() { _ = a.writeClipboardText(w.join.Code) })
		ui.Text(c, i18n.T("settings.sync.join.keep_open")).FontSize(typeMeta).TextColor(theme.TextMuted).Wrap().Grow(1).MinWidth(0)
	})
	syncWizardFooter(c,
		func() {
			if syncWizardButton(c, "sync-wizard-back", i18n.T("settings.sync.wizard.back"), false) {
				a.syncWizardBack()
			}
		},
		func() {
			if syncWizardPrimary(c, "sync-wizard-have-code", i18n.T("settings.sync.join.have_code"), false) {
				a.syncWizardToAccept()
			}
		})
}

func (a *AppController) renderSyncStepAccept(c *ui.Context, theme *ui.Theme, svc ui.Services, view syncViewSnapshot) {
	w, lane := view.wizard, view.lanes[laneSetup]
	payloadIssue, shortIssue, fingerprintIssue, recoveryIssue := syncAcceptIssues(w)
	settingsHint(c, theme, i18n.T("settings.sync.accept.hint"))

	payloadText := ""
	if strings.TrimSpace(w.payload) != "" && payloadIssue != syncInputOK {
		payloadText = i18n.T("settings.sync.invalid.too_long")
	}
	if v, changed := syncTextAreaField(c, theme, "payload", i18n.T("settings.sync.accept.payload"), i18n.T("settings.sync.accept.payload.placeholder"),
		w.payload, syncPayloadMax, payloadText, ""); changed {
		a.syncWizardSetField("payload", v)
	}
	if v, changed := syncTextField(c, theme, "short-code", i18n.T("settings.sync.accept.short_code"), "XXXX-XXXX",
		w.shortCode, syncShortCodeLen*2, true, syncCodeIssueText(w.shortCode, shortIssue, syncShortCodeLen), ""); changed {
		a.syncWizardSetField("short_code", v)
	}
	if v, changed := syncTextField(c, theme, "authorizer", i18n.T("settings.sync.accept.authorizer"), "xxxx xxxx xxxx xxxx",
		w.authorizer, syncFingerprintLen*2, true, syncFingerprintIssueText(w.authorizer, fingerprintIssue), ""); changed {
		a.syncWizardSetField("authorizer", v)
	}
	if v, changed := syncPasswordField(c, theme, "recovery-in", i18n.T("settings.sync.accept.recovery"), "XXXX-XXXX-XXXX-XXXX-XXXX-XXXX-XXXX-XXXX",
		w.recoveryIn, syncRecoveryCodeLen*2, true, syncCodeIssueText(w.recoveryIn, recoveryIssue, syncRecoveryCodeLen), i18n.T("settings.sync.accept.recovery.hint")); changed {
		a.syncWizardSetField("recovery_in", v)
	}
	renderSyncError(c, theme, "sync-setup-error", lane.err)

	valid := payloadIssue == syncInputOK && shortIssue == syncInputOK && fingerprintIssue == syncInputOK && recoveryIssue == syncInputOK
	syncWizardFooter(c,
		func() {
			if syncWizardButton(c, "sync-wizard-back", i18n.T("settings.sync.wizard.back"), lane.busy) {
				a.syncWizardBack()
			}
		},
		func() {
			label := i18n.T("settings.sync.wizard.join")
			if lane.busy {
				label = i18n.T("settings.sync.wizard.joining")
			}
			if syncWizardPrimary(c, "sync-wizard-join", label, !valid || lane.busy) {
				a.syncJoinAccept(svc)
			}
		})
}
