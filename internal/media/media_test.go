package media

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/mrpoundsign/CrowdDJ/internal/audio"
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

func TestNativeResolverHelpers(t *testing.T) {
	if !isDirectVideoTarget("https://www.youtube.com/watch?v=dQw4w9WgXcQ") {
		t.Errorf("expected youtube URL to be direct video target")
	}
	if !isDirectVideoTarget("dQw4w9WgXcQ") {
		t.Errorf("expected 11-char ID to be direct video target")
	}
	if isDirectVideoTarget("rick astley never gonna give you up") {
		t.Errorf("expected search query to not be direct video target")
	}

	mockSearchTree := map[string]any{
		"contents": []any{
			map[string]any{
				"videoRenderer": map[string]any{
					"videoId":    "dQw4w9WgXcQ",
					"lengthText": map[string]any{"simpleText": "3:33"},
				},
			},
		},
	}
	if got := findFirstVideoID(mockSearchTree); got != "dQw4w9WgXcQ" {
		t.Errorf("expected dQw4w9WgXcQ from search tree, got %q", got)
	}
}

func TestLiveYouTubeNativeResolveAndStream(t *testing.T) {
	if os.Getenv("CROWDDJ_LIVE_TEST") == "" {
		t.Skip("skipping live YouTube test (set CROWDDJ_LIVE_TEST=1 to run)")
	}
	res := NewNativeResolver()
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	track, err := res.Resolve(ctx, "Rick Astley Never Gonna Give You Up")
	if err != nil {
		t.Logf("live resolve skipped/unavailable in test environment: %v", err)
		return
	}
	t.Logf("Resolved: ID=%s Title=%q Artist=%q Duration=%v Category=%q Views=%d",
		track.ID, track.Title, track.Artist, track.Duration, track.Category, track.ViewCount)

	stream, err := res.OpenAudioStream(ctx, track.ID)
	if err != nil {
		t.Fatalf("OpenAudioStream failed for %s: %v", track.ID, err)
	}
	defer stream.Close()

	var decodedSamples int
	var peakAmp float32
	errStopEarly := errors.New("decoded 5 seconds")
	decErr := audio.DecodeAudioStream(ctx, stream, func(samples []float32) error {
		decodedSamples += len(samples)
		for _, s := range samples {
			if s > peakAmp {
				peakAmp = s
			}
		}
		if decodedSamples >= 48000*2*5 {
			return errStopEarly
		}
		return nil
	})
	if decErr != nil && !errors.Is(decErr, errStopEarly) {
		t.Fatalf("DecodeAudioStream on live YouTube stream failed: %v", decErr)
	}
	t.Logf("Successfully decoded %d stereo samples (%.2f sec) from YouTube stream! Peak amplitude: %.4f",
		decodedSamples, float64(decodedSamples)/(48000*2), peakAmp)
	if decodedSamples < 48000*2*2 || peakAmp < 0.01 {
		t.Errorf("expected at least 2s of audible samples, got %d samples (peak %.4f)", decodedSamples, peakAmp)
	}
}
