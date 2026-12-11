package ui

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"github.com/mrpoundsign/CrowdDJ/internal/config"
	"github.com/mrpoundsign/CrowdDJ/internal/streamdeck"
	"github.com/mrpoundsign/CrowdDJ/internal/towncrierlink"
	"github.com/mrpoundsign/CrowdDJ/internal/ws"
)

// OverlaysTabView provides the settings and control interface for OBS overlays,
// the local WebSocket/HTTP control server, the Elgato Stream Deck plugin, and TownCrier integration.
type OverlaysTabView struct {
	window   fyne.Window
	cfg      *config.Config
	wsServer *ws.Server
	onChange func()

	sdPluginsDir string // custom plugins directory (empty defaults to %APPDATA%\Elgato\StreamDeck\Plugins)
	tcNativeDir  string // custom TownCrier plugins/native directory (empty defaults to %APPDATA%\com.github.mrpoundsign.towncrier\plugins\native)
	tcPluginDir  string // custom CrowdDJ directory containing CrowdDJ.exe + plugin.json

	// Card 1: Server & Stream Deck
	serverEnabledCheck *widget.Check
	serverStatusLbl    *widget.Label
	sdStatusLbl        *widget.Label
	sdInstallBtn       *widget.Button
	hostEntry          *ScrollFriendlyEntry
	portEntry          *ScrollFriendlyEntry
	tokenEntry         *ScrollFriendlyEntry
	applyNetBtn        *widget.Button

	// Card 2: TownCrier Integration
	tcStatusLbl  *widget.Label
	tcInstallBtn *widget.Button
	tcRemoveBtn  *widget.Button

	// Card 3: OBS Now Playing Overlay
	nowPlayingCheck   *widget.Check
	statusFeedbackLbl *widget.Label
	copyOverlayBtn    *widget.Button
	designerBtn       *widget.Button
	testAlertBtn      *widget.Button
	posSelect         *widget.Select
	displayModeSelect *widget.Select
	scaleEntry        *ScrollFriendlyEntry
	opacityEntry      *ScrollFriendlyEntry
	accentEntry       *ScrollFriendlyEntry
	thumbCheck        *widget.Check
	requesterCheck    *widget.Check
	progressCheck     *widget.Check
}

// NewOverlaysTabView initializes a new OverlaysTabView.
func NewOverlaysTabView(w fyne.Window, cfg *config.Config, wsServer *ws.Server, onChange func()) *OverlaysTabView {
	return &OverlaysTabView{
		window:   w,
		cfg:      cfg,
		wsServer: wsServer,
		onChange: onChange,
	}
}

// SetStreamDeckPluginsDir sets a custom target base directory for Stream Deck plugin installation (useful for testing).
func (v *OverlaysTabView) SetStreamDeckPluginsDir(dir string) {
	v.sdPluginsDir = dir
}

// SetTownCrierDirs overrides TownCrier's plugins/native directory and CrowdDJ's plugin directory (useful for testing).
func (v *OverlaysTabView) SetTownCrierDirs(nativeDir, pluginDir string) {
	v.tcNativeDir = nativeDir
	v.tcPluginDir = pluginDir
}

// Build creates the Fyne canvas object for the OBS Overlays and Stream Deck tab.
func (v *OverlaysTabView) Build() fyne.CanvasObject {
	v.statusFeedbackLbl = widget.NewLabelWithStyle("", fyne.TextAlignLeading, fyne.TextStyle{Italic: true})

	card1 := v.buildServerCard()
	tcCard := v.buildTownCrierCard()
	card2 := v.buildNowPlayingCard()

	v.Refresh()

	content := container.NewVBox(
		card1,
		tcCard,
		card2,
		v.statusFeedbackLbl,
	)

	return container.NewVScroll(container.NewPadded(content))
}

