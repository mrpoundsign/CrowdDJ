package config

import (
	"os"
	"path/filepath"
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
	tmpDir, err := os.MkdirTemp("", "crowddj-test-*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	origConfigDir := os.Getenv("USERPROFILE")
	t.Setenv("USERPROFILE", tmpDir)
	t.Setenv("APPDATA", filepath.Join(tmpDir, "AppData", "Roaming"))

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
	_ = origConfigDir
}
