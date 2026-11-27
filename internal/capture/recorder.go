package capture

import (
	"context"
	"errors"
	"os"
	"time"
)

// RecordMode chooses what screen area to record.
type RecordMode string

const (
	RecordModeArea   RecordMode = "area"
	RecordModeWindow RecordMode = "window"
	RecordModeFull   RecordMode = "full"
)

var (
	// ErrRecordingActive is returned when starting a second simultaneous recording.
	ErrRecordingActive = errors.New("screen recording already active")
	// ErrRecordingNotActive is returned when stopping when no recording is active.
	ErrRecordingNotActive = errors.New("no active screen recording")
)

// RecordOptions configures native screen recording.
type RecordOptions struct {
	Mode         RecordMode
	OutputPath   string
	IncludeAudio bool
	ShowClicks   bool
	DelaySeconds int
	MaxDuration  time.Duration
	Region       *[4]int
}

// RecordingSession describes an active recording session.
type RecordingSession struct {
	ID         string     `json:"id"`
	Mode       RecordMode `json:"mode"`
	OutputPath string     `json:"outputPath"`
	StartedAt  time.Time  `json:"startedAt"`
}

// RecordResult reports the completed screen recording artifact.
type RecordResult struct {
	Path       string `json:"path"`
	DurationMs int64  `json:"durationMs"`
	SizeBytes  int64  `json:"sizeBytes"`
	Cancelled  bool   `json:"cancelled"`
}

// RecorderStatus captures live recorder state for UI & CLI inspection.
type RecorderStatus struct {
	Recording  bool       `json:"recording"`
	Mode       RecordMode `json:"mode,omitempty"`
	OutputPath string     `json:"outputPath,omitempty"`
	StartedAt  time.Time  `json:"startedAt,omitzero"`
}

// Recorder manages native screen recording sessions.
type Recorder interface {
	Start(ctx context.Context, opts RecordOptions) (*RecordingSession, error)
	Stop(ctx context.Context) (RecordResult, error)
	Status() RecorderStatus
}

// ProcessHandle abstracts a running child process so recorder tests can verify SIGINT behavior.
type ProcessHandle interface {
	PID() int
	Signal(sig os.Signal) error
	Wait() error
}

// ProcessStarter starts background capture commands cleanly for Recorder implementations.
type ProcessStarter interface {
	LookPath(file string) (string, error)
	Start(name string, args ...string) (ProcessHandle, error)
}
