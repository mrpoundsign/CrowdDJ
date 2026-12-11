package streamdeck_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/websocket"

	"github.com/mrpoundsign/CrowdDJ/internal/config"
	"github.com/mrpoundsign/CrowdDJ/internal/media"
	"github.com/mrpoundsign/CrowdDJ/internal/streamdeck"
	"github.com/mrpoundsign/CrowdDJ/internal/ws"
)

func TestInstallPlugin(t *testing.T) {
	if streamdeck.IsElgatoInstalled("") {
		t.Fatal("expected IsElgatoInstalled(\"\") to return false during unit tests")
	}
	if streamdeck.IsPluginInstalled("") {
		t.Fatal("expected IsPluginInstalled(\"\") to return false during unit tests")
	}

	baseDir := t.TempDir()
	elgatoPluginsDir := filepath.Join(baseDir, "Elgato", "StreamDeck", "Plugins")
	if streamdeck.IsElgatoInstalled(elgatoPluginsDir) {
		t.Fatal("expected IsElgatoInstalled=false before Elgato directory exists")
	}
	if err := os.MkdirAll(filepath.Dir(elgatoPluginsDir), 0o755); err != nil {
		t.Fatal(err)
	}
	if !streamdeck.IsElgatoInstalled(elgatoPluginsDir) {
		t.Fatal("expected IsElgatoInstalled=true when StreamDeck parent directory exists")
	}

	if streamdeck.IsPluginInstalled(baseDir) {
		t.Fatalf("expected IsPluginInstalled=false before installation")
	}

	installedDir, err := streamdeck.InstallPlugin(baseDir)
	if err != nil {
		t.Fatalf("InstallPlugin failed: %v", err)
	}
	wantDir := filepath.Join(baseDir, streamdeck.PluginDirName)
	if installedDir != wantDir {
		t.Fatalf("installedDir = %q, want %q", installedDir, wantDir)
	}
	if !streamdeck.IsPluginInstalled(baseDir) {
		t.Fatalf("expected IsPluginInstalled=true after installation")
	}

	requiredFiles := []string{
		"manifest.json",
		filepath.Join("bin", "plugin.js"),
		filepath.Join("property-inspector", "index.html"),
		filepath.Join("property-inspector", "pi.js"),
		filepath.Join("imgs", "plugin.svg"),
		filepath.Join("imgs", "playpause.svg"),
		filepath.Join("imgs", "skip.svg"),
		filepath.Join("imgs", "requests.svg"),
		filepath.Join("imgs", "volume.svg"),
	}
	for _, rel := range requiredFiles {
		full := filepath.Join(installedDir, rel)
		info, statErr := os.Stat(full)
		if statErr != nil {
			t.Errorf("missing expected file %s: %v", rel, statErr)
			continue
		}
		if info.Size() == 0 {
			t.Errorf("expected non-empty file %s", rel)
		}
	}

	status := streamdeck.CheckPluginStatus(baseDir)
	if !status.Installed || status.NeedsUpdate {
		t.Fatalf("expected installed and up-to-date status, got %+v", status)
	}
	if status.InstalledVersion != streamdeck.BundledPluginVersion() {
		t.Fatalf("InstalledVersion = %q, want %q", status.InstalledVersion, streamdeck.BundledPluginVersion())
	}
	if status.BundledVersion != "1.0.1.0" {
		t.Fatalf("BundledVersion = %q, want 1.0.1.0", status.BundledVersion)
	}

	// Test older version in manifest.json triggers NeedsUpdate
	manifestPath := filepath.Join(installedDir, "manifest.json")
	if err := os.WriteFile(manifestPath, []byte(`{"Version":"0.9.0.0"}`), 0o600); err != nil {
		t.Fatalf("write older manifest.json: %v", err)
	}
	olderStatus := streamdeck.CheckPluginStatus(baseDir)
	if !olderStatus.Installed || !olderStatus.NeedsUpdate || olderStatus.InstalledVersion != "0.9.0.0" {
		t.Fatalf("expected NeedsUpdate=true for 0.9.0.0, got %+v", olderStatus)
	}
}

type sdHostFrame struct {
	Event   string         `json:"event"`
	UUID    string         `json:"uuid,omitempty"`
	Context string         `json:"context,omitempty"`
	Payload map[string]any `json:"payload,omitempty"`
}

type recordedAction struct {
	Transport string
	Cmd       map[string]any
}

type mockCrowdDJServer struct {
	mu           sync.Mutex
	playing      bool
	paused       bool
	trackTitle   string
	queueCount   int
	requestsOpen bool
	volume       float64
	muted        bool
	clients      map[*websocket.Conn]bool
	actionsCh    chan recordedAction
}

func newMockCrowdDJServer() *mockCrowdDJServer {
	return &mockCrowdDJServer{
		playing:      false,
		paused:       false,
		trackTitle:   "Never Gonna Give You Up",
		queueCount:   4,
		requestsOpen: true,
		volume:       0.8,
		muted:        false,
		clients:      make(map[*websocket.Conn]bool),
		actionsCh:    make(chan recordedAction, 64),
	}
}

