package ws

// nowPlayingOverlayHTML is the OBS Browser Source page.
const nowPlayingOverlayHTML = `<!DOCTYPE html>
<html lang="en">
<head>
  <meta charset="UTF-8">
  <title>CrowdDJ Now Playing Overlay</title>
  <style>
    * {
      box-sizing: border-box;
      margin: 0;
      padding: 0;
    }
    :root {
      --accent-color: #6C5CE7;
      --accent-rgb: 108, 92, 231;
      --bg-opacity: 0.90;
      --overlay-scale: 1.0;
    }
    html, body {
      width: 100%;
      height: 100%;
      background: transparent !important;
      overflow: hidden;
      font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, Helvetica, Arial, sans-serif;
      -webkit-font-smoothing: antialiased;
    }

    /* Overlay position container */
    #overlay-root {
      position: absolute;
      transition: all 0.4s cubic-bezier(0.16, 1, 0.3, 1);
    }
    .pos-bottom-left { bottom: 28px; left: 28px; transform-origin: bottom left; }
    .pos-bottom-center { bottom: 28px; left: 50%; transform: translateX(-50%); transform-origin: bottom center; }
    .pos-bottom-right { bottom: 28px; right: 28px; transform-origin: bottom right; }
    .pos-top-left { top: 28px; left: 28px; transform-origin: top left; }
    .pos-top-center { top: 28px; left: 50%; transform: translateX(-50%); transform-origin: top center; }
    .pos-top-right { top: 28px; right: 28px; transform-origin: top right; }

    /* Glassmorphic card */
    .card {
      display: flex;
      align-items: center;
      gap: 16px;
      padding: 14px 18px;
      min-width: 360px;
      max-width: 480px;
      border-radius: 18px;
      background: rgba(18, 18, 24, var(--bg-opacity));
      backdrop-filter: blur(16px) saturate(180%);
      -webkit-backdrop-filter: blur(16px) saturate(180%);
      border: 1px solid rgba(255, 255, 255, 0.12);
      box-shadow: 0 16px 36px rgba(0, 0, 0, 0.45), 0 0 0 1px rgba(255, 255, 255, 0.05);
      opacity: 0;
      transform: translateY(24px) scale(calc(var(--overlay-scale) * 0.95));
      transition: opacity 0.5s cubic-bezier(0.16, 1, 0.3, 1), transform 0.5s cubic-bezier(0.16, 1, 0.3, 1);
      pointer-events: none;
    }
    .card.visible {
      opacity: 1;
      transform: translateY(0) scale(var(--overlay-scale));
      pointer-events: auto;
    }

    /* Thumbnail & Vinyl art */
    .thumb-wrap {
      position: relative;
      width: 66px;
      height: 66px;
      flex-shrink: 0;
      border-radius: 14px;
      overflow: hidden;
      background: #111;
      border: 1px solid rgba(255, 255, 255, 0.1);
      box-shadow: 0 4px 12px rgba(0, 0, 0, 0.35);
    }
    .thumb-img {
      width: 100%;
      height: 100%;
      object-fit: cover;
      display: block;
    }
    .thumb-fallback {
      width: 100%;
      height: 100%;
      display: flex;
      align-items: center;
      justify-content: center;
      background: radial-gradient(circle at center, #2d3436 0%, #111 80%);
    }
    .vinyl-icon {
      width: 42px;
      height: 42px;
      animation: vinylSpin 8s linear infinite;
      animation-play-state: paused;
    }
    .playing .vinyl-icon {
      animation-play-state: running;
    }
    @keyframes vinylSpin {
      100% { transform: rotate(360deg); }
    }

    /* Content block */
    .content {
      flex: 1;
      min-width: 0;
      display: flex;
      flex-direction: column;
      gap: 4px;
    }
    .badge-row {
      display: flex;
      align-items: center;
      justify-content: space-between;
      gap: 8px;
    }
    .status-badge {
      display: inline-flex;
      align-items: center;
      gap: 5px;
      font-size: 10px;
      font-weight: 700;
      letter-spacing: 0.8px;
      text-transform: uppercase;
      color: var(--accent-color);
    }
    .status-dot {
      width: 6px;
      height: 6px;
      border-radius: 50%;
      background: var(--accent-color);
      box-shadow: 0 0 8px var(--accent-color);
    }
    .playing .status-dot {
      animation: pulseDot 1.8s ease-in-out infinite;
    }
    @keyframes pulseDot {
      0%, 100% { opacity: 1; transform: scale(1); }
      50% { opacity: 0.4; transform: scale(0.8); }
    }

    /* Live Audio Spectrum (real-time FFT bands from audio engine) */
    .spectrum {
      display: inline-flex;
      align-items: flex-end;
      gap: 2px;
      height: 16px;
    }
    .spec-bar {
      width: 2.5px;
      height: 2px;
      background: var(--accent-color);
      border-radius: 1.5px;
      will-change: height;
      opacity: 0.9;
    }

    /* Titles */
    .title {
      font-size: 15px;
      font-weight: 700;
      color: #ffffff;
      line-height: 1.25;
      overflow: hidden;
      text-overflow: ellipsis;
      white-space: nowrap;
    }
    .artist {
      font-size: 12px;
      font-weight: 500;
      color: rgba(255, 255, 255, 0.72);
      overflow: hidden;
      text-overflow: ellipsis;
      white-space: nowrap;
    }

    /* Requester pill */
    .requester-pill {
      display: inline-flex;
      align-items: center;
      gap: 4px;
      align-self: flex-start;
      margin-top: 2px;
      font-size: 11px;
      font-weight: 600;
      padding: 2px 7px;
      border-radius: 6px;
      background: rgba(var(--accent-rgb), 0.16);
      color: var(--accent-color);
      border: 1px solid rgba(var(--accent-rgb), 0.3);
      max-width: 100%;
      overflow: hidden;
      text-overflow: ellipsis;
      white-space: nowrap;
    }

    /* Progress bar */
    .progress-section {
      margin-top: 6px;
      display: flex;
      flex-direction: column;
      gap: 3px;
    }
    .progress-track {
      width: 100%;
      height: 4px;
      background: rgba(255, 255, 255, 0.12);
      border-radius: 2px;
      overflow: hidden;
      position: relative;
    }
    .progress-fill {
      height: 100%;
      width: 0%;
      background: linear-gradient(90deg, var(--accent-color), #a29bfe);
      border-radius: 2px;
      transition: width 0.25s linear;
      box-shadow: 0 0 6px var(--accent-color);
    }
    .time-row {
      display: flex;
      justify-content: space-between;
      font-size: 10px;
      font-family: ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace;
      color: rgba(255, 255, 255, 0.5);
    }

    /* Utility classes for hiding toggled elements */
    .hidden { display: none !important; }
  </style>
  <style id="custom-css"></style>
</head>
<body>
  <div id="overlay-root" class="pos-bottom-left">
    <div id="card" class="card">
      <div id="thumb-container" class="thumb-wrap">
        <img id="thumb-img" class="thumb-img" src="" alt="" style="display:none;" />
        <div id="thumb-fallback" class="thumb-fallback">
          <svg class="vinyl-icon" viewBox="0 0 100 100" fill="none" xmlns="http://www.w3.org/2000/svg">
            <circle cx="50" cy="50" r="46" stroke="rgba(255,255,255,0.25)" stroke-width="4" fill="#1e272e"/>
            <circle cx="50" cy="50" r="34" stroke="rgba(255,255,255,0.12)" stroke-width="2"/>
            <circle cx="50" cy="50" r="22" stroke="rgba(255,255,255,0.12)" stroke-width="2"/>
            <circle cx="50" cy="50" r="14" fill="var(--accent-color)"/>
            <circle cx="50" cy="50" r="4" fill="#ffffff"/>
          </svg>
        </div>
      </div>

      <div class="content">
        <div class="badge-row">
          <div class="status-badge">
            <span class="status-dot"></span>
            <span id="status-text">Now Playing</span>
          </div>
          <div id="spectrum" class="spectrum" aria-hidden="true">
            <div class="spec-bar"></div>
            <div class="spec-bar"></div>
            <div class="spec-bar"></div>
            <div class="spec-bar"></div>
            <div class="spec-bar"></div>
            <div class="spec-bar"></div>
            <div class="spec-bar"></div>
            <div class="spec-bar"></div>
            <div class="spec-bar"></div>
            <div class="spec-bar"></div>
            <div class="spec-bar"></div>
            <div class="spec-bar"></div>
          </div>
        </div>

        <div id="track-title" class="title">Waiting for music...</div>
        <div id="track-artist" class="artist">CrowdDJ Media Player</div>

        <div id="requester-pill" class="requester-pill">
          <span id="requester-icon">🎧</span>
          <span id="requester-name">Requested by @Streamer</span>
        </div>

        <div id="progress-container" class="progress-section">
          <div class="progress-track">
            <div id="progress-fill" class="progress-fill"></div>
          </div>
          <div class="time-row">
            <span id="time-elapsed">0:00</span>
            <span id="time-duration">0:00</span>
          </div>
        </div>
      </div>
    </div>
  </div>

  <script>
    // URL query overrides
    const params = new URLSearchParams(window.location.search);
    const token = params.get('token') || params.get('auth_token') || '';
    const qPos = params.get('pos');
    const qScale = params.get('scale');
    const qMode = params.get('mode');
    const qAccent = params.get('accent');
    const qOpacity = params.get('opacity');

    // DOM Elements
    const root = document.getElementById('overlay-root');
    const card = document.getElementById('card');
    const thumbWrap = document.getElementById('thumb-container');
    const thumbImg = document.getElementById('thumb-img');
    const thumbFallback = document.getElementById('thumb-fallback');
    const statusText = document.getElementById('status-text');
    const titleEl = document.getElementById('track-title');
    const artistEl = document.getElementById('track-artist');
    const requesterPill = document.getElementById('requester-pill');
    const requesterIcon = document.getElementById('requester-icon');
    const requesterName = document.getElementById('requester-name');
    const specBars = Array.from(document.querySelectorAll('#spectrum .spec-bar'));
    const targetBands = new Array(specBars.length).fill(0);
    const displayBands = new Array(specBars.length).fill(0);
    const progressContainer = document.getElementById('progress-container');
    const progressFill = document.getElementById('progress-fill');
    const timeElapsed = document.getElementById('time-elapsed');
    const timeDuration = document.getElementById('time-duration');
    const customStyleEl = document.getElementById('custom-css');

    // State Variables
    let currentStyle = {
      overlay_position: 'Bottom-Left',
      overlay_scale: 100,
      overlay_display_mode: 'While Playing',
      overlay_accent_color: '#6C5CE7',
      overlay_bg_opacity: 90,
      overlay_show_thumbnail: true,
      overlay_show_requester: true,
      overlay_show_progress: true,
      overlay_custom_css: ''
    };

    let currentState = null;
    let currentElapsed = 0;
    let currentDuration = 0;
    let isPlaying = false;
    let lastTrackID = '';
    let trackChangeTimer = null;
    let testAlertTimer = null;

    function hexToRgb(hex) {
      hex = hex.replace('#', '');
      if (hex.length === 3) hex = hex.split('').map(c => c + c).join('');
      const num = parseInt(hex, 16);
      return [(num >> 16) & 255, (num >> 8) & 255, num & 255].join(', ');
    }

    function formatTime(seconds) {
      if (!seconds || seconds < 0) return '0:00';
      const s = Math.floor(seconds);
      const mins = Math.floor(s / 60);
      const secs = s % 60;
      return mins + ':' + (secs < 10 ? '0' : '') + secs;
    }

    function applyStyle(style) {
      currentStyle = Object.assign({}, currentStyle, style);

      // Overrides from URL query params
      if (qPos) currentStyle.overlay_position = qPos;
      if (qScale) currentStyle.overlay_scale = parseInt(qScale, 10);
      if (qMode) currentStyle.overlay_display_mode = qMode;
      if (qAccent) currentStyle.overlay_accent_color = qAccent;
      if (qOpacity) currentStyle.overlay_bg_opacity = parseInt(qOpacity, 10);

      // Position class
      const posMap = {
        'bottom-left': 'pos-bottom-left',
        'bottom-center': 'pos-bottom-center',
        'bottom-right': 'pos-bottom-right',
        'top-left': 'pos-top-left',
        'top-center': 'pos-top-center',
        'top-right': 'pos-top-right'
      };
      const pKey = (currentStyle.overlay_position || 'Bottom-Left').toLowerCase().replace(' ', '-');
      root.className = posMap[pKey] || 'pos-bottom-left';

      // CSS Variables
      const accent = currentStyle.overlay_accent_color || '#6C5CE7';
      document.documentElement.style.setProperty('--accent-color', accent);
      try {
        document.documentElement.style.setProperty('--accent-rgb', hexToRgb(accent));
      } catch (e) {}

      const opacity = (currentStyle.overlay_bg_opacity || 90) / 100;
      document.documentElement.style.setProperty('--bg-opacity', opacity);

      const scale = (currentStyle.overlay_scale || 100) / 100;
      document.documentElement.style.setProperty('--overlay-scale', scale);

      // Visibility toggles
      if (thumbWrap) {
        thumbWrap.classList.toggle('hidden', !currentStyle.overlay_show_thumbnail);
      }
      if (requesterPill) {
        requesterPill.classList.toggle('hidden', !currentStyle.overlay_show_requester);
      }
      if (progressContainer) {
        progressContainer.classList.toggle('hidden', !currentStyle.overlay_show_progress);
      }

      // Custom CSS
      if (customStyleEl) {
        customStyleEl.innerHTML = currentStyle.overlay_custom_css || '';
      }
    }

    function updateUI(state) {
      if (!state) return;
      currentState = state;
      isPlaying = state.playing && !state.paused;

      if (isPlaying) {
        card.classList.add('playing');
        statusText.textContent = 'Now Playing';
      } else if (state.paused) {
        card.classList.remove('playing');
        statusText.textContent = 'Paused';
      } else {
        card.classList.remove('playing');
        statusText.textContent = 'CrowdDJ';
      }

      const track = state.current_track;
      if (track) {
        titleEl.textContent = track.title || 'Untitled Track';
        artistEl.textContent = track.artist || 'Unknown Artist';

        if (track.is_backup) {
          if (track.discovered_by) {
            const discClean = track.discovered_by.startsWith('@') ? track.discovered_by : '@' + track.discovered_by;
            if (requesterIcon) requesterIcon.textContent = '✨';
            requesterName.textContent = 'Discovered by ' + discClean;
            requesterPill.style.display = currentStyle.overlay_show_requester ? 'inline-flex' : 'none';
          } else {
            if (requesterIcon) requesterIcon.textContent = '🎧';
            requesterName.textContent = 'Backup Playlist';
            requesterPill.style.display = currentStyle.overlay_show_requester ? 'inline-flex' : 'none';
          }
        } else if (track.requester) {
          const reqClean = track.requester.startsWith('@') ? track.requester : '@' + track.requester;
          if (requesterIcon) requesterIcon.textContent = '🎧';
          requesterName.textContent = 'Requested by ' + reqClean;
          requesterPill.style.display = currentStyle.overlay_show_requester ? 'inline-flex' : 'none';
        } else {
          requesterPill.style.display = 'none';
        }

        if (track.thumbnail_url && currentStyle.overlay_show_thumbnail) {
          thumbImg.onload = () => {
            thumbImg.style.display = 'block';
            thumbFallback.style.display = 'none';
          };
          thumbImg.onerror = () => {
            thumbImg.style.display = 'none';
            thumbFallback.style.display = 'flex';
          };
          thumbImg.src = track.thumbnail_url;
        } else {
          thumbImg.style.display = 'none';
          thumbFallback.style.display = 'flex';
        }

        currentElapsed = state.elapsed_sec || 0;
        currentDuration = state.duration_sec || 0;
        updateProgressUI();

        // Check track change for "On Track Change (10s)" mode
        if (track.id && track.id !== lastTrackID) {
          lastTrackID = track.id;
          handleTrackChange();
        }
      } else {
        titleEl.textContent = 'No track playing';
        artistEl.textContent = 'Waiting for requests...';
        requesterPill.style.display = 'none';
        thumbImg.style.display = 'none';
        thumbFallback.style.display = 'flex';
        currentElapsed = 0;
        currentDuration = 0;
        updateProgressUI();
      }

      if (!isPlaying) {
        clearSpectrum();
      }

      evaluateVisibility();
    }

    function updateSpectrum(bands) {
      if (!Array.isArray(bands) || specBars.length === 0) return;
      for (let i = 0; i < specBars.length; i++) {
        const raw = i < bands.length ? Number(bands[i]) : 0;
        targetBands[i] = Number.isFinite(raw) ? Math.max(0, Math.min(1, raw)) : 0;
      }
    }

    function clearSpectrum() {
      for (let i = 0; i < targetBands.length; i++) {
        targetBands[i] = 0;
      }
    }

    function renderSpectrumLoop() {
      const minH = 2;
      const maxH = 16;
      for (let i = 0; i < specBars.length; i++) {
        const target = isPlaying ? targetBands[i] : 0;
        const curr = displayBands[i];
        // Fast attack, smooth decay driven strictly by real FFT samples
        const next = target > curr ? curr + (target - curr) * 0.55 : curr + (target - curr) * 0.22;
        displayBands[i] = next < 0.005 ? 0 : next;
        const h = minH + displayBands[i] * (maxH - minH);
        specBars[i].style.height = h.toFixed(1) + 'px';
      }
      requestAnimationFrame(renderSpectrumLoop);
    }
    requestAnimationFrame(renderSpectrumLoop);

    function handleTrackChange() {
      const mode = (currentStyle.overlay_display_mode || '').toLowerCase();
      if (mode.includes('track change') || mode.includes('10s')) {
        card.classList.add('visible');
        if (trackChangeTimer) clearTimeout(trackChangeTimer);
        trackChangeTimer = setTimeout(() => {
          evaluateVisibility();
        }, 10000);
      }
    }

    function evaluateVisibility() {
      if (testAlertTimer) {
        card.classList.add('visible');
        return;
      }

      const mode = (currentStyle.overlay_display_mode || '').toLowerCase();
      if (mode.includes('always')) {
        card.classList.add('visible');
      } else if (mode.includes('track change') || mode.includes('10s')) {
        if (!trackChangeTimer) {
          card.classList.remove('visible');
        }
      } else if (mode.includes('paused') || mode.includes('stopped')) {
        if (currentState && currentState.current_track && (isPlaying || currentState.paused)) {
          card.classList.add('visible');
        } else {
          card.classList.remove('visible');
        }
      } else {
        // Default: "While Playing"
        if (isPlaying && currentState && currentState.current_track) {
          card.classList.add('visible');
        } else {
          card.classList.remove('visible');
        }
      }
    }

    function updateProgressUI() {
      if (currentDuration > 0) {
        const pct = Math.min(100, Math.max(0, (currentElapsed / currentDuration) * 100));
        progressFill.style.width = pct + '%';
        timeElapsed.textContent = formatTime(currentElapsed);
        timeDuration.textContent = formatTime(currentDuration);
      } else {
        progressFill.style.width = '0%';
        timeElapsed.textContent = '0:00';
        timeDuration.textContent = '0:00';
      }
    }

    // High frequency local progress interpolation
    setInterval(() => {
      if (isPlaying && currentDuration > 0 && currentElapsed < currentDuration) {
        currentElapsed += 0.25;
        updateProgressUI();
      }
    }, 250);

    function triggerTestAlert(testState, durationSeconds) {
      if (testAlertTimer) clearTimeout(testAlertTimer);
      statusText.textContent = 'Alert';
      updateUI(testState);
      card.classList.add('visible');

      testAlertTimer = setTimeout(() => {
        testAlertTimer = null;
        fetchState();
      }, (durationSeconds || 6) * 1000);
    }

    // Fetch initial style from server
    function fetchStyle() {
      const url = '/api/overlay/style' + (token ? '?token=' + encodeURIComponent(token) : '');
      fetch(url)
        .then(res => res.json())
        .then(style => applyStyle(style))
        .catch(err => console.error('fetchStyle error:', err));
    }

    // Fetch status fallback
    function fetchState() {
      const url = '/api/status' + (token ? '?token=' + encodeURIComponent(token) : '');
      fetch(url)
        .then(res => res.json())
        .then(state => updateUI(state))
        .catch(err => console.error('fetchState error:', err));
    }

    // WebSocket connection with auto-reconnect
    let ws = null;
    let reconnectDelay = 1000;

    function connectWS() {
      const proto = location.protocol === 'https:' ? 'wss:' : 'ws:';
      const wsUrl = proto + '//' + location.host + '/ws' + (token ? '?token=' + encodeURIComponent(token) : '');

      ws = new WebSocket(wsUrl);

      ws.onopen = () => {
        reconnectDelay = 1000;
      };

      ws.onmessage = (event) => {
        try {
          const msg = JSON.parse(event.data);
          if (msg.type === 'state') {
            updateUI(msg.state);
          } else if (msg.type === 'spectrum') {
            updateSpectrum(msg.bands);
          } else if (msg.type === 'test_alert') {
            triggerTestAlert(msg.state, msg.duration_s);
          } else if (msg.type === 'reload_style') {
            applyStyle(msg.style);
          }
        } catch (e) {
          console.error('WS parse error:', e);
        }
      };

      ws.onclose = () => {
        ws = null;
        clearSpectrum();
        setTimeout(connectWS, reconnectDelay);
        reconnectDelay = Math.min(reconnectDelay * 1.5, 10000);
      };

      ws.onerror = () => {
        if (ws) ws.close();
      };
    }

    // Polling fallback every 1.5s when WS is disconnected
    setInterval(() => {
      if (!ws || ws.readyState !== WebSocket.OPEN) {
        fetchState();
      }
    }, 1500);

    // Initial load
    fetchStyle();
    fetchState();
    connectWS();
  </script>
</body>
</html>`

