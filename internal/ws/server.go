package ws

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/mrpoundsign/CrowdDJ/internal/config"
	"github.com/mrpoundsign/CrowdDJ/internal/media"
	"golang.org/x/net/websocket"
)

// StateSnapshot represents the full current playback and queue state for clients.
type StateSnapshot struct {
	Playing           bool         `json:"playing"`
	Paused            bool         `json:"paused"`
	StopAfterCurrent  bool         `json:"stop_after_current"`
	Volume            float32      `json:"volume"`
	Muted             bool         `json:"muted"`
	AcceptingRequests bool         `json:"accepting_requests"`
	QueueLength       int          `json:"queue_length"`
	BackupLength      int          `json:"backup_length"`
	ElapsedSec        float64      `json:"elapsed_sec"`
	DurationSec       float64      `json:"duration_sec"`
	CurrentTrack      *media.Track `json:"current_track,omitempty"`
}

// Controller defines the application methods the WebSocket and HTTP endpoints can invoke.
type Controller interface {
	SnapshotState() StateSnapshot
	PlayPauseToggle()
	Play()
	Pause()
	StopPlayback()
	SetStopAfterCurrent(enabled *bool, toggle bool)
	Skip()
	AdjustVolume(volume *float32, delta *float32, muteToggle bool)
	SetAcceptingRequests(enabled *bool, toggle bool)
	ClearQueue()
}

// ControlAction represents a command sent over WebSocket or POST /api/control.
type ControlAction struct {
	Action     string   `json:"action"`                // "toggle_play", "play", "pause", "stop", "stop_after_current", "skip", "volume", "toggle_requests", "clear_queue"
	Volume     *float32 `json:"volume,omitempty"`      // explicit volume (0.0 - 1.0)
	Delta      *float32 `json:"delta,omitempty"`       // relative volume change (-0.05, +0.05)
	MuteToggle bool     `json:"mute_toggle,omitempty"` // toggle mute state
	Enabled    *bool    `json:"enabled,omitempty"`     // toggle_requests / stop_after_current target state
}

// OverlayStyle represents styling settings for the OBS overlay.
type OverlayStyle struct {
	OverlayPosition      string `json:"overlay_position"`
	OverlayScale         int    `json:"overlay_scale"`
	OverlayDisplayMode   string `json:"overlay_display_mode"`
	OverlayAccentColor   string `json:"overlay_accent_color"`
	OverlayBgOpacity     int    `json:"overlay_bg_opacity"`
	OverlayShowThumbnail bool   `json:"overlay_show_thumbnail"`
	OverlayShowRequester bool   `json:"overlay_show_requester"`
	OverlayShowProgress  bool   `json:"overlay_show_progress"`
	OverlayCustomCSS     string `json:"overlay_custom_css"`
}

type wsClient struct {
	ws *websocket.Conn
	mu sync.Mutex
}

func (c *wsClient) sendJSON(v any) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	_ = c.ws.SetWriteDeadline(time.Now().Add(5 * time.Second))
	return websocket.JSON.Send(c.ws, v)
}

// Server manages the local HTTP / WebSocket / OBS Overlay server.
type Server struct {
	mu         sync.RWMutex
	cfg        *config.Config
	controller Controller

	httpServer *http.Server
	listener   net.Listener
	running    bool
	addr       string
	stopCh     chan struct{}

	wsClientsMu sync.Mutex
	wsClients   map[*wsClient]bool

	sseClientsMu sync.Mutex
	sseClients   map[chan []byte]bool
}

// NewServer initializes a new Server.
func NewServer(cfg *config.Config, ctrl Controller) *Server {
	if cfg == nil {
		cfg = config.DefaultConfig()
	}
	return &Server{
		cfg:        cfg,
		controller: ctrl,
		wsClients:  make(map[*wsClient]bool),
		sseClients: make(map[chan []byte]bool),
	}
}

// SetController updates the controller reference.
func (s *Server) SetController(ctrl Controller) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.controller = ctrl
}

// IsRunning reports whether the server is currently listening.
func (s *Server) IsRunning() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.running
}

// Addr returns the bound address string (e.g. "http://127.0.0.1:8766").
func (s *Server) Addr() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.addr
}

// ClientCount returns the total number of connected WebSocket and SSE clients.
func (s *Server) ClientCount() int {
	s.wsClientsMu.Lock()
	wsCount := len(s.wsClients)
	s.wsClientsMu.Unlock()

	s.sseClientsMu.Lock()
	sseCount := len(s.sseClients)
	s.sseClientsMu.Unlock()

	return wsCount + sseCount
}