func (s *mockCrowdDJServer) statePayload() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	playbackState := "idle"
	if s.playing {
		playbackState = "playing"
	} else if s.paused {
		playbackState = "paused"
	}
	return map[string]any{
		"playback_state":     playbackState,
		"is_playing":         s.playing,
		"paused":             s.paused,
		"current_track":      map[string]any{"title": s.trackTitle},
		"queue_count":        s.queueCount,
		"accepting_requests": s.requestsOpen,
		"volume":             s.volume,
		"muted":              s.muted,
	}
}

func (s *mockCrowdDJServer) broadcastState() {
	raw, err := json.Marshal(s.statePayload())
	if err != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for conn := range s.clients {
		_ = websocket.Message.Send(conn, string(raw))
	}
}

func (s *mockCrowdDJServer) handleAction(transport string, cmd map[string]any) {
	act, _ := cmd["action"].(string)
	if act == "get_state" {
		s.broadcastState()
		return
	}

	s.mu.Lock()
	switch act {
	case "toggle_play":
		if s.playing {
			s.playing = false
			s.paused = true
		} else {
			s.playing = true
			s.paused = false
		}
	case "play":
		s.playing = true
		s.paused = false
	case "pause":
		s.playing = false
		s.paused = true
	case "skip":
		if s.queueCount > 0 {
			s.queueCount--
		}
	case "toggle_requests":
		s.requestsOpen = !s.requestsOpen
	case "open_requests":
		s.requestsOpen = true
	case "close_requests":
		s.requestsOpen = false
	case "volume":
		if muteToggle, ok := cmd["mute_toggle"].(bool); ok && muteToggle {
			s.muted = !s.muted
		}
		if delta, ok := cmd["delta"].(float64); ok {
			s.volume += delta
			if s.volume < 0 {
				s.volume = 0
			} else if s.volume > 1.0 {
				s.volume = 1.0
			}
		}
	}
	s.mu.Unlock()
	s.actionsCh <- recordedAction{Transport: transport, Cmd: cmd}
	s.broadcastState()
}

func findNodeBinary() string {
	if p, err := exec.LookPath("node"); err == nil {
		return p
	}
	candidates := []string{
		`C:\Program Files\nodejs\node.exe`,
		`C:\Program Files (x86)\nodejs\node.exe`,
	}
	for _, c := range candidates {
		if _, err := os.Stat(c); err == nil {
			return c
		}
	}
	return ""
}

func startPluginHost(t *testing.T, ctx context.Context, serverURL string) (<-chan sdHostFrame, func(map[string]any)) {
	t.Helper()
	nodeBin := findNodeBinary()
	if nodeBin == "" {
		t.Skip("node binary not found; skipping Stream Deck integration test")
	}

	baseDir := t.TempDir()
	installedDir, err := streamdeck.InstallPlugin(baseDir)
	if err != nil {
		t.Fatalf("InstallPlugin: %v", err)
	}
	pluginJS := filepath.Join(installedDir, "bin", "plugin.js")

	sdFramesCh := make(chan sdHostFrame, 256)
	sdConnCh := make(chan *websocket.Conn, 1)

	sdListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen for SD: %v", err)
	}
	t.Cleanup(func() { _ = sdListener.Close() })

	_, sdPortStr, _ := net.SplitHostPort(sdListener.Addr().String())
	sdMux := http.NewServeMux()
	sdWS := &websocket.Server{
		Handshake: func(cfg *websocket.Config, r *http.Request) error {
			return nil
		},
		Handler: websocket.Handler(func(conn *websocket.Conn) {
			select {
			case sdConnCh <- conn:
			default:
			}
			for {
				var msg string
				if err := websocket.Message.Receive(conn, &msg); err != nil {
					return
				}
				var f sdHostFrame
				if err := json.Unmarshal([]byte(msg), &f); err == nil {
					sdFramesCh <- f
				}
			}
		}),
	}
	sdMux.Handle("/", sdWS)
	sdHTTP := &http.Server{Handler: sdMux}
	go func() { _ = sdHTTP.Serve(sdListener) }()
	t.Cleanup(func() { _ = sdHTTP.Close() })

	cmd := exec.CommandContext(
		ctx,
		nodeBin,
		pluginJS,
		"-port", sdPortStr,
		"-pluginUUID", "crowddj-uuid-1",
		"-registerEvent", "registerPlugin",
		"-serverUrl", serverURL,
	)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start plugin.js: %v", err)
	}
	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})

	var sdConn *websocket.Conn
	select {
	case sdConn = <-sdConnCh:
	case <-ctx.Done():
		t.Fatalf("timed out waiting for plugin.js to connect to mock Stream Deck host")
	}

	registered := false
	for !registered {
		select {
		case f := <-sdFramesCh:
			if f.Event == "registerPlugin" && f.UUID == "crowddj-uuid-1" {
				registered = true
			}
		case <-ctx.Done():
			t.Fatalf("timed out waiting for registerPlugin frame")
		}
	}

	sendSD := func(msg map[string]any) {
		t.Helper()
		raw, _ := json.Marshal(msg)
		if err := websocket.Message.Send(sdConn, string(raw)); err != nil {
			t.Fatalf("websocket.Message.Send to plugin: %v", err)
		}
	}

	return sdFramesCh, sendSD
}

