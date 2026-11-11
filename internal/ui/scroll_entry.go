package ui

import (
	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/widget"
)

// ScrollFriendlyEntry prevents un-focused entries from intercepting mouse wheel scroll events
// from the parent VScroll container. When unfocused, its internal scroll container is disabled (ScrollNone)
// so the outer page scrolls smoothly. Once clicked into (gained focus), scrolling becomes active.
type ScrollFriendlyEntry struct {
	widget.Entry
}

// NewScrollEntry returns a new ScrollFriendlyEntry.
func NewScrollEntry() *ScrollFriendlyEntry {
	e := &ScrollFriendlyEntry{}
	e.ExtendBaseWidget(e)
	e.Scroll = fyne.ScrollNone
	return e
}

func (e *ScrollFriendlyEntry) FocusGained() {
	e.Scroll = fyne.ScrollHorizontalOnly
	e.Entry.FocusGained()
	e.Refresh()
}

func (e *ScrollFriendlyEntry) FocusLost() {
	e.Scroll = fyne.ScrollNone
	e.Entry.FocusLost()
	e.Refresh()
}