// overlayDesignerHTML is the interactive visual style preview & customizer page.
const overlayDesignerHTML = `<!DOCTYPE html>
<html lang="en">
<head>
  <meta charset="UTF-8">
  <title>CrowdDJ — OBS Overlay Designer & Live Remote</title>
  <meta name="viewport" content="width=device-width, initial-scale=1.0">
  <style>
    * {
      box-sizing: border-box;
      margin: 0;
      padding: 0;
    }
    :root {
      --bg-color: #0e1117;
      --card-bg: #161b22;
      --border-color: #30363d;
      --accent-color: #6C5CE7;
      --accent-rgb: 108, 92, 231;
      --text-main: #f0f6fc;
      --text-muted: #8b949e;
      --preview-scale: 1.0;
    }
    body {
      background: var(--bg-color);
      color: var(--text-main);
      font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, Helvetica, Arial, sans-serif;
      height: 100vh;
      display: flex;
      flex-direction: column;
      overflow: hidden;
    }
    header {
      background: var(--card-bg);
      border-bottom: 1px solid var(--border-color);
      padding: 12px 24px;
      display: flex;
      align-items: center;
      justify-content: space-between;
      flex-shrink: 0;
    }
    .brand {
      display: flex;
      align-items: center;
      gap: 12px;
    }
    .logo-badge {
      width: 32px;
      height: 32px;
      border-radius: 8px;
      background: linear-gradient(135deg, #6C5CE7 0%, #00CEC9 100%);
      display: flex;
      align-items: center;
      justify-content: center;
      font-weight: 800;
      font-size: 16px;
      color: #fff;
    }
    .title-group h1 {
      font-size: 16px;
      font-weight: 700;
      color: #fff;
    }
    .title-group p {
      font-size: 12px;
      color: var(--text-muted);
    }
    .header-actions {
      display: flex;
      gap: 10px;
    }

    /* Main split container */
    .app-body {
      display: flex;
      flex: 1;
      overflow: hidden;
    }

    /* Sidebar controls */
    .sidebar {
      width: 440px;
      background: var(--card-bg);
      border-right: 1px solid var(--border-color);
      overflow-y: auto;
      padding: 20px;
      display: flex;
      flex-direction: column;
      gap: 20px;
      flex-shrink: 0;
    }
    .section-title {
      font-size: 12px;
      font-weight: 700;
      text-transform: uppercase;
      letter-spacing: 0.6px;
      color: var(--accent-color);
      margin-bottom: 8px;
    }
    .form-group {
      display: flex;
      flex-direction: column;
      gap: 6px;
      margin-bottom: 12px;
    }
    .form-group label {
      font-size: 13px;
      font-weight: 600;
      color: var(--text-main);
      display: flex;
      justify-content: space-between;
    }
    .val-badge {
      color: var(--accent-color);
      font-weight: 700;
    }
    select, input[type="text"], textarea {
      background: #0e1117;
      border: 1px solid var(--border-color);
      color: #fff;
      padding: 8px 12px;
      border-radius: 6px;
      font-size: 13px;
      outline: none;
      transition: border-color 0.2s;
    }
    select:focus, input[type="text"]:focus, textarea:focus {
      border-color: var(--accent-color);
    }
    input[type="range"] {
      accent-color: var(--accent-color);
      cursor: pointer;
    }
    .swatches {
      display: flex;
      gap: 8px;
      margin-top: 6px;
      flex-wrap: wrap;
    }
    .swatch {
      width: 26px;
      height: 26px;
      border-radius: 6px;
      cursor: pointer;
      border: 2px solid transparent;
      transition: transform 0.15s;
    }
    .swatch:hover {
      transform: scale(1.15);
    }
    .swatch.active {
      border-color: #ffffff;
    }
    .color-row {
      display: flex;
      align-items: center;
      gap: 10px;
    }
    .color-input {
      width: 36px;
      height: 36px;
      border: none;
      border-radius: 6px;
      cursor: pointer;
      background: transparent;
    }

    /* Switch toggle */
    .switch-row {
      display: flex;
      align-items: center;
      justify-content: space-between;
      padding: 6px 0;
    }
    .switch-label {
      font-size: 13px;
      color: var(--text-main);
    }
    .toggle-switch {
      position: relative;
      display: inline-block;
      width: 40px;
      height: 22px;
    }
    .toggle-switch input { opacity: 0; width: 0; height: 0; }
    .slider {
      position: absolute; cursor: pointer; top: 0; left: 0; right: 0; bottom: 0;
      background-color: #30363d; transition: .25s; border-radius: 22px;
    }
    .slider:before {
      position: absolute; content: ""; height: 16px; width: 16px; left: 3px; bottom: 3px;
      background-color: white; transition: .25s; border-radius: 50%;
    }
    input:checked + .slider { background-color: var(--accent-color); }
    input:checked + .slider:before { transform: translateX(18px); }

    /* Button styles */
    .btn {
      padding: 8px 16px;
      border-radius: 6px;
      font-size: 13px;
      font-weight: 600;
      cursor: pointer;
      border: none;
      transition: background 0.2s, transform 0.1s;
      display: inline-flex;
      align-items: center;
      justify-content: center;
      gap: 6px;
    }
    .btn:active { transform: scale(0.98); }
    .btn-primary {
      background: var(--accent-color);
      color: #fff;
    }
    .btn-primary:hover { opacity: 0.9; }
    .btn-secondary {
      background: #21262d;
      color: #c9d1d9;
      border: 1px solid var(--border-color);
    }
    .btn-secondary:hover { background: #30363d; color: #fff; }
    .btn-alert {
      background: #e17055;
      color: #fff;
    }

    /* Playback Remote Box */
    .remote-card {
      background: #0e1117;
      border: 1px solid var(--border-color);
      border-radius: 8px;
      padding: 14px;
      display: flex;
      flex-direction: column;
      gap: 12px;
    }
    .remote-buttons {
      display: flex;
      gap: 8px;
      justify-content: center;
    }

    /* Preview Canvas Area */
    .canvas-wrap {
      flex: 1;
      display: flex;
      flex-direction: column;
      background: #090c10;
      position: relative;
      overflow: hidden;
    }
    .canvas-bar {
      padding: 10px 20px;
      background: rgba(22, 27, 34, 0.7);
      border-bottom: 1px solid var(--border-color);
      display: flex;
      align-items: center;
      justify-content: space-between;
      font-size: 12px;
      color: var(--text-muted);
    }
    .canvas-container {
      flex: 1;
      display: flex;
      align-items: center;
      justify-content: center;
      padding: 40px;
      position: relative;
      overflow: hidden;
    }
    .obs-frame {
      width: 100%;
      height: 100%;
      max-width: 1100px;
      max-height: 620px;
      aspect-ratio: 16 / 9;
      border: 2px dashed rgba(255, 255, 255, 0.15);
      border-radius: 12px;
      position: relative;
      background: 
        linear-gradient(45deg, #12161f 25%, transparent 25%), 
        linear-gradient(-45deg, #12161f 25%, transparent 25%), 
        linear-gradient(45deg, transparent 75%, #12161f 75%), 
        linear-gradient(-45deg, transparent 75%, #12161f 75%);
      background-size: 32px 32px;
      background-position: 0 0, 0 16px, 16px -16px, -16px 0;
      box-shadow: 0 20px 50px rgba(0,0,0,0.6);
      overflow: hidden;
    }
    .canvas-watermark {
      position: absolute;
      top: 50%;
      left: 50%;
      transform: translate(-50%, -50%);
      font-size: 28px;
      font-weight: 800;
      color: rgba(255, 255, 255, 0.04);
      letter-spacing: 4px;
      pointer-events: none;
      text-transform: uppercase;
      user-select: none;
    }

    /* Live preview iframe inside simulated canvas */
    #preview-iframe {
      width: 100%;
      height: 100%;
      border: none;
      background: transparent;
      pointer-events: none;
    }

    /* Toast */
    #toast {
      position: fixed;
      bottom: 24px;
      right: 24px;
      background: #238636;
      color: #fff;
      padding: 10px 18px;
      border-radius: 6px;
      font-size: 13px;
      font-weight: 600;
      opacity: 0;
      transform: translateY(20px);
      transition: all 0.3s;
      box-shadow: 0 4px 12px rgba(0,0,0,0.4);
      pointer-events: none;
      z-index: 999;
    }
    #toast.show {
      opacity: 1;
      transform: translateY(0);
    }
  </style>
</head>
<body>
  <header>
    <div class="brand">
      <div class="logo-badge">♫</div>
      <div class="title-group">
        <h1>CrowdDJ OBS Overlay Designer</h1>
        <p>Interactive Style Customizer & Live Remote Controller</p>
      </div>
    </div>
    <div class="header-actions">
      <button class="btn btn-secondary" onclick="copyObsURL()">
        📋 Copy OBS URL
      </button>
      <button class="btn btn-alert" onclick="sendTestAlert()">
        ⚡ Test Alert
      </button>
      <button class="btn btn-primary" onclick="saveSettings()">
        💾 Save Settings
      </button>
    </div>
  </header>

  <div class="app-body">
    <!-- Left Sidebar: Style Settings -->
    <div class="sidebar">
      <div>
        <div class="section-title">Layout & Position</div>
        <div class="form-group">
          <label for="sel-position">Overlay Position</label>
          <select id="sel-position" onchange="previewStyle()">
            <option value="Bottom-Left">Bottom-Left (Recommended)</option>
            <option value="Bottom-Center">Bottom-Center</option>
            <option value="Bottom-Right">Bottom-Right</option>
            <option value="Top-Left">Top-Left</option>
            <option value="Top-Center">Top-Center</option>
            <option value="Top-Right">Top-Right</option>
          </select>
        </div>

        <div class="form-group">
          <label>Overlay Scale <span id="val-scale" class="val-badge">100%</span></label>
          <input type="range" id="range-scale" min="50" max="180" value="100" oninput="updateRange('scale', '%')" onchange="previewStyle()">
        </div>

        <div class="form-group">
          <label for="sel-mode">Display Mode</label>
          <select id="sel-mode" onchange="previewStyle()">
            <option value="While Playing">While Playing (Hides when paused/stopped)</option>
            <option value="While Playing or Paused">While Playing or Paused (Hides when stopped)</option>
            <option value="On Track Change (10s)">On Track Change (Slides in for 10s)</option>
            <option value="Always Visible">Always Visible</option>
          </select>
        </div>
      </div>

      <div>
        <div class="section-title">Colors & Appearance</div>
        <div class="form-group">
          <label>Accent Color</label>
          <div class="color-row">
            <input type="color" id="picker-color" class="color-input" value="#6C5CE7" onchange="syncColorInput(this.value)">
            <input type="text" id="text-color" value="#6C5CE7" style="width: 120px;" oninput="syncColorPicker(this.value)">
          </div>
          <div class="swatches">
            <div class="swatch" style="background: #6C5CE7" onclick="setAccent('#6C5CE7')"></div>
            <div class="swatch" style="background: #00CEC9" onclick="setAccent('#00CEC9')"></div>
            <div class="swatch" style="background: #FF7675" onclick="setAccent('#FF7675')"></div>
            <div class="swatch" style="background: #FD79A8" onclick="setAccent('#FD79A8')"></div>
            <div class="swatch" style="background: #00B894" onclick="setAccent('#00B894')"></div>
            <div class="swatch" style="background: #FDCB6E" onclick="setAccent('#FDCB6E')"></div>
            <div class="swatch" style="background: #0984E3" onclick="setAccent('#0984E3')"></div>
            <div class="swatch" style="background: #E17055" onclick="setAccent('#E17055')"></div>
          </div>
        </div>

        <div class="form-group">
          <label>Background Opacity <span id="val-opacity" class="val-badge">90%</span></label>
          <input type="range" id="range-opacity" min="20" max="100" value="90" oninput="updateRange('opacity', '%')" onchange="previewStyle()">
        </div>
      </div>

      <div>
        <div class="section-title">Elements & Badges</div>
        <div class="switch-row">
          <span class="switch-label">Show Album Thumbnail</span>
          <label class="toggle-switch">
            <input type="checkbox" id="chk-thumb" checked onchange="previewStyle()">
            <span class="slider"></span>
          </label>
        </div>
        <div class="switch-row">
          <span class="switch-label">Show Requester / Discovered By Badge</span>
          <label class="toggle-switch">
            <input type="checkbox" id="chk-requester" checked onchange="previewStyle()">
            <span class="slider"></span>
          </label>
        </div>
        <div class="switch-row">
          <span class="switch-label">Show Progress Bar & Timestamps</span>
          <label class="toggle-switch">
            <input type="checkbox" id="chk-progress" checked onchange="previewStyle()">
            <span class="slider"></span>
          </label>
        </div>
      </div>

      <div>
        <div class="section-title">Custom CSS Override</div>
        <div class="form-group">
          <textarea id="txt-css" rows="3" placeholder="/* .card { border-radius: 8px; } */" oninput="previewStyle()"></textarea>
        </div>
      </div>

      <div>
        <div class="section-title">CrowdDJ Remote Control</div>
        <div class="remote-card">
          <div class="remote-buttons">
            <button class="btn btn-secondary" onclick="control('toggle_play')">⏯ Play / Pause</button>
            <button class="btn btn-secondary" onclick="control('skip')">⏭ Skip</button>
            <button class="btn btn-secondary" onclick="control('stop')">⏹ Stop</button>
          </div>
          <div class="form-group" style="margin: 0;">
            <label>Master Volume <span id="val-volume" class="val-badge">80%</span></label>
            <input type="range" id="range-volume" min="0" max="100" value="80" oninput="onVolumeSlider(this.value)">
          </div>
          <div class="switch-row" style="padding-top: 4px;">
            <span class="switch-label">Accept Song Requests</span>
            <label class="toggle-switch">
              <input type="checkbox" id="chk-requests" checked onchange="toggleRequests(this.checked)">
              <span class="slider"></span>
            </label>
          </div>
        </div>
      </div>
    </div>

    <!-- Right Area: Simulated OBS Stream Stage -->
    <div class="canvas-wrap">
      <div class="canvas-bar">
        <span>OBS Studio Stream Stage (1920x1080 Simulated Canvas)</span>
        <span id="client-info">Clients Connected: 1</span>
      </div>
      <div class="canvas-container">
        <div class="obs-frame">
          <div class="canvas-watermark">CROWDDJ OVERLAY PREVIEW</div>
          <iframe id="preview-iframe" src="/overlay/nowplaying"></iframe>
        </div>
      </div>
    </div>
  </div>

  <div id="toast">Saved successfully!</div>

  <script>
    const params = new URLSearchParams(window.location.search);
    const token = params.get('token') || '';

    function showToast(msg) {
      const toast = document.getElementById('toast');
      toast.textContent = msg;
      toast.classList.add('show');
      setTimeout(() => toast.classList.remove('show'), 2500);
    }

    function updateRange(id, unit) {
      const val = document.getElementById('range-' + id).value;
      document.getElementById('val-' + id).textContent = val + unit;
    }

    function syncColorInput(val) {
      document.getElementById('text-color').value = val;
      previewStyle();
    }

    function syncColorPicker(val) {
      if (/^#[0-9A-F]{6}$/i.test(val)) {
        document.getElementById('picker-color').value = val;
        previewStyle();
      }
    }

    function setAccent(color) {
      document.getElementById('picker-color').value = color;
      document.getElementById('text-color').value = color;
      previewStyle();
    }

    function getFormStyle() {
      return {
        overlay_position: document.getElementById('sel-position').value,
        overlay_scale: parseInt(document.getElementById('range-scale').value, 10),
        overlay_display_mode: document.getElementById('sel-mode').value,
        overlay_accent_color: document.getElementById('text-color').value,
        overlay_bg_opacity: parseInt(document.getElementById('range-opacity').value, 10),
        overlay_show_thumbnail: document.getElementById('chk-thumb').checked,
        overlay_show_requester: document.getElementById('chk-requester').checked,
        overlay_show_progress: document.getElementById('chk-progress').checked,
        overlay_custom_css: document.getElementById('txt-css').value
      };
    }

    function previewStyle() {
      const style = getFormStyle();
      const iframe = document.getElementById('preview-iframe');
      if (iframe && iframe.contentWindow && typeof iframe.contentWindow.applyStyle === 'function') {
        iframe.contentWindow.applyStyle(style);
      }
    }

    function loadInitialStyle() {
      const url = '/api/overlay/style' + (token ? '?token=' + encodeURIComponent(token) : '');
      fetch(url)
        .then(r => r.json())
        .then(style => {
          if (style.overlay_position) document.getElementById('sel-position').value = style.overlay_position;
          if (style.overlay_scale) {
            document.getElementById('range-scale').value = style.overlay_scale;
            document.getElementById('val-scale').textContent = style.overlay_scale + '%';
          }
          if (style.overlay_display_mode) document.getElementById('sel-mode').value = style.overlay_display_mode;
          if (style.overlay_accent_color) {
            document.getElementById('picker-color').value = style.overlay_accent_color;
            document.getElementById('text-color').value = style.overlay_accent_color;
          }
          if (style.overlay_bg_opacity) {
            document.getElementById('range-opacity').value = style.overlay_bg_opacity;
            document.getElementById('val-opacity').textContent = style.overlay_bg_opacity + '%';
          }
          document.getElementById('chk-thumb').checked = !!style.overlay_show_thumbnail;
          document.getElementById('chk-requester').checked = !!style.overlay_show_requester;
          document.getElementById('chk-progress').checked = !!style.overlay_show_progress;
          document.getElementById('txt-css').value = style.overlay_custom_css || '';

          previewStyle();
        })
        .catch(err => console.error('Error loading style:', err));
    }

    function saveSettings() {
      const style = getFormStyle();
      const url = '/api/overlay/style' + (token ? '?token=' + encodeURIComponent(token) : '');
      fetch(url, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(style)
      })
      .then(r => r.json())
      .then(data => {
        showToast('Settings saved & broadcast to OBS!');
        previewStyle();
      })
      .catch(err => showToast('Failed to save settings: ' + err));
    }

    function sendTestAlert() {
      const url = '/api/overlay/test' + (token ? '?token=' + encodeURIComponent(token) : '');
      fetch(url, { method: 'POST' })
        .then(r => r.json())
        .then(() => showToast('⚡ Test Alert Broadcasted!'))
        .catch(err => showToast('Alert failed: ' + err));
    }

    function copyObsURL() {
      const obsURL = window.location.origin + '/overlay/nowplaying' + (token ? '?token=' + encodeURIComponent(token) : '');
      navigator.clipboard.writeText(obsURL)
        .then(() => showToast('Copied OBS Browser Source URL to clipboard!'))
        .catch(() => prompt('Copy OBS Browser Source URL:', obsURL));
    }

    function control(action, extra) {
      const payload = Object.assign({ action: action }, extra || {});
      const url = '/api/control' + (token ? '?token=' + encodeURIComponent(token) : '');
      fetch(url, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(payload)
      })
      .then(r => r.json())
      .then(state => updatePlayerStatus(state))
      .catch(err => console.error('Control error:', err));
    }

    function onVolumeSlider(val) {
      document.getElementById('val-volume').textContent = val + '%';
      const vol = parseFloat(val) / 100;
      control('volume', { volume: vol });
    }

    function toggleRequests(enabled) {
      control('toggle_requests', { enabled: enabled });
    }

    function updatePlayerStatus(state) {
      if (!state) return;
      if (typeof state.volume === 'number') {
        const vPct = Math.round(state.volume * 100);
        document.getElementById('range-volume').value = vPct;
        document.getElementById('val-volume').textContent = vPct + '%';
      }
      if (typeof state.accepting_requests === 'boolean') {
        document.getElementById('chk-requests').checked = state.accepting_requests;
      }
    }

    function fetchStatus() {
      const url = '/api/status' + (token ? '?token=' + encodeURIComponent(token) : '');
      fetch(url)
        .then(r => r.json())
        .then(state => updatePlayerStatus(state))
        .catch(() => {});
    }

    // Init
    loadInitialStyle();
    fetchStatus();

    // Re-apply preview when iframe finishes loading
    document.getElementById('preview-iframe').onload = () => {
      previewStyle();
    };
  </script>
</body>
</html>`
