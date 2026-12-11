package ws

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mrpoundsign/CrowdDJ/internal/config"
	"github.com/mrpoundsign/CrowdDJ/internal/media"
	"golang.org/x/net/websocket"
)

type mockController struct {
	mu                sync.Mutex
	playing           bool
	paused            bool
	stopAfterCurrent  bool
	volume            float32
	muted             bool
	acceptingRequests bool
	queueLength       int
	backupLength      int
	elapsed           float64
	duration          float64
	currentTrack      *media.Track

	lastAction string
}

func newMockController() *mockController {
	return &mockController{
		playing:           true,
		paused:            false,
		volume:            0.8,
		muted:             false,
		acceptingRequests: true,
		queueLength:       2,
		backupLength:      5,
		elapsed:           15.0,
		duration:          180.0,
		currentTrack: &media.Track{
			ID:           "track-1",
			Title:        "Synth Wave Dream",
			Artist:       "Neon Artist",
			Duration:     3 * time.Minute,
			ThumbnailURL: "https://example.com/thumb.jpg",
			Requester:    "@StreamViewer",
		},
	}
}

func (m *mockController) SnapshotState() StateSnapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	return StateSnapshot{
		Playing:           m.playing,
		Paused:            m.paused,
		StopAfterCurrent:  m.stopAfterCurrent,
		Volume:            m.volume,
		Muted:             m.muted,
		AcceptingRequests: m.acceptingRequests,
		QueueLength:       m.queueLength,
		BackupLength:      m.backupLength,
		ElapsedSec:        m.elapsed,
		DurationSec:       m.duration,
		CurrentTrack:      m.currentTrack,
	}
}

func (m *mockController) PlayPauseToggle() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastAction = "play_pause_toggle"
	if m.playing {
		m.paused = !m.paused
	} else {
		m.playing = true
		m.paused = false
	}
}

func (m *mockController) Play() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastAction = "play"
	m.playing = true
	m.paused = false
}

func (m *mockController) Pause() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastAction = "pause"
	m.paused = true
}

func (m *mockController) StopPlayback() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastAction = "stop"
	m.playing = false
	m.paused = false
	m.stopAfterCurrent = false
}

func (m *mockController) SetStopAfterCurrent(enabled *bool, toggle bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastAction = "set_stop_after_current"
	if toggle {
		m.stopAfterCurrent = !m.stopAfterCurrent
	} else if enabled != nil {
		m.stopAfterCurrent = *enabled
	}
}

func (m *mockController) Skip() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastAction = "skip"
	m.elapsed = 0
}

func (m *mockController) AdjustVolume(vol *float32, delta *float32, muteToggle bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastAction = "adjust_volume"
	if muteToggle {
		m.muted = !m.muted
	}
	if vol != nil {
		m.volume = *vol
	}
	if delta != nil {
		m.volume += *delta
		if m.volume < 0 {
			m.volume = 0
		}
		if m.volume > 1 {
			m.volume = 1
		}
	}
}

func (m *mockController) SetAcceptingRequests(enabled *bool, toggle bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastAction = "set_accepting_requests"
	if toggle {
		m.acceptingRequests = !m.acceptingRequests
	} else if enabled != nil {
		m.acceptingRequests = *enabled
	}
}

func (m *mockController) ClearQueue() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastAction = "clear_queue"
	m.queueLength = 0
}

func createTestServer(t *testing.T, port int, token string) (*Server, *mockController) {
	cfg := config.DefaultConfig()
	cfg.WebServer.Host = "127.0.0.1"
	if port == 0 {
		cfg.WebServer.Port = -1
	} else {
		cfg.WebServer.Port = port
	}
	cfg.WebServer.AuthToken = token

	ctrl := newMockController()
	srv := NewServer(cfg, ctrl)
	if err := srv.Start(); err != nil {
		t.Fatalf("failed to start server on port %d: %v", port, err)
	}
	return srv, ctrl
}