// WSClientCount returns the number of connected WebSocket clients.
func (s *Server) WSClientCount() int {
	s.wsClientsMu.Lock()
	defer s.wsClientsMu.Unlock()
	return len(s.wsClients)
}

// BroadcastSpectrum sends real-time normalized FFT frequency bands to WebSocket clients only.
func (s *Server) BroadcastSpectrum(bands []float32) {
	s.wsClientsMu.Lock()
	if len(s.wsClients) == 0 {
		s.wsClientsMu.Unlock()
		return
	}
	wsList := make([]*wsClient, 0, len(s.wsClients))
	for cl := range s.wsClients {
		wsList = append(wsList, cl)
	}
	s.wsClientsMu.Unlock()

	msg := map[string]any{
		"type":  "spectrum",
		"bands": bands,
	}
	for _, cl := range wsList {
		go func(c *wsClient) {
			_ = c.sendJSON(msg)
		}(cl)
	}
}

// Snapshot returns the current StateSnapshot from the controller or an empty default.
func (s *Server) Snapshot() StateSnapshot {
	s.mu.RLock()
	ctrl := s.controller
	s.mu.RUnlock()

	if ctrl != nil {
		return ctrl.SnapshotState()
	}
	return StateSnapshot{
		Playing:           false,
		Paused:            false,
		Volume:            0.8,
		Muted:             false,
		AcceptingRequests: true,
	}
}

// Start opens the network listener and starts serving HTTP and WebSocket traffic.
func (s *Server) Start() error {
	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		return errors.New("server already running")
	}

	host := s.cfg.WebServer.Host
	if host == "" {
		host = config.DefaultWebSocketHost
	}
	port := s.cfg.WebServer.Port
	var bindAddr string
	if port < 0 {
		bindAddr = host + ":0"
	} else {
		if port == 0 {
			port = config.DefaultWebSocketPort
		}
		bindAddr = fmt.Sprintf("%s:%d", host, port)
	}
	ln, err := net.Listen("tcp", bindAddr)
	if err != nil {
		s.mu.Unlock()
		return fmt.Errorf("listen on %s: %w", bindAddr, err)
	}

	s.listener = ln
	s.addr = "http://" + ln.Addr().String()
	s.running = true
	s.stopCh = make(chan struct{})

	mux := http.NewServeMux()
	s.registerRoutes(mux)

	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}
	s.httpServer = srv
	s.mu.Unlock()

	go func() {
		_ = srv.Serve(ln)
	}()

	return nil
}

// Stop gracefully shuts down the server and disconnects active clients.
func (s *Server) Stop() error {
	s.mu.Lock()
	if !s.running {
		s.mu.Unlock()
		return nil
	}
	s.running = false
	if s.stopCh != nil {
		close(s.stopCh)
		s.stopCh = nil
	}
	srv := s.httpServer
	ln := s.listener
	s.httpServer = nil
	s.listener = nil
	s.mu.Unlock()

	// Disconnect WebSocket clients
	s.wsClientsMu.Lock()
	for cl := range s.wsClients {
		_ = cl.ws.Close()
	}
	s.wsClients = make(map[*wsClient]bool)
	s.wsClientsMu.Unlock()

	// Disconnect SSE clients
	s.sseClientsMu.Lock()
	for ch := range s.sseClients {
		close(ch)
	}
	s.sseClients = make(map[chan []byte]bool)
	s.sseClientsMu.Unlock()

	var err error
	if srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		err = srv.Shutdown(ctx)
	}
	if ln != nil {
		_ = ln.Close()
	}
	return err
}

// Restart updates host, port, token settings and restarts the server.
func (s *Server) Restart(host string, port int, token string) error {
	_ = s.Stop()

	s.mu.Lock()
	if host != "" {
		s.cfg.WebServer.Host = host
	}
	if port > 0 {
		s.cfg.WebServer.Port = port
	}
	s.cfg.WebServer.AuthToken = token
	s.mu.Unlock()

	return s.Start()
}

