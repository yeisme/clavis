package qrcode

import (
	"bytes"
	"errors"
	"image/png"
	"strings"
	"testing"
)

func TestQREncodeMatrixAndPNG(t *testing.T) {
	m1, err := Encode("hello")
	if err != nil {
		t.Fatalf("Encode short failed: %v", err)
	}
	if m1.Version != 1 || m1.Size != 21 {
		t.Fatalf("short QR got version=%d size=%d, want 1/21", m1.Version, m1.Size)
	}
	// Top-left finder corner (0,0) and center (3,3) must always be dark.
	if !m1.At(0, 0) || !m1.At(3, 3) || m1.At(1, 1) {
		t.Fatal("finder pattern modules invalid")
	}

	// Longer URL scales version upward automatically (including v7 version-info test).
	longURL := "https://example.com/" + strings.Repeat("a", 130)
	mLong, err := Encode(longURL)
	if err != nil {
		t.Fatalf("Encode long URL failed: %v", err)
	}
	if mLong.Version < 7 || mLong.Size != mLong.Version*4+17 {
		t.Fatalf("long URL got version=%d size=%d", mLong.Version, mLong.Size)
	}

	pngBytes, err := EncodePNG("https://clavis.app", 256)
	if err != nil || len(pngBytes) == 0 {
		t.Fatalf("EncodePNG failed: err=%v len=%d", err, len(pngBytes))
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(pngBytes))
	if err != nil || cfg.Width != cfg.Height || cfg.Width < 100 {
		t.Fatalf("invalid encoded PNG dimensions: %+v err=%v", cfg, err)
	}

	if _, err := Encode(""); !errors.Is(err, ErrEmptyInput) {
		t.Fatalf("expected ErrEmptyInput, got %v", err)
	}
	if _, err := Encode(strings.Repeat("x", 300)); !errors.Is(err, ErrInputTooLong) {
		t.Fatalf("expected ErrInputTooLong, got %v", err)
	}
}
