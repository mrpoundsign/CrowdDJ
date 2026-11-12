package ui

import (
	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/widget"
)

// ScrollLinkable is implemented by widgets that can forward mouse wheel scrolls to an enclosing VScroll.
type ScrollLinkable interface {
	SetParentScroll(s *container.Scroll)
}

// ScrollFriendlyEntry prevents unfocused entries from intercepting mouse wheel scroll events
// from the parent VScroll container. When unfocused, mouse wheel events are forwarded
// to the parent VScroll so scrolling never breaks when passing over input elements.
type ScrollFriendlyEntry struct {
	widget.Entry
	parentScroll *container.Scroll
	focused      bool
}

// NewScrollEntry returns a new ScrollFriendlyEntry.
func NewScrollEntry() *ScrollFriendlyEntry {
	e := &ScrollFriendlyEntry{}
	e.ExtendBaseWidget(e)
	e.Scroll = fyne.ScrollNone
	return e
}

func (e *ScrollFriendlyEntry) SetParentScroll(s *container.Scroll) {
	e.parentScroll = s
}

func (e *ScrollFriendlyEntry) Scrolled(ev *fyne.ScrollEvent) {
	if !e.focused && e.parentScroll != nil {
		e.parentScroll.Scrolled(ev)
		return
	}
}

func (e *ScrollFriendlyEntry) FocusGained() {
	e.focused = true
	e.Scroll = fyne.ScrollHorizontalOnly
	e.Entry.FocusGained()
	e.Refresh()
}

func (e *ScrollFriendlyEntry) FocusLost() {
	e.focused = false
	e.Scroll = fyne.ScrollNone
	e.Entry.FocusLost()
	e.Refresh()
}

// ScrollFriendlySelect forwards mouse wheel scroll events to parent VScroll so hovering
// over dropdowns while scrolling doesn't stop the scroll or accidentally change values.
type ScrollFriendlySelect struct {
	widget.Select
	parentScroll *container.Scroll
}

func NewScrollSelect(options []string, onChanged func(string)) *ScrollFriendlySelect {
	s := &ScrollFriendlySelect{}
	s.Options = options
	s.OnChanged = onChanged
	s.ExtendBaseWidget(s)
	return s
}

func (s *ScrollFriendlySelect) SetParentScroll(sc *container.Scroll) {
	s.parentScroll = sc
}

func (s *ScrollFriendlySelect) Scrolled(ev *fyne.ScrollEvent) {
	if s.parentScroll != nil {
		s.parentScroll.Scrolled(ev)
	}
}

// ScrollFriendlySlider forwards mouse wheel scroll events to parent VScroll.
type ScrollFriendlySlider struct {
	widget.Slider
	parentScroll *container.Scroll
}

func NewScrollSlider(min, max float64) *ScrollFriendlySlider {
	s := &ScrollFriendlySlider{}
	s.Min = min
	s.Max = max
	s.Step = 1
	s.ExtendBaseWidget(s)
	return s
}

func (s *ScrollFriendlySlider) SetParentScroll(sc *container.Scroll) {
	s.parentScroll = sc
}

func (s *ScrollFriendlySlider) Scrolled(ev *fyne.ScrollEvent) {
	if s.parentScroll != nil {
		s.parentScroll.Scrolled(ev)
	}
}

// AttachParentScroll recursively links all ScrollLinkable widgets in an object tree to sc.
func AttachParentScroll(obj fyne.CanvasObject, sc *container.Scroll) {
	if obj == nil || sc == nil {
		return
	}
	if sl, ok := obj.(ScrollLinkable); ok {
		sl.SetParentScroll(sc)
	}
	if c, ok := obj.(*fyne.Container); ok {
		for _, child := range c.Objects {
			AttachParentScroll(child, sc)
		}
	}
	if card, ok := obj.(*widget.Card); ok && card.Content != nil {
		AttachParentScroll(card.Content, sc)
	}
	if form, ok := obj.(*widget.Form); ok {
		for _, item := range form.Items {
			AttachParentScroll(item.Widget, sc)
		}
	}
}
