package ui

import (
	"image/color"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/theme"
)

// CrowdDJTheme provides a sleek, modern dark theme for streamers.
type CrowdDJTheme struct{}

var _ fyne.Theme = (*CrowdDJTheme)(nil)

func (t *CrowdDJTheme) Color(name fyne.ThemeColorName, variant fyne.ThemeVariant) color.Color {
	switch name {
	case theme.ColorNameBackground:
		return color.NRGBA{R: 0x12, G: 0x14, B: 0x1a, A: 0xff} // Deep slate navy
	case theme.ColorNameButton:
		return color.NRGBA{R: 0x22, G: 0x26, B: 0x34, A: 0xff}
	case theme.ColorNameDisabledButton:
		return color.NRGBA{R: 0x18, G: 0x1a, B: 0x22, A: 0xff}
	case theme.ColorNamePrimary:
		return color.NRGBA{R: 0x64, G: 0x6c, B: 0xff, A: 0xff} // Vibrant purple/indigo
	case theme.ColorNameHover:
		return color.NRGBA{R: 0x2d, G: 0x33, B: 0x47, A: 0xff}
	case theme.ColorNameInputBackground:
		return color.NRGBA{R: 0x1a, G: 0x1d, B: 0x26, A: 0xff}
	case theme.ColorNameForeground:
		return color.NRGBA{R: 0xf0, G: 0xf2, B: 0xf5, A: 0xff}
	case theme.ColorNameDisabled:
		return color.NRGBA{R: 0x60, G: 0x66, B: 0x75, A: 0xff}
	case theme.ColorNamePlaceHolder:
		return color.NRGBA{R: 0x70, G: 0x78, B: 0x8c, A: 0xff}
	case theme.ColorNameScrollBar:
		return color.NRGBA{R: 0x3d, G: 0x44, B: 0x5a, A: 0x88}
	case theme.ColorNameShadow:
		return color.NRGBA{R: 0x00, G: 0x00, B: 0x00, A: 0x66}
	default:
		return theme.DefaultTheme().Color(name, theme.VariantDark)
	}
}

func (t *CrowdDJTheme) Font(style fyne.TextStyle) fyne.Resource {
	return theme.DefaultTheme().Font(style)
}

func (t *CrowdDJTheme) Icon(name fyne.ThemeIconName) fyne.Resource {
	return theme.DefaultTheme().Icon(name)
}

func (t *CrowdDJTheme) Size(name fyne.ThemeSizeName) float32 {
	switch name {
	case theme.SizeNamePadding:
		return 6
	case theme.SizeNameInlineIcon:
		return 20
	case theme.SizeNameScrollBar:
		return 12
	default:
		return theme.DefaultTheme().Size(name)
	}
}