func TestServerLifecycle(t *testing.T) {
	srv, _ := createTestServer(t, 0, "")
	defer func() { _ = srv.Stop() }()

	if !srv.IsRunning() {
		t.Errorf("expected server to be running")
	}
	addr := srv.Addr()
	if !strings.HasPrefix(addr, "http://127.0.0.1:") {
		t.Errorf("expected addr starting with http://127.0.0.1:, got %s", addr)
	}

	// Double start should fail
	if err := srv.Start(); err == nil {
		t.Errorf("expected error on starting already running server")
	}

	// Restart
	if err := srv.Restart("127.0.0.1", 0, "secret-token"); err != nil {
		t.Fatalf("failed to restart: %v", err)
	}
	if !srv.IsRunning() {
		t.Errorf("expected server to be running after restart")
	}

	// Stop
	if err := srv.Stop(); err != nil {
		t.Fatalf("failed to stop: %v", err)
	}
	if srv.IsRunning() {
		t.Errorf("expected server to be stopped")
	}
}

func TestApiStatusAndControl(t *testing.T) {
	srv, ctrl := createTestServer(t, 0, "")
	defer func() { _ = srv.Stop() }()

	client := &http.Client{Timeout: 3 * time.Second}

	// GET /api/status
	resp, err := client.Get(srv.Addr() + "/api/status")
	if err != nil {
		t.Fatalf("GET /api/status failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		t.Errorf("expected 200 OK, got %d", resp.StatusCode)
	}

	var status StateSnapshot
	if err := json.NewDecoder(resp.Body).Decode(&status); err != nil {
		t.Fatalf("decode status failed: %v", err)
	}
	if !status.Playing || status.CurrentTrack == nil || status.CurrentTrack.Title != "Synth Wave Dream" {
		t.Errorf("unexpected status payload: %+v", status)
	}

	// POST /api/control actions
	boolPtr := func(b bool) *bool { return &b }
	actions := []struct {
		payload        string
		expectLast     string
		checkRequests  *bool
		checkStopAfter *bool
	}{
		{payload: `{"action": "toggle_play"}`, expectLast: "play_pause_toggle"},
		{payload: `{"action": "pause"}`, expectLast: "pause"},
		{payload: `{"action": "play"}`, expectLast: "play"},
		{payload: `{"action": "stop"}`, expectLast: "stop"},
		{payload: `{"action": "stop_after_current"}`, expectLast: "set_stop_after_current", checkStopAfter: boolPtr(true)},
		{payload: `{"action": "stop_after_current"}`, expectLast: "set_stop_after_current", checkStopAfter: boolPtr(false)},
		{payload: `{"action": "stop_after_current", "enabled": true}`, expectLast: "set_stop_after_current", checkStopAfter: boolPtr(true)},
		{payload: `{"action": "stop_after_current", "enabled": false}`, expectLast: "set_stop_after_current", checkStopAfter: boolPtr(false)},
		{payload: `{"action": "skip"}`, expectLast: "skip"},
		{payload: `{"action": "volume", "volume": 0.5}`, expectLast: "adjust_volume"},
		{payload: `{"action": "volume", "delta": 0.1, "mute_toggle": true}`, expectLast: "adjust_volume"},
		{payload: `{"action": "toggle_requests"}`, expectLast: "set_accepting_requests", checkRequests: boolPtr(false)},
		{payload: `{"action": "toggle_requests", "enabled": false}`, expectLast: "set_accepting_requests", checkRequests: boolPtr(false)},
		{payload: `{"action": "open_requests"}`, expectLast: "set_accepting_requests", checkRequests: boolPtr(true)},
		{payload: `{"action": "close_requests"}`, expectLast: "set_accepting_requests", checkRequests: boolPtr(false)},
		{payload: `{"action": "enable_requests"}`, expectLast: "set_accepting_requests", checkRequests: boolPtr(true)},
		{payload: `{"action": "disable_requests"}`, expectLast: "set_accepting_requests", checkRequests: boolPtr(false)},
		{payload: `{"action": "clear_queue"}`, expectLast: "clear_queue"},
	}

	for _, tc := range actions {
		postResp, err := client.Post(srv.Addr()+"/api/control", "application/json", strings.NewReader(tc.payload))
		if err != nil {
			t.Fatalf("POST /api/control failed for %s: %v", tc.payload, err)
		}
		if postResp.StatusCode != http.StatusOK {
			t.Errorf("expected 200 OK for %s, got %d", tc.payload, postResp.StatusCode)
		}
		var snap StateSnapshot
		if err := json.NewDecoder(postResp.Body).Decode(&snap); err != nil {
			t.Fatalf("decode control response for %s failed: %v", tc.payload, err)
		}
		_ = postResp.Body.Close()

		ctrl.mu.Lock()
		last := ctrl.lastAction
		acc := ctrl.acceptingRequests
		stopAfter := ctrl.stopAfterCurrent
		ctrl.mu.Unlock()
		if last != tc.expectLast {
			t.Errorf("for payload %s expected action %q, got %q", tc.payload, tc.expectLast, last)
		}
		if tc.checkRequests != nil {
			if acc != *tc.checkRequests {
				t.Errorf("for payload %s expected ctrl.acceptingRequests=%v, got %v", tc.payload, *tc.checkRequests, acc)
			}
			if snap.AcceptingRequests != *tc.checkRequests {
				t.Errorf("for payload %s expected snapshot accepting_requests=%v, got %v", tc.payload, *tc.checkRequests, snap.AcceptingRequests)
			}
		}
		if tc.checkStopAfter != nil {
			if stopAfter != *tc.checkStopAfter {
				t.Errorf("for payload %s expected ctrl.stopAfterCurrent=%v, got %v", tc.payload, *tc.checkStopAfter, stopAfter)
			}
			if snap.StopAfterCurrent != *tc.checkStopAfter {
				t.Errorf("for payload %s expected snapshot stop_after_current=%v, got %v", tc.payload, *tc.checkStopAfter, snap.StopAfterCurrent)
			}
		}
	}
}

func TestOverlayPages(t *testing.T) {
	srv, _ := createTestServer(t, 0, "")
	defer func() { _ = srv.Stop() }()

	client := &http.Client{Timeout: 3 * time.Second}

	// GET /overlay/nowplaying
	resp, err := client.Get(srv.Addr() + "/overlay/nowplaying")
	if err != nil {
		t.Fatalf("GET /overlay/nowplaying failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		t.Errorf("expected 200 OK, got %d", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	bodyStr := string(body)
	if !strings.Contains(bodyStr, "CrowdDJ Now Playing Overlay") || !strings.Contains(bodyStr, "overlay-root") {
		t.Errorf("nowplaying overlay HTML missing expected markers")
	}
	if strings.Contains(bodyStr, "eqBounce") {
		t.Errorf("nowplaying overlay HTML must not contain fake CSS eqBounce animation")
	}
	if !strings.Contains(bodyStr, "Discovered by ") || !strings.Contains(bodyStr, `id="spectrum"`) {
		t.Errorf("nowplaying overlay HTML missing Discovered by or real spectrum markers")
	}

	// GET /overlay/designer
	dResp, err := client.Get(srv.Addr() + "/overlay/designer")
	if err != nil {
		t.Fatalf("GET /overlay/designer failed: %v", err)
	}
	defer func() { _ = dResp.Body.Close() }()

	if dResp.StatusCode != http.StatusOK {
		t.Errorf("expected 200 OK for designer, got %d", dResp.StatusCode)
	}
	dBody, _ := io.ReadAll(dResp.Body)
	dBodyStr := string(dBody)
	if !strings.Contains(dBodyStr, "CrowdDJ OBS Overlay Designer") || !strings.Contains(dBodyStr, "preview-iframe") {
		t.Errorf("designer HTML missing expected markers")
	}
}

func TestOverlayStyleGetAndPost(t *testing.T) {
	srv, _ := createTestServer(t, 0, "")
	defer func() { _ = srv.Stop() }()

	client := &http.Client{Timeout: 3 * time.Second}

	// GET /api/overlay/style
	resp, err := client.Get(srv.Addr() + "/api/overlay/style")
	if err != nil {
		t.Fatalf("GET /api/overlay/style failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		t.Errorf("expected 200 OK, got %d", resp.StatusCode)
	}

	var style OverlayStyle
	if err := json.NewDecoder(resp.Body).Decode(&style); err != nil {
		t.Fatalf("decode style failed: %v", err)
	}
	if style.OverlayPosition != "Bottom-Left" || style.OverlayScale != 100 {
		t.Errorf("unexpected default style: %+v", style)
	}

	// POST /api/overlay/style
	update := OverlayStyle{
		OverlayPosition:      "Top-Right",
		OverlayScale:         120,
		OverlayDisplayMode:   "Always Visible",
		OverlayAccentColor:   "#00CEC9",
		OverlayBgOpacity:     85,
		OverlayShowThumbnail: true,
		OverlayShowRequester: true,
		OverlayShowProgress:  false,
		OverlayCustomCSS:     ".card { border: 2px solid red; }",
	}
	buf, _ := json.Marshal(update)
	postResp, err := client.Post(srv.Addr()+"/api/overlay/style", "application/json", bytes.NewReader(buf))
	if err != nil {
		t.Fatalf("POST /api/overlay/style failed: %v", err)
	}
	defer func() { _ = postResp.Body.Close() }()

	if postResp.StatusCode != http.StatusOK {
		t.Errorf("expected 200 OK, got %d", postResp.StatusCode)
	}

	var returnedStyle OverlayStyle
	_ = json.NewDecoder(postResp.Body).Decode(&returnedStyle)
	if returnedStyle.OverlayPosition != "Top-Right" || returnedStyle.OverlayScale != 120 || returnedStyle.OverlayAccentColor != "#00CEC9" {
		t.Errorf("unexpected updated style returned: %+v", returnedStyle)
	}

	// Verify persistence in config
	srv.mu.RLock()
	pos := srv.cfg.WebServer.OverlayPosition
	scale := srv.cfg.WebServer.OverlayScale
	color := srv.cfg.WebServer.OverlayAccentColor
	srv.mu.RUnlock()
	if pos != "Top-Right" || scale != 120 || color != "#00CEC9" {
		t.Errorf("config not updated: pos=%s scale=%d color=%s", pos, scale, color)
	}
}

func TestAuthTokenProtection(t *testing.T) {
	srv, _ := createTestServer(t, 0, "secret-token-123")
	defer func() { _ = srv.Stop() }()

	client := &http.Client{Timeout: 3 * time.Second}

	// Request without token should be 401
	resp, err := client.Get(srv.Addr() + "/api/status")
	if err != nil {
		t.Fatalf("GET /api/status failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("expected 401 Unauthorized, got %d", resp.StatusCode)
	}

	// Request with query param ?token=
	respWithQuery, err := client.Get(srv.Addr() + "/api/status?token=secret-token-123")
	if err != nil {
		t.Fatalf("GET /api/status with token query failed: %v", err)
	}
	_ = respWithQuery.Body.Close()
	if respWithQuery.StatusCode != http.StatusOK {
		t.Errorf("expected 200 OK with query token, got %d", respWithQuery.StatusCode)
	}

	// Request with Authorization header
	req, _ := http.NewRequest("GET", srv.Addr()+"/api/status", nil)
	req.Header.Set("Authorization", "Bearer secret-token-123")
	respWithAuth, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET /api/status with Bearer auth failed: %v", err)
	}
	_ = respWithAuth.Body.Close()
	if respWithAuth.StatusCode != http.StatusOK {
		t.Errorf("expected 200 OK with Bearer auth, got %d", respWithAuth.StatusCode)
	}
}

func TestBroadcastTestAlert(t *testing.T) {
	srv, _ := createTestServer(t, 0, "")
	defer func() { _ = srv.Stop() }()

	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Post(srv.Addr()+"/api/overlay/test", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatalf("POST /api/overlay/test failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		t.Errorf("expected 200 OK, got %d", resp.StatusCode)
	}
	var res map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&res)
	if res["success"] != true {
		t.Errorf("expected success true, got %v", res)
	}
}

func TestWebSocketCommunication(t *testing.T) {
	srv, ctrl := createTestServer(t, 0, "")
	defer func() { _ = srv.Stop() }()

	u, err := url.Parse(srv.Addr())
	if err != nil {
		t.Fatalf("parse addr: %v", err)
	}
	wsURL := fmt.Sprintf("ws://%s/ws", u.Host)

	ws, err := websocket.Dial(wsURL, "", srv.Addr())
	if err != nil {
		t.Fatalf("websocket.Dial failed: %v", err)
	}
	defer func() { _ = ws.Close() }()

	// Wait for client registry update
	time.Sleep(50 * time.Millisecond)
	if count := srv.ClientCount(); count < 1 {
		t.Errorf("expected ClientCount >= 1, got %d", count)
	}

	// Read initial message
	var initMsg map[string]any
	_ = ws.SetReadDeadline(time.Now().Add(2 * time.Second))
	if err := websocket.JSON.Receive(ws, &initMsg); err != nil {
		t.Fatalf("receive initial ws msg failed: %v", err)
	}
	if initMsg["type"] != "state" {
		t.Errorf("expected initial msg type 'state', got %v", initMsg["type"])
	}

	// Send command over WebSocket
	action := ControlAction{Action: "toggle_play"}
	_ = ws.SetWriteDeadline(time.Now().Add(2 * time.Second))
	if err := websocket.JSON.Send(ws, action); err != nil {
		t.Fatalf("send ws action failed: %v", err)
	}

	var toggleBroadcast map[string]any
	_ = ws.SetReadDeadline(time.Now().Add(2 * time.Second))
	if err := websocket.JSON.Receive(ws, &toggleBroadcast); err != nil {
		t.Fatalf("receive toggle_play broadcast failed: %v", err)
	}
	if toggleBroadcast["type"] != "state" {
		t.Errorf("expected broadcast msg type 'state', got %v", toggleBroadcast["type"])
	}

	ctrl.mu.Lock()
	last := ctrl.lastAction
	ctrl.mu.Unlock()
	if last != "play_pause_toggle" {
		t.Errorf("expected lastAction 'play_pause_toggle', got %q", last)
	}

	// Send get_state: should reply with state without mutating lastAction or broadcasting control execution
	_ = ws.SetWriteDeadline(time.Now().Add(2 * time.Second))
	if err := websocket.JSON.Send(ws, ControlAction{Action: "get_state"}); err != nil {
		t.Fatalf("send get_state failed: %v", err)
	}
	var stateReply map[string]any
	_ = ws.SetReadDeadline(time.Now().Add(2 * time.Second))
	if err := websocket.JSON.Receive(ws, &stateReply); err != nil {
		t.Fatalf("receive get_state reply failed: %v", err)
	}
	if stateReply["type"] != "state" {
		t.Errorf("expected get_state reply type 'state', got %v", stateReply["type"])
	}
	ctrl.mu.Lock()
	lastAfterGetState := ctrl.lastAction
	ctrl.mu.Unlock()
	if lastAfterGetState != "play_pause_toggle" {
		t.Errorf("expected get_state not to alter lastAction, got %q", lastAfterGetState)
	}

	// Send close_requests over WebSocket: should set acceptingRequests=false and broadcast state
	_ = ws.SetWriteDeadline(time.Now().Add(2 * time.Second))
	if err := websocket.JSON.Send(ws, ControlAction{Action: "close_requests"}); err != nil {
		t.Fatalf("send close_requests failed: %v", err)
	}
	var closeBroadcast map[string]any
	_ = ws.SetReadDeadline(time.Now().Add(2 * time.Second))
	if err := websocket.JSON.Receive(ws, &closeBroadcast); err != nil {
		t.Fatalf("receive close_requests broadcast failed: %v", err)
	}
	stateObj, _ := closeBroadcast["state"].(map[string]any)
	if stateObj == nil || stateObj["accepting_requests"] != false {
		t.Errorf("expected broadcast state accepting_requests=false, got %v", closeBroadcast["state"])
	}
	ctrl.mu.Lock()
	acc := ctrl.acceptingRequests
	ctrl.mu.Unlock()
	if acc {
		t.Errorf("expected ctrl.acceptingRequests=false after close_requests")
	}

	// Broadcast real-time spectrum bands and verify WebSocket client receives them
	srv.BroadcastSpectrum([]float32{0.1, 0.5, 0.9})
	var specMsg map[string]any
	_ = ws.SetReadDeadline(time.Now().Add(2 * time.Second))
	if err := websocket.JSON.Receive(ws, &specMsg); err != nil {
		t.Fatalf("receive spectrum broadcast failed: %v", err)
	}
	if specMsg["type"] != "spectrum" {
		t.Errorf("expected spectrum msg type 'spectrum', got %v", specMsg["type"])
	}
	bands, ok := specMsg["bands"].([]any)
	if !ok || len(bands) != 3 {
		t.Errorf("expected 3 spectrum bands, got %v", specMsg["bands"])
	}
}
