package uiapp

import (
	"testing"
)

func TestPinWindowManagerLimitsClampsAndGhostEscapeHatch(t *testing.T) {
	var opened, updated, closed []string
	ctrl, _ := newPhase3TestController(t, nil, func(o *Options) {
		o.OnOpenPinWindow = func(id string) { opened = append(opened, id) }
		o.OnUpdatePinWindow = func(st PinWindowState) { updated = append(updated, st.ID) }
		o.OnClosePinWindow = func(id string) { closed = append(closed, id) }
	})

	pngBytes := makeSolidPNG(120, 80)
	// Enforce max 8 active pins.
	var firstID string
	for i := 0; i < maxPinWindows; i++ {
		id, err := ctrl.PinImagePNG(pngBytes)
		if err != nil {
			t.Fatalf("pin %d failed: %v", i, err)
		}
		if i == 0 {
			firstID = id
		}
	}
	if _, err := ctrl.PinImagePNG(pngBytes); err == nil {
		t.Fatal("expected 9th pin to be rejected by maxPinWindows cap")
	}
	if len(opened) != maxPinWindows {
		t.Fatalf("opened=%d, want %d", len(opened), maxPinWindows)
	}

	// Zoom clamps [0.25 .. 4.00] and Opacity clamps [0.20 .. 1.00].
	st, ok := ctrl.AdjustPinZoom(firstID, 10.0)
	if !ok || st.Zoom != pinMaxZoom {
		t.Fatalf("zoom max clamp = %+v", st)
	}
	st, ok = ctrl.AdjustPinZoom(firstID, -10.0)
	if !ok || st.Zoom != pinMinZoom {
		t.Fatalf("zoom min clamp = %+v", st)
	}
	st, ok = ctrl.AdjustPinOpacity(firstID, -5.0)
	if !ok || st.Opacity != pinMinOpacity {
		t.Fatalf("opacity min clamp = %+v", st)
	}
	st, ok = ctrl.AdjustPinOpacity(firstID, 5.0)
	if !ok || st.Opacity != pinMaxOpacity {
		t.Fatalf("opacity max clamp = %+v", st)
	}

	// Ghost toggle + DisableAllPinGhost escape hatch.
	if !ctrl.TogglePinGhost(firstID) || !ctrl.HasGhostPins() {
		t.Fatal("expected first pin ghost mode enabled")
	}
	if n := ctrl.DisableAllPinGhost(); n != 1 || ctrl.HasGhostPins() {
		t.Fatalf("DisableAllPinGhost=%d HasGhostPins=%v, want 1/false", n, ctrl.HasGhostPins())
	}

	ctrl.ClosePin(firstID)
	if _, exists := ctrl.PinSnapshot(firstID); exists {
		t.Fatal("expected closed pin removed")
	}
	ctrl.CloseAllPins()
	if len(ctrl.ListPins()) != 0 || len(closed) != maxPinWindows {
		t.Fatalf("expected all pins closed cleanly, remaining=%d closed=%d", len(ctrl.ListPins()), len(closed))
	}
}
