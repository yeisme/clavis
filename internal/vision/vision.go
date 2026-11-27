package vision

import (
	"context"
	"errors"
)

// ErrVisionUnavailable indicates offline Vision.framework OCR/barcode detection is not supported on this OS.
var ErrVisionUnavailable = errors.New("vision framework unavailable")

// OCRResult holds recognized text and lines returned by offline OCR.
type OCRResult struct {
	Text   string   `json:"text"`
	Lines  []string `json:"lines,omitempty"`
	Engine string   `json:"engine"`
}

// BarcodeResult holds a decoded QR code / barcode payload.
type BarcodeResult struct {
	Payload   string `json:"payload"`
	Symbology string `json:"symbology,omitempty"`
}

// Available reports whether offline Apple Vision OCR/barcode APIs are available on this host.
func Available() bool {
	return platformAvailable()
}

// RecognizeText runs offline OCR over PNG/JPEG image bytes.
func RecognizeText(ctx context.Context, imageBytes []byte) (OCRResult, error) {
	if ctx != nil && ctx.Err() != nil {
		return OCRResult{}, ctx.Err()
	}
	if len(imageBytes) == 0 {
		return OCRResult{}, errors.New("vision: empty image bytes")
	}
	return platformRecognizeText(ctx, imageBytes)
}

// DetectBarcodes scans image bytes offline for QR codes and barcodes.
func DetectBarcodes(ctx context.Context, imageBytes []byte) ([]BarcodeResult, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if len(imageBytes) == 0 {
		return nil, errors.New("vision: empty image bytes")
	}
	return platformDetectBarcodes(ctx, imageBytes)
}
