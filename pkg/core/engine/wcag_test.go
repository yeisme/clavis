package engine

import (
	"math"
	"strings"
	"testing"
)

func TestAnalyzeColorAndWCAGContrast(t *testing.T) {
	// Black vs white must equal 21:1 and AAA.
	bw := ContrastRatio(0, 0, 0, 255, 255, 255)
	if math.Abs(bw-21.0) > 0.01 || WCAGGrade(bw) != "AAA" {
		t.Fatalf("black/white ratio=%v grade=%s", bw, WCAGGrade(bw))
	}
	info := AnalyzeColor(10, 132, 255)
	if info.Hex != "#0A84FF" || !strings.HasPrefix(info.OKLCH, "oklch(") || !strings.HasPrefix(info.HSL, "hsl(") {
		t.Fatalf("unexpected ColorInfo: %+v", info)
	}
	r, g, b, ok := ParseHexColor("#f80")
	if !ok || r != 255 || g != 136 || b != 0 {
		t.Fatalf("ParseHexColor(#f80) = (%d,%d,%d,%v)", r, g, b, ok)
	}
}
