package uiapp

import (
	"context"
	"path/filepath"
	"strings"
	"time"

	"github.com/yeisme/clavis/internal/capture"
	"github.com/yeisme/clavis/internal/storage"
	"github.com/yeisme/clavis/pkg/core/i18n"
	runtimecoord "github.com/yeisme/clavis/pkg/core/runtime"
)

// RecorderStatus returns the live screen-recording status, if a recorder is wired.
func (c *AppController) RecorderStatus() capture.RecorderStatus {
	if c == nil {
		return capture.RecorderStatus{}
	}
	c.mu.Lock()
	rec := c.recorder
	c.mu.Unlock()
	if rec == nil {
		return capture.RecorderStatus{}
	}
	return rec.Status()
}

// StartScreenRecording begins native screen capture recording in area, window, or full mode.
func (c *AppController) StartScreenRecording(opts capture.RecordOptions) (*capture.RecordingSession, error) {
	if c == nil {
		return nil, capture.ErrCaptureUnavailable
	}
	c.mu.Lock()
	rec := c.recorder
	c.mu.Unlock()
	if rec == nil {
		return nil, capture.ErrCaptureUnavailable
	}
	sess, err := rec.Start(c.lifeCtx(), opts)
	if err != nil {
		c.ShowToastOrHUD(err.Error())
		return nil, err
	}
	c.ShowToastOrHUD(i18n.Tf("record.started", string(sess.Mode)))
	c.triggerRepaint()
	return sess, nil
}

// StopScreenRecording gracefully sends SIGINT to screencapture -v, optionally converts
// to "mp4" or "gif" via ffmpeg (falling back cleanly to raw .mov), and records the
// artifact into CaptureAssetStore.
func (c *AppController) StopScreenRecording(exportFormat string) (capture.RecordResult, error) {
	if c == nil {
		return capture.RecordResult{}, capture.ErrCaptureUnavailable
	}
	c.mu.Lock()
	rec := c.recorder
	assets := c.captureAssets
	wp := c.workPool
	c.mu.Unlock()
	if rec == nil {
		return capture.RecordResult{}, capture.ErrCaptureUnavailable
	}

	res, err := rec.Stop(c.lifeCtx())
	if err != nil {
		c.ShowToastOrHUD(err.Error())
		c.triggerRepaint()
		return res, err
	}
	if res.Cancelled || res.Path == "" {
		c.ShowToastOrHUD(i18n.T("record.cancelled"))
		c.triggerRepaint()
		return res, nil
	}

	finalPath := res.Path
	format := strings.ToLower(strings.TrimSpace(exportFormat))
	if format == "mp4" || format == "gif" {
		targetPath := strings.TrimSuffix(res.Path, filepath.Ext(res.Path)) + "." + format
		convert := func(convCtx context.Context) error {
			if format == "mp4" {
				return capture.TranscodeMP4(convCtx, nil, res.Path, targetPath, capture.TranscodeMP4Options{})
			}
			return capture.TranscodeGIF(convCtx, nil, res.Path, targetPath, capture.TranscodeGIFOptions{})
		}
		var convErr error
		if wp != nil {
			convErr = wp.Do(c.lifeCtx(), runtimecoord.LaneIO, "ffmpeg:"+format, convert)
		} else {
			convErr = convert(c.lifeCtx())
		}
		if convErr == nil {
			finalPath = targetPath
		}
	}

	if assets != nil {
		_, _ = assets.Record(c.lifeCtx(), storage.CaptureAsset{
			Kind:       "recording",
			FilePath:   finalPath,
			ByteSize:   res.SizeBytes,
			DurationMs: res.DurationMs,
		})
	}
	_ = c.writeClipboardText(finalPath)
	c.ShowToastOrHUD(i18n.Tf("record.stopped", filepath.Base(finalPath)))
	c.triggerRepaint()
	return capture.RecordResult{
		Path:       finalPath,
		DurationMs: res.DurationMs,
		SizeBytes:  res.SizeBytes,
	}, nil
}

func (c *AppController) recordCaptureAssetPNG(filePath string, width, height int, byteSize int64) {
	if c == nil || strings.TrimSpace(filePath) == "" {
		return
	}
	c.mu.Lock()
	assets := c.captureAssets
	c.mu.Unlock()
	if assets == nil {
		return
	}
	go func() {
		_, _ = assets.Record(c.lifeCtx(), storage.CaptureAsset{
			Kind:      "screenshot",
			FilePath:  filePath,
			Width:     width,
			Height:    height,
			ByteSize:  byteSize,
			CreatedAt: time.Now().UTC(),
		})
	}()
}