func waitForSetImageText(t *testing.T, ctx context.Context, frames <-chan sdHostFrame, targetCtx, substr string) string {
	t.Helper()
	for {
		select {
		case f := <-frames:
			if f.Event == "setImage" && f.Context == targetCtx {
				img, _ := f.Payload["image"].(string)
				dec, _ := url.PathUnescape(img)
				if strings.Contains(dec, substr) {
					return dec
				}
			}
		case <-ctx.Done():
			t.Fatalf("timed out waiting for setImage on %s containing %q", targetCtx, substr)
		}
	}
}

func waitForFeedbackValue(t *testing.T, ctx context.Context, frames <-chan sdHostFrame, targetCtx, wantVal string) {
	t.Helper()
	for {
		select {
		case f := <-frames:
			if f.Event == "setFeedback" && f.Context == targetCtx {
				val, _ := f.Payload["value"].(string)
				if val == wantVal {
					return
				}
			}
		case <-ctx.Done():
			t.Fatalf("timed out waiting for setFeedback value=%q on %s", wantVal, targetCtx)
		}
	}
}

func TestStreamDeckPluginEndToEndWithHostSimulator(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	// 1. Start mock CrowdDJ Server (WebSocket at /ws, HTTP control at /api/control)
	mockCDJ := newMockCrowdDJServer()
	cdjListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen for CrowdDJ: %v", err)
	}
	defer func() { _ = cdjListener.Close() }()

	_, cdjPortStr, _ := net.SplitHostPort(cdjListener.Addr().String())
	cdjMux := http.NewServeMux()

	cdjWS := &websocket.Server{
		Handshake: func(cfg *websocket.Config, r *http.Request) error {
			return nil
		},
		Handler: websocket.Handler(func(conn *websocket.Conn) {
			mockCDJ.mu.Lock()
			mockCDJ.clients[conn] = true
			mockCDJ.mu.Unlock()
			defer func() {
				mockCDJ.mu.Lock()
				delete(mockCDJ.clients, conn)
				mockCDJ.mu.Unlock()
			}()

			// Send initial state on connect
			raw, _ := json.Marshal(mockCDJ.statePayload())
			_ = websocket.Message.Send(conn, string(raw))

			for {
				var msg string
				if err := websocket.Message.Receive(conn, &msg); err != nil {
					return
				}
				var cmd map[string]any
				if err := json.Unmarshal([]byte(msg), &cmd); err == nil {
					mockCDJ.handleAction("ws", cmd)
				}
			}
		}),
	}
	cdjMux.Handle("/ws", cdjWS)
	cdjMux.HandleFunc("/api/control", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var cmd map[string]any
		_ = json.Unmarshal(body, &cmd)
		mockCDJ.handleAction("http", cmd)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(mockCDJ.statePayload())
	})

	cdjHTTP := &http.Server{Handler: cdjMux}
	go func() { _ = cdjHTTP.Serve(cdjListener) }()
	defer func() { _ = cdjHTTP.Close() }()

	cdjWSURL := fmt.Sprintf("ws://127.0.0.1:%s/ws", cdjPortStr)
	sdFramesCh, sendSD := startPluginHost(t, ctx, cdjWSURL)

	expectSingleAction := func(wantAction, wantTransport string) map[string]any {
		t.Helper()
		var rec recordedAction
		select {
		case rec = <-mockCDJ.actionsCh:
		case <-ctx.Done():
			t.Fatalf("timed out waiting for %s action over %s", wantAction, wantTransport)
		}
		gotAct, _ := rec.Cmd["action"].(string)
		if gotAct != wantAction || rec.Transport != wantTransport {
			t.Fatalf("expected action %q over %q, got %q over %q", wantAction, wantTransport, gotAct, rec.Transport)
		}
		select {
		case extra := <-mockCDJ.actionsCh:
			t.Fatalf("unexpected duplicate action after %s/%s: %+v", wantAction, wantTransport, extra)
		case <-time.After(150 * time.Millisecond):
		}
		return rec.Cmd
	}

	// 2. Send willAppear for all four actions
	sendSD(map[string]any{
		"event":   "willAppear",
		"action":  "com.github.mrpoundsign.crowddj.playpause",
		"context": "ctx-playpause",
		"payload": map[string]any{"settings": map[string]any{}},
	})
	sendSD(map[string]any{
		"event":   "willAppear",
		"action":  "com.github.mrpoundsign.crowddj.skip",
		"context": "ctx-skip",
		"payload": map[string]any{"settings": map[string]any{}},
	})
	sendSD(map[string]any{
		"event":   "willAppear",
		"action":  "com.github.mrpoundsign.crowddj.requests",
		"context": "ctx-requests",
		"payload": map[string]any{"settings": map[string]any{}},
	})
	sendSD(map[string]any{
		"event":   "willAppear",
		"action":  "com.github.mrpoundsign.crowddj.volume",
		"context": "ctx-volume",
		"payload": map[string]any{"settings": map[string]any{"step": 5}},
	})

	// Wait for initial WS state snapshot from mockCDJ (queueCount: 4) before testing WS actions
	waitForSetImageText(t, ctx, sdFramesCh, "ctx-skip", "Queue: 4")

	// 3. Test KeyDown on Play/Pause -> single ws toggle_play -> PLAYING, then second KeyDown -> PAUSED
	sendSD(map[string]any{
		"event":   "keyDown",
		"action":  "com.github.mrpoundsign.crowddj.playpause",
		"context": "ctx-playpause",
		"payload": map[string]any{"settings": map[string]any{}},
	})
	expectSingleAction("toggle_play", "ws")
	waitForSetImageText(t, ctx, sdFramesCh, "ctx-playpause", "PLAYING")
	mockCDJ.mu.Lock()
	if !mockCDJ.playing || mockCDJ.paused {
		t.Fatalf("expected server playing=true paused=false after 1st toggle, got playing=%v paused=%v", mockCDJ.playing, mockCDJ.paused)
	}
	mockCDJ.mu.Unlock()

	sendSD(map[string]any{
		"event":   "keyDown",
		"action":  "com.github.mrpoundsign.crowddj.playpause",
		"context": "ctx-playpause",
		"payload": map[string]any{"settings": map[string]any{}},
	})
	expectSingleAction("toggle_play", "ws")
	waitForSetImageText(t, ctx, sdFramesCh, "ctx-playpause", "PAUSED")
	mockCDJ.mu.Lock()
	if mockCDJ.playing || !mockCDJ.paused {
		t.Fatalf("expected server playing=false paused=true after 2nd toggle (pause), got playing=%v paused=%v", mockCDJ.playing, mockCDJ.paused)
	}
	mockCDJ.mu.Unlock()

	// 4. Test KeyDown on Skip -> single skip -> queueCount decrements by 1 (4 -> 3)
	sendSD(map[string]any{
		"event":   "keyDown",
		"action":  "com.github.mrpoundsign.crowddj.skip",
		"context": "ctx-skip",
		"payload": map[string]any{"settings": map[string]any{}},
	})
	expectSingleAction("skip", "ws")
	waitForSetImageText(t, ctx, sdFramesCh, "ctx-skip", "Queue: 3")
	mockCDJ.mu.Lock()
	if mockCDJ.queueCount != 3 {
		t.Fatalf("expected queueCount=3 after single skip, got %d", mockCDJ.queueCount)
	}
	mockCDJ.mu.Unlock()

	// 5. Test KeyDown on Requests -> single toggle_requests -> CLOSED, then second KeyDown -> OPEN
	sendSD(map[string]any{
		"event":   "keyDown",
		"action":  "com.github.mrpoundsign.crowddj.requests",
		"context": "ctx-requests",
		"payload": map[string]any{"settings": map[string]any{}},
	})
	expectSingleAction("toggle_requests", "ws")
	waitForSetImageText(t, ctx, sdFramesCh, "ctx-requests", "CLOSED")
	mockCDJ.mu.Lock()
	if mockCDJ.requestsOpen {
		t.Fatalf("expected requestsOpen=false after 1st toggle")
	}
	mockCDJ.mu.Unlock()

	sendSD(map[string]any{
		"event":   "keyDown",
		"action":  "com.github.mrpoundsign.crowddj.requests",
		"context": "ctx-requests",
		"payload": map[string]any{"settings": map[string]any{}},
	})
	expectSingleAction("toggle_requests", "ws")
	waitForSetImageText(t, ctx, sdFramesCh, "ctx-requests", "OPEN")
	mockCDJ.mu.Lock()
	if !mockCDJ.requestsOpen {
		t.Fatalf("expected requestsOpen=true after 2nd toggle")
	}
	mockCDJ.mu.Unlock()

	// 6. Test dialRotate on Volume (+2 ticks * 5% = +10% -> 90%, not 100%)
	sendSD(map[string]any{
		"event":   "dialRotate",
		"action":  "com.github.mrpoundsign.crowddj.volume",
		"context": "ctx-volume",
		"payload": map[string]any{
			"ticks":    2,
			"settings": map[string]any{"step": 5},
		},
	})
	expectSingleAction("volume", "ws")
	waitForFeedbackValue(t, ctx, sdFramesCh, "ctx-volume", "90%")
	mockCDJ.mu.Lock()
	if mockCDJ.volume < 0.899 || mockCDJ.volume > 0.901 {
		t.Fatalf("expected volume ~0.90 after single dialRotate, got %v", mockCDJ.volume)
	}
	mockCDJ.mu.Unlock()

	// 7. Test dialDown on Volume -> single mute toggle -> MUTED; release event ignored
	sendSD(map[string]any{
		"event":   "dialDown",
		"action":  "com.github.mrpoundsign.crowddj.volume",
		"context": "ctx-volume",
		"payload": map[string]any{"pressed": true, "settings": map[string]any{}},
	})
	expectSingleAction("volume", "ws")
	waitForFeedbackValue(t, ctx, sdFramesCh, "ctx-volume", "MUTED")
	mockCDJ.mu.Lock()
	if !mockCDJ.muted {
		t.Fatalf("expected muted=true after dialDown")
	}
	mockCDJ.mu.Unlock()

	// Release frame (pressed=false) should not trigger another toggle
	sendSD(map[string]any{
		"event":   "dialPress",
		"action":  "com.github.mrpoundsign.crowddj.volume",
		"context": "ctx-volume",
		"payload": map[string]any{"pressed": false, "settings": map[string]any{}},
	})
	select {
	case extra := <-mockCDJ.actionsCh:
		t.Fatalf("unexpected action on release frame: %+v", extra)
	case <-time.After(150 * time.Millisecond):
	}
}

