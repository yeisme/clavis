package engine

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// ColorInfo captures multi-space color representations and WCAG 2.1 contrast against white & black.
type ColorInfo struct {
	Hex           string  `json:"hex"`
	RGB           string  `json:"rgb"`
	HSL           string  `json:"hsl"`
	OKLCH         string  `json:"oklch"`
	ContrastWhite float64 `json:"contrastWhite"`
	ContrastBlack float64 `json:"contrastBlack"`
	GradeWhite    string  `json:"gradeWhite"`
	GradeBlack    string  `json:"gradeBlack"`
}

func linearizeChannel(u8 uint8) float64 {
	c := float64(u8) / 255.0
	if c <= 0.04045 {
		return c / 12.92
	}
	return math.Pow((c+0.055)/1.055, 2.4)
}

func relativeLuminance(r, g, b uint8) float64 {
	return 0.2126*linearizeChannel(r) + 0.7152*linearizeChannel(g) + 0.0722*linearizeChannel(b)
}

// ContrastRatio computes WCAG 2.1 contrast ratio (1..21) between two sRGB colors.
func ContrastRatio(r1, g1, b1, r2, g2, b2 uint8) float64 {
	l1 := relativeLuminance(r1, g1, b1)
	l2 := relativeLuminance(r2, g2, b2)
	if l1 < l2 {
		l1, l2 = l2, l1
	}
	return (l1 + 0.05) / (l2 + 0.05)
}

// WCAGGrade maps a WCAG 2.1 contrast ratio onto AAA / AA / AA Large / Fail.
func WCAGGrade(ratio float64) string {
	switch {
	case ratio >= 7.0:
		return "AAA"
	case ratio >= 4.5:
		return "AA"
	case ratio >= 3.0:
		return "AA Large"
	default:
		return "Fail"
	}
}

// AnalyzeColor formats sRGB (r,g,b) as HEX/RGB/HSL/OKLCH along with white/black WCAG contrast.
func AnalyzeColor(r, g, b uint8) ColorInfo {
	hexStr := fmt.Sprintf("#%02X%02X%02X", r, g, b)
	rgbStr := fmt.Sprintf("rgb(%d, %d, %d)", r, g, b)

	// HSL conversion.
	rf, gf, bf := float64(r)/255.0, float64(g)/255.0, float64(b)/255.0
	maxC := math.Max(rf, math.Max(gf, bf))
	minC := math.Min(rf, math.Min(gf, bf))
	l := (maxC + minC) / 2
	var h, s float64
	if d := maxC - minC; d > 0 {
		if l > 0.5 {
			s = d / (2.0 - maxC - minC)
		} else {
			s = d / (maxC + minC)
		}
		switch maxC {
		case rf:
			h = (gf - bf) / d
			if gf < bf {
				h += 6
			}
		case gf:
			h = (bf-rf)/d + 2
		case bf:
			h = (rf-gf)/d + 4
		}
		h *= 60
	}
	hslStr := fmt.Sprintf("hsl(%.0f, %.0f%%, %.0f%%)", math.Round(h), math.Round(s*100), math.Round(l*100))

	// OKLCH conversion via linear sRGB -> LMS -> OKLab.
	lr, lg, lb := linearizeChannel(r), linearizeChannel(g), linearizeChannel(b)
	lCone := math.Cbrt(0.4122214708*lr + 0.5363325363*lg + 0.0514459929*lb)
	mCone := math.Cbrt(0.2119034982*lr + 0.6806995451*lg + 0.1073969566*lb)
	sCone := math.Cbrt(0.0883024619*lr + 0.2817188376*lg + 0.6299787005*lb)
	okL := 0.2104542553*lCone + 0.7936177850*mCone - 0.0040720468*sCone
	okA := 1.9779984951*lCone - 2.4285922050*mCone + 0.4505937099*sCone
	okB := 0.0259040371*lCone + 0.7827717662*mCone - 0.8086757660*sCone
	okC := math.Hypot(okA, okB)
	okH := math.Atan2(okB, okA) * 180.0 / math.Pi
	if okH < 0 {
		okH += 360.0
	}
	oklchStr := fmt.Sprintf("oklch(%.2f %.3f %.0f)", okL, okC, okH)

	cw := ContrastRatio(r, g, b, 255, 255, 255)
	cb := ContrastRatio(r, g, b, 0, 0, 0)
	return ColorInfo{
		Hex:           hexStr,
		RGB:           rgbStr,
		HSL:           hslStr,
		OKLCH:         oklchStr,
		ContrastWhite: cw,
		ContrastBlack: cb,
		GradeWhite:    WCAGGrade(cw),
		GradeBlack:    WCAGGrade(cb),
	}
}

// ParseHexColor parses "#RGB", "RGB", "#RRGGBB", or "RRGGBB".
func ParseHexColor(s string) (r, g, b uint8, ok bool) {
	s = strings.TrimSpace(strings.TrimPrefix(s, "#"))
	if len(s) == 3 {
		v, err := strconv.ParseUint(s, 16, 16)
		if err != nil {
			return 0, 0, 0, false
		}
		r = uint8(((v >> 8) & 0xF) * 17)
		g = uint8(((v >> 4) & 0xF) * 17)
		b = uint8((v & 0xF) * 17)
		return r, g, b, true
	}
	if len(s) == 6 {
		v, err := strconv.ParseUint(s, 16, 32)
		if err != nil {
			return 0, 0, 0, false
		}
		return uint8((v >> 16) & 0xFF), uint8((v >> 8) & 0xFF), uint8(v & 0xFF), true
	}
	return 0, 0, 0, false
}
