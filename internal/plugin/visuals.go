package plugin

import (
	"fmt"
	"html"
	"math"
	"net/url"
	"strings"

	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
)

func svgDataURI(svg string) string {
	encoded := url.PathEscape(strings.TrimSpace(svg))
	encoded = strings.ReplaceAll(encoded, "+", "%2B")
	return "data:image/svg+xml;utf8," + encoded
}

func defaultActionSVG(actionID string) string {
	switch actionID {
	case "play_pause":
		s, _, _, _, _ := buildPlayPauseSVG(false, false, "")
		return s
	case "skip":
		s, _, _, _ := buildSkipSVG(0, false)
		return s
	case "toggle_requests":
		s, _, _, _, _ := buildRequestsSVG(true, 0)
		return s
	case "volume":
		s, _, _, _, _ := buildVolumeSVG(80, false)
		return s
	case "mute_toggle":
		s, _, _, _, _ := buildVolumeSVG(80, true)
		return s
	case "volume_up":
		return buildVolumeStepSVG("+5%")
	case "volume_down":
		return buildVolumeStepSVG("-5%")
	case "stop":
		s, _, _, _ := buildStopSVG(false)
		return s
	case "stop_after_current":
		s, _, _, _, _ := buildStopAfterCurrentSVG(false)
		return s
	case "save_backup":
		s, _, _, _ := buildSaveBackupSVG(false, false)
		return s
	default:
		return ""
	}
}

