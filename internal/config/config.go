package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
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

// DefaultTwitchClientID provided by user.
const DefaultTwitchClientID = "r5h2v3jra521oxub4np3z6268zlvhl"

// TwitchConfig holds settings for Twitch chat and EventSub integration.
type TwitchConfig struct {
	Channel      string    `json:"channel"`
	Enabled      bool      `json:"enabled"`
	ClientID     string    `json:"client_id"`
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token"`
	TokenExpiry  time.Time `json:"token_expiry"`
	BotUser      string    `json:"bot_user"`
	ReplyInChat  bool      `json:"reply_in_chat"` // Requires OAuth
	RewardTitle  string    `json:"reward_title"`  // Channel Points custom reward title (e.g. "Song Request")
	RewardOnly   bool      `json:"reward_only"`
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
	BackupPlaylistURL string `json:"backup_playlist_url"`
	ShuffleBackup     bool   `json:"shuffle_backup"`
	RequestsCutIn     bool   `json:"requests_cut_in"`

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

	// UI Scale
	UIScale string `json:"ui_scale"`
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
			ReplyInChat: false,
			RewardTitle: "Song Request",
			RewardOnly:  false,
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

// ConfigDir returns the platform-specific directory where CrowdDJ stores configuration and cache.
func ConfigDir() (string, error) {
	baseDir, err := os.UserConfigDir()
	if err != nil {
		baseDir = os.TempDir()
	}
	appDir := filepath.Join(baseDir, "CrowdDJ")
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
func Load() (*Config, error) {
	path, err := ConfigFilePath()
	if err != nil {
		return DefaultConfig(), err
	}

	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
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

	clone := *c
	clone.VideoBlacklist = append([]string(nil), c.VideoBlacklist...)
	clone.BannedTags = append([]string(nil), c.BannedTags...)
	clone.BannedUsers = append([]string(nil), c.BannedUsers...)
	return &clone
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
