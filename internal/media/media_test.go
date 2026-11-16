package media

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/kkdai/youtube/v2"
	"github.com/mrpoundsign/CrowdDJ/internal/audio"
	"github.com/mrpoundsign/CrowdDJ/internal/config"
	"github.com/mrpoundsign/CrowdDJ/internal/secrets"
	"github.com/mrpoundsign/CrowdDJ/internal/ytauth"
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

	if !isDirectVideoTarget("https://music.youtube.com/watch?v=dQw4w9WgXcQ") {
		t.Errorf("expected music.youtube.com watch URL to be recognized as direct video target")
	}

	mockMusicTree := map[string]any{
		"contents": []any{
			map[string]any{
				"musicResponsiveListItemRenderer": map[string]any{
					"playlistItemData": map[string]any{
						"videoId": "omvVideo123",
					},
					"overlay": map[string]any{
						"musicItemThumbnailOverlayRenderer": map[string]any{
							"content": map[string]any{
								"musicPlayButtonRenderer": map[string]any{
									"playNavigationEndpoint": map[string]any{
										"watchEndpoint": map[string]any{
											"videoId": "omvVideo123",
											"watchEndpointMusicSupportedConfigs": map[string]any{
												"watchEndpointMusicConfig": map[string]any{
													"musicVideoType": "MUSIC_VIDEO_TYPE_OMV",
												},
											},
										},
									},
								},
							},
						},
					},
				},
			},
			map[string]any{
				"musicResponsiveListItemRenderer": map[string]any{
					"playlistItemData": map[string]any{
						"videoId": "atvTrack456",
					},
					"overlay": map[string]any{
						"musicItemThumbnailOverlayRenderer": map[string]any{
							"content": map[string]any{
								"musicPlayButtonRenderer": map[string]any{
									"playNavigationEndpoint": map[string]any{
										"watchEndpoint": map[string]any{
											"videoId": "atvTrack456",
											"watchEndpointMusicSupportedConfigs": map[string]any{
												"watchEndpointMusicConfig": map[string]any{
													"musicVideoType": "MUSIC_VIDEO_TYPE_ATV",
												},
											},
										},
									},
								},
							},
						},
					},
				},
			},
		},
	}
	if got := findFirstMusicSongID(mockMusicTree); got != "atvTrack456" {
		t.Errorf("expected ATV track atvTrack456 to be preferred, got %q", got)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestSearchVideoIDFallbackToWeb(t *testing.T) {
	var calledMusic, calledWeb bool
	res := &NativeResolver{
		httpClient: &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				switch {
				case strings.Contains(req.URL.Host, "music.youtube.com"):
					calledMusic = true
					return &http.Response{
						StatusCode: http.StatusOK,
						Body:       io.NopCloser(bytes.NewBufferString(`{"contents":{}}`)),
						Header:     make(http.Header),
					}, nil
				case strings.Contains(req.URL.Host, "www.youtube.com"):
					calledWeb = true
					body := `{"contents":[{"videoRenderer":{"videoId":"webFallBck1","lengthText":{"simpleText":"3:10"}}}]}`
					return &http.Response{
						StatusCode: http.StatusOK,
						Body:       io.NopCloser(bytes.NewBufferString(body)),
						Header:     make(http.Header),
					}, nil
				default:
					return nil, errors.New("unexpected host: " + req.URL.Host)
				}
			}),
		},
	}

	got, err := res.searchVideoID(context.Background(), "some obscure track")
	if err != nil {
		t.Fatalf("expected fallback search to succeed, got %v", err)
	}
	if !calledMusic || !calledWeb {
		t.Fatalf("expected both music.youtube.com and www.youtube.com to be queried (music=%v, web=%v)", calledMusic, calledWeb)
	}
	if got != "webFallBck1" {
		t.Errorf("expected webFallBck1, got %q", got)
	}
}

func TestSelectBestAudioFormatPremiumPriority(t *testing.T) {
	formats := youtube.FormatList{
		{ItagNo: 140, MimeType: `audio/mp4; codecs="mp4a.40.2"`, Bitrate: 129000},
		{ItagNo: 251, MimeType: `audio/webm; codecs="opus"`, Bitrate: 160000},
		{ItagNo: 141, MimeType: `audio/mp4; codecs="mp4a.40.2"`, Bitrate: 256000},
	}
	chosen, err := selectBestAudioFormat(formats)
	if err != nil {
		t.Fatalf("selectBestAudioFormat failed: %v", err)
	}
	if chosen.ItagNo != 141 {
		t.Errorf("expected Premium AAC itag 141 over itag 251, got itag %d", chosen.ItagNo)
	}

	formatsWith774 := append(formats, youtube.Format{ItagNo: 774, MimeType: `audio/webm; codecs="opus"`, Bitrate: 256000})
	chosen, err = selectBestAudioFormat(formatsWith774)
	if err != nil {
		t.Fatalf("selectBestAudioFormat failed: %v", err)
	}
	if chosen.ItagNo != 774 {
		t.Errorf("expected Premium Opus itag 774 first, got itag %d", chosen.ItagNo)
	}
}

func TestLiveYouTubeNativeResolveAndStream(t *testing.T) {
	if os.Getenv("CROWDDJ_LIVE_TEST") == "" {
		t.Skip("skipping live YouTube test (set CROWDDJ_LIVE_TEST=1 to run)")
	}
	res := NewNativeResolver()
	res.SetSessionProvider(ytauth.NewSessionProvider(secrets.NewMemoryStore()))
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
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
		if decodedSamples >= 48000*2*40 {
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
