package uiapp

import (
	"fmt"

	"github.com/egoist/mygo/ui"
	"github.com/yeisme/clavis/pkg/core/engine"
	"github.com/yeisme/clavis/pkg/core/i18n"
)

func (a *AppController) renderClipboardBatchFooter(c *ui.Context, theme *ui.Theme, batchIDs []string) {
	ui.Text(c, i18n.Tf("clipboard.batch.selected_count", len(batchIDs))).
		Key("batch-count").FontSize(typeMeta).FontWeight(700).TextColor(theme.Text).SingleLine()

	ui.Spacer(c)

	mergeBtn := ui.Button(c, i18n.T("clipboard.batch.merge_paste")).Key("batch-merge-paste").Padding(space2, space8)
	if mergeBtn.Clicked() {
		_ = a.BatchMergePasteSelected()
	}

	if len(batchIDs) == 2 {
		diffBtn := ui.Button(c, i18n.T("clipboard.batch.diff_two")).Key("batch-diff").Padding(space2, space8)
		if diffBtn.Clicked() {
			a.BatchDiffSelected()
		}
	}

	stackBtn := ui.Button(c, i18n.T("clipboard.batch.to_stack")).Key("batch-stack").Padding(space2, space8)
	if stackBtn.Clicked() {
		a.BatchAddSelectedToPasteStack()
	}

	aiBtn := ui.Button(c, i18n.T("clipboard.batch.ask_ai")).Key("batch-ai").Padding(space2, space8)
	if aiBtn.Clicked() {
		a.BatchSendSelectedToAI()
	}

	delLabel := i18n.T("clipboard.batch.delete")
	delBtn := ui.ButtonBase(c).Key("batch-delete").Label(delLabel).
		Padding(space2, space8).Radius(radiusChip).Background(kitStateErrorColor(theme)).FocusRing(false)
	delBtn.Children(func() {
		ui.Text(c, delLabel).FontSize(typeMeta).FontWeight(600).
			TextColor(ui.RGB(255, 255, 255)).SingleLine()
	})
	if delBtn.Clicked() {
		a.BatchDeleteSelected()
	}

	cancelBtn := ui.Button(c, i18n.T("clipboard.batch.cancel")).Key("batch-cancel").Padding(space2, space8)
	if cancelBtn.Clicked() {
		a.ClearClipboardBatchSelection()
	}
}

func (a *AppController) renderPasteStackBar(c *ui.Context, theme *ui.Theme) {
	snap := a.PasteStackSnapshot()
	if !snap.Recording && len(snap.Items) == 0 {
		return
	}
	orderLabel := "FIFO"
	if !snap.FIFO {
		orderLabel = "LIFO"
	}

	ui.Row(c).FillWidth().Padding(space4, space8).Gap(space8).AlignItems(ui.Center).
		Radius(radiusRow).Background(contentSurface(theme)).Border(space1, hairline(theme)).Children(func() {
		renderSemanticIcon(c, "square.3.layers.3d", typeMeta, theme.Accent)
		statusText := fmt.Sprintf("Paste Stack · %s · %s",
			orderLabel,
			i18n.Tf("clipboard.stack.count", len(snap.Items)),
		)
		if snap.Recording {
			statusText += i18n.T("clipboard.stack.recording_tag")
		}
		ui.Text(c, statusText).FontSize(typeMeta).FontWeight(600).TextColor(theme.Text).SingleLine().Grow(1)

		if len(snap.Items) > 0 {
			popBtn := ui.Button(c, i18n.T("clipboard.stack.pop_paste")).Key("stack-pop").Padding(space2, space6)
			if popBtn.Clicked() {
				a.PopAndPasteFromStack()
			}
		}
		modeBtn := ui.Button(c, orderLabel).Key("stack-order").Padding(space2, space6)
		if modeBtn.Clicked() {
			a.SetPasteStackFIFO(!snap.FIFO)
		}
		recLabel := i18n.T("clipboard.stack.record")
		if snap.Recording {
			recLabel = i18n.T("clipboard.stack.pause")
		}
		recBtn := ui.Button(c, recLabel).Key("stack-rec").Padding(space2, space6)
		if recBtn.Clicked() {
			a.TogglePasteStackRecording()
		}
		if len(snap.Items) > 0 {
			clearBtn := ui.Button(c, i18n.T("clipboard.stack.clear")).Key("stack-clear").Padding(space2, space6)
			if clearBtn.Clicked() {
				a.ClearPasteStack()
			}
		}
	})
}

func (a *AppController) renderClipboardBatchDiffOverlay(c *ui.Context, theme *ui.Theme) {
	diff := a.batchDiffState()
	if !diff.active {
		return
	}
	ui.Column(c).FillWidth().MaxHeight(180).Padding(space8, space10).Gap(space6).
		Radius(radiusRow).Background(contentSurface(theme)).Border(space1, hairline(theme)).Children(func() {
		ui.Row(c).FillWidth().Gap(space8).AlignItems(ui.Center).Children(func() {
			title := i18n.Tf("clipboard.batch.diff_header", diff.titleA, diff.titleB, diff.result.Similarity*100, diff.result.Deleted, diff.result.Inserted)
			ui.Text(c, title).FontSize(typeMeta).FontWeight(700).TextColor(theme.Text).SingleLine().Grow(1)
			if !diff.tooLarge {
				if ui.Button(c, i18n.T("clipboard.batch.diff_copy")).Key("batch-diff-copy").Padding(space2, space6).Clicked() {
					a.CopyBatchDiffText()
				}
			}
			if ui.Button(c, i18n.T("clipboard.batch.diff_close")).Key("batch-diff-close").Padding(space2, space6).Clicked() {
				a.CloseBatchDiff()
			}
		})
		if diff.tooLarge {
			ui.Text(c, i18n.T("clipboard.batch.diff_too_large")).
				FontSize(typeMeta).TextColor(secondaryInk(theme)).SingleLine()
			return
		}
		spans := make([]ui.Span, 0, len(diff.result.Spans))
		delInk := ui.RGB(214, 62, 62)
		insInk := ui.RGB(36, 148, 82)
		for i, sp := range diff.result.Spans {
			if i >= 400 {
				spans = append(spans, ui.Span{Text: " …", Color: secondaryInk(theme)})
				break
			}
			switch sp.Op {
			case engine.DiffDelete:
				spans = append(spans, ui.Span{Text: sp.Text, Color: delInk, Underline: true})
			case engine.DiffInsert:
				spans = append(spans, ui.Span{Text: sp.Text, Color: insInk, Weight: 600})
			default:
				spans = append(spans, ui.Span{Text: sp.Text, Color: theme.Text})
			}
		}
		ui.Scroll(c).FillWidth().Grow(1).Children(func() {
			if len(spans) > 0 {
				ui.RichText(c, spans...).FontSize(typeMeta).Wrap()
			}
		})
	})
}
