package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDefaultConfig(t *testing.T) {
	cfg := DefaultConfig()
	if !cfg.AcceptingRequests {
		t.Errorf("expected AcceptingRequests to default to true")
	}
	if cfg.QueueLimit != 20 {
		t.Errorf("expected QueueLimit 20, got %d", cfg.QueueLimit)
	}
	if cfg.MaxFreeDuration() != 7*time.Minute {
		t.Errorf("expected MaxFreeDuration 7m, got %v", cfg.MaxFreeDuration())
	}
	if !cfg.LimitToMusic {
		t.Errorf("expected LimitToMusic true by default")
	}
}

func TestUserLevelComparison(t *testing.T) {
	tests := []struct {
		roles    []string
		minLevel string
		expected bool
	}{
		{[]string{}, UserLevelEveryone, true},
		{[]string{}, UserLevelSubscriber, false},
		{[]string{"subscriber"}, UserLevelSubscriber, true},
		{[]string{"subscriber"}, UserLevelVIP, false},
		{[]string{"vip"}, UserLevelSubscriber, true},
		{[]string{"moderator"}, UserLevelVIP, true},
		{[]string{"broadcaster"}, UserLevelModerator, true},
	}

	for _, tt := range tests {
		got := MeetsUserLevel(tt.roles, tt.minLevel)
		if got != tt.expected {
			t.Errorf("MeetsUserLevel(%v, %q) = %v; want %v", tt.roles, tt.minLevel, got, tt.expected)
		}
	}
}

func TestFilters(t *testing.T) {
	cfg := DefaultConfig()
	cfg.BannedUsers = []string{"TrollUser", "spammer"}
	cfg.BannedTags = []string{"4chan", "offensive"}
	cfg.VideoBlacklist = []string{"dQw4w9WgXcQ"}

	if !cfg.IsUserBanned("@trolluser") {
		t.Errorf("expected @trolluser to be banned")
	}
	if cfg.IsUserBanned("gooduser") {
		t.Errorf("gooduser should not be banned")
	}

	if !cfg.IsVideoBlacklisted("dQw4w9WgXcQ", "https://youtube.com/watch?v=dQw4w9WgXcQ") {
		t.Errorf("expected video to be blacklisted")
	}
	if cfg.IsVideoBlacklisted("safeID", "https://youtube.com/watch?v=safeID") {
		t.Errorf("expected safeID to not be blacklisted")
	}

	banned, tag := cfg.HasBannedTag([]string{"pop", "music", "offensive-meme"})
	if !banned || tag != "offensive" {
		t.Errorf("expected banned tag 'offensive', got %v, %q", banned, tag)
	}
}

func TestSaveAndLoad(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("CROWDDJ_CONFIG_DIR", tmpDir)

	cfg := DefaultConfig()
	cfg.QueueLimit = 42
	cfg.Twitch.Channel = "teststreamer"
	if err := cfg.Save(); err != nil {
		t.Fatalf("failed to save config: %v", err)
	}

	loaded, err := Load()
	if err != nil {
		t.Fatalf("failed to load config: %v", err)
	}
	if loaded.QueueLimit != 42 {
		t.Errorf("expected QueueLimit 42, got %d", loaded.QueueLimit)
	}
	if loaded.Twitch.Channel != "teststreamer" {
		t.Errorf("expected Twitch.Channel 'teststreamer', got %q", loaded.Twitch.Channel)
	}
}

func TestWebServerConfigDefaults(t *testing.T) {
	cfg := DefaultConfig()
	if !cfg.WebServer.Enabled {
		t.Errorf("expected WebServer.Enabled to default to true")
	}
	if cfg.WebServer.Host != DefaultWebSocketHost {
		t.Errorf("expected host %q, got %q", DefaultWebSocketHost, cfg.WebServer.Host)
	}
	if cfg.WebServer.Port != DefaultWebSocketPort {
		t.Errorf("expected port %d, got %d", DefaultWebSocketPort, cfg.WebServer.Port)
	}
	if !cfg.WebServer.NowPlayingEnabled {
		t.Errorf("expected NowPlayingEnabled true")
	}
	if cfg.WebServer.OverlayPosition != "Bottom-Left" {
		t.Errorf("expected position 'Bottom-Left', got %q", cfg.WebServer.OverlayPosition)
	}
	if cfg.WebServer.OverlayScale != 100 {
		t.Errorf("expected scale 100, got %d", cfg.WebServer.OverlayScale)
	}
	if cfg.WebServer.OverlayDisplayMode != "While Playing" {
		t.Errorf("expected display mode 'While Playing', got %q", cfg.WebServer.OverlayDisplayMode)
	}
	if cfg.WebServer.OverlayAccentColor != "#6C5CE7" {
		t.Errorf("expected accent color '#6C5CE7', got %q", cfg.WebServer.OverlayAccentColor)
	}
	if cfg.WebServer.OverlayBgOpacity != 90 {
		t.Errorf("expected bg opacity 90, got %d", cfg.WebServer.OverlayBgOpacity)
	}
	if !cfg.WebServer.OverlayShowThumbnail || !cfg.WebServer.OverlayShowRequester || !cfg.WebServer.OverlayShowProgress {
		t.Errorf("expected show thumbnail, requester, progress to default to true")
	}
}

