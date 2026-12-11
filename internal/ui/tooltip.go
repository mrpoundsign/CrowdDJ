package ui

import (
	"sync"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

const tooltipHoverDelay = 350 * time.Millisecond

var (
	tooltipLayersMu sync.RWMutex
	tooltipLayers   = make(map[fyne.Canvas]*fyne.Container)
)

// RegisterTooltipLayer creates and registers a non-blocking transparent layer
// (matching TownCrier's container.NewWithoutLayout pattern) to be stacked above main content.
func RegisterTooltipLayer(cnv fyne.Canvas) fyne.CanvasObject {
	layer := container.NewWithoutLayout()
	if cnv != nil {
		tooltipLayersMu.Lock()
		tooltipLayers[cnv] = layer
		tooltipLayersMu.Unlock()
	}
	return layer
}

// TooltipButton is a Fyne widget.Button that displays a non-blocking hover tooltip.
type TooltipButton struct {
	widget.Button

	mu      sync.Mutex
	tooltip string
	hovered bool
	timer   *time.Timer
	overlay fyne.CanvasObject
	layer   *fyne.Container
}

// NewTooltipIconButton creates an icon-only button with a hover tooltip.
func NewTooltipIconButton(icon fyne.Resource, tooltip string, tapped func()) *TooltipButton {
	b := &TooltipButton{
		tooltip: tooltip,
	}
	b.Icon = icon
	b.OnTapped = tapped
	b.ExtendBaseWidget(b)
	return b
}

// NewTooltipButtonWithIcon creates a labeled button with an icon and hover tooltip.
func NewTooltipButtonWithIcon(label string, icon fyne.Resource, tooltip string, tapped func()) *TooltipButton {
	b := &TooltipButton{
		tooltip: tooltip,
	}
	b.Text = label
	b.Icon = icon
	b.OnTapped = tapped
	b.ExtendBaseWidget(b)
	return b
}

// SetTooltip updates the button's tooltip text.
func (b *TooltipButton) SetTooltip(tooltip string) {
	b.mu.Lock()
	b.tooltip = tooltip
	b.mu.Unlock()
}

// MouseIn schedules the tooltip to appear after a short hover delay.
func (b *TooltipButton) MouseIn(e *desktop.MouseEvent) {
	b.Button.MouseIn(e)

	b.mu.Lock()
	b.hovered = true
	if b.timer != nil {
		b.timer.Stop()
	}
	tip := b.tooltip
	if tip == "" {
		b.mu.Unlock()
		return
	}
	b.timer = time.AfterFunc(tooltipHoverDelay, func() {
		fyne.Do(func() {
			b.showTooltip()
		})
	})
	b.mu.Unlock()
}

// MouseOut cancels any pending tooltip and hides the active tooltip.
func (b *TooltipButton) MouseOut() {
	b.mu.Lock()
	b.hovered = false
	if b.timer != nil {
		b.timer.Stop()
		b.timer = nil
	}
	b.mu.Unlock()

	b.hideTooltip()
	b.Button.MouseOut()
}

// Tapped hides any active tooltip before invoking the button tap handler.
func (b *TooltipButton) Tapped(e *fyne.PointEvent) {
	b.hideTooltip()
	b.Button.Tapped(e)
}

func (b *TooltipButton) showTooltip() {
	b.mu.Lock()
	if !b.hovered || b.tooltip == "" || b.overlay != nil {
		b.mu.Unlock()
		return
	}
	tip := b.tooltip
	b.mu.Unlock()

	app := fyne.CurrentApp()
	if app == nil || app.Driver() == nil {
		return
	}
	cnv := app.Driver().CanvasForObject(b)
	if cnv == nil {
		return
	}

	bgColor := theme.Color(theme.ColorNameOverlayBackground)
	bg := canvas.NewRectangle(bgColor)
	bg.CornerRadius = 4
	bg.StrokeColor = theme.Color(theme.ColorNameInputBorder)
	bg.StrokeWidth = 1

	lbl := canvas.NewText(tip, theme.Color(theme.ColorNameForeground))
	lbl.TextSize = theme.CaptionTextSize()

	box := container.NewStack(bg, container.New(layout.NewCustomPaddedLayout(4, 4, 8, 8), lbl))
	tipSize := box.MinSize()
	box.Resize(tipSize)

	btnPos := app.Driver().AbsolutePositionForObject(b)
	btnSize := b.Size()
	cnvSize := cnv.Size()

	x := btnPos.X + (btnSize.Width-tipSize.Width)/2
	if x+tipSize.Width > cnvSize.Width-4 {
		x = cnvSize.Width - tipSize.Width - 4
	}
	if x < 4 {
		x = 4
	}

	y := btnPos.Y + btnSize.Height + 4
	if y+tipSize.Height > cnvSize.Height-4 {
		y = btnPos.Y - tipSize.Height - 4
	}
	if y < 4 {
		y = 4
	}

	box.Move(fyne.NewPos(x, y))

	tooltipLayersMu.RLock()
	layer := tooltipLayers[cnv]
	tooltipLayersMu.RUnlock()

	if layer == nil {
		// Fallback for isolated widget tests without a registered root tooltip layer.
		layer = container.NewWithoutLayout()
		tooltipLayersMu.Lock()
		tooltipLayers[cnv] = layer
		tooltipLayersMu.Unlock()
	}

	b.mu.Lock()
	if !b.hovered {
		b.mu.Unlock()
		return
	}
	b.overlay = box
	b.layer = layer
	b.mu.Unlock()

	layer.Add(box)
	layer.Refresh()
}

func (b *TooltipButton) hideTooltip() {
	b.mu.Lock()
	ov := b.overlay
	layer := b.layer
	b.overlay = nil
	b.layer = nil
	b.mu.Unlock()

	if ov != nil && layer != nil {
		layer.Remove(ov)
		layer.Refresh()
	}
}
