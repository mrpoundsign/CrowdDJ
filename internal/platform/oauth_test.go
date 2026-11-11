package platform

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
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

	// Direct check against server logic
	req, _ := http.NewRequestWithContext(context.Background(), "GET", server.URL, nil)
	req.Header.Set("Client-Id", "test-client")
	req.Header.Set("Authorization", "Bearer mocktoken")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("mock request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Errorf("expected 200, got %d", resp.StatusCode)
	}
}
