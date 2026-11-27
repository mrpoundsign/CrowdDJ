package platform

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mrpoundsign/CrowdDJ/internal/config"
	"github.com/mrpoundsign/CrowdDJ/internal/media"
	"github.com/mrpoundsign/CrowdDJ/internal/queue"
	"github.com/mrpoundsign/CrowdDJ/internal/secrets"
)

type twitchStatusEvent struct {
	status    string
	connected bool
}

func newTestTwitchClient(t *testing.T, store secrets.Store, ircAddr string, baseDelay, maxDelay time.Duration) *TwitchClient {
	t.Helper()
	cfg := config.DefaultConfig()
	qm := queue.NewManager(cfg)
	vs := queue.NewVoteSkip()
	proc := NewCommandProcessor(cfg, qm, vs, media.NewMockResolver())
	oauthMgr := NewOAuthManager("test-client", store)
	return &TwitchClient{
		cfg:            cfg,
		processor:      proc,
		oauthMgr:       oauthMgr,
		ircAddress:     ircAddr,
		baseRetryDelay: baseDelay,
		maxRetryDelay:  maxDelay,
	}
}

func startMockIRCServer(t *testing.T, handler func(connIndex int, passLine string, conn net.Conn)) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen mock irc: %v", err)
	}

	var wg sync.WaitGroup
	var connCount atomic.Int32

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			idx := int(connCount.Add(1))
			wg.Add(1)
			go func(c net.Conn, connIdx int) {
				defer wg.Done()
				defer func() { _ = c.Close() }()

				reader := bufio.NewReader(c)
				var passLine string
				for {
					line, readErr := reader.ReadString('\n')
					if readErr != nil {
						return
					}
					trimmed := strings.TrimSpace(line)
					if strings.HasPrefix(trimmed, "PASS ") {
						passLine = trimmed
					}
					if strings.HasPrefix(trimmed, "NICK ") {
						break
					}
				}
				handler(connIdx, passLine, c)
			}(conn, idx)
		}
	}()

	t.Cleanup(func() {
		_ = ln.Close()
		wg.Wait()
	})

	return ln.Addr().String()
}

func TestTwitchClientReconnectsAndRefreshesOnAuthFailure(t *testing.T) {
	var refreshCalls atomic.Int32
	oauthServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		refreshCalls.Add(1)
		_ = json.NewEncoder(w).Encode(TokenResponse{
			AccessToken:  "fresh-token",
			RefreshToken: "fresh-refresh",
			ExpiresIn:    3600,
		})
	}))
	defer oauthServer.Close()

	store := secrets.NewMemoryStore()
	_ = store.Set(SecretTwitchAccessToken, "stale-token")
	_ = store.Set(SecretTwitchRefreshToken, "old-refresh")
	// Set expiry in the future so initial Connect uses stale-token and only refreshes after auth failure.
	_ = store.Set(SecretTwitchTokenExpiry, strconv.FormatInt(time.Now().Add(1*time.Hour).Unix(), 10))
	_ = store.Set(SecretTwitchUserLogin, "testuser")

	var mu sync.Mutex
	var passLines []string

	connectedCh := make(chan struct{}, 1)
	ircAddr := startMockIRCServer(t, func(connIdx int, passLine string, conn net.Conn) {
		mu.Lock()
		passLines = append(passLines, passLine)
		mu.Unlock()

		if connIdx == 1 {
			_, _ = io.WriteString(conn, ":tmi.twitch.tv NOTICE * :Login authentication failed\r\n")
			return
		}

		_, _ = io.WriteString(conn, ":tmi.twitch.tv 001 testuser :Welcome, GLHF!\r\n")
		// Hold socket open until client disconnects or test ends.
		_, _ = io.Copy(io.Discard, conn)
	})

	tc := newTestTwitchClient(t, store, ircAddr, 20*time.Millisecond, 80*time.Millisecond)
	tc.oauthMgr.tokenEndpoint = oauthServer.URL
	tc.SetStatusCallback(func(_ string, connected bool) {
		if connected {
			select {
			case connectedCh <- struct{}{}:
			default:
			}
		}
	})

	if err := tc.Connect(context.Background(), "testchan"); err != nil {
		t.Fatalf("Connect failed: %v", err)
	}
	defer tc.Disconnect()

	select {
	case <-connectedCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for TwitchClient to reconnect with refreshed token")
	}

	if !tc.IsConnected() {
		t.Fatal("expected IsConnected() to be true after reconnect")
	}
	if refreshCalls.Load() != 1 {
		t.Fatalf("expected 1 OAuth refresh call, got %d", refreshCalls.Load())
	}

	mu.Lock()
	gotPasses := append([]string(nil), passLines...)
	mu.Unlock()

	if len(gotPasses) != 2 || gotPasses[0] != "PASS oauth:stale-token" || gotPasses[1] != "PASS oauth:fresh-token" {
		t.Fatalf("unexpected PASS sequence: %v", gotPasses)
	}
}

