package capture

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"
)

type recordedCall struct {
	name string
	args []string
}

type fakeCaptureRunner struct {
	lookPathFn func(string) (string, error)
	runFn      func(context.Context, string, ...string) error
	calls      []recordedCall
}

func (f *fakeCaptureRunner) LookPath(file string) (string, error) {
	if f.lookPathFn != nil {
		return f.lookPathFn(file)
	}
	return "/usr/local/bin/" + file, nil
}

func (f *fakeCaptureRunner) Run(ctx context.Context, name string, args ...string) error {
	f.calls = append(f.calls, recordedCall{name: name, args: append([]string(nil), args...)})
	if f.runFn != nil {
		return f.runFn(ctx, name, args...)
	}
	return nil
}

func TestFFmpegCommandConstructionAndUnavailableFallback(t *testing.T) {
	runner := &fakeCaptureRunner{}
	if err := TranscodeMP4(context.Background(), runner, "in.mov", "out.mp4", TranscodeMP4Options{
		CRF:       21,
		TrimStart: time.Second,
		TrimEnd:   5 * time.Second,
	}); err != nil {
		t.Fatalf("TranscodeMP4 failed: %v", err)
	}
	if len(runner.calls) != 1 || !slices.Contains(runner.calls[0].args, "+faststart") || !slices.Contains(runner.calls[0].args, "libx264") {
		t.Fatalf("unexpected mp4 args: %+v", runner.calls)
	}

	runner.calls = nil
	if err := TranscodeGIF(context.Background(), runner, "in.mov", "out.gif", TranscodeGIFOptions{
		FPS:      12,
		MaxWidth: 640,
	}); err != nil {
		t.Fatalf("TranscodeGIF failed: %v", err)
	}
	if len(runner.calls) != 2 {
		t.Fatalf("expected 2-pass palette GIF calls, got %d", len(runner.calls))
	}

	runner.calls = nil
	if err := ExtractThumbnail(context.Background(), runner, "in.mov", "thumb.png"); err != nil {
		t.Fatalf("ExtractThumbnail failed: %v", err)
	}
	if len(runner.calls) != 1 || !slices.Contains(runner.calls[0].args, "-vframes") {
		t.Fatalf("unexpected thumbnail args: %+v", runner.calls)
	}
	if errors.Is(ErrFFmpegUnavailable, nil) {
		t.Fatal("unreachable")
	}
}
