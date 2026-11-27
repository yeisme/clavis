//go:build darwin

package vision

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"

	"github.com/yeisme/clavis/pkg/core/qrcode"
	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
)

func TestVisionQRRoundTripAndOfflineOCR(t *testing.T) {
	if !Available() {
		t.Skip("Vision.framework unavailable")
	}

	// 1. Pure-Go QRCode PNG -> Apple Vision VNDetectBarcodesRequest round-trip.
	const targetPayload = "https://clavis.app/phase4-qr"
	qrPNG, err := qrcode.EncodePNG(targetPayload, 256)
	if err != nil {
		t.Fatalf("qrcode.EncodePNG failed: %v", err)
	}
	barcodes, err := DetectBarcodes(context.Background(), qrPNG)
	if err != nil {
		t.Fatalf("DetectBarcodes failed: %v", err)
	}
	if len(barcodes) == 0 || barcodes[0].Payload != targetPayload {
		t.Fatalf("expected QR payload %q, got %+v", targetPayload, barcodes)
	}

	// 2. Clean text rendered into white PNG -> Apple Vision VNRecognizeTextRequest OCR.
	canvas := image.NewRGBA(image.Rect(0, 0, 480, 120))
	white := color.RGBA{R: 255, G: 255, B: 255, A: 255}
	for y := 0; y < 120; y++ {
		for x := 0; x < 480; x++ {
			canvas.SetRGBA(x, y, white)
		}
	}
	ttf, err := opentype.Parse(goregular.TTF)
	if err != nil {
		t.Fatal(err)
	}
	face, err := opentype.NewFace(ttf, &opentype.FaceOptions{Size: 42, DPI: 72, Hinting: font.HintingFull})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = face.Close() }()
	d := font.Drawer{
		Dst:  canvas,
		Src:  image.NewUniform(color.RGBA{R: 0, G: 0, B: 0, A: 255}),
		Face: face,
		Dot:  fixed.P(32, 74),
	}
	d.DrawString("CLAVIS 2026")

	var buf bytes.Buffer
	if err := png.Encode(&buf, canvas); err != nil {
		t.Fatal(err)
	}
	ocrRes, err := RecognizeText(context.Background(), buf.Bytes())
	if err != nil {
		t.Fatalf("RecognizeText failed: %v", err)
	}
	upper := strings.ToUpper(ocrRes.Text)
	if !strings.Contains(upper, "CLAVIS") || !strings.Contains(upper, "2026") {
		t.Fatalf("expected OCR to contain 'CLAVIS' and '2026', got %q", ocrRes.Text)
	}
}
