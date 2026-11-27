//go:build !darwin

package capture

import "context"

type stubRecorder struct{}

// NewRecorder returns a no-op Recorder stub on non-macOS targets.
func NewRecorder() Recorder {
	return stubRecorder{}
}

func (stubRecorder) Start(context.Context, RecordOptions) (*RecordingSession, error) {
	return nil, ErrCaptureUnavailable
}

func (stubRecorder) Stop(context.Context) (RecordResult, error) {
	return RecordResult{}, ErrCaptureUnavailable
}

func (stubRecorder) Status() RecorderStatus {
	return RecorderStatus{}
}