// ExecuteControl runs a control action via the controller and broadcasts the resulting state.
func (s *Server) ExecuteControl(action ControlAction) StateSnapshot {
	s.mu.RLock()
	ctrl := s.controller
	s.mu.RUnlock()

	if ctrl != nil {
		switch strings.ToLower(strings.TrimSpace(action.Action)) {
		case "toggle_play", "play_pause", "toggle":
			ctrl.PlayPauseToggle()
		case "play":
			ctrl.Play()
		case "pause":
			ctrl.Pause()
		case "stop":
			ctrl.StopPlayback()
		case "stop_after_current", "stop_after_song", "toggle_stop_after_current":
			if action.Enabled != nil {
				ctrl.SetStopAfterCurrent(action.Enabled, false)
			} else {
				ctrl.SetStopAfterCurrent(nil, true)
			}
		case "skip", "next":
			ctrl.Skip()
		case "volume", "vol":
			ctrl.AdjustVolume(action.Volume, action.Delta, action.MuteToggle)
		case "toggle_requests", "requests":
			if action.Enabled != nil {
				ctrl.SetAcceptingRequests(action.Enabled, false)
			} else {
				ctrl.SetAcceptingRequests(nil, true)
			}
		case "open_requests", "enable_requests":
			enabled := true
			ctrl.SetAcceptingRequests(&enabled, false)
		case "close_requests", "disable_requests":
			enabled := false
			ctrl.SetAcceptingRequests(&enabled, false)
		case "clear_queue", "clear":
			ctrl.ClearQueue()
		}
	}

	s.BroadcastState()
	return s.Snapshot()
}

// BroadcastState broadcasts updated state to all connected clients.
func (s *Server) BroadcastState() {
	snap := s.Snapshot()
	msg := map[string]any{
		"type":  "state",
		"state": snap,
	}
	s.broadcastJSON(msg)
}

// BroadcastStyleReload broadcasts the current overlay style to all connected clients.
func (s *Server) BroadcastStyleReload() {
	s.mu.RLock()
	style := OverlayStyle{
		OverlayPosition:      s.cfg.WebServer.OverlayPosition,
		OverlayScale:         s.cfg.WebServer.OverlayScale,
		OverlayDisplayMode:   s.cfg.WebServer.OverlayDisplayMode,
		OverlayAccentColor:   s.cfg.WebServer.OverlayAccentColor,
		OverlayBgOpacity:     s.cfg.WebServer.OverlayBgOpacity,
		OverlayShowThumbnail: s.cfg.WebServer.OverlayShowThumbnail,
		OverlayShowRequester: s.cfg.WebServer.OverlayShowRequester,
		OverlayShowProgress:  s.cfg.WebServer.OverlayShowProgress,
		OverlayCustomCSS:     s.cfg.WebServer.OverlayCustomCSS,
	}
	s.mu.RUnlock()

	s.broadcastJSON(map[string]any{
		"type":  "reload_style",
		"style": style,
	})
}

// BroadcastTestAlert sends a test alert with a simulated synthwave track for 6 seconds.
func (s *Server) BroadcastTestAlert() {
	testTrack := &media.Track{
		ID:            "crowddj-synthwave-test",
		Title:         "CrowdDJ Test Track - Synthwave Mix",
		Artist:        "Mr. Poundsign",
		Duration:      3*time.Minute + 45*time.Second,
		ThumbnailURL:  "",
		WebpageURL:    "https://twitch.tv/mrpoundsign",
		Requester:     "@StreamTester",
		RequesterRole: "vip",
		AddedAt:       time.Now(),
	}
	testState := StateSnapshot{
		Playing:           true,
		Paused:            false,
		Volume:            0.85,
		Muted:             false,
		AcceptingRequests: true,
		QueueLength:       3,
		BackupLength:      12,
		ElapsedSec:        45.0,
		DurationSec:       225.0,
		CurrentTrack:      testTrack,
	}
	msg := map[string]any{
		"type":       "test_alert",
		"state":      testState,
		"duration_s": 6,
	}
	s.broadcastJSON(msg)
}

func (s *Server) broadcastJSON(v any) {
	data, err := json.Marshal(v)
	if err != nil {
		return
	}

	// Broadcast to WebSocket clients
	s.wsClientsMu.Lock()
	wsList := make([]*wsClient, 0, len(s.wsClients))
	for cl := range s.wsClients {
		wsList = append(wsList, cl)
	}
	s.wsClientsMu.Unlock()

	for _, cl := range wsList {
		go func(c *wsClient) {
			_ = c.sendJSON(v)
		}(cl)
	}

	// Broadcast to SSE clients
	s.sseClientsMu.Lock()
	for ch := range s.sseClients {
		select {
		case ch <- data:
		default:
		}
	}
	s.sseClientsMu.Unlock()
}

