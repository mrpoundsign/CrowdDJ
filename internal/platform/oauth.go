package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	TwitchDeviceEndpoint = "https://id.twitch.tv/oauth2/device"
	TwitchTokenEndpoint  = "https://id.twitch.tv/oauth2/token"
	TwitchUsersEndpoint  = "https://api.twitch.tv/helix/users"
)

// DefaultTwitchScopes for CrowdDJ song requests, chat replies, and channel points redemptions.
var DefaultTwitchScopes = []string{
	"user:read:chat",
	"user:write:chat",
	"channel:read:redemptions",
	"chat:read",
	"chat:edit",
}

// DeviceCodeResponse holds the response from Twitch's RFC 8628 device authorization endpoint.
type DeviceCodeResponse struct {
	DeviceCode      string `json:"device_code"`
	UserCode        string `json:"user_code"`
	VerificationURI string `json:"verification_uri"`
	ExpiresIn       int    `json:"expires_in"`
	Interval        int    `json:"interval"`
}

// TokenResponse represents the OAuth token response from Twitch.
type TokenResponse struct {
	AccessToken  string   `json:"access_token"`
	RefreshToken string   `json:"refresh_token"`
	ExpiresIn    int      `json:"expires_in"`
	TokenType    string   `json:"token_type"`
	Scope        []string `json:"scope"`
	Message      string   `json:"message,omitempty"`
	Status       int      `json:"status,omitempty"`
}

// RequestDeviceCode initiates RFC 8628 device code flow.
func RequestDeviceCode(ctx context.Context, clientID string, scopes []string) (*DeviceCodeResponse, error) {
	if clientID == "" {
		return nil, errors.New("client ID cannot be empty")
	}
	if len(scopes) == 0 {
		scopes = DefaultTwitchScopes
	}

	data := url.Values{
		"client_id": {clientID},
		"scopes":    {strings.Join(scopes, " ")},
	}

	req, err := http.NewRequestWithContext(ctx, "POST", TwitchDeviceEndpoint, strings.NewReader(data.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request device code: %w", err)
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("twitch returned status %d: %s", resp.StatusCode, string(body))
	}

	var dResp DeviceCodeResponse
	if err := json.Unmarshal(body, &dResp); err != nil {
		return nil, fmt.Errorf("parse device code response: %w", err)
	}
	if dResp.Interval <= 0 {
		dResp.Interval = 5
	}
	if dResp.ExpiresIn <= 0 {
		dResp.ExpiresIn = 1800
	}
	return &dResp, nil
}

// PollToken continuously polls Twitch's token endpoint until the user authorizes or context expires.
func PollToken(ctx context.Context, clientID, deviceCode string, interval int) (*TokenResponse, error) {
	if interval < 1 {
		interval = 5
	}
	ticker := time.NewTicker(time.Duration(interval) * time.Second)
	defer ticker.Stop()

	client := &http.Client{Timeout: 10 * time.Second}

	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ticker.C:
			data := url.Values{
				"client_id":   {clientID},
				"scopes":      {strings.Join(DefaultTwitchScopes, " ")},
				"device_code": {deviceCode},
				"grant_type":  {"urn:ietf:params:oauth:grant-type:device_code"},
			}

			req, err := http.NewRequestWithContext(ctx, "POST", TwitchTokenEndpoint, strings.NewReader(data.Encode()))
			if err != nil {
				return nil, err
			}
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

			resp, err := client.Do(req)
			if err != nil {
				continue // retry next tick
			}

			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()

			if resp.StatusCode == http.StatusOK {
				var tResp TokenResponse
				if err := json.Unmarshal(body, &tResp); err == nil && tResp.AccessToken != "" {
					return &tResp, nil
				}
			}

			var errResp struct {
				Message string `json:"message"`
				Status  int    `json:"status"`
			}
			if err := json.Unmarshal(body, &errResp); err == nil {
				msg := strings.ToLower(errResp.Message)
				if strings.Contains(msg, "authorization_pending") {
					continue
				}
				if strings.Contains(msg, "slow_down") {
					ticker.Reset(time.Duration(interval+5) * time.Second)
					continue
				}
				if strings.Contains(msg, "expired_token") || strings.Contains(msg, "access_denied") {
					return nil, errors.New(errResp.Message)
				}
			}
		}
	}
}

// FetchAuthenticatedUser returns the user login and display name for a Twitch access token.
func FetchAuthenticatedUser(ctx context.Context, clientID, token string) (userID, login, displayName string, err error) {
	req, err := http.NewRequestWithContext(ctx, "GET", TwitchUsersEndpoint, nil)
	if err != nil {
		return "", "", "", err
	}
	cleanToken := strings.TrimPrefix(token, "oauth:")
	req.Header.Set("Client-Id", clientID)
	req.Header.Set("Authorization", "Bearer "+cleanToken)

	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", "", "", fmt.Errorf("fetch user info: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return "", "", "", fmt.Errorf("users endpoint status %d: %s", resp.StatusCode, string(body))
	}

	var root struct {
		Data []struct {
			ID          string `json:"id"`
			Login       string `json:"login"`
			DisplayName string `json:"display_name"`
		} `json:"data"`
	}

	if err := json.NewDecoder(resp.Body).Decode(&root); err != nil {
		return "", "", "", fmt.Errorf("parse user response: %w", err)
	}
	if len(root.Data) == 0 {
		return "", "", "", errors.New("no user data returned")
	}

	u := root.Data[0]
	return u.ID, u.Login, u.DisplayName, nil
}