func TestTwitchClientRefreshesTokenOnServerReconnect(t *testing.T) {
	var refreshCalls atomic.Int32
	oauthServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		refreshCalls.Add(1)
		_ = json.NewEncoder(w).Encode(TokenResponse{
			AccessToken:  "refreshed-token",
			RefreshToken: "refreshed-refresh",
			ExpiresIn:    3600,
		})
	}))
	defer oauthServer.Close()

	store := secrets.NewMemoryStore()
	_ = store.Set(SecretTwitchAccessToken, "initial-token")
	_ = store.Set(SecretTwitchRefreshToken, "initial-refresh")
	_ = store.Set(SecretTwitchTokenExpiry, strconv.FormatInt(time.Now().Add(1*time.Hour).Unix(), 10))
	_ = store.Set(SecretTwitchUserLogin, "testuser")

	var mu sync.Mutex
	var passLines []string

	conn1Ready := make(chan net.Conn, 1)
	connectedCh := make(chan struct{}, 4)

	ircAddr := startMockIRCServer(t, func(connIdx int, passLine string, conn net.Conn) {
		mu.Lock()
		passLines = append(passLines, passLine)
		mu.Unlock()

		_, _ = io.WriteString(conn, ":tmi.twitch.tv 001 testuser :Welcome, GLHF!\r\n")
		if connIdx == 1 {
			conn1Ready <- conn
		}
		_, _ = io.Copy(io.Discard, conn)
	})

	tc := newTestTwitchClient(t, store, ircAddr, 20*time.Millisecond, 80*time.Millisecond)
	tc.oauthMgr.tokenEndpoint = oauthServer.URL
	tc.SetStatusCallback(func(_ string, connected bool) {
		if connected {
			connectedCh <- struct{}{}
		}
	})

	if err := tc.Connect(context.Background(), "testchan"); err != nil {
		t.Fatalf("Connect failed: %v", err)
	}
	defer tc.Disconnect()

	// Wait for initial connect.
	select {
	case <-connectedCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for initial Twitch connect")
	}

	var firstConn net.Conn
	select {
	case firstConn = <-conn1Ready:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for first server connection")
	}

	// Expire token before server requests RECONNECT.
	_ = store.Set(SecretTwitchTokenExpiry, strconv.FormatInt(time.Now().Add(-1*time.Minute).Unix(), 10))
	_, _ = io.WriteString(firstConn, ":tmi.twitch.tv RECONNECT\r\n")

	// Wait for second connect after RECONNECT.
	select {
	case <-connectedCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for Twitch reconnect after RECONNECT")
	}

	if refreshCalls.Load() != 1 {
		t.Fatalf("expected 1 OAuth refresh call on RECONNECT, got %d", refreshCalls.Load())
	}

	mu.Lock()
	gotPasses := append([]string(nil), passLines...)
	mu.Unlock()

	if len(gotPasses) != 2 || gotPasses[0] != "PASS oauth:initial-token" || gotPasses[1] != "PASS oauth:refreshed-token" {
		t.Fatalf("unexpected PASS sequence across RECONNECT: %v", gotPasses)
	}
}

func TestTwitchClientDisconnectStopsReconnectLoop(t *testing.T) {
	store := secrets.NewMemoryStore()
	_ = store.Set(SecretTwitchAccessToken, "stale-token")
	_ = store.Set(SecretTwitchRefreshToken, "old-refresh")
	_ = store.Set(SecretTwitchTokenExpiry, strconv.FormatInt(time.Now().Add(1*time.Hour).Unix(), 10))
	_ = store.Set(SecretTwitchUserLogin, "testuser")

	// Mock OAuth server returns 500 after initial auth failure so subsequent retries stay fast and offline.
	oauthServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "temporarily unavailable", http.StatusInternalServerError)
	}))
	defer oauthServer.Close()

	ircAddr := startMockIRCServer(t, func(_ int, _ string, conn net.Conn) {
		_, _ = io.WriteString(conn, ":tmi.twitch.tv NOTICE * :Login authentication failed\r\n")
	})

	tc := newTestTwitchClient(t, store, ircAddr, 120*time.Millisecond, 240*time.Millisecond)
	tc.oauthMgr.tokenEndpoint = oauthServer.URL

	reconnectingCh := make(chan struct{}, 1)
	var mu sync.Mutex
	var events []twitchStatusEvent
	var disconnectIdx = -1

	tc.SetStatusCallback(func(status string, connected bool) {
		mu.Lock()
		events = append(events, twitchStatusEvent{status: status, connected: connected})
		if status == "Disconnected" && !connected {
			disconnectIdx = len(events) - 1
		}
		mu.Unlock()

		if strings.Contains(status, "reconnecting in") {
			select {
			case reconnectingCh <- struct{}{}:
			default:
			}
		}
	})

	if err := tc.Connect(context.Background(), "testchan"); err != nil {
		t.Fatalf("Connect failed: %v", err)
	}

	select {
	case <-reconnectingCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for reconnect status callback")
	}

	tc.Disconnect()

	if tc.IsRunning() {
		t.Fatal("expected IsRunning() to be false after Disconnect")
	}
	if tc.IsConnected() {
		t.Fatal("expected IsConnected() to be false after Disconnect")
	}

	// Wait longer than maxRetryDelay to confirm no stray reconnect callbacks fire.
	time.Sleep(350 * time.Millisecond)

	mu.Lock()
	defer mu.Unlock()
	if disconnectIdx < 0 {
		t.Fatalf("expected Disconnected status event, got %+v", events)
	}
	if disconnectIdx != len(events)-1 {
		t.Fatalf("expected no status events after Disconnected, got trailing events: %+v", events[disconnectIdx+1:])
	}
}