func (s *Server) isAuthorized(r *http.Request) bool {
	s.mu.RLock()
	token := s.cfg.WebServer.AuthToken
	s.mu.RUnlock()

	if strings.TrimSpace(token) == "" {
		return true
	}

	// Check query param
	qToken := r.URL.Query().Get("token")
	if qToken == "" {
		qToken = r.URL.Query().Get("auth_token")
	}
	if qToken == token {
		return true
	}

	// Check Authorization header
	authHeader := r.Header.Get("Authorization")
	if after, ok := strings.CutPrefix(authHeader, "Bearer "); ok {
		if after == token {
			return true
		}
	}
	if authHeader == token {
		return true
	}

	// Check X-Auth-Token header
	if r.Header.Get("X-Auth-Token") == token {
		return true
	}

	return false
}

func (s *Server) writeCORS(w http.ResponseWriter) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, X-Auth-Token")
}

func (s *Server) writeJSONError(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

func (s *Server) registerRoutes(mux *http.ServeMux) {
	// WebSocket endpoint
	wsServer := websocket.Server{
		Handshake: func(cfg *websocket.Config, req *http.Request) error {
			if !s.isAuthorized(req) {
				return errors.New("unauthorized")
			}
			return nil
		},
		Handler: websocket.Handler(s.handleWebSocket),
	}
	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		if !s.isAuthorized(r) {
			s.writeJSONError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		wsServer.ServeHTTP(w, r)
	})

	// API endpoints
	mux.HandleFunc("/api/status", s.handleStatus)
	mux.HandleFunc("/api/control", s.handleControl)
	mux.HandleFunc("/api/overlay/style", s.handleOverlayStyle)
	mux.HandleFunc("/api/overlay/test", s.handleOverlayTest)
	mux.HandleFunc("/api/overlay/stream", s.handleSSE)

	// Overlay HTML pages
	mux.HandleFunc("/overlay/nowplaying", s.handleNowPlaying)
	mux.HandleFunc("/overlay/designer", s.handleDesigner)
	mux.HandleFunc("/", s.handleRoot)
}

func (s *Server) handleWebSocket(ws *websocket.Conn) {
	client := &wsClient{ws: ws}

	s.wsClientsMu.Lock()
	s.wsClients[client] = true
	s.wsClientsMu.Unlock()

	defer func() {
		s.wsClientsMu.Lock()
		delete(s.wsClients, client)
		s.wsClientsMu.Unlock()
		_ = ws.Close()
	}()

	// Send initial state snapshot on connect
	initialMsg := map[string]any{
		"type":  "state",
		"state": s.Snapshot(),
	}
	_ = client.sendJSON(initialMsg)

	// Listen for incoming commands
	for {
		var action ControlAction
		if err := websocket.JSON.Receive(ws, &action); err != nil {
			break
		}

		if action.Action != "" {
			if strings.EqualFold(strings.TrimSpace(action.Action), "get_state") {
				_ = client.sendJSON(map[string]any{
					"type":  "state",
					"state": s.Snapshot(),
				})
				continue
			}
			s.ExecuteControl(action)
		}
	}
}

func (s *Server) handleSSE(w http.ResponseWriter, r *http.Request) {
	s.writeCORS(w)
	if !s.isAuthorized(r) {
		s.writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "Streaming unsupported", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	ch := make(chan []byte, 16)
	s.sseClientsMu.Lock()
	s.sseClients[ch] = true
	s.sseClientsMu.Unlock()

	defer func() {
		s.sseClientsMu.Lock()
		delete(s.sseClients, ch)
		s.sseClientsMu.Unlock()
	}()

	// Send initial state
	snap := s.Snapshot()
	initData, _ := json.Marshal(map[string]any{
		"type":  "state",
		"state": snap,
	})
	_, _ = fmt.Fprintf(w, "data: %s\n\n", initData)
	flusher.Flush()

	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
			_, _ = fmt.Fprintf(w, ": heartbeat\n\n")
			flusher.Flush()
		case data, ok := <-ch:
			if !ok {
				return
			}
			_, _ = fmt.Fprintf(w, "data: %s\n\n", data)
			flusher.Flush()
		}
	}
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		s.writeCORS(w)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	s.writeCORS(w)
	if !s.isAuthorized(r) {
		s.writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	snap := s.Snapshot()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(snap)
}

