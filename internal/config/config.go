package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// RequestMode options
const (
	RequestModeFree   = "free"
	RequestModePoints = "points"
	RequestModeBoth   = "both"
)

// UserLevel role hierarchy
const (
	UserLevelEveryone    = "everyone"
	UserLevelRegular     = "regular"
	UserLevelSubscriber  = "subscriber"
	UserLevelVIP         = "vip"
	UserLevelModerator   = "moderator"
	UserLevelBroadcaster = "broadcaster"
)

// AutoFilterLevel thresholds
const (
	AutoFilterOff    = "off"
	AutoFilterLow    = "low" // 65%+ rating, 5k+ views
	AutoFilterMedium = "medium"
	AutoFilterHigh   = "high"
)

// DefaultWebSocketHost and DefaultWebSocketPort for local control & OBS overlay
const (
	DefaultWebSocketHost = "127.0.0.1"
	DefaultWebSocketPort = 8766
)

// AppID is the official reverse-DNS application identifier matching FyneApp.toml and TownCrier conventions.
const AppID = "com.github.mrpoundsign.crowddj"

// DefaultTwitchClientID provided by user.
const DefaultTwitchClientID = "r5h2v3jra521oxub4np3z6268zlvhl"

// WebServerConfig holds settings for the local HTTP / WebSocket / OBS Overlay server.
type WebServerConfig struct {
	Enabled              bool   `json:"enabled"`
	Host                 string `json:"host"`
	Port                 int    `json:"port"`
	AuthToken            string `json:"auth_token"`
	NowPlayingEnabled    bool   `json:"now_playing_enabled"`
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

// TwitchConfig holds settings for Twitch chat and EventSub integration.
// Sensitive OAuth tokens are stored in the system keyring via internal/secrets.
type TwitchConfig struct {
	Channel     string `json:"channel"`
	Enabled     bool   `json:"enabled"`
	ClientID    string `json:"client_id"`
	BotUser     string `json:"bot_user"`
	ReplyInChat bool   `json:"reply_in_chat"` // Requires OAuth
	RewardTitle string `json:"reward_title"`  // Channel Points custom reward title (e.g. "Song Request")
	RewardOnly  bool   `json:"reward_only"`
}

// Config represents all application and StreamElements MediaRequest-compatible settings.
type Config struct {
	mu sync.RWMutex `json:"-"`

	// General Requests
	AcceptingRequests    bool   `json:"accepting_requests"`
	RequestMode          string `json:"request_mode"`
	ApproveRequestsFirst bool   `json:"approve_requests_first"`

	// Queue & Limits
	QueueLimit             int `json:"queue_limit"`
	MaxFreeDurationMinutes int `json:"max_free_duration_minutes"`
	MaxFreeDurationSeconds int `json:"max_free_duration_seconds"`
	MaxFreeRequestsPerUser int `json:"max_free_requests_per_user"`
	MaxPaidRequestsPerUser int `json:"max_paid_requests_per_user"`

	// Backup Playlist
	BackupPlaylistURL  string   `json:"backup_playlist_url"`
	BackupPlaylistURLs []string `json:"backup_playlist_urls,omitempty"`
	ShuffleBackup      bool     `json:"shuffle_backup"`
	RequestsCutIn      bool     `json:"requests_cut_in"`

	// Chat & Loyalty
	LoyaltyCost        int    `json:"loyalty_cost"`
	SubscriberDiscount int    `json:"subscriber_discount"`
	MinimumUserLevel   string `json:"minimum_user_level"`
	ExemptUserLevel    string `json:"exempt_user_level"`
	EnableSkipVoting   bool   `json:"enable_skip_voting"`
	VotesRequired      int    `json:"votes_required"`

	// Player
	Autoplay           bool    `json:"autoplay"`
	DelayBetweenVideos int     `json:"delay_between_videos"`
	AudioDeviceID      string  `json:"audio_device_id"`
	AudioDeviceName    string  `json:"audio_device_name"`
	Volume             float32 `json:"volume"`

	// Content Filters
	LimitToMusic   bool     `json:"limit_to_music"`
	AutoFilter     string   `json:"auto_filter"`
	StreamLocation string   `json:"stream_location"`
	VideoBlacklist []string `json:"video_blacklist"`
	BannedTags     []string `json:"banned_tags"`
	BannedUsers    []string `json:"banned_users"`

	// Platform Integrations
	Twitch TwitchConfig `json:"twitch"`

	// Web Server & OBS Overlay
	WebServer WebServerConfig `json:"web_server"`

	// Updates & Version Checking
	Update UpdateConfig `json:"update"`

	// UI Scale
	UIScale string `json:"ui_scale"`
}

// UpdateConfig configures application version checking and self-update preferences.
type UpdateConfig struct {
	CheckOnStartup bool   `json:"check_on_startup"`
	SkippedVersion string `json:"skipped_version,omitempty"`
}

// DefaultConfig returns a new Config with StreamElements MediaRequest default values.
func DefaultConfig() *Config {
	return &Config{
		AcceptingRequests:      true,
		RequestMode:            RequestModeFree,
		ApproveRequestsFirst:   false,
		QueueLimit:             20,
		MaxFreeDurationMinutes: 7,
		MaxFreeDurationSeconds: 0,
		MaxFreeRequestsPerUser: 2,
		MaxPaidRequestsPerUser: 10,
		BackupPlaylistURL:      "",
		BackupPlaylistURLs:     make([]string, 0),
		ShuffleBackup:          true,
		RequestsCutIn:          false,
		LoyaltyCost:            5,
		SubscriberDiscount:     100,
		MinimumUserLevel:       UserLevelEveryone,
		ExemptUserLevel:        UserLevelSubscriber,
		EnableSkipVoting:       true,
		VotesRequired:          5,
		Autoplay:               true,
		DelayBetweenVideos:     0,
		AudioDeviceID:          "",
		AudioDeviceName:        "Default Audio Device",
		Volume:                 0.8,
		LimitToMusic:           true,
		AutoFilter:             AutoFilterLow,
		StreamLocation:         "",
		VideoBlacklist:         make([]string, 0),
		BannedTags:             []string{"4chan", "troll"},
		BannedUsers:            make([]string, 0),
		Twitch: TwitchConfig{
			Channel:     "",
			Enabled:     false,
			ClientID:    DefaultTwitchClientID,
			ReplyInChat: true,
			RewardTitle: "Song Request",
			RewardOnly:  false,
		},
		WebServer: WebServerConfig{
			Enabled:              true,
			Host:                 DefaultWebSocketHost,
			Port:                 DefaultWebSocketPort,
			AuthToken:            "",
			NowPlayingEnabled:    true,
			OverlayPosition:      "Bottom-Left",
			OverlayScale:         100,
			OverlayDisplayMode:   "While Playing",
			OverlayAccentColor:   "#6C5CE7",
			OverlayBgOpacity:     90,
			OverlayShowThumbnail: true,
			OverlayShowRequester: true,
			OverlayShowProgress:  true,
			OverlayCustomCSS:     "",
		},
		Update: UpdateConfig{
			CheckOnStartup: true,
		},
		UIScale: "1.0",
	}
}

// MaxFreeDuration returns the total max free request duration as time.Duration.
func (c *Config) MaxFreeDuration() time.Duration {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return time.Duration(c.MaxFreeDurationMinutes)*time.Minute + time.Duration(c.MaxFreeDurationSeconds)*time.Second
}

// AllBackupPlaylistURLs returns all configured backup playlist URLs (deduplicated),
// combining BackupPlaylistURLs and legacy BackupPlaylistURL.
func (c *Config) AllBackupPlaylistURLs() []string {
	c.mu.RLock()
	defer c.mu.RUnlock()

	seen := make(map[string]struct{})
	out := make([]string, 0, len(c.BackupPlaylistURLs)+1)
	addIfNew := func(raw string) {
		u := strings.TrimSpace(raw)
		if u == "" {
			return
		}
		if _, ok := seen[u]; ok {
			return
		}
		seen[u] = struct{}{}
		out = append(out, u)
	}
	for _, u := range c.BackupPlaylistURLs {
		addIfNew(u)
	}
	addIfNew(c.BackupPlaylistURL)
	return out
}

// AddBackupPlaylistURL appends a backup playlist URL to the configured list if not already present.
// Returns true if the URL was newly added.
func (c *Config) AddBackupPlaylistURL(rawURL string) bool {
	u := strings.TrimSpace(rawURL)
	if u == "" {
		return false
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	// Ensure legacy BackupPlaylistURL is preserved in the slice before appending.
	if legacy := strings.TrimSpace(c.BackupPlaylistURL); legacy != "" {
		hasLegacy := false
		for _, existing := range c.BackupPlaylistURLs {
			if strings.TrimSpace(existing) == legacy {
				hasLegacy = true
				break
			}
		}
		if !hasLegacy {
			c.BackupPlaylistURLs = append(c.BackupPlaylistURLs, legacy)
		}
	}

	for _, existing := range c.BackupPlaylistURLs {
		if strings.TrimSpace(existing) == u {
			if strings.TrimSpace(c.BackupPlaylistURL) == "" {
				c.BackupPlaylistURL = u
			}
			return false
		}
	}

	c.BackupPlaylistURLs = append(c.BackupPlaylistURLs, u)
	c.BackupPlaylistURL = u
	return true
}

// RemoveBackupPlaylistURL removes a backup playlist URL from the configured list.
// Returns true if the URL was found and removed.
func (c *Config) RemoveBackupPlaylistURL(rawURL string) bool {
	u := strings.TrimSpace(rawURL)
	if u == "" {
		return false
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	removed := false
	filtered := make([]string, 0, len(c.BackupPlaylistURLs))
	for _, existing := range c.BackupPlaylistURLs {
		if strings.TrimSpace(existing) == u {
			removed = true
			continue
		}
		filtered = append(filtered, existing)
	}
	c.BackupPlaylistURLs = filtered

	if strings.TrimSpace(c.BackupPlaylistURL) == u {
		removed = true
		if len(c.BackupPlaylistURLs) > 0 {
			c.BackupPlaylistURL = c.BackupPlaylistURLs[len(c.BackupPlaylistURLs)-1]
		} else {
			c.BackupPlaylistURL = ""
		}
	}
	return removed
}

// ConfigDir returns the platform-specific directory where CrowdDJ stores configuration and cache.
// It follows TownCrier's reverse-DNS app ID convention (%APPDATA%\com.github.mrpoundsign.crowddj on Windows,
// ~/.config/com.github.mrpoundsign.crowddj on Linux/macOS).
func ConfigDir() (string, error) {
	if custom := os.Getenv("CROWDDJ_CONFIG_DIR"); custom != "" {
		if err := os.MkdirAll(custom, 0755); err != nil {
			return "", fmt.Errorf("create config dir: %w", err)
		}
		return custom, nil
	}
	baseDir, err := os.UserConfigDir()
	if err != nil {
		baseDir = os.TempDir()
	}
	appDir := filepath.Join(baseDir, AppID)
	if err := os.MkdirAll(appDir, 0755); err != nil {
		return "", fmt.Errorf("create config dir: %w", err)
	}
	return appDir, nil
}

// ConfigFilePath returns the full path to config.json.
func ConfigFilePath() (string, error) {
	dir, err := ConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "config.json"), nil
}

// Load loads the configuration from disk, creating default if not exists.
// Follows TownCrier's pattern with automated migration fallback from legacy config locations.
func Load() (*Config, error) {
	path, err := ConfigFilePath()
	if err != nil {
		return DefaultConfig(), err
	}

	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			// Migration fallback: check if legacy config exists (like TownCrier)
			if baseDir, errDir := os.UserConfigDir(); errDir == nil {
				candidates := []string{
					filepath.Join(baseDir, "CrowdDJ", "config.json"),
					filepath.Join(baseDir, "com.mrpoundsign.crowddj", "config.json"),
				}
				for _, legacyPath := range candidates {
					if legacyData, errLegacy := os.ReadFile(legacyPath); errLegacy == nil {
						cfg := DefaultConfig()
						if errParse := json.Unmarshal(legacyData, cfg); errParse == nil {
							_ = cfg.Save() // Migrate immediately to new AppID location
							// Also migrate backup_playlist.json if present
							legacyPlaylist := filepath.Join(filepath.Dir(legacyPath), "backup_playlist.json")
							if plData, errPl := os.ReadFile(legacyPlaylist); errPl == nil {
								if newDir, errNew := ConfigDir(); errNew == nil {
									_ = os.WriteFile(filepath.Join(newDir, "backup_playlist.json"), plData, 0644)
								}
							}
							return cfg, nil
						}
					}
				}
			}

			cfg := DefaultConfig()
			_ = cfg.Save()
			return cfg, nil
		}
		return nil, fmt.Errorf("read config file: %w", err)
	}

	cfg := DefaultConfig()
	if err := json.Unmarshal(data, cfg); err != nil {
		return nil, fmt.Errorf("parse config json: %w", err)
	}

	// Ensure WebServer defaults if loaded from older config without web_server block
	if cfg.WebServer.Port == 0 {
		cfg.WebServer.Port = DefaultWebSocketPort
	}
	if cfg.WebServer.Host == "" {
		cfg.WebServer.Host = DefaultWebSocketHost
	}
	if cfg.WebServer.OverlayPosition == "" {
		cfg.WebServer.OverlayPosition = "Bottom-Left"
	}
	if cfg.WebServer.OverlayScale <= 0 {
		cfg.WebServer.OverlayScale = 100
	}
	if cfg.WebServer.OverlayDisplayMode == "" {
		cfg.WebServer.OverlayDisplayMode = "While Playing"
	}
	if cfg.WebServer.OverlayAccentColor == "" {
		cfg.WebServer.OverlayAccentColor = "#6C5CE7"
	}
	if cfg.WebServer.OverlayBgOpacity <= 0 {
		cfg.WebServer.OverlayBgOpacity = 90
	}

	return cfg, nil
}

