package storage

import (
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// ErrAssetColorUnavailable is returned when a local asset cannot be decoded.
var ErrAssetColorUnavailable = errors.New("asset dominant color unavailable")

// DominantColor is the small, offline color summary used by the asset library.
// It intentionally contains no source pixels and is safe to persist as metadata.
type DominantColor struct {
	R      uint8  `json:"r"`
	G      uint8  `json:"g"`
	B      uint8  `json:"b"`
	Hex    string `json:"hex"`
	Family string `json:"family"`
}

// ExtractDominantColor decodes a local image and returns a quantized dominant
// color. Sampling is bounded so a very large screenshot cannot monopolize the
// background OCR/asset worker.
func ExtractDominantColor(path string) (DominantColor, error) {
	path = filepath.Clean(strings.TrimSpace(path))
	if path == "." || path == "" || !ocrPathAllowed(path) {
		return DominantColor{}, fmt.Errorf("%w: protected or empty path", ErrAssetColorUnavailable)
	}
	f, err := os.Open(path)
	if err != nil {
		return DominantColor{}, fmt.Errorf("%w: %v", ErrAssetColorUnavailable, err)
	}
	defer f.Close()
	img, _, err := image.Decode(f)
	if err != nil {
		return DominantColor{}, fmt.Errorf("%w: %v", ErrAssetColorUnavailable, err)
	}
	b := img.Bounds()
	if b.Dx() <= 0 || b.Dy() <= 0 {
		return DominantColor{}, fmt.Errorf("%w: invalid image dimensions", ErrAssetColorUnavailable)
	}
	// A 16x16x16 RGB histogram is stable enough for UI filtering and uses a
	// bounded amount of memory even for multi-megapixel captures.
	const bins = 16
	hist := make([]int64, bins*bins*bins)
	step := 1
	if pixels := int64(b.Dx()) * int64(b.Dy()); pixels > 65536 {
		step = int(math.Ceil(math.Sqrt(float64(pixels) / 65536)))
	}
	for y := b.Min.Y; y < b.Max.Y; y += step {
		for x := b.Min.X; x < b.Max.X; x += step {
			r, g, bb, a := img.At(x, y).RGBA()
			if a < 0x4000 {
				continue
			}
			r8, g8, b8 := uint8(r>>8), uint8(g>>8), uint8(bb>>8)
			idx := int(r8>>4)*bins*bins + int(g8>>4)*bins + int(b8>>4)
			hist[idx]++
		}
	}
	best := 0
	for i := 1; i < len(hist); i++ {
		if hist[i] > hist[best] {
			best = i
		}
	}
	if hist[best] == 0 {
		return DominantColor{}, fmt.Errorf("%w: transparent image", ErrAssetColorUnavailable)
	}
	r := uint8((best/(bins*bins))*16 + 8)
	g := uint8(((best/bins)%bins)*16 + 8)
	bb := uint8((best%bins)*16 + 8)
	return DominantColor{R: r, G: g, B: bb, Hex: fmt.Sprintf("#%02X%02X%02X", r, g, bb), Family: ColorFamily(r, g, bb)}, nil
}

// ColorFamily maps RGB to a small, stable filter vocabulary.
func ColorFamily(r, g, b uint8) string {
	maxv, minv := r, r
	if g > maxv {
		maxv = g
	}
	if b > maxv {
		maxv = b
	}
	if g < minv {
		minv = g
	}
	if b < minv {
		minv = b
	}
	if int(maxv)-int(minv) < 18 {
		if maxv < 64 {
			return "black"
		}
		if minv > 220 {
			return "white"
		}
		return "gray"
	}
	h := rgbHue(r, g, b)
	// Keep bucket boundaries explicit so filtering is deterministic across
	// platforms.
	switch {
	case h < 0.06 || h >= 0.94:
		return "red"
	case h < 0.14:
		return "orange"
	case h < 0.20:
		return "yellow"
	case h < 0.43:
		return "green"
	case h < 0.56:
		return "cyan"
	case h < 0.72:
		return "blue"
	case h < 0.86:
		return "purple"
	default:
		return "pink"
	}
}

func rgbHue(r, g, b uint8) float64 {
	rf, gf, bf := float64(r)/255, float64(g)/255, float64(b)/255
	maxv, minv := rf, rf
	if gf > maxv {
		maxv = gf
	}
	if bf > maxv {
		maxv = bf
	}
	if gf < minv {
		minv = gf
	}
	if bf < minv {
		minv = bf
	}
	delta := maxv - minv
	if delta == 0 {
		return 0
	}
	var h float64
	switch maxv {
	case rf:
		h = (gf - bf) / delta
	case gf:
		h = 2 + (bf-rf)/delta
	default:
		h = 4 + (rf-gf)/delta
	}
	h /= 6
	if h < 0 {
		h += 1
	}
	return h
}

// MatchesColorFamily accepts a precomputed summary and a case-insensitive
// family name. Empty filters match every asset.
func MatchesColorFamily(summary DominantColor, family string) bool {
	family = strings.ToLower(strings.TrimSpace(family))
	return family == "" || strings.EqualFold(summary.Family, family)
}

// DominantColorHex formats a color without requiring callers to know the
// internal representation used by the histogram.
func DominantColorHex(c DominantColor) string {
	if strings.TrimSpace(c.Hex) != "" {
		return strings.ToUpper(strings.TrimSpace(c.Hex))
	}
	return fmt.Sprintf("#%02X%02X%02X", c.R, c.G, c.B)
}

// sortedColorTags keeps optional color metadata deterministic when it is
// stored alongside the asset's existing tags.
func sortedColorTags(tags []string) []string {
	seen := make(map[string]struct{}, len(tags))
	out := make([]string, 0, len(tags))
	for _, tag := range tags {
		tag = strings.TrimSpace(tag)
		if tag == "" {
			continue
		}
		if _, ok := seen[tag]; ok {
			continue
		}
		seen[tag] = struct{}{}
		out = append(out, tag)
	}
	sort.Strings(out)
	return out
}
