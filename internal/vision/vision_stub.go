//go:build !darwin

package vision

import "context"

func platformAvailable() bool {
	return false
}

func platformRecognizeText(context.Context, []byte) (OCRResult, error) {
	return OCRResult{}, ErrVisionUnavailable
}

func platformDetectBarcodes(context.Context, []byte) ([]BarcodeResult, error) {
	return nil, ErrVisionUnavailable
}