func (s *Server) handleControl(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		s.writeCORS(w)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	s.writeCORS(w)
	if !s.isAuthorized(r) {
		s.writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if r.Method != http.MethodPost {
		s.writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var action ControlAction
	if err := json.NewDecoder(r.Body).Decode(&action); err != nil {
		s.writeJSONError(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return
	}

	snap := s.ExecuteControl(action)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(snap)
}

func (s *Server) handleOverlayStyle(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		s.writeCORS(w)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	s.writeCORS(w)
	if !s.isAuthorized(r) {
		s.writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	if r.Method == http.MethodGet {
		s.mu.RLock()
		style := OverlayStyle{
			OverlayPosition:      s.cfg.WebServer.OverlayPosition,
			OverlayScale:         s.cfg.WebServer.OverlayScale,
			OverlayDisplayMode:   s.cfg.WebServer.OverlayDisplayMode,
			OverlayAccentColor:   s.cfg.WebServer.OverlayAccentColor,
			OverlayBgOpacity:     s.cfg.WebServer.OverlayBgOpacity,
			OverlayShowThumbnail: s.cfg.WebServer.OverlayShowThumbnail,
			OverlayShowRequester: s.cfg.WebServer.OverlayShowRequester,
			OverlayShowProgress:  s.cfg.WebServer.OverlayShowProgress,
			OverlayCustomCSS:     s.cfg.WebServer.OverlayCustomCSS,
		}
		s.mu.RUnlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(style)
		return
	}

	if r.Method == http.MethodPost {
		var style OverlayStyle
		if err := json.NewDecoder(r.Body).Decode(&style); err != nil {
			s.writeJSONError(w, http.StatusBadRequest, "invalid json: "+err.Error())
			return
		}

		s.mu.Lock()
		if style.OverlayPosition != "" {
			s.cfg.WebServer.OverlayPosition = style.OverlayPosition
		}
		if style.OverlayScale > 0 {
			s.cfg.WebServer.OverlayScale = style.OverlayScale
		}
		if style.OverlayDisplayMode != "" {
			s.cfg.WebServer.OverlayDisplayMode = style.OverlayDisplayMode
		}
		if style.OverlayAccentColor != "" {
			s.cfg.WebServer.OverlayAccentColor = style.OverlayAccentColor
		}
		if style.OverlayBgOpacity > 0 {
			s.cfg.WebServer.OverlayBgOpacity = style.OverlayBgOpacity
		}
		s.cfg.WebServer.OverlayShowThumbnail = style.OverlayShowThumbnail
		s.cfg.WebServer.OverlayShowRequester = style.OverlayShowRequester
		s.cfg.WebServer.OverlayShowProgress = style.OverlayShowProgress
		s.cfg.WebServer.OverlayCustomCSS = style.OverlayCustomCSS
		_ = s.cfg.Save()

		updatedStyle := OverlayStyle{
			OverlayPosition:      s.cfg.WebServer.OverlayPosition,
			OverlayScale:         s.cfg.WebServer.OverlayScale,
			OverlayDisplayMode:   s.cfg.WebServer.OverlayDisplayMode,
			OverlayAccentColor:   s.cfg.WebServer.OverlayAccentColor,
			OverlayBgOpacity:     s.cfg.WebServer.OverlayBgOpacity,
			OverlayShowThumbnail: s.cfg.WebServer.OverlayShowThumbnail,
			OverlayShowRequester: s.cfg.WebServer.OverlayShowRequester,
			OverlayShowProgress:  s.cfg.WebServer.OverlayShowProgress,
			OverlayCustomCSS:     s.cfg.WebServer.OverlayCustomCSS,
		}
		s.mu.Unlock()

		// Broadcast reload_style to all connected clients
		s.broadcastJSON(map[string]any{
			"type":  "reload_style",
			"style": updatedStyle,
		})

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(updatedStyle)
		return
	}

	s.writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
}

func (s *Server) handleOverlayTest(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		s.writeCORS(w)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	s.writeCORS(w)
	if !s.isAuthorized(r) {
		s.writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	s.BroadcastTestAlert()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"success": true,
		"message": "Test alert broadcasted",
	})
}

func (s *Server) handleNowPlaying(w http.ResponseWriter, r *http.Request) {
	if !s.isAuthorized(r) {
		s.writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write([]byte(nowPlayingOverlayHTML))
}

func (s *Server) handleDesigner(w http.ResponseWriter, r *http.Request) {
	if !s.isAuthorized(r) {
		s.writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write([]byte(overlayDesignerHTML))
}

func (s *Server) handleRoot(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	http.Redirect(w, r, "/overlay/designer", http.StatusFound)
}