func TestWebServerLoadPopulatesMissingDefaults(t *testing.T) {
	tmpDir := t.TempDir()
	cfgDir := filepath.Join(tmpDir, AppID)
	t.Setenv("CROWDDJ_CONFIG_DIR", cfgDir)

	// Write empty json config
	cfgPath, err := ConfigFilePath()
	if err != nil {
		t.Fatalf("failed to get config path: %v", err)
	}
	if err := os.WriteFile(cfgPath, []byte(`{"queue_limit": 15, "web_server": {}}`), 0644); err != nil {
		t.Fatalf("failed to write test config: %v", err)
	}

	loaded, err := Load()
	if err != nil {
		t.Fatalf("failed to load: %v", err)
	}
	if loaded.QueueLimit != 15 {
		t.Errorf("expected QueueLimit 15, got %d", loaded.QueueLimit)
	}
	if loaded.WebServer.Port != DefaultWebSocketPort {
		t.Errorf("expected Port %d, got %d", DefaultWebSocketPort, loaded.WebServer.Port)
	}
	if loaded.WebServer.Host != DefaultWebSocketHost {
		t.Errorf("expected Host %s, got %s", DefaultWebSocketHost, loaded.WebServer.Host)
	}
	if loaded.WebServer.OverlayPosition != "Bottom-Left" {
		t.Errorf("expected default position 'Bottom-Left', got %s", loaded.WebServer.OverlayPosition)
	}
}

func TestLegacyMigrationFromTownCrierPattern(t *testing.T) {
	tempRoot := t.TempDir()
	legacyDir := filepath.Join(tempRoot, "CrowdDJ")
	_ = os.MkdirAll(legacyDir, 0755)
	legacyPath := filepath.Join(legacyDir, "config.json")
	_ = os.WriteFile(legacyPath, []byte(`{"queue_limit": 33, "twitch": {"channel": "streamer99"}}`), 0644)
	legacyPlaylist := filepath.Join(legacyDir, "backup_playlist.json")
	_ = os.WriteFile(legacyPlaylist, []byte(`[{"id":"song1","title":"Migrated Song"}]`), 0644)

	// Direct UserConfigDir simulation via CROWDDJ_CONFIG_DIR pointing to new AppID
	newAppDir := filepath.Join(tempRoot, AppID)
	t.Setenv("CROWDDJ_CONFIG_DIR", newAppDir)

	// Also simulate UserConfigDir lookup for legacy fallback
	t.Setenv("APPDATA", tempRoot)
	t.Setenv("XDG_CONFIG_HOME", tempRoot)
	t.Setenv("USERPROFILE", tempRoot)

	loaded, err := Load()
	if err != nil {
		t.Fatalf("failed to load during legacy migration: %v", err)
	}
	if loaded.QueueLimit != 33 {
		t.Errorf("expected migrated QueueLimit 33, got %d", loaded.QueueLimit)
	}
	if loaded.Twitch.Channel != "streamer99" {
		t.Errorf("expected Twitch.Channel 'streamer99', got %q", loaded.Twitch.Channel)
	}

	// Verify migrated playlist was also copied
	migratedPl, err := os.ReadFile(filepath.Join(newAppDir, "backup_playlist.json"))
	if err != nil || !strings.Contains(string(migratedPl), "Migrated Song") {
		t.Errorf("expected backup_playlist.json to be migrated to %s", newAppDir)
	}
}

func TestSaveUnitTestSafetyGuard(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home dir")
	}
	nonTempDir := filepath.Join(home, ".crowddj-safety-test")
	_ = os.MkdirAll(nonTempDir, 0755)
	defer func() { _ = os.RemoveAll(nonTempDir) }()

	t.Setenv("CROWDDJ_CONFIG_DIR", nonTempDir)

	cfg := DefaultConfig()
	err = cfg.Save()
	if err == nil {
		t.Fatalf("expected Save() to be rejected outside os.TempDir() during unit tests, but it succeeded")
	}
	if !strings.Contains(err.Error(), "refusing to save configuration outside of temporary directory") {
		t.Errorf("unexpected error message: %v", err)
	}
}

func TestLegacyBackupPlaylistURLFieldsIgnoredAndDropped(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("CROWDDJ_CONFIG_DIR", tmpDir)

	cfgPath, err := ConfigFilePath()
	if err != nil {
		t.Fatalf("ConfigFilePath: %v", err)
	}
	legacyJSON := `{
  "queue_limit": 25,
  "backup_playlist_url": "https://music.youtube.com/playlist?list=RDTMAK5uy_legacy",
  "backup_playlist_urls": [
    "https://music.youtube.com/playlist?list=PLOLD",
    "https://music.youtube.com/playlist?list=RDTMAK5uy_legacy"
  ]
}`
	if err := os.WriteFile(cfgPath, []byte(legacyJSON), 0644); err != nil {
		t.Fatalf("write legacy config: %v", err)
	}

	loaded, err := Load()
	if err != nil {
		t.Fatalf("Load failed with legacy playlist URL fields: %v", err)
	}
	if loaded.QueueLimit != 25 {
		t.Errorf("expected QueueLimit 25, got %d", loaded.QueueLimit)
	}

	if err := loaded.Save(); err != nil {
		t.Fatalf("Save failed: %v", err)
	}
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read saved config: %v", err)
	}
	if strings.Contains(string(raw), "backup_playlist_url") {
		t.Errorf("expected legacy backup_playlist_url fields to be dropped on Save, got:\n%s", string(raw))
	}
}
