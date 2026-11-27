package uiapp

import (
	"context"

	"github.com/yeisme/clavis/internal/capture"
	"github.com/yeisme/clavis/pkg/core/engine"
	"github.com/yeisme/clavis/pkg/core/i18n"
)

// EyedropperResult combines a screen color patch with full color-space formatting & WCAG contrast.
type EyedropperResult struct {
	Patch capture.ColorPatch
	Color engine.ColorInfo
}

// InspectEyedropperColor analyzes sRGB values into HEX/RGB/HSL/OKLCH + WCAG contrast and copies HEX.
func (c *AppController) InspectEyedropperColor(r, g, b uint8) EyedropperResult {
	info := engine.AnalyzeColor(r, g, b)
	if c != nil {
		_ = c.writeClipboardText(info.Hex)
		c.ShowToastOrHUD(i18n.Tf("eyedropper.copied", info.Hex, info.ContrastWhite, info.GradeWhite, info.ContrastBlack, info.GradeBlack))
	}
	return EyedropperResult{Color: info}
}

// SampleEyedropperAt samples an 11x11 pixel patch around screen coordinates (x, y) and copies its HEX.
func (c *AppController) SampleEyedropperAt(ctx context.Context, x, y int) (EyedropperResult, error) {
	patch, err := capture.SamplePatchAt(ctx, nil, x, y, 5)
	if err != nil {
		return EyedropperResult{}, err
	}
	info := engine.AnalyzeColor(patch.CenterR, patch.CenterG, patch.CenterB)
	if c != nil {
		_ = c.writeClipboardText(info.Hex)
		c.ShowToastOrHUD(i18n.Tf("eyedropper.copied", info.Hex, info.ContrastWhite, info.GradeWhite, info.ContrastBlack, info.GradeBlack))
	}
	return EyedropperResult{Patch: patch, Color: info}, nil
}
