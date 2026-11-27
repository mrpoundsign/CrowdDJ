package ui

import (
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/theme"
)

func TestTooltipButtonLifecycle(t *testing.T) {
	app := test.NewApp()
	defer app.Quit()

	tapped := false
	btn := NewTooltipIconButton(theme.MediaPlayIcon(), "Play", func() {
		tapped = true
	})

	win := test.NewWindow(btn)
	defer win.Close()
	win.Resize(fyne.NewSize(300, 200))
	layer := RegisterTooltipLayer(win.Canvas()).(*fyne.Container)

	// Show tooltip while hovered.
	btn.mu.Lock()
	btn.hovered = true
	btn.mu.Unlock()
	btn.showTooltip()

	if len(layer.Objects) != 1 {
		t.Fatalf("expected 1 tooltip object in layer when shown, got %d", len(layer.Objects))
	}
	if len(win.Canvas().Overlays().List()) != 0 {
		t.Fatalf("expected 0 modal overlays (tooltip must not block clicks), got %d", len(win.Canvas().Overlays().List()))
	}

	// Tapping should dismiss tooltip and invoke OnTapped.
	btn.Tapped(&fyne.PointEvent{})
	if !tapped {
		t.Errorf("expected OnTapped to fire")
	}
	if len(layer.Objects) != 0 {
		t.Fatalf("expected 0 tooltip objects after Tapped, got %d", len(layer.Objects))
	}

	// MouseIn + MouseOut should leave no lingering tooltip.
	btn.SetTooltip("Pause")
	btn.MouseIn(&desktop.MouseEvent{})
	btn.MouseOut()
	if len(layer.Objects) != 0 {
		t.Fatalf("expected 0 tooltip objects after MouseOut, got %d", len(layer.Objects))
	}
}
