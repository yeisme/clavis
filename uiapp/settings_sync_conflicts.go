package uiapp

import (
	"fmt"

	"github.com/egoist/mygo/ui"
	"github.com/yeisme/clavis/pkg/core/i18n"
)

// syncConflictRowID is the identifier the UI tracks and resolves a conflict by:
// its ConflictID, or its ObjectID when the backend gave none.
func syncConflictRowID(it syncConflictItem) string {
	return nonEmptyOr(it.ConflictID, it.ObjectID)
}

func (a *AppController) renderSyncConflictsCard(c *ui.Context, theme *ui.Theme, svc ui.Services, view syncViewSnapshot) {
	lane := view.lanes[laneConflicts]
	settingsSourceCard(c, theme, i18n.T("settings.sync.conflicts.title"), "", func() {
		ui.Row(c).FillWidth().Gap(space8).AlignItems(ui.Center).Children(func() {
			if n := len(view.conflicts.items); n > 0 {
				kitStatusPill(c, theme, i18n.Tf("settings.sync.conflicts.count", n), chipDanger)
			}
			ui.Spacer(c)
			if ui.Button(c, i18n.T("settings.diag.refresh")).Key("sync-conflicts-refresh").Disabled(lane.busy).Padding(space2, space8).Shrink(0).Clicked() {
				a.syncRefreshLists()
			}
		})
		switch {
		case !view.conflicts.loaded && lane.busy:
			kitInlineLoading(c, theme, "sync-conflicts-loading", i18n.T("settings.sync.conflicts.loading"))
		case !view.conflicts.loaded && lane.err.Key != "":
			renderSyncError(c, theme, "sync-conflicts-error", lane.err)
		case len(view.conflicts.items) == 0:
			settingsHint(c, theme, i18n.T("settings.sync.conflicts.empty"))
		default:
			settingsHint(c, theme, i18n.T("settings.sync.conflicts.intro"))
			ui.Column(c).FillWidth().Gap(space8).Children(func() {
				for _, it := range view.conflicts.items {
					a.renderSyncConflictRow(c, theme, svc, view, it)
				}
			})
		}
		if view.conflicts.loaded {
			renderSyncError(c, theme, "sync-conflicts-error", lane.err)
		}
	})
}

func (a *AppController) renderSyncConflictRow(c *ui.Context, theme *ui.Theme, svc ui.Services, view syncViewSnapshot, it syncConflictItem) {
	id := syncConflictRowID(it)
	busy := view.lanes[laneConflicts].busy
	resolving := view.conflicts.resolving == id
	confirming := view.conflicts.confirmID == id

	kitCard(c, theme, cardInset, func() {
		ui.Column(c).Key("sync-conflict:" + id).FillWidth().Gap(space6).Children(func() {
			ui.Row(c).FillWidth().Gap(space8).AlignItems(ui.Center).Children(func() {
				ui.Text(c, it.ObjectID).FontSize(typeBody).FontWeight(600).TextColor(theme.Text).Font(syncMonoFamily).SingleLine().Grow(1).MinWidth(0)
				kitStatusPill(c, theme, syncClassLabel(it.Class), chipNeutral)
			})
			renderSyncConflictSide(c, theme, i18n.T("settings.sync.devices.self"), it.LocalVersion, it.Local)
			renderSyncConflictSide(c, theme, i18n.T("settings.sync.conflicts.other"), it.RemoteVersion, it.Remote)
			switch {
			case resolving:
				kitInlineLoading(c, theme, "sync-conflict-busy:"+id, i18n.T("settings.sync.conflicts.resolving"))
			case confirming:
				prompt := i18n.T("settings.sync.conflicts.confirm_other")
				confirmLabel := i18n.T("settings.sync.conflicts.use_other")
				keepLocal := view.conflicts.confirmL
				if keepLocal {
					prompt = i18n.T("settings.sync.conflicts.confirm_mine")
					confirmLabel = i18n.T("settings.sync.conflicts.keep_mine")
				}
				kitDeleteConfirmRow(c, theme, "sync-conflict-confirm:"+id, prompt, confirmLabel, i18n.T("settings.sync.devices.keep"),
					func() { a.syncCancelResolve() },
					func() { a.syncResolveConflict(svc, id, keepLocal) })
			default:
				ui.Row(c).FillWidth().Gap(space8).AlignItems(ui.Center).Children(func() {
					ui.Spacer(c)
					if ui.Button(c, i18n.T("settings.sync.conflicts.use_other")).Key("sync-conflict-use-other:"+id).Disabled(busy).Padding(space2, space10).Shrink(0).Clicked() {
						a.syncAskResolve(id, false)
					}
					if ui.Button(c, i18n.T("settings.sync.conflicts.keep_mine")).Key("sync-conflict-keep-mine:"+id).Disabled(busy).Padding(space2, space10).Shrink(0).Clicked() {
						a.syncAskResolve(id, true)
					}
				})
			}
		})
	})
}

// renderSyncConflictSide describes one side of a conflict: who, which version,
// how big, and — only where privacy allows — an excerpt.
func renderSyncConflictSide(c *ui.Context, theme *ui.Theme, who string, version uint64, p syncPreview) {
	ui.Column(c).FillWidth().Gap(space2).Children(func() {
		ui.Row(c).FillWidth().Gap(space8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, who).FontSize(typeMeta).FontWeight(600).TextColor(theme.Text).SingleLine()
			meta := fmt.Sprintf("v%d", version)
			if p.Size > 0 {
				meta += " · " + formatSyncSize(p.Size)
			}
			ui.Text(c, meta).FontSize(typeMeta).TextColor(theme.TextMuted).SingleLine()
		})
		switch p.Kind {
		case syncPreviewText:
			ui.Text(c, p.Text).FontSize(typeMeta).TextColor(theme.TextMuted).Font(syncMonoFamily).Wrap()
		case syncPreviewBinary:
			ui.Text(c, i18n.T("settings.sync.conflicts.binary")).FontSize(typeMeta).TextColor(theme.TextMuted).Wrap()
		case syncPreviewHidden:
			ui.Text(c, i18n.T("settings.sync.conflicts.hidden")).FontSize(typeMeta).TextColor(theme.TextMuted).Wrap()
		default:
			ui.Text(c, i18n.T("settings.sync.conflicts.empty_side")).FontSize(typeMeta).TextColor(theme.TextMuted).Wrap()
		}
	})
}