func (v *OverlaysTabView) buildTownCrierCard() *widget.Card {
	v.tcStatusLbl = widget.NewLabel("")
	v.tcStatusLbl.Wrapping = fyne.TextWrapWord

	v.tcInstallBtn = widget.NewButtonWithIcon("Register in TownCrier", theme.DownloadIcon(), func() {
		pluginDir, exeBase := v.resolveCrowdDJPluginDir()
		if err := towncrierlink.EnsurePluginManifest(pluginDir, exeBase); err != nil {
			errMsg := fmt.Sprintf("⚠️ Failed preparing CrowdDJ plugin manifest: %v", err)
			v.tcStatusLbl.SetText(errMsg)
			v.setFeedback(errMsg)
			return
		}
		if _, err := towncrierlink.InstallLink(pluginDir, v.tcNativeDir); err != nil {
			errMsg := fmt.Sprintf("⚠️ TownCrier registration failed: %v", err)
			v.tcStatusLbl.SetText(errMsg)
			v.setFeedback(errMsg)
			return
		}
		v.refreshTownCrierUI()
		v.setFeedback("✓ Registered CrowdDJ in TownCrier. Open TownCrier -> Settings -> Plugins to approve & enable.")
	})
	v.tcInstallBtn.Importance = widget.HighImportance

	v.tcRemoveBtn = widget.NewButtonWithIcon("Remove Link", theme.DeleteIcon(), func() {
		if err := towncrierlink.RemoveLink(v.tcNativeDir); err != nil {
			errMsg := fmt.Sprintf("⚠️ Failed removing TownCrier link: %v", err)
			v.tcStatusLbl.SetText(errMsg)
			v.setFeedback(errMsg)
			return
		}
		v.refreshTownCrierUI()
		v.setFeedback("Removed CrowdDJ plugin link from TownCrier.")
	})

	info := widget.NewLabelWithStyle(
		"Writes a .link.json drop-in pointing TownCrier to this CrowdDJ installation. TownCrier keeps SHA-256 trust approval in Settings -> Plugins.",
		fyne.TextAlignLeading,
		fyne.TextStyle{Italic: true},
	)
	info.Wrapping = fyne.TextWrapWord

	actions := container.NewHBox(v.tcInstallBtn, v.tcRemoveBtn)
	cardContent := container.NewVBox(
		v.tcStatusLbl,
		actions,
		info,
	)
	return widget.NewCard(
		"TownCrier Integration",
		"Run CrowdDJ inside TownCrier with native TTS audio ducking, unified chat/redemptions, and PoundControl/Stream Deck actions",
		cardContent,
	)
}

func (v *OverlaysTabView) resolveCrowdDJPluginDir() (pluginDir, exeBase string) {
	if strings.TrimSpace(v.tcPluginDir) != "" {
		return filepath.Clean(v.tcPluginDir), ""
	}
	exePath, err := os.Executable()
	if err == nil && exePath != "" {
		return filepath.Dir(exePath), filepath.Base(exePath)
	}
	return ".", ""
}

