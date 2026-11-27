package plugin

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/mrpoundsign/CrowdDJ/internal/media"
	"github.com/mrpoundsign/TownCrier/pkg/pluginsdk"
	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
)

//go:embed overlays/now_playing.html
var nowPlayingOverlayHTML []byte

// nowPlayingOverlayState is serialized into Host.OverlayBroadcast("now_playing", ...).
type nowPlayingOverlayState struct {
	Playing       bool    `json:"playing"`
	Paused        bool    `json:"paused"`
	TrackID       string  `json:"track_id,omitempty"`
	Title         string  `json:"title"`
	Artist        string  `json:"artist"`
	Requester     string  `json:"requester"`
	IsBackup      bool    `json:"is_backup,omitempty"`
	DiscoveredBy  string  `json:"discovered_by,omitempty"`
	ThumbnailURL  string  `json:"thumbnail_url,omitempty"`
	ElapsedSec    float64 `json:"elapsed_sec"`
	DurationSec   float64 `json:"duration_sec"`
	QueueLength   int     `json:"queue_length"`
	AccentColor   string  `json:"accent_color,omitempty"`
	ShowThumbnail bool    `json:"show_thumbnail"`
	ShowRequester bool    `json:"show_requester"`
	ShowProgress  bool    `json:"show_progress"`
}

func formatTrackCredit(t *media.Track) string {
	if t == nil {
		return ""
	}
	if t.IsBackup {
		if d := strings.TrimPrefix(strings.TrimSpace(t.DiscoveredBy), "@"); d != "" {
			return "Discovered by @" + d
		}
		return "Backup Playlist"
	}
	req := strings.TrimPrefix(strings.TrimSpace(t.Requester), "@")
	credit := "Backup Playlist"
	if req != "" {
		credit = "Requested by @" + req
	}
	if d := strings.TrimPrefix(strings.TrimSpace(t.DiscoveredBy), "@"); d != "" {
		credit += " • Discovered by @" + d
	}
	return credit
}

func (p *CrowdDJPlugin) marshalOverlayState(playing, paused bool, cur *media.Track, elapsedSec float64, queueLen int) string {
	st := nowPlayingOverlayState{
		Playing:       playing,
		Paused:        paused,
		ElapsedSec:    elapsedSec,
		QueueLength:   queueLen,
		AccentColor:   p.cfg.WebServer.OverlayAccentColor,
		ShowThumbnail: p.cfg.WebServer.OverlayShowThumbnail,
		ShowRequester: p.cfg.WebServer.OverlayShowRequester,
		ShowProgress:  p.cfg.WebServer.OverlayShowProgress,
	}
	if cur != nil {
		st.TrackID = cur.ID
		st.Title = cur.Title
		st.Artist = cur.Artist
		st.Requester = formatTrackCredit(cur)
		st.IsBackup = cur.IsBackup
		st.DiscoveredBy = cur.DiscoveredBy
		st.ThumbnailURL = cur.ThumbnailURL
		st.DurationSec = cur.Duration.Seconds()
	}
	b, _ := json.Marshal(st)
	return string(b)
}

// GetOverlayAsset serves CrowdDJ's plugin-scoped OBS browser source overlay via TownCrier.
func (p *CrowdDJPlugin) GetOverlayAsset(assetPath string) (string, []byte, bool, error) {
	clean := strings.TrimSpace(strings.TrimPrefix(assetPath, "/"))
	if clean == "" || clean == "index.html" || clean == "now_playing.html" {
		return "text/html; charset=utf-8", nowPlayingOverlayHTML, true, nil
	}
	return "", nil, false, nil
}

// OnOverlayStyleChanged persists TownCrier Designer overlay style updates for CrowdDJ.
func (p *CrowdDJPlugin) OnOverlayStyleChanged(req *pluginv1.OnOverlayStyleChangedRequest) error {
	if req == nil || p.cfg == nil {
		return nil
	}
	vals := req.GetValues()

	p.mu.Lock()
	if v := strings.TrimSpace(pluginsdk.GetSettingString(vals, "accent_color", "")); v != "" {
		p.cfg.WebServer.OverlayAccentColor = v
	}
	if _, ok := vals.GetValues()["bg_opacity"]; ok {
		op := int(pluginsdk.GetSettingNumber(vals, "bg_opacity", float64(p.cfg.WebServer.OverlayBgOpacity)))
		p.cfg.WebServer.OverlayBgOpacity = max(0, min(100, op))
	}
	if _, ok := vals.GetValues()["scale"]; ok {
		sc := int(pluginsdk.GetSettingNumber(vals, "scale", float64(p.cfg.WebServer.OverlayScale)))
		p.cfg.WebServer.OverlayScale = max(50, min(200, sc))
	}
	if mode := strings.TrimSpace(pluginsdk.GetSettingString(vals, "display_mode", "")); mode != "" {
		p.cfg.WebServer.OverlayDisplayMode = mode
	}
	if pos := strings.TrimSpace(pluginsdk.GetSettingString(vals, "position", "")); pos != "" {
		p.cfg.WebServer.OverlayPosition = pos
	}
	if _, ok := vals.GetValues()["show_thumbnail"]; ok {
		p.cfg.WebServer.OverlayShowThumbnail = pluginsdk.GetSettingBool(vals, "show_thumbnail", p.cfg.WebServer.OverlayShowThumbnail)
	}
	if _, ok := vals.GetValues()["show_requester"]; ok {
		p.cfg.WebServer.OverlayShowRequester = pluginsdk.GetSettingBool(vals, "show_requester", p.cfg.WebServer.OverlayShowRequester)
	}
	if _, ok := vals.GetValues()["show_progress"]; ok {
		p.cfg.WebServer.OverlayShowProgress = pluginsdk.GetSettingBool(vals, "show_progress", p.cfg.WebServer.OverlayShowProgress)
	}
	p.cfg.WebServer.OverlayCustomCSS = req.GetCustomCss()
	err := p.cfg.Save()
	p.mu.Unlock()
	if err != nil {
		return fmt.Errorf("save overlay style config: %w", err)
	}
	return nil
}