func TestStreamDeckPluginHTTPFallbackWhenWSDisconnected(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	var mu sync.Mutex
	requestsOpen := true
	type httpCall struct {
		auth string
		cmd  map[string]any
	}
	callsCh := make(chan httpCall, 16)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	defer func() { _ = ln.Close() }()

	_, portStr, _ := net.SplitHostPort(ln.Addr().String())
	mux := http.NewServeMux()
	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "ws unavailable", http.StatusServiceUnavailable)
	})
	mux.HandleFunc("/api/control", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var cmd map[string]any
		_ = json.Unmarshal(body, &cmd)

		mu.Lock()
		if act, _ := cmd["action"].(string); act == "toggle_requests" {
			requestsOpen = !requestsOpen
		}
		openNow := requestsOpen
		mu.Unlock()

		callsCh <- httpCall{auth: r.Header.Get("Authorization"), cmd: cmd}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"playing":            false,
			"paused":             false,
			"accepting_requests": openNow,
			"queue_length":       0,
			"volume":             0.8,
			"muted":              false,
		})
	})

	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	defer func() { _ = srv.Close() }()

	wsURL := fmt.Sprintf("ws://127.0.0.1:%s/ws?token=fallback-secret", portStr)
	sdFramesCh, sendSD := startPluginHost(t, ctx, wsURL)

	sendSD(map[string]any{
		"event":   "willAppear",
		"action":  "com.github.mrpoundsign.crowddj.requests",
		"context": "ctx-requests",
		"payload": map[string]any{"settings": map[string]any{}},
	})
	offlineSVG := waitForSetImageText(t, ctx, sdFramesCh, "ctx-requests", "OFFLINE")
	if !strings.Contains(offlineSVG, "#18181B") || !strings.Contains(offlineSVG, "#52525B") {
		t.Errorf("expected grey offline palette (#18181B/#52525B), got svg: %s", offlineSVG)
	}

	sendSD(map[string]any{
		"event":   "keyDown",
		"action":  "com.github.mrpoundsign.crowddj.requests",
		"context": "ctx-requests",
		"payload": map[string]any{"settings": map[string]any{}},
	})

	var call httpCall
	select {
	case call = <-callsCh:
	case <-ctx.Done():
		t.Fatalf("timed out waiting for HTTP fallback POST /api/control")
	}
	if call.auth != "Bearer fallback-secret" {
		t.Errorf("expected Bearer fallback-secret header, got %q", call.auth)
	}
	if call.cmd["action"] != "toggle_requests" {
		t.Errorf("expected toggle_requests HTTP payload, got %v", call.cmd)
	}
	select {
	case extra := <-callsCh:
		t.Fatalf("unexpected duplicate HTTP fallback request: %+v", extra)
	case <-time.After(150 * time.Millisecond):
	}

	waitForSetImageText(t, ctx, sdFramesCh, "ctx-requests", "CLOSED")
}