func (v *OverlaysTabView) buildServerCard() *widget.Card {
	// 1. Enable checkbox
	v.serverEnabledCheck = widget.NewCheck("Enable Local Control Server & Elgato Stream Deck (/ws, /api/*)", func(checked bool) {
		v.cfg.WebServer.Enabled = checked
		_ = v.cfg.Save()

		if v.wsServer != nil {
			shouldRun := v.cfg.WebServer.Enabled || v.cfg.WebServer.NowPlayingEnabled
			if shouldRun && !v.wsServer.IsRunning() {
				_ = v.wsServer.Start()
			} else if !shouldRun && v.wsServer.IsRunning() {
				_ = v.wsServer.Stop()
			}
		}

		v.Refresh()
		if v.onChange != nil {
			v.onChange()
		}
		if checked {
			v.setFeedback("✓ Local Control Server enabled.")
		} else {
			v.setFeedback("Local Control Server stopped.")
		}
	})
	v.serverEnabledCheck.SetChecked(v.cfg.WebServer.Enabled)

	// 2. Server Status Label
	v.serverStatusLbl = widget.NewLabelWithStyle("", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})

	// 3. Elgato Stream Deck Section
	v.sdStatusLbl = widget.NewLabel("")
	v.sdStatusLbl.Wrapping = fyne.TextWrapWord

	v.sdInstallBtn = widget.NewButtonWithIcon("Install Elgato Stream Deck Plugin", theme.DownloadIcon(), func() {
		installedPath, err := streamdeck.InstallPlugin(v.sdPluginsDir)
		if err != nil {
			errMsg := fmt.Sprintf("⚠️ Stream Deck plugin install failed: %v", err)
			v.sdStatusLbl.SetText(errMsg)
			v.setFeedback(errMsg)
			return
		}

		// Ensure server is enabled when installing plugin
		if !v.cfg.WebServer.Enabled {
			v.cfg.WebServer.Enabled = true
			_ = v.cfg.Save()
			if v.wsServer != nil && !v.wsServer.IsRunning() {
				_ = v.wsServer.Start()
			}
			if v.serverEnabledCheck != nil {
				v.serverEnabledCheck.SetChecked(true)
			}
		}

		v.refreshStreamDeckUI(installedPath)
		v.Refresh()
		if v.onChange != nil {
			v.onChange()
		}
		v.setFeedback("✓ Elgato Stream Deck plugin v" + streamdeck.BundledPluginVersion() + " installed & control server enabled.")
	})
	v.sdInstallBtn.Importance = widget.HighImportance

	sdRow := container.NewBorder(nil, nil, v.sdInstallBtn, nil, v.sdStatusLbl)

	sdInfo := widget.NewLabelWithStyle(
		"Control CrowdDJ directly from your Elgato Stream Deck keys with live track artwork, pause/resume, skip, volume dial, and request gating.",
		fyne.TextAlignLeading,
		fyne.TextStyle{Italic: true},
	)
	sdInfo.Wrapping = fyne.TextWrapWord

	sdSection := container.NewVBox(
		widget.NewLabelWithStyle("Elgato Stream Deck Integration:", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
		sdRow,
		sdInfo,
	)

	// 4. Network Configuration
	host := strings.TrimSpace(v.cfg.WebServer.Host)
	if host == "" {
		host = config.DefaultWebSocketHost
	}
	v.hostEntry = NewScrollEntry()
	v.hostEntry.SetPlaceHolder(config.DefaultWebSocketHost)
	v.hostEntry.SetText(host)

	port := v.cfg.WebServer.Port
	if port <= 0 || port > 65535 {
		port = config.DefaultWebSocketPort
	}
	v.portEntry = NewScrollEntry()
	v.portEntry.SetPlaceHolder(strconv.Itoa(config.DefaultWebSocketPort))
	v.portEntry.SetText(strconv.Itoa(port))

	v.tokenEntry = NewScrollEntry()
	v.tokenEntry.Password = true
	v.tokenEntry.SetPlaceHolder("Optional shared secret token (leave blank for no-auth)")
	v.tokenEntry.SetText(v.cfg.WebServer.AuthToken)

	v.applyNetBtn = widget.NewButtonWithIcon("Apply & Restart Server", theme.ConfirmIcon(), func() {
		newHost := strings.TrimSpace(v.hostEntry.Text)
		if newHost == "" {
			newHost = config.DefaultWebSocketHost
			v.hostEntry.SetText(newHost)
		}
		newPort, err := strconv.Atoi(strings.TrimSpace(v.portEntry.Text))
		if err != nil || newPort <= 0 || newPort > 65535 {
			v.setFeedback("⚠️ Invalid port number (must be 1..65535)")
			return
		}
		newToken := strings.TrimSpace(v.tokenEntry.Text)

		v.cfg.WebServer.Host = newHost
		v.cfg.WebServer.Port = newPort
		v.cfg.WebServer.AuthToken = newToken
		_ = v.cfg.Save()

		if v.wsServer != nil {
			if err := v.wsServer.Restart(newHost, newPort, newToken); err != nil {
				v.setFeedback("⚠️ Restart server failed: " + err.Error())
			} else {
				v.setFeedback(fmt.Sprintf("✓ Server restarted on %s:%d", newHost, newPort))
			}
		}

		v.Refresh()
		if v.onChange != nil {
			v.onChange()
		}
	})

	netRow := container.NewGridWithColumns(3,
		container.NewBorder(nil, nil, widget.NewLabel("Host:"), nil, v.hostEntry),
		container.NewBorder(nil, nil, widget.NewLabel("Port:"), nil, v.portEntry),
		v.applyNetBtn,
	)
	tokenRow := container.NewBorder(nil, nil, widget.NewLabel("Auth Token:"), nil, v.tokenEntry)

	netSection := container.NewVBox(
		widget.NewSeparator(),
		v.serverStatusLbl,
		netRow,
		tokenRow,
	)

	cardContent := container.NewVBox(
		v.serverEnabledCheck,
		sdSection,
		netSection,
	)

	return widget.NewCard("Local Control Server & Elgato Stream Deck", "WebSocket & HTTP API for external controllers, Elgato Stream Deck, and OBS overlays", cardContent)
}

