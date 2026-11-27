package annotate

import (
	"image"
	"image/color"
	"math"
)

// BeautifyOptions configures 1-click gradient backdrop, rounded corners, and drop shadow.
type BeautifyOptions struct {
	Preset        string `json:"preset"`
	Padding       int    `json:"padding"`
	CornerRadius  int    `json:"cornerRadius"`
	ShadowRadius  int    `json:"shadowRadius"`
	ShadowOffsetY int    `json:"shadowOffsetY"`
}

// BeautifyPresetInfo describes a named gradient preset.
type BeautifyPresetInfo struct {
	ID         string
	Name       string
	StartColor color.RGBA
	EndColor   color.RGBA
}

var beautifyPresets = []BeautifyPresetInfo{
	{ID: "sunset", Name: "Sunset", StartColor: color.RGBA{R: 255, G: 123, B: 84, A: 255}, EndColor: color.RGBA{R: 168, G: 68, B: 185, A: 255}},
	{ID: "ocean", Name: "Ocean", StartColor: color.RGBA{R: 32, G: 156, B: 238, A: 255}, EndColor: color.RGBA{R: 62, G: 78, B: 214, A: 255}},
	{ID: "mint", Name: "Mint", StartColor: color.RGBA{R: 46, G: 213, B: 162, A: 255}, EndColor: color.RGBA{R: 18, G: 137, B: 167, A: 255}},
	{ID: "slate", Name: "Slate", StartColor: color.RGBA{R: 52, G: 60, B: 74, A: 255}, EndColor: color.RGBA{R: 24, G: 28, B: 36, A: 255}},
	{ID: "aura", Name: "Aura", StartColor: color.RGBA{R: 255, G: 184, B: 108, A: 255}, EndColor: color.RGBA{R: 255, G: 94, B: 146, A: 255}},
}

// BeautifyPresets returns the ordered list of built-in gradient presets.
func BeautifyPresets() []BeautifyPresetInfo {
	out := make([]BeautifyPresetInfo, len(beautifyPresets))
	copy(out, beautifyPresets)
	return out
}

func resolveBeautifyPreset(id string) BeautifyPresetInfo {
	for _, p := range beautifyPresets {
		if p.ID == id {
			return p
		}
	}
	return beautifyPresets[0]
}

// ApplyBeautify composites src onto a padded gradient backdrop with rounded corners and soft shadow.
func ApplyBeautify(src *image.RGBA, opts BeautifyOptions) *image.RGBA {
	if src == nil {
		return nil
	}
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	if sw <= 0 || sh <= 0 {
		return src
	}

	pad := opts.Padding
	if pad <= 0 {
		pad = 48
	}
	radius := opts.CornerRadius
	if radius <= 0 {
		radius = 16
	}
	if maxR := min(sw, sh) / 2; radius > maxR {
		radius = maxR
	}
	shadowR := opts.ShadowRadius
	if shadowR <= 0 {
		shadowR = 20
	}
	shadowOffY := opts.ShadowOffsetY
	if shadowOffY <= 0 {
		shadowOffY = 10
	}

	dw := sw + pad*2
	dh := sh + pad*2
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	preset := resolveBeautifyPreset(opts.Preset)

	// 1. Diagonal gradient backdrop.
	denom := float64(max(1, dw+dh-2))
	for y := 0; y < dh; y++ {
		for x := 0; x < dw; x++ {
			t := float64(x+y) / denom
			r := uint8(float64(preset.StartColor.R)*(1-t) + float64(preset.EndColor.R)*t)
			g := uint8(float64(preset.StartColor.G)*(1-t) + float64(preset.EndColor.G)*t)
			bl := uint8(float64(preset.StartColor.B)*(1-t) + float64(preset.EndColor.B)*t)
			dst.SetRGBA(x, y, color.RGBA{R: r, G: g, B: bl, A: 255})
		}
	}

	// 2. Soft drop shadow underneath the rounded screenshot rectangle.
	ox, oy := pad, pad
	sMinX := max(0, ox-shadowR)
	sMaxX := min(dw-1, ox+sw+shadowR)
	sMinY := max(0, oy+shadowOffY-shadowR)
	sMaxY := min(dh-1, oy+shadowOffY+sh+shadowR)
	for y := sMinY; y <= sMaxY; y++ {
		for x := sMinX; x <= sMaxX; x++ {
			d := roundedRectSDF(float64(x-ox), float64(y-(oy+shadowOffY)), float64(sw), float64(sh), float64(radius))
			if d > float64(shadowR) {
				continue
			}
			t := 0.0
			if d <= 0 {
				t = 1.0
			} else {
				u := 1.0 - d/float64(shadowR)
				t = u * u
			}
			alpha := 0.32 * t
			inv := 1.0 - alpha
			off := dst.PixOffset(x, y)
			dst.Pix[off+0] = uint8(float64(dst.Pix[off+0]) * inv)
			dst.Pix[off+1] = uint8(float64(dst.Pix[off+1]) * inv)
			dst.Pix[off+2] = uint8(float64(dst.Pix[off+2]) * inv)
		}
	}

	// 3. Composite rounded-corner src with 1px edge anti-aliasing.
	for y := 0; y < sh; y++ {
		for x := 0; x < sw; x++ {
			d := roundedRectSDF(float64(x)+0.5, float64(y)+0.5, float64(sw), float64(sh), float64(radius))
			if d >= 0.75 {
				continue
			}
			cov := 1.0
			if d > -0.75 {
				cov = 0.5 - d/1.5
				if cov < 0 {
					cov = 0
				} else if cov > 1 {
					cov = 1
				}
			}
			sOff := src.PixOffset(b.Min.X+x, b.Min.Y+y)
			dOff := dst.PixOffset(ox+x, oy+y)
			alpha := (float64(src.Pix[sOff+3]) / 255.0) * cov
			inv := 1.0 - alpha
			dst.Pix[dOff+0] = uint8(float64(src.Pix[sOff+0])*alpha + float64(dst.Pix[dOff+0])*inv)
			dst.Pix[dOff+1] = uint8(float64(src.Pix[sOff+1])*alpha + float64(dst.Pix[dOff+1])*inv)
			dst.Pix[dOff+2] = uint8(float64(src.Pix[sOff+2])*alpha + float64(dst.Pix[dOff+2])*inv)
			dst.Pix[dOff+3] = 255
		}
	}
	return dst
}

func roundedRectSDF(px, py, w, h, r float64) float64 {
	cx, cy := w/2, h/2
	qx := math.Abs(px-cx) - (cx - r)
	qy := math.Abs(py-cy) - (cy - r)
	ox := math.Max(qx, 0)
	oy := math.Max(qy, 0)
	return math.Hypot(ox, oy) + math.Min(math.Max(qx, qy), 0) - r
}
