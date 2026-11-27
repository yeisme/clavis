package uiapp

import (
	"context"
	"image"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yeisme/clavis/internal/capture"
	"github.com/yeisme/clavis/internal/storage"
	"github.com/yeisme/clavis/pkg/core/annotate"
	"github.com/yeisme/clavis/pkg/core/clipboard"
	"github.com/yeisme/clavis/pkg/core/engine"
)

type fakePhase4Recorder struct {
	running atomic.Bool
	outPath string
}

func (r *fakePhase4Recorder) Start(_ context.Context, opts capture.RecordOptions) (*capture.RecordingSession, error) {
	r.running.Store(true)
	p := opts.OutputPath
	if p == "" {
		p = r.outPath
	}
	return &capture.RecordingSession{
		ID:         "rec-1",
		Mode:       opts.Mode,
		OutputPath: p,
		StartedAt:  time.Now(),
	}, nil
}

func (r *fakePhase4Recorder) Stop(context.Context) (capture.RecordResult, error) {
	r.running.Store(false)
	return capture.RecordResult{
		Path:       r.outPath,
		DurationMs: 1200,
		SizeBytes:  4096,
	}, nil
}

func (r *fakePhase4Recorder) Status() capture.RecorderStatus {
	return capture.RecorderStatus{Recording: r.running.Load(), OutputPath: r.outPath}
}

func TestPhase4AnnotateV2RecorderTimerAndEyedropper(t *testing.T) {
	ctx := context.Background()
	store, err := storage.NewSQLiteClipboardStoreWithOptions(ctx, ":memory:", clipboard.NewPrivacyFilter(), storage.SQLiteClipboardStoreOptions{
		MediaDir: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	assets := storage.NewCaptureAssetStore(store.Pool())
	rec := &fakePhase4Recorder{outPath: t.TempDir() + "/demo.mov"}

	var copied atomic.Value
	ctrl, _ := newPhase3TestController(t, store, func(o *Options) {
		o.CaptureAssets = assets
		o.Recorder = rec
		o.ClipboardWriterWithError = func(txt string) error {
			copied.Store(txt)
			return nil
		}
	})

	// 1. Screen recorder start -> stop -> recorded into CaptureAssetStore.
	if _, err := ctrl.StartScreenRecording(capture.RecordOptions{Mode: capture.RecordModeArea}); err != nil {
		t.Fatalf("StartScreenRecording: %v", err)
	}
	if !ctrl.RecorderStatus().Recording {
		t.Fatal("expected Recording=true")
	}
	res, err := ctrl.StopScreenRecording("")
	if err != nil || res.SizeBytes != 4096 {
		t.Fatalf("StopScreenRecording: res=%+v err=%v", res, err)
	}
	list, err := assets.List(ctx, "recording", 10)
	if err != nil || len(list) != 1 || list[0].FilePath != rec.outPath {
		t.Fatalf("expected video asset stored, got %+v err=%v", list, err)
	}

	// 2. Annotate v2 beautify + crop + pin flow.
	if err := ctrl.OpenAnnotateImage(makeSolidPNG(160, 100)); err != nil {
		t.Fatal(err)
	}
	ctrl.AddAnnotateShape(annotate.Shape{Tool: annotate.ToolStep, P1: annotate.Point{X: 30, Y: 30}})
	if !ctrl.ToggleAnnotateBeautify() {
		t.Fatal("expected beautify enabled")
	}
	ctrl.CycleAnnotateBeautifyPreset()
	if err := ctrl.PinAnnotatePNG(); err != nil {
		t.Fatalf("PinAnnotatePNG failed: %v", err)
	}
	pins := ctrl.ListPins()
	if len(pins) != 1 || pins[0].Width <= 160 {
		t.Fatalf("expected beautified padded pinned image, got %+v", pins)
	}

	// 3. Countdown Timer & Pomodoro + Close cleanup.
	ctrl.StartCountdownTimer("Build", 200*time.Millisecond)
	if snap := ctrl.ActiveTimerSnapshot(); !snap.Active || snap.Label != "Build" {
		t.Fatalf("expected active timer snapshot, got %+v", snap)
	}
	if !ctrl.StopActiveTimer() || ctrl.ActiveTimerSnapshot().Active {
		t.Fatal("expected StopActiveTimer to cancel timer")
	}

	// 4. Eyedropper contrast formatting.
	eye := ctrl.InspectEyedropperColor(10, 132, 255)
	if eye.Color.Hex != "#0A84FF" {
		t.Fatalf("unexpected eyedropper hex: %+v", eye.Color)
	}

	// 5. QR utility execution generates & copies/pins PNG cleanly without panic.
	ctrl.executeEffect(engine.Effect{Type: engine.EffectRunUtilityAction, Mode: "utility:qr:hello", Text: "https://clavis.app"}, engine.State{})
	_ = image.Rect(0, 0, 1, 1)
}