func (v *OverlaysTabView) buildNowPlayingCard() *widget.Card {
	// 1. Enable Checkbox
	v.nowPlayingCheck = widget.NewCheck("Enable OBS 'Now Playing' Browser Overlay (/overlay/nowplaying)", func(checked bool) {
		v.cfg.WebServer.NowPlayingEnabled = checked
		_ = v.cfg.Save()
		if v.wsServer != nil {
			shouldRun := v.cfg.WebServer.Enabled || v.cfg.WebServer.NowPlayingEnabled
			if shouldRun && !v.wsServer.IsRunning() {
				_ = v.wsServer.Start()
			} else if !shouldRun && v.wsServer.IsRunning() {
				_ = v.wsServer.Stop()
			}
			v.wsServer.BroadcastStyleReload()
		}
		v.Refresh()
		if v.onChange != nil {
			v.onChange()
		}
		if checked {
			v.setFeedback("✓ OBS 'Now Playing' Browser Overlay enabled.")
		} else {
			v.setFeedback("OBS 'Now Playing' Browser Overlay disabled.")
		}
	})
	v.nowPlayingCheck.SetChecked(v.cfg.WebServer.NowPlayingEnabled)

	// 2. Quick Action Buttons Row
	v.copyOverlayBtn = widget.NewButtonWithIcon("📋 Copy OBS Overlay URL", theme.ContentCopyIcon(), func() {
		overlayURL := v.overlayURL("/overlay/nowplaying")
		if app := fyne.CurrentApp(); app != nil && app.Clipboard() != nil {
			app.Clipboard().SetContent(overlayURL)
		}
		v.setFeedback("✓ Copied OBS Overlay URL: " + overlayURL)
	})
	v.copyOverlayBtn.Importance = widget.HighImportance

	v.designerBtn = widget.NewButtonWithIcon("🎨 Open Live Style Designer", theme.ColorPaletteIcon(), func() {
		designerURL := v.overlayURL("/overlay/designer")
		if parsed, err := url.Parse(designerURL); err == nil && fyne.CurrentApp() != nil {
			_ = fyne.CurrentApp().OpenURL(parsed)
		}
		if app := fyne.CurrentApp(); app != nil && app.Clipboard() != nil {
			app.Clipboard().SetContent(designerURL)
		}
		v.setFeedback("🎨 Opened OBS Live Style Designer: " + designerURL)
	})

	v.testAlertBtn = widget.NewButtonWithIcon("▶ Test 'Now Playing' Alert", theme.MediaPlayIcon(), func() {
		if v.wsServer != nil {
			v.wsServer.BroadcastTestAlert()
			v.setFeedback("▶ Sent 6-second simulated 'Now Playing' alert to OBS overlay!")
		}
	})

	quickActionsRow := container.NewHBox(
		v.copyOverlayBtn,
		v.designerBtn,
		v.testAlertBtn,
	)

	overlayInfo := widget.NewLabelWithStyle(
		"Add a Browser Source in OBS (recommended: 800×240) and paste the overlay URL. Styling changes update live in OBS immediately.",
		fyne.TextAlignLeading,
		fyne.TextStyle{Italic: true},
	)
	overlayInfo.Wrapping = fyne.TextWrapWord

	// 3. Inline Style Controls
	positions := []string{"Bottom-Left", "Bottom-Center", "Bottom-Right", "Top-Left", "Top-Center", "Top-Right"}
	curPos := v.cfg.WebServer.OverlayPosition
	if curPos == "" {
		curPos = "Bottom-Left"
	}
	v.posSelect = widget.NewSelect(positions, func(s string) {
		v.cfg.WebServer.OverlayPosition = s
		_ = v.cfg.Save()
		if v.wsServer != nil {
			v.wsServer.BroadcastStyleReload()
		}
	})
	v.posSelect.SetSelected(curPos)

	displayModes := []string{"While Playing", "While Playing or Paused", "On Track Change (10s)", "Always Visible"}
	curMode := v.cfg.WebServer.OverlayDisplayMode
	if curMode == "" {
		curMode = "While Playing"
	}
	v.displayModeSelect = widget.NewSelect(displayModes, func(s string) {
		v.cfg.WebServer.OverlayDisplayMode = s
		_ = v.cfg.Save()
		if v.wsServer != nil {
			v.wsServer.BroadcastStyleReload()
		}
	})
	v.displayModeSelect.SetSelected(curMode)

	scale := v.cfg.WebServer.OverlayScale
	if scale <= 0 {
		scale = 100
	}
	v.scaleEntry = NewScrollEntry()
	v.scaleEntry.SetText(strconv.Itoa(scale))
	v.scaleEntry.OnChanged = func(s string) {
		val, err := strconv.Atoi(strings.TrimSpace(s))
		if err == nil && val >= 25 && val <= 300 {
			v.cfg.WebServer.OverlayScale = val
			_ = v.cfg.Save()
			if v.wsServer != nil {
				v.wsServer.BroadcastStyleReload()
			}
		}
	}

	opacity := v.cfg.WebServer.OverlayBgOpacity
	if opacity <= 0 {
		opacity = 90
	}
	v.opacityEntry = NewScrollEntry()
	v.opacityEntry.SetText(strconv.Itoa(opacity))
	v.opacityEntry.OnChanged = func(s string) {
		val, err := strconv.Atoi(strings.TrimSpace(s))
		if err == nil && val >= 0 && val <= 100 {
			v.cfg.WebServer.OverlayBgOpacity = val
			_ = v.cfg.Save()
			if v.wsServer != nil {
				v.wsServer.BroadcastStyleReload()
			}
		}
	}

	accent := v.cfg.WebServer.OverlayAccentColor
	if accent == "" {
		accent = "#6C5CE7"
	}
	v.accentEntry = NewScrollEntry()
	v.accentEntry.SetText(accent)
	v.accentEntry.OnChanged = func(s string) {
		s = strings.TrimSpace(s)
		if strings.HasPrefix(s, "#") && (len(s) == 4 || len(s) == 7) {
			v.cfg.WebServer.OverlayAccentColor = s
			_ = v.cfg.Save()
			if v.wsServer != nil {
				v.wsServer.BroadcastStyleReload()
			}
		}
	}

	v.thumbCheck = widget.NewCheck("Show Album / Video Thumbnail", func(checked bool) {
		v.cfg.WebServer.OverlayShowThumbnail = checked
		_ = v.cfg.Save()
		if v.wsServer != nil {
			v.wsServer.BroadcastStyleReload()
		}
	})
	v.thumbCheck.SetChecked(v.cfg.WebServer.OverlayShowThumbnail)

	v.requesterCheck = widget.NewCheck("Show Requester (@username)", func(checked bool) {
		v.cfg.WebServer.OverlayShowRequester = checked
		_ = v.cfg.Save()
		if v.wsServer != nil {
			v.wsServer.BroadcastStyleReload()
		}
	})
	v.requesterCheck.SetChecked(v.cfg.WebServer.OverlayShowRequester)

	v.progressCheck = widget.NewCheck("Show Progress Bar", func(checked bool) {
		v.cfg.WebServer.OverlayShowProgress = checked
		_ = v.cfg.Save()
		if v.wsServer != nil {
			v.wsServer.BroadcastStyleReload()
		}
	})
	v.progressCheck.SetChecked(v.cfg.WebServer.OverlayShowProgress)

	styleRow1 := container.NewGridWithColumns(2,
		container.NewBorder(nil, nil, widget.NewLabel("Position:"), nil, v.posSelect),
		container.NewBorder(nil, nil, widget.NewLabel("Display Mode:"), nil, v.displayModeSelect),
	)

	styleRow2 := container.NewGridWithColumns(3,
		container.NewBorder(nil, nil, widget.NewLabel("Scale (%):"), nil, v.scaleEntry),
		container.NewBorder(nil, nil, widget.NewLabel("Bg Opacity (%):"), nil, v.opacityEntry),
		container.NewBorder(nil, nil, widget.NewLabel("Accent Color:"), nil, v.accentEntry),
	)

	checksRow := container.NewHBox(
		v.thumbCheck,
		v.requesterCheck,
		v.progressCheck,
	)

	styleSection := container.NewVBox(
		widget.NewSeparator(),
		widget.NewLabelWithStyle("Inline Overlay Style Controls:", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
		styleRow1,
		styleRow2,
		checksRow,
	)

	cardContent := container.NewVBox(
		v.nowPlayingCheck,
		quickActionsRow,
		overlayInfo,
		styleSection,
	)

	return widget.NewCard("OBS 'Now Playing' Browser Overlay", "Customizable broadcast overlay for OBS Studio and Streamlabs Desktop", cardContent)
}

func (v *OverlaysTabView) overlayURL(path string) string {
	host := v.cfg.WebServer.Host
	if host == "" {
		host = config.DefaultWebSocketHost
	}
	port := v.cfg.WebServer.Port
	if port <= 0 {
		port = config.DefaultWebSocketPort
	}
	base := fmt.Sprintf("http://%s:%d%s", host, port, path)
	token := strings.TrimSpace(v.cfg.WebServer.AuthToken)
	if token != "" {
		base += "?token=" + url.QueryEscape(token)
	}
	return base
}

func (v *OverlaysTabView) setFeedback(msg string) {
	if v.statusFeedbackLbl != nil {
		v.statusFeedbackLbl.SetText(msg)
	}
}

// Refresh updates the server status, TownCrier link state, and Elgato Stream Deck installation status labels.
func (v *OverlaysTabView) Refresh() {
	// 1. Server status
	if v.serverStatusLbl != nil {
		if v.wsServer != nil && v.wsServer.IsRunning() {
			addr := v.wsServer.Addr()
			if addr == "" {
				addr = fmt.Sprintf("http://%s:%d", v.cfg.WebServer.Host, v.cfg.WebServer.Port)
			}
			v.serverStatusLbl.SetText(fmt.Sprintf("🟢 Listening on %s [Control API / Stream Deck / OBS] (%d connected clients)", addr, v.wsServer.ClientCount()))
		} else {
			v.serverStatusLbl.SetText("⚪ Local Web Server Stopped")
		}
	}

	// 2. TownCrier link status
	v.refreshTownCrierUI()

	// 3. Stream Deck plugin status
	v.refreshStreamDeckUI("")
}

func (v *OverlaysTabView) refreshTownCrierUI() {
	if v.tcStatusLbl == nil {
		return
	}
	st := towncrierlink.CheckStatus(v.tcNativeDir)
	switch {
	case st.Linked:
		v.tcStatusLbl.SetText(fmt.Sprintf("✓ Linked to TownCrier (%s) — approve once in TownCrier -> Settings -> Plugins if updated", st.PluginDir))
		if v.tcInstallBtn != nil {
			v.tcInstallBtn.SetText("Update TownCrier Link")
			v.tcInstallBtn.Importance = widget.MediumImportance
			v.tcInstallBtn.Refresh()
		}
		if v.tcRemoveBtn != nil {
			v.tcRemoveBtn.Enable()
		}
	case st.TownCrierDetected:
		v.tcStatusLbl.SetText("TownCrier detected on this system, but CrowdDJ is not linked yet.")
		if v.tcInstallBtn != nil {
			v.tcInstallBtn.SetText("Register in TownCrier")
			v.tcInstallBtn.Importance = widget.HighImportance
			v.tcInstallBtn.Refresh()
		}
		if v.tcRemoveBtn != nil {
			v.tcRemoveBtn.Disable()
		}
	default:
		v.tcStatusLbl.SetText("TownCrier not detected yet (click Register in TownCrier to pre-create the plugin link).")
		if v.tcInstallBtn != nil {
			v.tcInstallBtn.SetText("Register in TownCrier")
			v.tcInstallBtn.Importance = widget.MediumImportance
			v.tcInstallBtn.Refresh()
		}
		if v.tcRemoveBtn != nil {
			v.tcRemoveBtn.Disable()
		}
	}
}

func (v *OverlaysTabView) refreshStreamDeckUI(justInstalledPath string) {
	st := streamdeck.CheckPluginStatus(v.sdPluginsDir)
	if !st.Installed {
		if v.sdStatusLbl != nil {
			v.sdStatusLbl.SetText("Stream Deck Plugin: Not installed (Bundled: v" + st.BundledVersion + ")")
		}
		if v.sdInstallBtn != nil {
			v.sdInstallBtn.SetText("Install Elgato Stream Deck Plugin (v" + st.BundledVersion + ")")
			v.sdInstallBtn.Importance = widget.HighImportance
			v.sdInstallBtn.Refresh()
		}
		return
	}
	if st.NeedsUpdate {
		if v.sdStatusLbl != nil {
			v.sdStatusLbl.SetText(fmt.Sprintf("⬆ Stream Deck Plugin update available: v%s -> v%s", st.InstalledVersion, st.BundledVersion))
		}
		if v.sdInstallBtn != nil {
			v.sdInstallBtn.SetText("Update Elgato Stream Deck Plugin to v" + st.BundledVersion)
			v.sdInstallBtn.Importance = widget.HighImportance
			v.sdInstallBtn.Refresh()
		}
		return
	}
	if justInstalledPath != "" {
		if v.sdStatusLbl != nil {
			v.sdStatusLbl.SetText(fmt.Sprintf("✓ Installed Stream Deck plugin v%s to %s (restart Elgato Stream Deck app to load)", st.InstalledVersion, justInstalledPath))
		}
	} else {
		if v.sdStatusLbl != nil {
			v.sdStatusLbl.SetText("✓ Stream Deck Plugin v" + st.InstalledVersion + " installed (up to date)")
		}
	}
	if v.sdInstallBtn != nil {
		v.sdInstallBtn.SetText("Reinstall Elgato Stream Deck Plugin (v" + st.BundledVersion + ")")
		v.sdInstallBtn.Importance = widget.MediumImportance
		v.sdInstallBtn.Refresh()
	}
}