// Save persists the current configuration to disk safely.
func (c *Config) Save() error {
	c.mu.RLock()
	defer c.mu.RUnlock()

	path, err := ConfigFilePath()
	if err != nil {
		return err
	}

	if testing.Testing() {
		// During unit tests, never write to the host user config.
		// Only writes inside os.TempDir() are permitted (TownCrier safety pattern).
		tempDir := filepath.Clean(os.TempDir())
		cleanPath := filepath.Clean(path)
		rel, err := filepath.Rel(tempDir, cleanPath)
		isTemp := err == nil && !strings.HasPrefix(rel, "..") && !filepath.IsAbs(rel)
		if !isTemp {
			return errors.New("refusing to save configuration outside of temporary directory during unit tests")
		}
	}

	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal config: %w", err)
	}

	tmpPath := path + ".tmp"
	if err := os.WriteFile(tmpPath, data, 0644); err != nil {
		return fmt.Errorf("write temp config: %w", err)
	}

	if err := os.Rename(tmpPath, path); err != nil {
		// Windows fallback if rename fails over existing file
		_ = os.Remove(path)
		if err := os.Rename(tmpPath, path); err != nil {
			return fmt.Errorf("save config: %w", err)
		}
	}
	return nil
}

// Clone returns a deep copy of the configuration.
func (c *Config) Clone() *Config {
	c.mu.RLock()
	defer c.mu.RUnlock()

	return &Config{
		AcceptingRequests:      c.AcceptingRequests,
		RequestMode:            c.RequestMode,
		ApproveRequestsFirst:   c.ApproveRequestsFirst,
		QueueLimit:             c.QueueLimit,
		MaxFreeDurationMinutes: c.MaxFreeDurationMinutes,
		MaxFreeDurationSeconds: c.MaxFreeDurationSeconds,
		MaxFreeRequestsPerUser: c.MaxFreeRequestsPerUser,
		MaxPaidRequestsPerUser: c.MaxPaidRequestsPerUser,
		BackupPlaylistURL:      c.BackupPlaylistURL,
		BackupPlaylistURLs:     append([]string(nil), c.BackupPlaylistURLs...),
		ShuffleBackup:          c.ShuffleBackup,
		RequestsCutIn:          c.RequestsCutIn,
		LoyaltyCost:            c.LoyaltyCost,
		SubscriberDiscount:     c.SubscriberDiscount,
		MinimumUserLevel:       c.MinimumUserLevel,
		ExemptUserLevel:        c.ExemptUserLevel,
		EnableSkipVoting:       c.EnableSkipVoting,
		VotesRequired:          c.VotesRequired,
		Autoplay:               c.Autoplay,
		DelayBetweenVideos:     c.DelayBetweenVideos,
		AudioDeviceID:          c.AudioDeviceID,
		AudioDeviceName:        c.AudioDeviceName,
		Volume:                 c.Volume,
		LimitToMusic:           c.LimitToMusic,
		AutoFilter:             c.AutoFilter,
		StreamLocation:         c.StreamLocation,
		VideoBlacklist:         append([]string(nil), c.VideoBlacklist...),
		BannedTags:             append([]string(nil), c.BannedTags...),
		BannedUsers:            append([]string(nil), c.BannedUsers...),
		Twitch:                 c.Twitch,
		WebServer:              c.WebServer,
		UIScale:                c.UIScale,
	}
}