func truncateTileLabel(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if maxRunes <= 0 || s == "" {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	if maxRunes <= 1 {
		return "…"
	}
	return string(runes[:maxRunes-1]) + "…"
}

func renderTileSVG(_, iconSVG, title, subtitle string) string {
	safeTitle := html.EscapeString(title)
	safeSub := html.EscapeString(subtitle)
	subElem := ""
	if safeSub != "" {
		subElem = fmt.Sprintf(`<text x="72" y="128" text-anchor="middle" font-family="Segoe UI,system-ui,sans-serif" font-size="13" font-weight="600" fill="#94A3B8">%s</text>`, safeSub)
	}
	svg := fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" width="144" height="144" viewBox="0 0 144 144">
  <rect width="144" height="144" rx="14" fill="#0F172A"/>
  %s
  <text x="72" y="108" text-anchor="middle" font-family="Segoe UI,system-ui,sans-serif" font-size="16" font-weight="700" fill="#F8FAFC">%s</text>
  %s
</svg>`, iconSVG, safeTitle, subElem)
	return svgDataURI(svg)
}

func buildPlayPauseSVG(playing, paused bool, trackTitle string) (svgURI, title, subtitle, color string, state int32) {
	switch {
	case playing:
		color = "#22C55E"
		title = "Playing"
		subtitle = truncateTileLabel(trackTitle, 16)
		if subtitle == "" {
			subtitle = "Tap to pause"
		}
		state = 1
		icon := `<rect x="50" y="28" width="14" height="44" rx="4" fill="#22C55E"/><rect x="80" y="28" width="14" height="44" rx="4" fill="#22C55E"/>`
		return renderTileSVG(color, icon, "PLAYING", subtitle), title, subtitle, color, state
	case paused:
		color = "#F59E0B"
		title = "Paused"
		subtitle = truncateTileLabel(trackTitle, 16)
		if subtitle == "" {
			subtitle = "Tap to resume"
		}
		state = 2
		icon := `<polygon points="54,26 100,50 54,74" fill="#F59E0B"/>`
		return renderTileSVG(color, icon, "PAUSED", subtitle), title, subtitle, color, state
	default:
		color = "#64748B"
		title = "Play"
		subtitle = "Idle"
		state = 0
		icon := `<polygon points="54,26 100,50 54,74" fill="#94A3B8"/>`
		return renderTileSVG(color, icon, "PLAY", "Queue idle"), title, subtitle, color, state
	}
}

func buildSkipSVG(queueCount int, hasCurrent bool) (svgURI, title, subtitle, color string) {
	color = "#06B6D4"
	title = "Skip"
	subtitle = fmt.Sprintf("Queue: %d", queueCount)
	fill := "#06B6D4"
	if !hasCurrent && queueCount == 0 {
		fill = "#64748B"
	}
	icon := fmt.Sprintf(`<polygon points="40,28 74,50 40,72" fill="%s"/><polygon points="72,28 106,50 72,72" fill="%s"/><rect x="104" y="28" width="6" height="44" rx="2" fill="%s"/>`, fill, fill, fill)
	return renderTileSVG(color, icon, "SKIP", subtitle), title, subtitle, color
}

func buildRequestsSVG(accepting bool, pendingCount int) (svgURI, title, subtitle, color string, state int32) {
	if accepting {
		color = "#10B981"
		title = "Req Open"
		subtitle = "OPEN"
		if pendingCount > 0 {
			subtitle = fmt.Sprintf("OPEN (%d)", pendingCount)
		}
		state = 1
		icon := `<circle cx="72" cy="50" r="24" fill="none" stroke="#10B981" stroke-width="5"/><polyline points="60,50 69,59 86,41" fill="none" stroke="#10B981" stroke-width="5" stroke-linecap="round" stroke-linejoin="round"/>`
		return renderTileSVG(color, icon, "REQUESTS", subtitle), title, subtitle, color, state
	}
	color = "#F43F5E"
	title = "Req Closed"
	subtitle = "CLOSED"
	state = 0
	icon := `<circle cx="72" cy="50" r="24" fill="none" stroke="#F43F5E" stroke-width="5"/><line x1="61" y1="39" x2="83" y2="61" stroke="#F43F5E" stroke-width="5" stroke-linecap="round"/><line x1="83" y1="39" x2="61" y2="61" stroke="#F43F5E" stroke-width="5" stroke-linecap="round"/>`
	return renderTileSVG(color, icon, "REQUESTS", subtitle), title, subtitle, color, state
}

func buildVolumeSVG(volPct int, muted bool) (svgURI, title, subtitle, color, feedback string) {
	if volPct < 0 {
		volPct = 0
	}
	if volPct > 100 {
		volPct = 100
	}
	if muted || volPct == 0 {
		color = "#F43F5E"
		title = "MUTED"
		subtitle = "Tap to unmute"
		feedback = "MUTED"
		icon := `<polygon points="36,42 52,42 68,26 68,74 52,58 36,58" fill="#F43F5E"/><line x1="82" y1="38" x2="104" y2="62" stroke="#F43F5E" stroke-width="5" stroke-linecap="round"/><line x1="104" y1="38" x2="82" y2="62" stroke="#F43F5E" stroke-width="5" stroke-linecap="round"/>`
		return renderTileSVG(color, icon, "MUTED", fmt.Sprintf("%d%%", volPct)), title, subtitle, color, feedback
	}
	color = "#06B6D4"
	title = fmt.Sprintf("%d%%", volPct)
	subtitle = "Volume"
	feedback = title
	barW := max(int(math.Round(float64(volPct)*0.96)), 4)
	icon := fmt.Sprintf(`<polygon points="38,38 50,38 64,24 64,66 50,52 38,52" fill="#06B6D4"/><path d="M74,35 Q84,45 74,55" fill="none" stroke="#06B6D4" stroke-width="4" stroke-linecap="round"/><path d="M84,27 Q98,45 84,63" fill="none" stroke="#06B6D4" stroke-width="4" stroke-linecap="round"/><rect x="24" y="76" width="96" height="8" rx="4" fill="#1E293B"/><rect x="24" y="76" width="%d" height="8" rx="4" fill="#06B6D4"/>`, barW)
	return renderTileSVG(color, icon, "VOLUME", title), title, subtitle, color, feedback
}

func buildVolumeStepSVG(deltaLabel string) string {
	icon := `<polygon points="44,38 56,38 70,24 70,66 56,52 44,52" fill="#06B6D4"/><path d="M80,34 Q90,45 80,56" fill="none" stroke="#06B6D4" stroke-width="4" stroke-linecap="round"/>`
	return renderTileSVG("#06B6D4", icon, "VOLUME", deltaLabel)
}

func buildStopSVG(active bool) (svgURI, title, subtitle, color string) {
	color = "#EF4444"
	title = "Stop"
	subtitle = "Idle"
	fill := "#64748B"
	if active {
		fill = "#EF4444"
		subtitle = "Clear track"
	}
	icon := fmt.Sprintf(`<rect x="50" y="28" width="44" height="44" rx="6" fill="%s"/>`, fill)
	return renderTileSVG(color, icon, "STOP", subtitle), title, subtitle, color
}

func buildStopAfterCurrentSVG(armed bool) (svgURI, title, subtitle, color string, state int32) {
	if armed {
		color = "#F59E0B"
		title = "Stop After"
		subtitle = "ARMED"
		state = 1
		icon := `<rect x="42" y="30" width="38" height="38" rx="6" fill="#F59E0B"/><rect x="90" y="28" width="8" height="42" rx="3" fill="#F59E0B"/>`
		return renderTileSVG(color, icon, "STOP AFTER", subtitle), title, subtitle, color, state
	}
	color = "#64748B"
	title = "Stop After"
	subtitle = "Off"
	state = 0
	icon := `<rect x="42" y="30" width="38" height="38" rx="6" fill="#64748B"/><rect x="90" y="28" width="8" height="42" rx="3" fill="#64748B"/>`
	return renderTileSVG(color, icon, "STOP AFTER", subtitle), title, subtitle, color, state
}

func buildSaveBackupSVG(hasCurr, alreadySaved bool) (svgURI, title, subtitle, color string) {
	color = "#F59E0B"
	title = "Save"
	subtitle = "No track"
	stroke := "#64748B"
	if hasCurr && alreadySaved {
		color = "#10B981"
		subtitle = "Saved"
		stroke = "#10B981"
	} else if hasCurr {
		subtitle = "Add backup"
		stroke = "#F59E0B"
	}
	icon := fmt.Sprintf(`<path d="M48,26 L88,26 L98,36 L98,74 L48,74 Z" fill="none" stroke="%s" stroke-width="4" stroke-linejoin="round"/><rect x="58" y="26" width="24" height="14" fill="none" stroke="%s" stroke-width="3"/><rect x="58" y="54" width="28" height="20" fill="none" stroke="%s" stroke-width="3"/>`, stroke, stroke, stroke)
	return renderTileSVG(color, icon, "BACKUP", subtitle), title, subtitle, color
}

func (p *CrowdDJPlugin) computeActionVisuals() []*pluginv1.ActionVisualState {
	p.mu.RLock()
	accepting := p.cfg.AcceptingRequests
	p.mu.RUnlock()

	p.ttsMu.Lock()
	volPct := int(math.Round(float64(p.userVolume * 100)))
	muted := p.muted || p.userVolume <= 0
	p.ttsMu.Unlock()

	paused := p.isPaused()
	snap := p.queueMgr.Snapshot()
	curr := snap.CurrentTrack
	playing := p.isPlaying() || (p.playMode.Load() && !paused && curr != nil)
	hasCurr := curr != nil
	currTitle := ""
	alreadySaved := false
	if curr != nil {
		currTitle = curr.Title
		alreadySaved = p.queueMgr.HasBackupTrack(curr.ID)
	}

	ppImg, ppTitle, ppSub, ppColor, ppState := buildPlayPauseSVG(playing, paused, currTitle)
	skipImg, skipTitle, skipSub, skipColor := buildSkipSVG(len(snap.RequestQueue), hasCurr)
	reqImg, reqTitle, reqSub, reqColor, reqState := buildRequestsSVG(accepting, len(snap.RequestQueue))
	volImg, volTitle, volSub, volColor, volFeedback := buildVolumeSVG(volPct, muted)
	stopImg, stopTitle, stopSub, stopColor := buildStopSVG(hasCurr || playing || paused)
	stopAfterImg, stopAfterTitle, stopAfterSub, stopAfterColor, stopAfterState := buildStopAfterCurrentSVG(p.stopAfterCurrent.Load())
	saveImg, saveTitle, saveSub, saveColor := buildSaveBackupSVG(hasCurr, alreadySaved)

	muteState := int32(0)
	if muted {
		muteState = 1
	}

	return []*pluginv1.ActionVisualState{
		{
			ActionId:        "play_pause",
			Title:           ppTitle,
			Subtitle:        ppSub,
			Color:           ppColor,
			BackgroundColor: "#0F172A",
			ImageDataUri:    ppImg,
			State:           ppState,
		},
		{
			ActionId:        "skip",
			Title:           skipTitle,
			Subtitle:        skipSub,
			Color:           skipColor,
			BackgroundColor: "#0F172A",
			ImageDataUri:    skipImg,
		},
		{
			ActionId:        "toggle_requests",
			Title:           reqTitle,
			Subtitle:        reqSub,
			Color:           reqColor,
			BackgroundColor: "#0F172A",
			ImageDataUri:    reqImg,
			State:           reqState,
		},
		{
			ActionId:        "volume",
			Title:           volTitle,
			Subtitle:        volSub,
			Color:           volColor,
			BackgroundColor: "#0F172A",
			ImageDataUri:    volImg,
			State:           muteState,
			HasProgress:     true,
			ProgressPercent: int32(volPct),
			FeedbackValue:   volFeedback,
		},
		{
			ActionId:        "mute_toggle",
			Title:           volTitle,
			Subtitle:        volSub,
			Color:           volColor,
			BackgroundColor: "#0F172A",
			ImageDataUri:    volImg,
			State:           muteState,
		},
		{
			ActionId:        "stop",
			Title:           stopTitle,
			Subtitle:        stopSub,
			Color:           stopColor,
			BackgroundColor: "#0F172A",
			ImageDataUri:    stopImg,
		},
		{
			ActionId:        "stop_after_current",
			Title:           stopAfterTitle,
			Subtitle:        stopAfterSub,
			Color:           stopAfterColor,
			BackgroundColor: "#0F172A",
			ImageDataUri:    stopAfterImg,
			State:           stopAfterState,
		},
		{
			ActionId:        "save_backup",
			Title:           saveTitle,
			Subtitle:        saveSub,
			Color:           saveColor,
			BackgroundColor: "#0F172A",
			ImageDataUri:    saveImg,
		},
	}
}

func (p *CrowdDJPlugin) pushActionVisuals() {
	p.mu.RLock()
	h := p.host
	p.mu.RUnlock()
	if h == nil {
		return
	}

	states := p.computeActionVisuals()

	p.visualMu.Lock()
	if p.lastVisualSig == nil {
		p.lastVisualSig = make(map[string]string, len(states))
	}
	var toSend []*pluginv1.ActionVisualState
	for _, st := range states {
		sig := fmt.Sprintf("%s|%s|%s|%s|%d|%v|%d|%s|%s",
			st.Title, st.Subtitle, st.Color, st.BackgroundColor,
			st.State, st.HasProgress, st.ProgressPercent, st.FeedbackValue, st.ImageDataUri)
		if p.lastVisualSig[st.ActionId] != sig {
			p.lastVisualSig[st.ActionId] = sig
			toSend = append(toSend, st)
		}
	}
	p.visualMu.Unlock()

	for _, st := range toSend {
		_ = h.UpdateActionVisual(st)
	}
}
