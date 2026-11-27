package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mrpoundsign/CrowdDJ/internal/config"
	"github.com/mrpoundsign/CrowdDJ/internal/secrets"
)

const (
	TwitchDeviceEndpoint = "https://id.twitch.tv/oauth2/device"
	TwitchTokenEndpoint  = "https://id.twitch.tv/oauth2/token"
	TwitchUsersEndpoint  = "https://api.twitch.tv/helix/users"

	SecretTwitchAccessToken  = "twitch_access_token"
	SecretTwitchRefreshToken = "twitch_refresh_token"
	SecretTwitchTokenExpiry  = "twitch_token_expiry"
	SecretTwitchUserID       = "twitch_user_id"
	SecretTwitchUserLogin    = "twitch_user_login"
	SecretTwitchDisplayName  = "twitch_display_name"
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

// OAuthManager manages Twitch Device Code flow, token refreshing, and OS keyring persistence.
type OAuthManager struct {
	mu             sync.RWMutex
	clientID       string
	deviceEndpoint string
	tokenEndpoint  string
	usersEndpoint  string
	httpClient     *http.Client
	store          secrets.Store
}

// NewOAuthManager creates a new OAuthManager backed by the OS keyring store.
func NewOAuthManager(clientID string, store secrets.Store) *OAuthManager {
	if clientID == "" {
		clientID = config.DefaultTwitchClientID
	}
	if store == nil {
		store = secrets.NewKeyringStore(secrets.ServiceName)
	}
	return &OAuthManager{
		clientID:       clientID,
		deviceEndpoint: TwitchDeviceEndpoint,
		tokenEndpoint:  TwitchTokenEndpoint,
		usersEndpoint:  TwitchUsersEndpoint,
		httpClient:     &http.Client{Timeout: 15 * time.Second},
		store:          store,
	}
}

// SetClientID updates the Twitch Client ID.
func (m *OAuthManager) SetClientID(clientID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if clientID != "" {
		m.clientID = clientID
	}
}

// ClientID returns the current Twitch Client ID.
func (m *OAuthManager) ClientID() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.clientID
}

// HasToken reports whether an access token is present in the secret store.
func (m *OAuthManager) HasToken() bool {
	tok, err := m.store.Get(SecretTwitchAccessToken)
	return err == nil && tok != ""
}

// StoredUser returns the cached user ID, login, and display name from the secret store.
func (m *OAuthManager) StoredUser() (userID, login, displayName string) {
	userID, _ = m.store.Get(SecretTwitchUserID)
	login, _ = m.store.Get(SecretTwitchUserLogin)
	displayName, _ = m.store.Get(SecretTwitchDisplayName)
	return userID, login, displayName
}

// SaveTokens saves the access token, refresh token, and expiry timestamp into the secret store.
func (m *OAuthManager) SaveTokens(tokens *TokenResponse) error {
	if tokens == nil || tokens.AccessToken == "" {
		return errors.New("empty tokens cannot be saved")
	}
	if err := m.store.Set(SecretTwitchAccessToken, tokens.AccessToken); err != nil {
		return fmt.Errorf("save access token: %w", err)
	}
	if tokens.RefreshToken != "" {
		if err := m.store.Set(SecretTwitchRefreshToken, tokens.RefreshToken); err != nil {
			return fmt.Errorf("save refresh token: %w", err)
		}
	}
	if tokens.ExpiresIn > 0 {
		expiryUnix := time.Now().Add(time.Duration(tokens.ExpiresIn) * time.Second).Unix()
		_ = m.store.Set(SecretTwitchTokenExpiry, strconv.FormatInt(expiryUnix, 10))
	}
	return nil
}

// ClearTokens removes all stored Twitch credentials from the OS keyring.
func (m *OAuthManager) ClearTokens() error {
	_ = m.store.Delete(SecretTwitchAccessToken)
	_ = m.store.Delete(SecretTwitchRefreshToken)
	_ = m.store.Delete(SecretTwitchTokenExpiry)
	_ = m.store.Delete(SecretTwitchUserID)
	_ = m.store.Delete(SecretTwitchUserLogin)
	_ = m.store.Delete(SecretTwitchDisplayName)
	return nil
}

// ForceRefreshAccessToken unconditionally exchanges the stored refresh token for a new access token.
func (m *OAuthManager) ForceRefreshAccessToken(ctx context.Context) (string, error) {
	refreshTok, err := m.store.Get(SecretTwitchRefreshToken)
	if err != nil || refreshTok == "" {
		return "", errors.New("no Twitch refresh token stored; OAuth re-authorization required")
	}
	refreshed, err := m.RefreshToken(ctx, refreshTok)
	if err != nil {
		return "", err
	}
	return refreshed.AccessToken, nil
}

