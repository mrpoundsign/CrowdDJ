package platform

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mrpoundsign/CrowdDJ/internal/secrets"
)

func TestOAuthDeviceCodeSerialization(t *testing.T) {
	dResp := DeviceCodeResponse{
		DeviceCode:      "dev-12345",
		UserCode:        "WXYZ-9876",
		VerificationURI: "https://www.twitch.tv/activate",
		ExpiresIn:       1800,
		Interval:        5,
	}

	data, err := json.Marshal(dResp)
	if err != nil {
		t.Fatalf("failed to marshal device code: %v", err)
	}

	var parsed DeviceCodeResponse
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatalf("failed to unmarshal device code: %v", err)
	}

	if parsed.UserCode != "WXYZ-9876" {
		t.Errorf("expected user code WXYZ-9876, got %s", parsed.UserCode)
	}
}

func TestOAuthManagerSecretStore(t *testing.T) {
	store := secrets.NewMemoryStore()
	mgr := NewOAuthManager("r5h2v3jra521oxub4np3z6268zlvhl", store)

	if mgr.HasToken() {
		t.Fatalf("expected HasToken false initially")
	}

	err := mgr.SaveTokens(&TokenResponse{
		AccessToken:  "access-abc",
		RefreshToken: "refresh-xyz",
		ExpiresIn:    3600,
	})
	if err != nil {
		t.Fatalf("unexpected error saving tokens: %v", err)
	}

	if !mgr.HasToken() {
		t.Fatalf("expected HasToken true after SaveTokens")
	}

	tok, err := mgr.GetValidAccessToken(context.Background())
	if err != nil || tok != "access-abc" {
		t.Fatalf("expected access-abc, got %q, err=%v", tok, err)
	}

	_ = mgr.ClearTokens()
	if mgr.HasToken() {
		t.Fatalf("expected HasToken false after ClearTokens")
	}
}

func TestFetchAuthenticatedUserMock(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Client-Id") != "test-client" {
			http.Error(w, "missing client id", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]any{
				{
					"id":           "123456",
					"login":        "testbroadcaster",
					"display_name": "TestBroadcaster",
				},
			},
		})
	}))
	defer server.Close()

	store := secrets.NewMemoryStore()
	mgr := NewOAuthManager("test-client", store)
	mgr.usersEndpoint = server.URL
	_ = mgr.SaveTokens(&TokenResponse{AccessToken: "mocktoken"})

	uID, login, disp, err := mgr.FetchAuthenticatedUser(context.Background())
	if err != nil {
		t.Fatalf("unexpected error fetching user: %v", err)
	}
	if uID != "123456" || login != "testbroadcaster" || disp != "TestBroadcaster" {
		t.Errorf("unexpected user details: %s, %s, %s", uID, login, disp)
	}

	storedID, storedLogin, storedDisp := mgr.StoredUser()
	if storedID != "123456" || storedLogin != "testbroadcaster" || storedDisp != "TestBroadcaster" {
		t.Errorf("expected stored user details in keyring store, got %s, %s, %s", storedID, storedLogin, storedDisp)
	}
}

func TestOAuthGetValidAccessTokenRefreshesWhenExpired(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_ = r.ParseForm()
		if r.Form.Get("grant_type") != "refresh_token" || r.Form.Get("refresh_token") != "old-refresh" {
			http.Error(w, "bad refresh request", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(TokenResponse{
			AccessToken:  "fresh-access",
			RefreshToken: "fresh-refresh",
			ExpiresIn:    3600,
		})
	}))
	defer server.Close()

	store := secrets.NewMemoryStore()
	mgr := NewOAuthManager("test-client", store)
	mgr.tokenEndpoint = server.URL

	_ = store.Set(SecretTwitchAccessToken, "expired-access")
	_ = store.Set(SecretTwitchRefreshToken, "old-refresh")
	_ = store.Set(SecretTwitchTokenExpiry, strconv.FormatInt(time.Now().Add(-1*time.Minute).Unix(), 10))

	tok, err := mgr.GetValidAccessToken(context.Background())
	if err != nil {
		t.Fatalf("unexpected error refreshing expired token: %v", err)
	}
	if tok != "fresh-access" {
		t.Fatalf("expected fresh-access, got %q", tok)
	}
	if calls.Load() != 1 {
		t.Fatalf("expected 1 refresh call, got %d", calls.Load())
	}
}

func TestOAuthGetValidAccessTokenReturnsErrorWhenExpiredAndRefreshFails(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "upstream failure", http.StatusInternalServerError)
	}))
	defer server.Close()

	store := secrets.NewMemoryStore()
	mgr := NewOAuthManager("test-client", store)
	mgr.tokenEndpoint = server.URL

	_ = store.Set(SecretTwitchAccessToken, "expired-access")
	_ = store.Set(SecretTwitchRefreshToken, "old-refresh")
	_ = store.Set(SecretTwitchTokenExpiry, strconv.FormatInt(time.Now().Add(-1*time.Minute).Unix(), 10))

	tok, err := mgr.GetValidAccessToken(context.Background())
	if err == nil {
		t.Fatalf("expected error when expired and refresh returns 500, got token %q", tok)
	}
	if !mgr.HasToken() {
		t.Fatalf("expected transient 500 failure not to wipe stored tokens")
	}

	// Token near expiry (2 minutes remaining) should still fall back to existing token on transient 500.
	_ = store.Set(SecretTwitchTokenExpiry, strconv.FormatInt(time.Now().Add(2*time.Minute).Unix(), 10))
	tok, err = mgr.GetValidAccessToken(context.Background())
	if err != nil || tok != "expired-access" {
		t.Fatalf("expected fallback to unexpired token on transient 500, got tok=%q err=%v", tok, err)
	}
}

func TestOAuthForceRefreshAccessToken(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_ = json.NewEncoder(w).Encode(TokenResponse{
			AccessToken:  "forced-access",
			RefreshToken: "forced-refresh",
			ExpiresIn:    3600,
		})
	}))
	defer server.Close()

	store := secrets.NewMemoryStore()
	mgr := NewOAuthManager("test-client", store)
	mgr.tokenEndpoint = server.URL

	_ = mgr.SaveTokens(&TokenResponse{
		AccessToken:  "still-valid-access",
		RefreshToken: "initial-refresh",
		ExpiresIn:    3600,
	})

	tok, err := mgr.ForceRefreshAccessToken(context.Background())
	if err != nil {
		t.Fatalf("unexpected error force-refreshing token: %v", err)
	}
	if tok != "forced-access" {
		t.Fatalf("expected forced-access, got %q", tok)
	}
	if calls.Load() != 1 {
		t.Fatalf("expected 1 refresh call, got %d", calls.Load())
	}

	storedRefresh, _ := store.Get(SecretTwitchRefreshToken)
	if storedRefresh != "forced-refresh" {
		t.Fatalf("expected persisted refresh token forced-refresh, got %q", storedRefresh)
	}
}
