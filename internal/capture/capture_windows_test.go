//go:build windows

package capture

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image/png"
	"testing"
)

func TestWindowsCaptureDIBDecodeAndBounds(t *testing.T) {
	// A bottom-up 1x1 24-bit CF_DIB with one red pixel and a padded row.
	dib := make([]byte, 40+4)
	binary.LittleEndian.PutUint32(dib[0:4], 40)
	binary.LittleEndian.PutUint32(dib[4:8], 1)
	binary.LittleEndian.PutUint32(dib[8:12], 1)
	binary.LittleEndian.PutUint16(dib[12:14], 1)
	binary.LittleEndian.PutUint16(dib[14:16], 24)
	binary.LittleEndian.PutUint32(dib[16:20], 0)
	dib[40], dib[41], dib[42] = 0, 0, 255
	pngBytes, width, height, err := decodeWinDIBToPNG(dib)
	if err != nil || width != 1 || height != 1 || len(pngBytes) == 0 {
		t.Fatalf("decodeWinDIBToPNG = (%d, %d, %v, %d bytes)", width, height, err, len(pngBytes))
	}
	decoded, err := png.Decode(bytes.NewReader(pngBytes))
	if err != nil {
		t.Fatalf("decoded PNG: %v", err)
	}
	r, g, b, a := decoded.At(0, 0).RGBA()
	if r != 0xffff || g != 0 || b != 0 || a != 0xffff {
		t.Fatalf("decoded pixel = (%#x,%#x,%#x,%#x), want opaque red", r, g, b, a)
	}
	if got, err := winCapturePixelBytes(2, 3); err != nil || got != 24 {
		t.Fatalf("winCapturePixelBytes(2,3) = (%d,%v), want (24,nil)", got, err)
	}
	if _, err := winCapturePixelBytes(0, 3); err == nil {
		t.Fatal("zero width must be rejected")
	}
	x, y, width, height, err := winCaptureBounds(-1920, -120, 3840, 2160, 1920, 1080)
	if err != nil || x != -1920 || y != -120 || width != 3840 || height != 2160 {
		t.Fatalf("virtual bounds = (%d,%d,%d,%d,%v)", x, y, width, height, err)
	}
	x, y, width, height, err = winCaptureBounds(0, 0, 0, 0, 2560, 1440)
	if err != nil || x != 0 || y != 0 || width != 2560 || height != 1440 {
		t.Fatalf("primary fallback bounds = (%d,%d,%d,%d,%v)", x, y, width, height, err)
	}
	if _, _, _, _, err = winCaptureBounds(0, 0, 0, 0, 0, 0); !errors.Is(err, ErrCaptureUnavailable) {
		t.Fatalf("invalid bounds err = %v, want ErrCaptureUnavailable", err)
	}
}
