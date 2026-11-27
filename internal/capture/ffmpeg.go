package capture

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// ErrFFmpegUnavailable is returned when ffmpeg cannot be located on the system.
var ErrFFmpegUnavailable = errors.New("ffmpeg unavailable")

// TranscodeMP4Options configures H.264 MP4 post-processing via ffmpeg.
type TranscodeMP4Options struct {
	CRF       int
	TrimStart time.Duration
	TrimEnd   time.Duration
}

// TranscodeGIFOptions configures 2-pass palette GIF conversion via ffmpeg.
type TranscodeGIFOptions struct {
	FPS       int
	MaxWidth  int
	TrimStart time.Duration
	TrimEnd   time.Duration
}

// FindFFmpeg locates the ffmpeg binary using CommandRunner.LookPath and common Homebrew/system paths.
func FindFFmpeg(runner CommandRunner) (string, error) {
	if runner == nil {
		runner = osCommandRunner{}
	}
	if p, err := runner.LookPath("ffmpeg"); err == nil && strings.TrimSpace(p) != "" {
		return p, nil
	}
	for _, candidate := range []string{"/opt/homebrew/bin/ffmpeg", "/usr/local/bin/ffmpeg"} {
		if _, err := os.Stat(candidate); err == nil {
			return candidate, nil
		}
	}
	return "", ErrFFmpegUnavailable
}

func appendTrimArgs(args []string, trimStart, trimEnd time.Duration) []string {
	if trimStart > 0 {
		args = append(args, "-ss", fmt.Sprintf("%.3f", trimStart.Seconds()))
	}
	if trimEnd > 0 && trimEnd > trimStart {
		args = append(args, "-to", fmt.Sprintf("%.3f", trimEnd.Seconds()))
	}
	return args
}

// TranscodeMP4 converts a captured .mov/.mp4 into web-ready H.264 +faststart MP4.
func TranscodeMP4(ctx context.Context, runner CommandRunner, inPath, outPath string, opts TranscodeMP4Options) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if runner == nil {
		runner = osCommandRunner{}
	}
	bin, err := FindFFmpeg(runner)
	if err != nil {
		return err
	}
	if strings.TrimSpace(inPath) == "" || strings.TrimSpace(outPath) == "" {
		return errors.New("ffmpeg: input and output paths are required")
	}
	crf := opts.CRF
	if crf <= 0 {
		crf = 23
	}
	args := []string{"-y", "-i", inPath}
	args = appendTrimArgs(args, opts.TrimStart, opts.TrimEnd)
	args = append(args,
		"-c:v", "libx264",
		"-pix_fmt", "yuv420p",
		"-preset", "veryfast",
		"-crf", strconv.Itoa(crf),
		"-movflags", "+faststart",
		outPath,
	)
	return runner.Run(ctx, bin, args...)
}

// TranscodeGIF converts a screen recording to a 2-pass palette-optimized GIF.
func TranscodeGIF(ctx context.Context, runner CommandRunner, inPath, outPath string, opts TranscodeGIFOptions) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if runner == nil {
		runner = osCommandRunner{}
	}
	bin, err := FindFFmpeg(runner)
	if err != nil {
		return err
	}
	if strings.TrimSpace(inPath) == "" || strings.TrimSpace(outPath) == "" {
		return errors.New("ffmpeg: input and output paths are required")
	}
	fps := opts.FPS
	if fps <= 0 {
		fps = 15
	}
	maxW := opts.MaxWidth
	if maxW <= 0 {
		maxW = 960
	}

	palettePath := filepath.Join(os.TempDir(), fmt.Sprintf("clavis-palette-%d.png", time.Now().UnixNano()))
	defer os.Remove(palettePath)

	vfScale := fmt.Sprintf("fps=%d,scale=%d:-1:flags=lanczos", fps, maxW)

	pass1 := appendTrimArgs([]string{"-y"}, opts.TrimStart, opts.TrimEnd)
	pass1 = append(pass1, "-i", inPath, "-vf", vfScale+",palettegen=stats_mode=diff", palettePath)
	if err := runner.Run(ctx, bin, pass1...); err != nil {
		return err
	}

	pass2 := appendTrimArgs([]string{"-y"}, opts.TrimStart, opts.TrimEnd)
	pass2 = append(pass2, "-i", inPath, "-i", palettePath, "-lavfi", vfScale+"[x];[x][1:v]paletteuse=dither=bayer:bayer_scale=5", outPath)
	return runner.Run(ctx, bin, pass2...)
}

// ExtractThumbnail extracts a single PNG frame near 0.2s from a video recording.
func ExtractThumbnail(ctx context.Context, runner CommandRunner, inPath, outPNGPath string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if runner == nil {
		runner = osCommandRunner{}
	}
	bin, err := FindFFmpeg(runner)
	if err != nil {
		return err
	}
	if strings.TrimSpace(inPath) == "" || strings.TrimSpace(outPNGPath) == "" {
		return errors.New("ffmpeg: input and output paths are required")
	}
	return runner.Run(ctx, bin, "-y", "-ss", "0.2", "-i", inPath, "-vframes", "1", outPNGPath)
}