type realCountingController struct {
	mu                sync.Mutex
	playing           bool
	paused            bool
	volume            float32
	muted             bool
	acceptingRequests bool
	queueLength       int
	currentTrack      *media.Track

	playPauseCalls int
	playCalls      int
	pauseCalls     int
	skipCalls      int
	requestsCalls  int
}

func (c *realCountingController) SnapshotState() ws.StateSnapshot {
	c.mu.Lock()
	defer c.mu.Unlock()
	return ws.StateSnapshot{
		Playing:           c.playing,
		Paused:            c.paused,
		Volume:            c.volume,
		Muted:             c.muted,
		AcceptingRequests: c.acceptingRequests,
		QueueLength:       c.queueLength,
		CurrentTrack:      c.currentTrack,
	}
}

func (c *realCountingController) PlayPauseToggle() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.playPauseCalls++
	if c.playing {
		c.playing = false
		c.paused = true
	} else {
		c.playing = true
		c.paused = false
	}
}

func (c *realCountingController) Play() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.playCalls++
	c.playing = true
	c.paused = false
}

func (c *realCountingController) Pause() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pauseCalls++
	if c.playing {
		c.playing = false
		c.paused = true
	}
}

func (c *realCountingController) StopPlayback() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.playing = false
	c.paused = false
	c.currentTrack = nil
}

