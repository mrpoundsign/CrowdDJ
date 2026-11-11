package platform

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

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
