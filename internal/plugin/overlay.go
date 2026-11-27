package plugin

import (
	"encoding/json"
	"strings"

	"github.com/mrpoundsign/CrowdDJ/internal/media"
)

// nowPlayingOverlayState is serialized into Host.OverlayBroadcast("now_playing", ...).
type nowPlayingOverlayState struct {
	Playing       bool    `json:"playing"`
	Paused        bool    `json:"paused"`
	Title         string  `json:"title"`
	Artist        string  `json:"artist"`
	Requester     string  `json:"requester"`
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
		st.Title = cur.Title
		st.Artist = cur.Artist
		st.Requester = formatTrackCredit(cur)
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
	if clean == "" || clean == "index.html" {
		return "text/html; charset=utf-8", []byte(crowdDJPluginOverlayHTML), true, nil
	}
	return "", nil, false, nil
}

const crowdDJPluginOverlayHTML = `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<title>CrowdDJ Now Playing (TownCrier Plugin)</title>
<style>
  * { box-sizing: border-box; margin: 0; padding: 0; }
  :root { --accent: #38BDF8; --bg: rgba(15, 23, 42, 0.92); }
  html, body {
    width: 100%; height: 100%;
    background: transparent; overflow: hidden;
    font-family: 'Segoe UI', Inter, system-ui, -apple-system, sans-serif;
    color: #F8FAFC;
  }
  .wrap {
    position: fixed; bottom: 24px; left: 24px;
    transition: opacity 300ms ease, transform 300ms ease;
    opacity: 0; transform: translateY(14px);
  }
  .wrap.visible { opacity: 1; transform: translateY(0); }
  .card {
    display: flex; align-items: center; gap: 14px;
    min-width: 340px; max-width: 480px;
    padding: 12px 16px; border-radius: 14px;
    background: var(--bg);
    border: 1.5px solid rgba(56, 189, 248, 0.45);
    box-shadow: 0 12px 30px rgba(0, 0, 0, 0.5);
  }
  .thumb {
    width: 58px; height: 58px; border-radius: 10px;
    object-fit: cover; background: #0B1120; flex-shrink: 0;
  }
  .meta { flex: 1; min-width: 0; }
  .badge { font-size: 10px; font-weight: 700; letter-spacing: 0.08em; color: var(--accent); text-transform: uppercase; }
  .title { font-size: 15px; font-weight: 700; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; margin-top: 2px; }
  .artist { font-size: 12px; color: #94A3B8; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
  .req { font-size: 11px; color: var(--accent); margin-top: 3px; }
  .bar { height: 4px; border-radius: 2px; background: rgba(255,255,255,0.14); margin-top: 7px; overflow: hidden; }
  .fill { height: 100%; width: 0%; background: var(--accent); transition: width 0.25s linear; }
</style>
</head>
<body>
  <div id="wrap" class="wrap">
    <div class="card">
      <img id="thumb" class="thumb" src="" alt="" style="display:none;" />
      <div class="meta">
        <div id="badge" class="badge">Now Playing</div>
        <div id="title" class="title">Waiting for track...</div>
        <div id="artist" class="artist"></div>
        <div id="req" class="req"></div>
        <div class="bar"><div id="fill" class="fill"></div></div>
      </div>
    </div>
  </div>
<script>
  const wrap = document.getElementById('wrap');
  const thumb = document.getElementById('thumb');
  const badge = document.getElementById('badge');
  const titleEl = document.getElementById('title');
  const artistEl = document.getElementById('artist');
  const reqEl = document.getElementById('req');
  const fillEl = document.getElementById('fill');

  function applyState(st) {
    if (!st) return;
    if (st.accent_color) document.documentElement.style.setProperty('--accent', st.accent_color);
    const hasTrack = !!st.title;
    if (!hasTrack && !st.playing) {
      wrap.classList.remove('visible');
      return;
    }
    wrap.classList.add('visible');
    badge.textContent = st.paused ? 'Paused' : (st.playing ? 'Now Playing' : 'Queued');
    titleEl.textContent = st.title || 'No track';
    artistEl.textContent = st.artist || '';
    reqEl.textContent = (st.show_requester !== false) ? (st.requester || '') : '';
    if (st.show_thumbnail !== false && st.thumbnail_url) {
      thumb.src = st.thumbnail_url;
      thumb.style.display = 'block';
    } else {
      thumb.style.display = 'none';
    }
    const pct = (st.duration_sec > 0 && st.show_progress !== false) ? Math.min(100, Math.max(0, (st.elapsed_sec / st.duration_sec) * 100)) : 0;
    fillEl.style.width = pct.toFixed(1) + '%';
  }

  const eventsUrl = window.location.pathname.replace(/\/overlay.*$/, '/events') + window.location.search;
  const es = new EventSource(eventsUrl);
  es.addEventListener('now_playing', (ev) => {
    try {
      const outer = JSON.parse(ev.data);
      applyState(outer.payload || outer);
    } catch (_) {}
  });
</script>
</body>
</html>`
