//go:build darwin

package capture

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"time"
)

const macOSCaptureBin = "/usr/sbin/screencapture"

type darwinCapturer struct {
	runner CommandRunner
}

// NewCapturer constructs the platform screenshot capturer.
func NewCapturer() Capturer {
	return &darwinCapturer{runner: osCommandRunner{}}
}

func NewCapturerWithRunner(r CommandRunner) Capturer {
	if r == nil {
		r = osCommandRunner{}
	}
	return &darwinCapturer{runner: r}
}

func (c *darwinCapturer) resolveBinary() (string, error) {
	if _, err := os.Stat(macOSCaptureBin); err == nil {
		return macOSCaptureBin, nil
	}
	if c.runner != nil {
		if p, err := c.runner.LookPath("screencapture"); err == nil && p != "" {
			return p, nil
		}
	}
	return "", ErrCaptureUnavailable
}

func (c *darwinCapturer) CaptureInteractive(ctx context.Context) (Result, error) {
	return c.run(ctx, "-i", "-r", "-x")
}

func (c *darwinCapturer) CaptureFull(ctx context.Context) (Result, error) {
	return c.run(ctx, "-r", "-x")
}

func (c *darwinCapturer) CaptureWindow(ctx context.Context) (Result, error) {
	return c.run(ctx, "-w", "-i", "-r", "-x")
}

func (c *darwinCapturer) CaptureDelayed(ctx context.Context, delay time.Duration, interactive bool) (Result, error) {
	secs := int(delay.Seconds())
	if secs < 1 {
		secs = 1
	}
	flags := []string{"-T", strconv.Itoa(secs), "-r", "-x"}
	if interactive {
		flags = append([]string{"-i"}, flags...)
	}
	return c.run(ctx, flags...)
}

func (c *darwinCapturer) CaptureRegion(ctx context.Context, x, y, w, h int) (Result, error) {
	if w <= 0 || h <= 0 {
		return Result{}, fmt.Errorf("capture: invalid region %dx%d", w, h)
	}
	rectArg := fmt.Sprintf("%d,%d,%d,%d", x, y, w, h)
	return c.run(ctx, "-R", rectArg, "-r", "-x")
}

var _ ExtendedCapturer = (*darwinCapturer)(nil)

func (c *darwinCapturer) run(ctx context.Context, flags ...string) (Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	bin, err := c.resolveBinary()
	if err != nil {
		return Result{}, err
	}
	tmpPath, err := createTempCaptureFile(".png")
	if err != nil {
		return Result{}, err
	}
	defer os.Remove(tmpPath)

	args := append(append([]string(nil), flags...), tmpPath)
	runErr := c.runner.Run(ctx, bin, args...)
	if _, statErr := os.Stat(tmpPath); statErr != nil {
		// User pressed Esc to dismiss interactive region selection.
		if runErr == nil || ctx.Err() == nil {
			return Result{Cancelled: true}, nil
		}
		return Result{}, runErr
	}
	if runErr != nil {
		return Result{}, runErr
	}
	return readCapturedPNG(tmpPath)
}
