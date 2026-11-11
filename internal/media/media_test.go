package media

import (
	"context"
	"testing"
	"time"

	"github.com/mrpoundsign/CrowdDJ/internal/config"
)

func TestTrackFormatting(t *testing.T) {
	track := &Track{
		Title:    "Test Track",
		Duration: 213 * time.Second, // 3m 33s
	}
	if got := track.DurationString(); got != "03:33" {
		t.Errorf("expected 03:33, got %s", got)
	}

	longTrack := &Track{
		Duration: 3665 * time.Second, // 1h 1m 5s
	}
	if got := longTrack.DurationString(); got != "01:01:05" {
		t.Errorf("expected 01:01:05, got %s", got)
	}
}

func TestFilterEvaluation(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.MaxFreeDurationMinutes = 5
	cfg.MaxFreeDurationSeconds = 0
	cfg.LimitToMusic = true
	cfg.BannedTags = []string{"troll", "offensive"}
	cfg.VideoBlacklist = []string{"blacklistedID"}

	// Valid track
	goodTrack := &Track{
		ID:        "good1",
		Title:     "Good Song",
		Duration:  3 * time.Minute,
		Category:  "Music",
		ViewCount: 10000,
		Requester: "niceviewer",
	}
	res := EvaluateTrack(goodTrack, cfg)
	if !res.Allowed {
		t.Errorf("expected good track allowed, got rejected: %s", res.Reason)
	}

	// Too long track
	longTrack := &Track{
		ID:        "long1",
		Title:     "Long Song",
		Duration:  6 * time.Minute,
		Category:  "Music",
		ViewCount: 10000,
		Requester: "niceviewer",
	}
	res = EvaluateTrack(longTrack, cfg)
	if res.Allowed {
		t.Errorf("expected long track rejected for duration")
	}

	// Not music
	gamingTrack := &Track{
		ID:        "game1",
		Title:     "Gaming Stream Highlights",
		Duration:  3 * time.Minute,
		Category:  "Gaming",
		ViewCount: 10000,
		Requester: "niceviewer",
	}
	res = EvaluateTrack(gamingTrack, cfg)
	if res.Allowed {
		t.Errorf("expected gaming track rejected for category")
	}

	// Blacklisted ID
	blackTrack := &Track{
		ID:        "blacklistedID",
		Title:     "Troll Song",
		Duration:  2 * time.Minute,
		Category:  "Music",
		ViewCount: 10000,
		Requester: "niceviewer",
	}
	res = EvaluateTrack(blackTrack, cfg)
	if res.Allowed {
		t.Errorf("expected blacklisted track rejected")
	}

	// Banned tag
	tagTrack := &Track{
		ID:        "tag1",
		Title:     "Tagged Song",
		Duration:  2 * time.Minute,
		Category:  "Music",
		Tags:      []string{"rock", "troll"},
		ViewCount: 10000,
		Requester: "niceviewer",
	}
	res = EvaluateTrack(tagTrack, cfg)
	if res.Allowed {
		t.Errorf("expected track with banned tag rejected")
	}
}

func TestMockResolver(t *testing.T) {
	resolver := NewMockResolver()
	ctx := context.Background()

	track, err := resolver.Resolve(ctx, "rick")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if track.Title != "Never Gonna Give You Up" {
		t.Errorf("unexpected title: %s", track.Title)
	}

	streamURL, err := resolver.GetAudioStreamURL(ctx, track.ID)
	if err != nil {
		t.Fatalf("unexpected stream url err: %v", err)
	}
	if streamURL == "" {
		t.Errorf("expected non-empty stream URL")
	}

	pl, err := resolver.FetchPlaylist(ctx, "https://youtube.com/playlist?list=mock")
	if err != nil {
		t.Fatalf("unexpected playlist err: %v", err)
	}
	if len(pl) == 0 {
		t.Errorf("expected non-empty playlist")
	}
}