func (c *realCountingController) SetStopAfterCurrent(_ *bool, _ bool) {}

func (c *realCountingController) Skip() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.skipCalls++
	if c.queueLength > 0 {
		c.queueLength--
	}
}

func (c *realCountingController) AdjustVolume(volume *float32, delta *float32, muteToggle bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if muteToggle {
		c.muted = !c.muted
	}
	if volume != nil {
		c.volume = *volume
	}
	if delta != nil {
		c.volume += *delta
	}
}

func (c *realCountingController) SetAcceptingRequests(enabled *bool, toggle bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.requestsCalls++
	if toggle {
		c.acceptingRequests = !c.acceptingRequests
	} else if enabled != nil {
		c.acceptingRequests = *enabled
	}
}

func (c *realCountingController) ClearQueue() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.queueLength = 0
}

func TestStreamDeckPluginWithRealWSServer(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	cfg := config.DefaultConfig()
	cfg.WebServer.Host = "127.0.0.1"
	cfg.WebServer.Port = -1

	ctrl := &realCountingController{
		playing:           false,
		paused:            false,
		volume:            0.8,
		acceptingRequests: true,
		queueLength:       3,
		currentTrack: &media.Track{
			ID:     "real-1",
			Title:  "Real Server Track",
			Artist: "Tester",
		},
	}

	srv := ws.NewServer(cfg, ctrl)
	if err := srv.Start(); err != nil {
		t.Fatalf("ws.Server.Start: %v", err)
	}
	defer func() { _ = srv.Stop() }()

	u, err := url.Parse(srv.Addr())
	if err != nil {
		t.Fatalf("parse addr: %v", err)
	}
	wsURL := fmt.Sprintf("ws://%s/ws", u.Host)
	sdFramesCh, sendSD := startPluginHost(t, ctx, wsURL)

	// Register keys including explicit pause, close, open behaviors
	sendSD(map[string]any{
		"event":   "willAppear",
		"action":  "com.github.mrpoundsign.crowddj.playpause",
		"context": "ctx-pp-toggle",
		"payload": map[string]any{"settings": map[string]any{}},
	})
	sendSD(map[string]any{
		"event":   "willAppear",
		"action":  "com.github.mrpoundsign.crowddj.playpause",
		"context": "ctx-pp-pause",
		"payload": map[string]any{"settings": map[string]any{"keyBehavior": "pause"}},
	})
	sendSD(map[string]any{
		"event":   "willAppear",
		"action":  "com.github.mrpoundsign.crowddj.skip",
		"context": "ctx-skip",
		"payload": map[string]any{"settings": map[string]any{}},
	})
	sendSD(map[string]any{
		"event":   "willAppear",
		"action":  "com.github.mrpoundsign.crowddj.requests",
		"context": "ctx-req-toggle",
		"payload": map[string]any{"settings": map[string]any{}},
	})
	sendSD(map[string]any{
		"event":   "willAppear",
		"action":  "com.github.mrpoundsign.crowddj.requests",
		"context": "ctx-req-close",
		"payload": map[string]any{"settings": map[string]any{"keyBehavior": "close"}},
	})
	sendSD(map[string]any{
		"event":   "willAppear",
		"action":  "com.github.mrpoundsign.crowddj.requests",
		"context": "ctx-req-open",
		"payload": map[string]any{"settings": map[string]any{"keyBehavior": "open"}},
	})

	// Initial state from real ws.Server uses queue_length -> Queue: 3
	waitForSetImageText(t, ctx, sdFramesCh, "ctx-skip", "Queue: 3")

	// 1. Toggle Play -> PLAYING, single call
	sendSD(map[string]any{
		"event":   "keyDown",
		"action":  "com.github.mrpoundsign.crowddj.playpause",
		"context": "ctx-pp-toggle",
		"payload": map[string]any{"settings": map[string]any{}},
	})
	waitForSetImageText(t, ctx, sdFramesCh, "ctx-pp-toggle", "PLAYING")
	time.Sleep(150 * time.Millisecond)
	ctrl.mu.Lock()
	if ctrl.playPauseCalls != 1 || !ctrl.playing || ctrl.paused {
		t.Fatalf("expected playPauseCalls=1 playing=true paused=false, got calls=%d playing=%v paused=%v",
			ctrl.playPauseCalls, ctrl.playing, ctrl.paused)
	}
	ctrl.mu.Unlock()

	// 2. Explicit Pause -> PAUSED, single call
	sendSD(map[string]any{
		"event":   "keyDown",
		"action":  "com.github.mrpoundsign.crowddj.playpause",
		"context": "ctx-pp-pause",
		"payload": map[string]any{"settings": map[string]any{"keyBehavior": "pause"}},
	})
	waitForSetImageText(t, ctx, sdFramesCh, "ctx-pp-pause", "PAUSED")
	time.Sleep(150 * time.Millisecond)
	ctrl.mu.Lock()
	if ctrl.pauseCalls != 1 || ctrl.playing || !ctrl.paused {
		t.Fatalf("expected pauseCalls=1 playing=false paused=true, got calls=%d playing=%v paused=%v",
			ctrl.pauseCalls, ctrl.playing, ctrl.paused)
	}
	ctrl.mu.Unlock()

	// 3. Skip -> Queue: 2, single call
	sendSD(map[string]any{
		"event":   "keyDown",
		"action":  "com.github.mrpoundsign.crowddj.skip",
		"context": "ctx-skip",
		"payload": map[string]any{"settings": map[string]any{}},
	})
	waitForSetImageText(t, ctx, sdFramesCh, "ctx-skip", "Queue: 2")
	time.Sleep(150 * time.Millisecond)
	ctrl.mu.Lock()
	if ctrl.skipCalls != 1 || ctrl.queueLength != 2 {
		t.Fatalf("expected skipCalls=1 queueLength=2, got calls=%d queueLength=%d", ctrl.skipCalls, ctrl.queueLength)
	}
	ctrl.mu.Unlock()

	// 4. Toggle Requests -> CLOSED, single call
	sendSD(map[string]any{
		"event":   "keyDown",
		"action":  "com.github.mrpoundsign.crowddj.requests",
		"context": "ctx-req-toggle",
		"payload": map[string]any{"settings": map[string]any{}},
	})
	waitForSetImageText(t, ctx, sdFramesCh, "ctx-req-toggle", "CLOSED")
	time.Sleep(150 * time.Millisecond)
	ctrl.mu.Lock()
	if ctrl.requestsCalls != 1 || ctrl.acceptingRequests {
		t.Fatalf("expected requestsCalls=1 acceptingRequests=false, got calls=%d acc=%v", ctrl.requestsCalls, ctrl.acceptingRequests)
	}
	ctrl.mu.Unlock()

	// 5. Explicit Open Requests -> OPEN, single call
	sendSD(map[string]any{
		"event":   "keyDown",
		"action":  "com.github.mrpoundsign.crowddj.requests",
		"context": "ctx-req-open",
		"payload": map[string]any{"settings": map[string]any{"keyBehavior": "open"}},
	})
	waitForSetImageText(t, ctx, sdFramesCh, "ctx-req-open", "OPEN")
	time.Sleep(150 * time.Millisecond)
	ctrl.mu.Lock()
	if ctrl.requestsCalls != 2 || !ctrl.acceptingRequests {
		t.Fatalf("expected requestsCalls=2 acceptingRequests=true, got calls=%d acc=%v", ctrl.requestsCalls, ctrl.acceptingRequests)
	}
	ctrl.mu.Unlock()

	// 6. Explicit Close Requests -> CLOSED, single call
	sendSD(map[string]any{
		"event":   "keyDown",
		"action":  "com.github.mrpoundsign.crowddj.requests",
		"context": "ctx-req-close",
		"payload": map[string]any{"settings": map[string]any{"keyBehavior": "close"}},
	})
	waitForSetImageText(t, ctx, sdFramesCh, "ctx-req-close", "CLOSED")
	time.Sleep(150 * time.Millisecond)
	ctrl.mu.Lock()
	if ctrl.requestsCalls != 3 || ctrl.acceptingRequests {
		t.Fatalf("expected requestsCalls=3 acceptingRequests=false, got calls=%d acc=%v", ctrl.requestsCalls, ctrl.acceptingRequests)
	}
	ctrl.mu.Unlock()

	// 7. Non-state broadcasts (reload_style, test_alert) must NOT corrupt playback state or track title
	srv.BroadcastStyleReload()
	srv.BroadcastTestAlert()
	time.Sleep(150 * time.Millisecond)

	// Re-open requests to trigger a state refresh across all keys and verify ctx-pp-pause still shows PAUSED + Real Server Track
	sendSD(map[string]any{
		"event":   "keyDown",
		"action":  "com.github.mrpoundsign.crowddj.requests",
		"context": "ctx-req-open",
		"payload": map[string]any{"settings": map[string]any{"keyBehavior": "open"}},
	})
	svg := waitForSetImageText(t, ctx, sdFramesCh, "ctx-pp-pause", "PAUSED")
	if !strings.Contains(svg, "Real Server T") {
		t.Errorf("expected real track title preserved after reload_style/test_alert, got svg: %s", svg)
	}
}