// IsUserBanned reports whether a user login is banned.
func (c *Config) IsUserBanned(username string) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	cleaned := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(username), "@"))
	for _, u := range c.BannedUsers {
		if strings.ToLower(strings.TrimPrefix(strings.TrimSpace(u), "@")) == cleaned {
			return true
		}
	}
	return false
}

// IsVideoBlacklisted reports whether a video ID or URL is on the blacklist.
func (c *Config) IsVideoBlacklisted(videoID, rawURL string) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	cleanID := strings.TrimSpace(videoID)
	cleanURL := strings.TrimSpace(rawURL)

	for _, item := range c.VideoBlacklist {
		t := strings.TrimSpace(item)
		if t == "" {
			continue
		}
		if cleanID != "" && (t == cleanID || strings.Contains(cleanURL, t)) {
			return true
		}
		if cleanURL != "" && strings.Contains(cleanURL, t) {
			return true
		}
	}
	return false
}

// HasBannedTag reports whether any of the track's tags match banned tags.
func (c *Config) HasBannedTag(tags []string) (bool, string) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	for _, t := range tags {
		tagLower := strings.ToLower(strings.TrimSpace(t))
		for _, b := range c.BannedTags {
			bLower := strings.ToLower(strings.TrimSpace(b))
			if bLower != "" && (tagLower == bLower || strings.Contains(tagLower, bLower)) {
				return true, b
			}
		}
	}
	return false, ""
}

// UserLevelRank returns an integer rank for hierarchy comparison.
func UserLevelRank(level string) int {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case UserLevelBroadcaster:
		return 500
	case UserLevelModerator, "mod":
		return 400
	case UserLevelVIP:
		return 300
	case UserLevelSubscriber, "sub":
		return 200
	case UserLevelRegular:
		return 100
	default:
		return 0 // Everyone
	}
}

// MeetsUserLevel checks if the highest of userRoles satisfies the required minimumLevel.
func MeetsUserLevel(userRoles []string, minimumLevel string) bool {
	minRank := UserLevelRank(minimumLevel)
	if minRank == 0 {
		return true // Everyone can access
	}
	userRank := 0
	for _, r := range userRoles {
		rank := UserLevelRank(r)
		if rank > userRank {
			userRank = rank
		}
	}
	return userRank >= minRank
}
