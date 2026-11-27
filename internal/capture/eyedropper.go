package capture

import (
	"image"
	"image/draw"
)

// ColorPatch holds an NxN pixel grid sampled from screen coordinates and its center pixel.
type ColorPatch struct {
	Width   int
	Height  int
	Pixels  *image.RGBA
	CenterR uint8
	CenterG uint8
	CenterB uint8
}

func extractColorPatch(img image.Image) ColorPatch {
	if img == nil {
		return ColorPatch{}
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return ColorPatch{}
	}
	rgba := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(rgba, rgba.Bounds(), img, b.Min, draw.Src)
	cx, cy := w/2, h/2
	c := rgba.RGBAAt(cx, cy)
	return ColorPatch{
		Width:   w,
		Height:  h,
		Pixels:  rgba,
		CenterR: c.R,
		CenterG: c.G,
		CenterB: c.B,
	}
}
