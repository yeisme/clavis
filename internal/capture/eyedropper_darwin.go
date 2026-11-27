//go:build darwin

package capture

import (
	"bytes"
	"context"
	"fmt"
	"image/png"
)

// SamplePatchAt captures a (2*radius+1)x(2*radius+1) patch centered at screen coordinate (x, y).
func SamplePatchAt(ctx context.Context, runner CommandRunner, x, y, radius int) (ColorPatch, error) {
	if radius <= 0 {
		radius = 5
	}
	size := radius*2 + 1
	cap := NewCapturerWithRunner(runner).(*darwinCapturer)
	res, err := cap.CaptureRegion(ctx, x-radius, y-radius, size, size)
	if err != nil {
		return ColorPatch{}, err
	}
	if res.Cancelled || len(res.PNG) == 0 {
		return ColorPatch{}, fmt.Errorf("eyedropper: empty capture at (%d,%d)", x, y)
	}
	img, err := png.Decode(bytes.NewReader(res.PNG))
	if err != nil {
		return ColorPatch{}, err
	}
	return extractColorPatch(img), nil
}
