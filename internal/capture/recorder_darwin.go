//go:build darwin

package capture

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"time"
)

const defaultRecorderStopWait = 5 * time.Second

type osProcessHandle struct {
	cmd *exec.Cmd
}

func (p *osProcessHandle) PID() int {
	if p == nil || p.cmd == nil || p.cmd.Process == nil {
		return 0
	}
	return p.cmd.Process.Pid
}

func (p *osProcessHandle) Signal(sig os.Signal) error {
	if p == nil || p.cmd == nil || p.cmd.Process == nil {
		return nil
	}
	return p.cmd.Process.Signal(sig)
}

func (p *osProcessHandle) Wait() error {
	if p == nil || p.cmd == nil {
		return nil
	}
	return p.cmd.Wait()
}

type osProcessStarter struct{}

func (osProcessStarter) LookPath(file string) (string, error) {
	return exec.LookPath(file)
}

func (osProcessStarter) Start(name string, args ...string) (ProcessHandle, error) {
	cmd := exec.Command(name, args...)
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &osProcessHandle{cmd: cmd}, nil
}

type darwinRecorder struct {
	starter ProcessStarter

	mu       sync.Mutex
	active   bool
	session  RecordingSession
	proc     ProcessHandle
	waitDone chan error
}

// NewRecorder constructs the macOS native screen recorder backed by screencapture -v.
func NewRecorder() Recorder {
	return &darwinRecorder{starter: osProcessStarter{}}
}

// NewRecorderWithStarter constructs a macOS recorder with an injectable process starter for tests.
func NewRecorderWithStarter(s ProcessStarter) Recorder {
	if s == nil {
		s = osProcessStarter{}
	}
	return &darwinRecorder{starter: s}
}

func (r *darwinRecorder) resolveBinary() (string, error) {
	if _, err := os.Stat(macOSCaptureBin); err == nil {
		return macOSCaptureBin, nil
	}
	if r.starter != nil {
		if p, err := r.starter.LookPath("screencapture"); err == nil && p != "" {
			return p, nil
		}
	}
	return "", ErrCaptureUnavailable
}

func buildDarwinRecordArgs(opts RecordOptions, outPath string) []string {
	args := []string{"-v"}
	if opts.IncludeAudio {
		args = append(args, "-g")
	}
	if opts.ShowClicks {
		args = append(args, "-k")
	}
	if opts.DelaySeconds > 0 {
		args = append(args, "-T", strconv.Itoa(opts.DelaySeconds))
	}
	if opts.MaxDuration > 0 {
		secs := int(opts.MaxDuration.Seconds())
		if secs < 1 {
			secs = 1
		}
		args = append(args, "-V", strconv.Itoa(secs))
	}
	if opts.Region != nil && opts.Region[2] > 0 && opts.Region[3] > 0 {
		args = append(args, "-R", fmt.Sprintf("%d,%d,%d,%d", opts.Region[0], opts.Region[1], opts.Region[2], opts.Region[3]))
	} else {
		switch opts.Mode {
		case RecordModeWindow:
			args = append(args, "-w", "-i")
		case RecordModeFull:
			// Full screen uses -v without -i/-w.
		default:
			args = append(args, "-i")
		}
	}
	args = append(args, outPath)
	return args
}

func (r *darwinRecorder) Start(ctx context.Context, opts RecordOptions) (*RecordingSession, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	bin, err := r.resolveBinary()
	if err != nil {
		return nil, err
	}
	mode := opts.Mode
	if mode == "" {
		mode = RecordModeArea
	}

	outPath := opts.OutputPath
	if outPath == "" {
		home, _ := os.UserHomeDir()
		dir := filepath.Join(home, "Movies", "Clavis")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("create recording dir: %w", err)
		}
		outPath = filepath.Join(dir, "clavis-rec-"+time.Now().Format("20060102-150405")+".mov")
	} else {
		if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
			return nil, fmt.Errorf("create recording dir: %w", err)
		}
	}

	r.mu.Lock()
	if r.active {
		r.mu.Unlock()
		return nil, ErrRecordingActive
	}

	args := buildDarwinRecordArgs(opts, outPath)
	proc, err := r.starter.Start(bin, args...)
	if err != nil {
		r.mu.Unlock()
		return nil, fmt.Errorf("start screencapture recording: %w", err)
	}

	waitDone := make(chan error, 1)
	go func() {
		waitDone <- proc.Wait()
	}()

	now := time.Now()
	sess := RecordingSession{
		ID:         fmt.Sprintf("rec-%d", now.UnixNano()),
		Mode:       mode,
		OutputPath: outPath,
		StartedAt:  now,
	}
	r.active = true
	r.session = sess
	r.proc = proc
	r.waitDone = waitDone
	r.mu.Unlock()

	copySess := sess
	return &copySess, nil
}

func (r *darwinRecorder) Stop(ctx context.Context) (RecordResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	r.mu.Lock()
	if !r.active || r.proc == nil {
		r.mu.Unlock()
		return RecordResult{}, ErrRecordingNotActive
	}
	proc := r.proc
	waitDone := r.waitDone
	sess := r.session
	r.mu.Unlock()

	// CRITICAL: screencapture -v requires SIGINT to flush the QuickTime moov atom cleanly.
	_ = proc.Signal(syscall.SIGINT)

	var waitErr error
	timer := time.NewTimer(defaultRecorderStopWait)
	select {
	case waitErr = <-waitDone:
		timer.Stop()
	case <-timer.C:
		_ = proc.Signal(syscall.SIGTERM)
		grace := time.NewTimer(2 * time.Second)
		select {
		case waitErr = <-waitDone:
			grace.Stop()
		case <-grace.C:
			_ = proc.Signal(syscall.SIGKILL)
			waitErr = <-waitDone
		}
	case <-ctx.Done():
		timer.Stop()
		_ = proc.Signal(syscall.SIGTERM)
		waitErr = ctx.Err()
	}

	r.mu.Lock()
	r.active = false
	r.proc = nil
	r.waitDone = nil
	r.session = RecordingSession{}
	r.mu.Unlock()

	durMs := time.Since(sess.StartedAt).Milliseconds()
	fi, statErr := os.Stat(sess.OutputPath)
	if statErr != nil || fi.Size() == 0 {
		if waitErr == nil || os.IsNotExist(statErr) {
			return RecordResult{
				Path:       sess.OutputPath,
				DurationMs: durMs,
				Cancelled:  true,
			}, nil
		}
		return RecordResult{Path: sess.OutputPath, DurationMs: durMs}, waitErr
	}
	return RecordResult{
		Path:       sess.OutputPath,
		DurationMs: durMs,
		SizeBytes:  fi.Size(),
		Cancelled:  false,
	}, nil
}

func (r *darwinRecorder) Status() RecorderStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.active {
		return RecorderStatus{}
	}
	return RecorderStatus{
		Recording:  true,
		Mode:       r.session.Mode,
		OutputPath: r.session.OutputPath,
		StartedAt:  r.session.StartedAt,
	}
}
