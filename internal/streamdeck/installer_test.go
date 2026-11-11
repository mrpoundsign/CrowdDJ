package streamdeck_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/websocket"

	"github.com/mrpoundsign/CrowdDJ/internal/streamdeck"
)

func TestInstallPlugin(t *testing.T) {
	baseDir := t.TempDir()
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
	if status.BundledVersion != "1.0.0.0" {
		t.Fatalf("BundledVersion = %q, want 1.0.0.0", status.BundledVersion)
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
	actionsCh    chan map[string]any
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
		actionsCh:    make(chan map[string]any, 64),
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

func (s *mockCrowdDJServer) handleAction(cmd map[string]any) {
	s.mu.Lock()
	act, _ := cmd["action"].(string)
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
	s.actionsCh <- cmd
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

func TestStreamDeckPluginEndToEndWithHostSimulator(t *testing.T) {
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
					mockCDJ.handleAction(cmd)
				}
			}
		}),
	}
	cdjMux.Handle("/ws", cdjWS)
	cdjMux.HandleFunc("/api/control", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var cmd map[string]any
		_ = json.Unmarshal(body, &cmd)
		mockCDJ.handleAction(cmd)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(mockCDJ.statePayload())
	})

	cdjHTTP := &http.Server{Handler: cdjMux}
	go func() { _ = cdjHTTP.Serve(cdjListener) }()
	defer func() { _ = cdjHTTP.Close() }()

	// 2. Start mock Elgato Stream Deck Host
	sdFramesCh := make(chan sdHostFrame, 128)
	sdConnCh := make(chan *websocket.Conn, 1)

	sdListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen for SD: %v", err)
	}
	defer func() { _ = sdListener.Close() }()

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
	defer func() { _ = sdHTTP.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	cdjWSURL := fmt.Sprintf("ws://127.0.0.1:%s/ws", cdjPortStr)
	cmd := exec.CommandContext(
		ctx,
		nodeBin,
		pluginJS,
		"-port", sdPortStr,
		"-pluginUUID", "crowddj-uuid-1",
		"-registerEvent", "registerPlugin",
		"-serverUrl", cdjWSURL,
	)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start plugin.js: %v", err)
	}
	defer func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()

	var sdConn *websocket.Conn
	select {
	case sdConn = <-sdConnCh:
	case <-ctx.Done():
		t.Fatalf("timed out waiting for plugin.js to connect to mock Stream Deck host")
	}

	// Wait for registerPlugin frame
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

	// 3. Send willAppear for all four actions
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

	// Wait for initial setImage for ctx-playpause to render IDLE
	gotIdle := false
	for !gotIdle {
		select {
		case f := <-sdFramesCh:
			if f.Event == "setImage" && f.Context == "ctx-playpause" {
				img, _ := f.Payload["image"].(string)
				dec, _ := url.PathUnescape(img)
				if strings.Contains(dec, "IDLE") {
					gotIdle = true
				}
			}
		case <-ctx.Done():
			t.Fatalf("timed out waiting for initial IDLE setImage on ctx-playpause")
		}
	}

	// 4. Test KeyDown on Play/Pause -> should send toggle_play and update to PLAYING
	sendSD(map[string]any{
		"event":   "keyDown",
		"action":  "com.github.mrpoundsign.crowddj.playpause",
		"context": "ctx-playpause",
		"payload": map[string]any{"settings": map[string]any{}},
	})

	gotPlaying := false
	for !gotPlaying {
		select {
		case f := <-sdFramesCh:
			if f.Event == "setImage" && f.Context == "ctx-playpause" {
				img, _ := f.Payload["image"].(string)
				dec, _ := url.PathUnescape(img)
				if strings.Contains(dec, "PLAYING") {
					gotPlaying = true
				}
			}
		case <-ctx.Done():
			t.Fatalf("timed out waiting for PLAYING image update on ctx-playpause")
		}
	}

	// 5. Test KeyDown on Skip -> should send skip action and update queue count
	sendSD(map[string]any{
		"event":   "keyDown",
		"action":  "com.github.mrpoundsign.crowddj.skip",
		"context": "ctx-skip",
		"payload": map[string]any{"settings": map[string]any{}},
	})

	gotSkipQueue := false
	for !gotSkipQueue {
		select {
		case f := <-sdFramesCh:
			if f.Event == "setImage" && f.Context == "ctx-skip" {
				img, _ := f.Payload["image"].(string)
				dec, _ := url.PathUnescape(img)
				if strings.Contains(dec, "Queue: 3") {
					gotSkipQueue = true
				}
			}
		case <-ctx.Done():
			t.Fatalf("timed out waiting for Queue: 3 image update on ctx-skip")
		}
	}

	// 6. Test KeyDown on Requests -> should toggle to CLOSED
	sendSD(map[string]any{
		"event":   "keyDown",
		"action":  "com.github.mrpoundsign.crowddj.requests",
		"context": "ctx-requests",
		"payload": map[string]any{"settings": map[string]any{}},
	})

	gotClosed := false
	for !gotClosed {
		select {
		case f := <-sdFramesCh:
			if f.Event == "setImage" && f.Context == "ctx-requests" {
				img, _ := f.Payload["image"].(string)
				dec, _ := url.PathUnescape(img)
				if strings.Contains(dec, "CLOSED") {
					gotClosed = true
				}
			}
		case <-ctx.Done():
			t.Fatalf("timed out waiting for CLOSED image update on ctx-requests")
		}
	}

	// 7. Test dialRotate on Volume (+2 ticks * 5% = +10% -> 90%)
	sendSD(map[string]any{
		"event":   "dialRotate",
		"action":  "com.github.mrpoundsign.crowddj.volume",
		"context": "ctx-volume",
		"payload": map[string]any{
			"ticks":    2,
			"settings": map[string]any{"step": 5},
		},
	})

	gotVol90 := false
	for !gotVol90 {
		select {
		case f := <-sdFramesCh:
			if f.Event == "setFeedback" && f.Context == "ctx-volume" {
				val, _ := f.Payload["value"].(string)
				if val == "90%" {
					gotVol90 = true
				}
			}
		case <-ctx.Done():
			t.Fatalf("timed out waiting for setFeedback value=90%% on ctx-volume")
		}
	}

	// 8. Test dialPress on Volume -> should toggle mute
	sendSD(map[string]any{
		"event":   "dialPress",
		"action":  "com.github.mrpoundsign.crowddj.volume",
		"context": "ctx-volume",
		"payload": map[string]any{"settings": map[string]any{}},
	})

	gotMuted := false
	for !gotMuted {
		select {
		case f := <-sdFramesCh:
			if f.Event == "setFeedback" && f.Context == "ctx-volume" {
				val, _ := f.Payload["value"].(string)
				if val == "MUTED" {
					gotMuted = true
				}
			}
		case <-ctx.Done():
			t.Fatalf("timed out waiting for setFeedback value=MUTED on ctx-volume")
		}
	}
}
