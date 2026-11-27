//go:build !darwin

package capture

import "context"

// SamplePatchAt returns ErrCaptureUnavailable on non-macOS platforms.
func SamplePatchAt(context.Context, CommandRunner, int, int, int) (ColorPatch, error) {
	return ColorPatch{}, ErrCaptureUnavailable
}