// GetValidAccessToken returns a valid access token from the keyring, refreshing automatically if near expiry.
func (m *OAuthManager) GetValidAccessToken(ctx context.Context) (string, error) {
	accessTok, err := m.store.Get(SecretTwitchAccessToken)
	if err != nil || accessTok == "" {
		return "", errors.New("no Twitch access token stored; OAuth authorization required")
	}

	expiryStr, err := m.store.Get(SecretTwitchTokenExpiry)
	if err == nil && expiryStr != "" {
		if expUnix, parseErr := strconv.ParseInt(expiryStr, 10, 64); parseErr == nil {
			expiryTime := time.Unix(expUnix, 0)
			untilExpiry := time.Until(expiryTime)
			if untilExpiry < 5*time.Minute {
				refreshTok, rErr := m.store.Get(SecretTwitchRefreshToken)
				if rErr == nil && refreshTok != "" {
					if refreshed, refErr := m.RefreshToken(ctx, refreshTok); refErr == nil {
						return refreshed.AccessToken, nil
					} else if untilExpiry <= 0 {
						return "", fmt.Errorf("twitch access token expired and refresh failed: %w", refErr)
					}
				} else if untilExpiry <= 0 {
					return "", errors.New("twitch access token expired and no refresh token is available")
				}
			}
		}
	}

	return accessTok, nil
}

// RequestDeviceCode initiates RFC 8628 device code flow.
func (m *OAuthManager) RequestDeviceCode(ctx context.Context, scopes []string) (*DeviceCodeResponse, error) {
	m.mu.RLock()
	cID := m.clientID
	endpoint := m.deviceEndpoint
	client := m.httpClient
	m.mu.RUnlock()

	if len(scopes) == 0 {
		scopes = DefaultTwitchScopes
	}

	data := url.Values{
		"client_id": {cID},
		"scopes":    {strings.Join(scopes, " ")},
	}

	req, err := http.NewRequestWithContext(ctx, "POST", endpoint, strings.NewReader(data.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request device code: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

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

// PollToken continuously polls Twitch's token endpoint until the user authorizes or context expires,
// and saves the resulting tokens into the OS keyring.
func (m *OAuthManager) PollToken(ctx context.Context, deviceCode string, interval int) (*TokenResponse, error) {
	m.mu.RLock()
	cID := m.clientID
	endpoint := m.tokenEndpoint
	client := m.httpClient
	m.mu.RUnlock()

	if interval < 1 {
		interval = 5
	}
	ticker := time.NewTicker(time.Duration(interval) * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ticker.C:
			data := url.Values{
				"client_id":   {cID},
				"scopes":      {strings.Join(DefaultTwitchScopes, " ")},
				"device_code": {deviceCode},
				"grant_type":  {"urn:ietf:params:oauth:grant-type:device_code"},
			}

			req, err := http.NewRequestWithContext(ctx, "POST", endpoint, strings.NewReader(data.Encode()))
			if err != nil {
				return nil, err
			}
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

			resp, err := client.Do(req)
			if err != nil {
				continue
			}

			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()

			if resp.StatusCode == http.StatusOK {
				var tResp TokenResponse
				if err := json.Unmarshal(body, &tResp); err == nil && tResp.AccessToken != "" {
					if saveErr := m.SaveTokens(&tResp); saveErr != nil {
						return &tResp, saveErr
					}
					_, _, _, _ = m.FetchAuthenticatedUser(ctx)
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

// RefreshToken exchanges a refresh token for a new access token and stores it in the OS keyring.
func (m *OAuthManager) RefreshToken(ctx context.Context, refreshToken string) (*TokenResponse, error) {
	m.mu.RLock()
	cID := m.clientID
	endpoint := m.tokenEndpoint
	client := m.httpClient
	m.mu.RUnlock()

	data := url.Values{
		"client_id":     {cID},
		"grant_type":    {"refresh_token"},
		"refresh_token": {refreshToken},
	}

	req, err := http.NewRequestWithContext(ctx, "POST", endpoint, strings.NewReader(data.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("refresh token: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnauthorized {
			_ = m.ClearTokens()
		}
		return nil, fmt.Errorf("refresh token failed (%d): %s", resp.StatusCode, string(body))
	}

	var tResp TokenResponse
	if err := json.Unmarshal(body, &tResp); err != nil {
		return nil, err
	}
	_ = m.SaveTokens(&tResp)
	return &tResp, nil
}

// FetchAuthenticatedUser fetches the authenticated user's profile and saves it in the secret store.
func (m *OAuthManager) FetchAuthenticatedUser(ctx context.Context) (userID, login, displayName string, err error) {
	tok, err := m.store.Get(SecretTwitchAccessToken)
	if err != nil || tok == "" {
		return "", "", "", errors.New("no access token stored")
	}

	m.mu.RLock()
	cID := m.clientID
	endpoint := m.usersEndpoint
	client := m.httpClient
	m.mu.RUnlock()

	req, err := http.NewRequestWithContext(ctx, "GET", endpoint, nil)
	if err != nil {
		return "", "", "", err
	}
	cleanToken := strings.TrimPrefix(tok, "oauth:")
	req.Header.Set("Client-Id", cID)
	req.Header.Set("Authorization", "Bearer "+cleanToken)

	resp, err := client.Do(req)
	if err != nil {
		return "", "", "", fmt.Errorf("fetch user info: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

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
	_ = m.store.Set(SecretTwitchUserID, u.ID)
	_ = m.store.Set(SecretTwitchUserLogin, u.Login)
	_ = m.store.Set(SecretTwitchDisplayName, u.DisplayName)

	return u.ID, u.Login, u.DisplayName, nil
}