func TestStreamDeckPluginButtonsGoGreyWhenCrowdDJCloses(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	cfg := config.DefaultConfig()
	cfg.WebServer.Host = "127.0.0.1"
	cfg.WebServer.Port = -1

	ctrl := &realCountingController{
		playing:           true,
		paused:            false,
		volume:            0.8,
		acceptingRequests: true,
		queueLength:       3,
		currentTrack: &media.Track{
			ID:     "live-1",
			Title:  "Active Track",
			Artist: "Tester",
		},
	}

	srv := ws.NewServer(cfg, ctrl)
	if err := srv.Start(); err != nil {
		t.Fatalf("ws.Server.Start: %v", err)
	}
	defer func() { _ = srv.Stop() }()

	u, err := url.Parse(srv.Addr())
	if err != nil {
		t.Fatalf("parse addr: %v", err)
	}
	portNum, err := strconv.Atoi(u.Port())
	if err != nil || portNum <= 0 {
		t.Fatalf("parse server port from %q: %v", srv.Addr(), err)
	}
	wsURL := fmt.Sprintf("ws://%s/ws", u.Host)
	sdFramesCh, sendSD := startPluginHost(t, ctx, wsURL)

	// Register all 4 actions
	sendSD(map[string]any{
		"event":   "willAppear",
		"action":  "com.github.mrpoundsign.crowddj.playpause",
		"context": "ctx-playpause",
		"payload": map[string]any{"settings": map[string]any{}},
	})
	sendSD(map[string]any{
		"event":   "willAppear",
		"action":  "com.github.mrpoundsign.crowddj.skip",
		"context": "ctx-skip",
		"payload": map[string]any{"settings": map[string]any{}},
	})
	sendSD(map[string]any{
		"event":   "willAppear",
		"action":  "com.github.mrpoundsign.crowddj.requests",
		"context": "ctx-requests",
		"payload": map[string]any{"settings": map[string]any{}},
	})
	sendSD(map[string]any{
		"event":   "willAppear",
		"action":  "com.github.mrpoundsign.crowddj.volume",
		"context": "ctx-volume",
		"payload": map[string]any{"settings": map[string]any{"step": 5}},
	})

	waitForExpectedImages := func(wantByCtx map[string]string, requireGrey bool, wantFeedbackVal string, wantIndicatorZero bool) {
		t.Helper()
		remaining := make(map[string]string, len(wantByCtx))
		maps.Copy(remaining, wantByCtx)
		gotFeedback := wantFeedbackVal == ""
		for len(remaining) > 0 || !gotFeedback {
			select {
			case f := <-sdFramesCh:
				if f.Event == "setImage" {
					wantSub, ok := remaining[f.Context]
					if !ok {
						continue
					}
					img, _ := f.Payload["image"].(string)
					dec, _ := url.PathUnescape(img)
					if strings.Contains(dec, wantSub) {
						if requireGrey && (!strings.Contains(dec, "#18181B") || !strings.Contains(dec, "#52525B")) {
							continue
						}
						delete(remaining, f.Context)
					}
				} else if f.Event == "setFeedback" && f.Context == "ctx-volume" && !gotFeedback {
					val, _ := f.Payload["value"].(string)
					if val != wantFeedbackVal {
						continue
					}
					if wantIndicatorZero {
						ind, _ := f.Payload["indicator"].(map[string]any)
						indVal, ok := ind["value"].(float64)
						if !ok || indVal != 0 {
							continue
						}
					}
					gotFeedback = true
				}
			case <-ctx.Done():
				t.Fatalf("timed out waiting for frames (remaining images=%v, gotFeedback=%v)", remaining, gotFeedback)
			}
		}
	}

	activeExpect := map[string]string{
		"ctx-playpause": "PLAYING",
		"ctx-skip":      "Queue: 3",
		"ctx-requests":  "OPEN",
		"ctx-volume":    "80%",
	}
	offlineExpect := map[string]string{
		"ctx-playpause": "OFFLINE",
		"ctx-skip":      "OFFLINE",
		"ctx-requests":  "OFFLINE",
		"ctx-volume":    "OFFLINE",
	}

	// 1. Wait for live active state across all 4 buttons
	waitForExpectedImages(activeExpect, false, "80%", false)

	// 2. Close CrowdDJ server -> all 4 buttons must go grey OFFLINE and dial feedback OFFLINE (0)
	if err := srv.Stop(); err != nil {
		t.Fatalf("srv.Stop: %v", err)
	}
	waitForExpectedImages(offlineExpect, true, "OFFLINE", true)

	// 3. Reopen CrowdDJ server on same port -> plugin reconnects and restores live active state
	if err := srv.Restart("127.0.0.1", portNum, ""); err != nil {
		t.Fatalf("srv.Restart: %v", err)
	}
	waitForExpectedImages(activeExpect, false, "80%", false)
}
