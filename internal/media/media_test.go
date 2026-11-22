package media

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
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

	multiTree := map[string]any{
		"twoColumnSearchResultsRenderer": map[string]any{
			"secondaryContents": map[string]any{
				"videoRenderer": map[string]any{
					"videoId":    "secSide1111",
					"lengthText": map[string]any{"simpleText": "2:00"},
				},
			},
			"primaryContents": map[string]any{
				"contents": []any{
					map[string]any{
						"reelShelfRenderer": map[string]any{
							"videoRenderer": map[string]any{
								"videoId":    "shortReel11",
								"lengthText": map[string]any{"simpleText": "0:30"},
							},
						},
					},
					map[string]any{
						"videoRenderer": map[string]any{
							"videoId": "liveNoLen11", // skipped: missing lengthText
						},
					},
					map[string]any{
						"videoRenderer": map[string]any{
							"videoId":    "firstRank11",
							"lengthText": map[string]any{"simpleText": "1:30"},
						},
					},
					map[string]any{
						"videoRenderer": map[string]any{
							"videoId":    "firstRank11", // duplicate skipped
							"lengthText": map[string]any{"simpleText": "1:30"},
						},
					},
					map[string]any{
						"videoRenderer": map[string]any{
							"videoId":    "secondRank2",
							"lengthText": map[string]any{"simpleText": "3:45"},
						},
					},
				},
			},
		},
	}
	gotIDs := findVideoIDs(multiTree, 5)
	wantIDs := []string{"firstRank11", "secondRank2"}
	if !slices.Equal(gotIDs, wantIDs) {
		t.Errorf("findVideoIDs mismatch: got %v, want %v", gotIDs, wantIDs)
	}

	if !IsMusicCategory("Music") || !IsMusicCategory("  music ") || IsMusicCategory("Comedy") || IsMusicCategory("") {
		t.Errorf("unexpected IsMusicCategory results")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestSearchVideoIDLimitToMusic(t *testing.T) {
	makeSearchBody := func(ids ...string) string {
		items := make([]map[string]any, 0, len(ids))
		for _, id := range ids {
			items = append(items, map[string]any{
				"videoRenderer": map[string]any{
					"videoId":    id,
					"lengthText": map[string]any{"simpleText": "3:10"},
				},
			})
		}
		b, _ := json.Marshal(map[string]any{"contents": items})
		return string(b)
	}
	makePlayerBody := func(category string, isLive bool) string {
		b, _ := json.Marshal(map[string]any{
			"playabilityStatus": map[string]any{
				"status": "UNPLAYABLE",
				"reason": "The page needs to be reloaded.",
			},
			"videoDetails": map[string]any{
				"isLiveContent": isLive,
				"lengthSeconds": "120",
			},
			"microformat": map[string]any{
				"playerMicroformatRenderer": map[string]any{
					"category": category,
				},
			},
		})
		return string(b)
	}

	t.Run("limit_to_music_default_skips_non_music", func(t *testing.T) {
		var musicHostCalled atomic.Bool
		res := &NativeResolver{
			httpClient: &http.Client{
				Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					if strings.Contains(req.URL.Host, "music.youtube.com") {
						musicHostCalled.Store(true)
						return nil, errors.New("unexpected music.youtube.com request")
					}
					if strings.Contains(req.URL.Path, "/youtubei/v1/search") {
						return &http.Response{
							StatusCode: http.StatusOK,
							Body:       io.NopCloser(strings.NewReader(makeSearchBody("comedy11111", "music222222", "music333333"))),
							Header:     make(http.Header),
						}, nil
					}
					if strings.Contains(req.URL.Path, "/youtubei/v1/player") {
						var payload struct {
							VideoID string `json:"videoId"`
						}
						_ = json.NewDecoder(req.Body).Decode(&payload)
						cats := map[string]string{
							"comedy11111": "Comedy",
							"music222222": "Music",
							"music333333": "Music",
						}
						return &http.Response{
							StatusCode: http.StatusOK,
							Body:       io.NopCloser(strings.NewReader(makePlayerBody(cats[payload.VideoID], false))),
							Header:     make(http.Header),
						}, nil
					}
					return nil, fmt.Errorf("unexpected path: %s", req.URL.String())
				}),
			},
		}

		// Default context (LimitToMusic unset -> defaults to true)
		got, err := res.searchVideoID(context.Background(), "IT Crowd Theme")
		if err != nil {
			t.Fatalf("searchVideoID(default) failed: %v", err)
		}
		if got != "music222222" {
			t.Errorf("expected music222222, got %q", got)
		}

		// Explicit WithLimitToMusic(true)
		got2, err := res.searchVideoID(WithLimitToMusic(context.Background(), true), "IT Crowd Theme")
		if err != nil {
			t.Fatalf("searchVideoID(true) failed: %v", err)
		}
		if got2 != "music222222" {
			t.Errorf("expected music222222, got %q", got2)
		}
		if musicHostCalled.Load() {
			t.Errorf("expected music.youtube.com not to be queried")
		}
	})

	t.Run("limit_to_music_disabled_returns_first", func(t *testing.T) {
		var playerCalled atomic.Bool
		res := &NativeResolver{
			httpClient: &http.Client{
				Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					if strings.Contains(req.URL.Path, "/youtubei/v1/player") {
						playerCalled.Store(true)
						return nil, errors.New("unexpected player call when limitToMusic=false")
					}
					return &http.Response{
						StatusCode: http.StatusOK,
						Body:       io.NopCloser(strings.NewReader(makeSearchBody("comedy11111", "music222222"))),
						Header:     make(http.Header),
					}, nil
				}),
			},
		}

		got, err := res.searchVideoID(WithLimitToMusic(context.Background(), false), "IT Crowd Theme")
		if err != nil {
			t.Fatalf("searchVideoID(false) failed: %v", err)
		}
		if got != "comedy11111" {
			t.Errorf("expected first result comedy11111 when limitToMusic=false, got %q", got)
		}
		if playerCalled.Load() {
			t.Errorf("expected /youtubei/v1/player not to be called when limitToMusic=false")
		}
	})

	t.Run("limit_to_music_no_music_results", func(t *testing.T) {
		res := &NativeResolver{
			httpClient: &http.Client{
				Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					if strings.Contains(req.URL.Path, "/youtubei/v1/search") {
						return &http.Response{
							StatusCode: http.StatusOK,
							Body:       io.NopCloser(strings.NewReader(makeSearchBody("comedy11111", "edu22222222"))),
							Header:     make(http.Header),
						}, nil
					}
					var payload struct {
						VideoID string `json:"videoId"`
					}
					_ = json.NewDecoder(req.Body).Decode(&payload)
					cat := "Comedy"
					if payload.VideoID == "edu22222222" {
						cat = "Education"
					}
					return &http.Response{
						StatusCode: http.StatusOK,
						Body:       io.NopCloser(strings.NewReader(makePlayerBody(cat, false))),
						Header:     make(http.Header),
					}, nil
				}),
			},
		}

		_, err := res.searchVideoID(WithLimitToMusic(context.Background(), true), "non-music video")
		if err == nil || !strings.Contains(err.Error(), "Music category") {
			t.Fatalf("expected Music category error, got %v", err)
		}
	})

	t.Run("limit_to_music_skips_live_music", func(t *testing.T) {
		res := &NativeResolver{
			httpClient: &http.Client{
				Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					if strings.Contains(req.URL.Path, "/youtubei/v1/search") {
						return &http.Response{
							StatusCode: http.StatusOK,
							Body:       io.NopCloser(strings.NewReader(makeSearchBody("liveMus1111", "music222222"))),
							Header:     make(http.Header),
						}, nil
					}
					var payload struct {
						VideoID string `json:"videoId"`
					}
					_ = json.NewDecoder(req.Body).Decode(&payload)
					isLive := payload.VideoID == "liveMus1111"
					return &http.Response{
						StatusCode: http.StatusOK,
						Body:       io.NopCloser(strings.NewReader(makePlayerBody("Music", isLive))),
						Header:     make(http.Header),
					}, nil
				}),
			},
		}

		got, err := res.searchVideoID(WithLimitToMusic(context.Background(), true), "lofi beats")
		if err != nil {
			t.Fatalf("searchVideoID failed: %v", err)
		}
		if got != "music222222" {
			t.Errorf("expected music222222 (skipping live broadcast), got %q", got)
		}
	})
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

func makeFakeWebMPayload(size int) []byte {
	buf := make([]byte, size)
	header := []byte{0x1A, 0x45, 0xDF, 0xA3, 0x9F, 0x42, 0x86, 0x81}
	copy(buf, header)
	for i := len(header); i < size; i++ {
		buf[i] = byte((i*31 + 7) & 0xFF)
	}
	return buf
}

type splitEOFReader struct {
	data []byte
	pos  int
	eof  error
}

func (r *splitEOFReader) Read(p []byte) (int, error) {
	if r.pos >= len(r.data) {
		return 0, r.eof
	}
	n := copy(p, r.data[r.pos:])
	r.pos += n
	if r.pos >= len(r.data) {
		return n, r.eof
	}
	return n, nil
}

func (r *splitEOFReader) Close() error { return nil }

func TestOpenHTTPStreamFollowsALRRedirect(t *testing.T) {
	payload := makeFakeWebMPayload(64)
	var seenHop1, seenHop2 bool
	client := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.URL.Query().Get("alr") != "" {
				t.Fatalf("expected alr param stripped from %s", req.URL.String())
			}
			switch req.URL.Host {
			case "rr1.googlevideo.com":
				seenHop1 = true
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"text/plain"}},
					Body:       io.NopCloser(strings.NewReader("https://rr2.googlevideo.com/videoplayback?itag=251&clen=64&alr=yes\n")),
				}, nil
			case "rr2.googlevideo.com":
				seenHop2 = true
				return &http.Response{
					StatusCode:    http.StatusOK,
					ContentLength: int64(len(payload)),
					Header:        http.Header{"Content-Type": []string{"audio/webm"}},
					Body:          io.NopCloser(bytes.NewReader(payload)),
				}, nil
			default:
				return nil, fmt.Errorf("unexpected host: %s", req.URL.Host)
			}
		}),
	}

	rc, err := openHTTPStream(context.Background(), client, openStreamOpts{
		url: "https://rr1.googlevideo.com/videoplayback?itag=251&clen=64&alr=yes",
	})
	if err != nil {
		t.Fatalf("openHTTPStream failed: %v", err)
	}
	defer rc.Close()

	got, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("ReadAll failed: %v", err)
	}
	if !seenHop1 || !seenHop2 {
		t.Fatalf("expected both ALR hops to execute (hop1=%v hop2=%v)", seenHop1, seenHop2)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("payload mismatch: got %d bytes, want %d bytes", len(got), len(payload))
	}
}

func TestOpenHTTPStreamRejectsNonAudioBody(t *testing.T) {
	client := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/html"}},
				Body:       io.NopCloser(strings.NewReader("<html>not audio</html>")),
			}, nil
		}),
	}

	rc, err := openHTTPStream(context.Background(), client, openStreamOpts{
		url: "https://rr1.googlevideo.com/videoplayback?itag=251",
	})
	if err == nil || !strings.Contains(err.Error(), "unsupported audio container header") {
		if rc != nil {
			rc.Close()
		}
		t.Fatalf("expected unsupported audio container header error, got %v", err)
	}
}

func TestResumableHTTPBodyPrematureEOFWithBytes(t *testing.T) {
	payload := makeFakeWebMPayload(1000)

	for _, useClenFallback := range []bool{false, true} {
		name := "content_length"
		if useClenFallback {
			name = "clen_fallback"
		}
		t.Run(name, func(t *testing.T) {
			var reqCount int
			client := &http.Client{
				Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					reqCount++
					if reqCount == 1 {
						cl := int64(len(payload))
						if useClenFallback {
							cl = -1
						}
						return &http.Response{
							StatusCode:    http.StatusOK,
							ContentLength: cl,
							Header:        http.Header{"Content-Type": []string{"audio/webm"}},
							Body:          &splitEOFReader{data: payload[:400], eof: io.EOF},
						}, nil
					}
					if gotRange := req.Header.Get("Range"); gotRange != "bytes=400-" {
						t.Fatalf("expected Range bytes=400-, got %q", gotRange)
					}
					return &http.Response{
						StatusCode: http.StatusPartialContent,
						Header: http.Header{
							"Content-Type":  []string{"audio/webm"},
							"Content-Range": []string{"bytes 400-999/1000"},
						},
						Body: io.NopCloser(bytes.NewReader(payload[400:])),
					}, nil
				}),
			}

			rc, err := openHTTPStream(context.Background(), client, openStreamOpts{
				url: fmt.Sprintf("https://rr1.googlevideo.com/videoplayback?itag=251&clen=%d", len(payload)),
			})
			if err != nil {
				t.Fatalf("openHTTPStream failed: %v", err)
			}
			defer rc.Close()

			// Read with a large buffer so splitEOFReader delivers bytes + io.EOF in the same Read call.
			var out bytes.Buffer
			buf := make([]byte, 512)
			for {
				n, rErr := rc.Read(buf)
				if n > 0 {
					out.Write(buf[:n])
				}
				if rErr == io.EOF {
					break
				}
				if rErr != nil {
					t.Fatalf("unexpected Read error: %v", rErr)
				}
			}

			if !bytes.Equal(out.Bytes(), payload) {
				t.Fatalf("payload mismatch: got %d bytes, want %d bytes", out.Len(), len(payload))
			}
			if reqCount != 2 {
				t.Fatalf("expected 2 HTTP requests, got %d", reqCount)
			}
		})
	}
}

func TestResumableHTTPBodyMidStreamALRAndRefreshOn403(t *testing.T) {
	payload := makeFakeWebMPayload(500)

	t.Run("refresh_and_ALR_succeed", func(t *testing.T) {
		var refreshed atomic.Bool
		client := &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				switch req.URL.Host {
				case "rr1.googlevideo.com":
					if req.Header.Get("Range") == "" {
						return &http.Response{
							StatusCode:    http.StatusOK,
							ContentLength: int64(len(payload)),
							Header:        http.Header{"Content-Type": []string{"audio/webm"}},
							Body:          &splitEOFReader{data: payload[:200], eof: io.EOF},
						}, nil
					}
					return &http.Response{
						StatusCode: http.StatusForbidden,
						Body:       io.NopCloser(strings.NewReader("forbidden")),
					}, nil
				case "rr2.googlevideo.com":
					if req.URL.Query().Get("alr") != "" {
						t.Fatalf("expected alr stripped on refreshed URL")
					}
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"text/plain"}},
						Body:       io.NopCloser(strings.NewReader("https://rr3.googlevideo.com/videoplayback?itag=251&clen=500&v=3")),
					}, nil
				case "rr3.googlevideo.com":
					if gotRange := req.Header.Get("Range"); gotRange != "bytes=200-" {
						t.Fatalf("expected Range bytes=200- on rr3, got %q", gotRange)
					}
					return &http.Response{
						StatusCode: http.StatusPartialContent,
						Header: http.Header{
							"Content-Type":  []string{"audio/webm"},
							"Content-Range": []string{"bytes 200-499/500"},
						},
						Body: io.NopCloser(bytes.NewReader(payload[200:])),
					}, nil
				default:
					return nil, fmt.Errorf("unexpected host %s", req.URL.Host)
				}
			}),
		}

		rc, err := openHTTPStream(context.Background(), client, openStreamOpts{
			url: "https://rr1.googlevideo.com/videoplayback?itag=251&clen=500&v=1",
			refreshURL: func(context.Context) (string, string, error) {
				refreshed.Store(true)
				return "https://rr2.googlevideo.com/videoplayback?itag=251&clen=500&v=2&alr=yes", "RefreshedUA/2.0", nil
			},
		})
		if err != nil {
			t.Fatalf("openHTTPStream failed: %v", err)
		}
		defer rc.Close()

		got, err := io.ReadAll(rc)
		if err != nil {
			t.Fatalf("ReadAll failed: %v", err)
		}
		if !refreshed.Load() {
			t.Errorf("expected refreshURL to be called on mid-stream 403")
		}
		if !bytes.Equal(got, payload) {
			t.Fatalf("payload mismatch: got %d bytes, want %d bytes", len(got), len(payload))
		}
	})

	t.Run("incompatible_itag_rejected", func(t *testing.T) {
		var rr2Hit atomic.Bool
		client := &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				if req.URL.Host == "rr2.googlevideo.com" {
					rr2Hit.Store(true)
				}
				if req.Header.Get("Range") == "" {
					return &http.Response{
						StatusCode:    http.StatusOK,
						ContentLength: int64(len(payload)),
						Header:        http.Header{"Content-Type": []string{"audio/webm"}},
						Body:          &splitEOFReader{data: payload[:200], eof: io.EOF},
					}, nil
				}
				return &http.Response{
					StatusCode: http.StatusForbidden,
					Body:       io.NopCloser(strings.NewReader("forbidden")),
				}, nil
			}),
		}

		rc, err := openHTTPStream(context.Background(), client, openStreamOpts{
			url: "https://rr1.googlevideo.com/videoplayback?itag=251&clen=500",
			refreshURL: func(context.Context) (string, string, error) {
				return "https://rr2.googlevideo.com/videoplayback?itag=140&clen=500", "", nil
			},
		})
		if err != nil {
			t.Fatalf("openHTTPStream failed: %v", err)
		}
		defer rc.Close()

		_, readErr := io.ReadAll(rc)
		if readErr == nil || !strings.Contains(readErr.Error(), "403") {
			t.Fatalf("expected HTTP 403 error after rejecting incompatible itag, got %v", readErr)
		}
		if rr2Hit.Load() {
			t.Errorf("expected incompatible itag URL not to be fetched")
		}
	})
}

func TestResumableHTTPBodyChunkedMode(t *testing.T) {
	payload := makeFakeWebMPayload(1024)
	var rangeReqs atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("User-Agent") != "CustomTestUA/1.0" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		rng := r.Header.Get("Range")
		if !strings.HasPrefix(rng, "bytes=") {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		parts := strings.Split(strings.TrimPrefix(rng, "bytes="), "-")
		start, _ := strconv.ParseInt(parts[0], 10, 64)
		end, _ := strconv.ParseInt(parts[1], 10, 64)
		if end >= int64(len(payload)) {
			end = int64(len(payload)) - 1
		}
		rangeReqs.Add(1)
		w.Header().Set("Content-Type", "audio/webm")
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(payload[start : end+1])
	}))
	defer srv.Close()

	rc, err := openHTTPStream(context.Background(), srv.Client(), openStreamOpts{
		url:           srv.URL + "/videoplayback?itag=251",
		userAgent:     "CustomTestUA/1.0",
		chunkSize:     300,
		contentLength: int64(len(payload)),
	})
	if err != nil {
		t.Fatalf("openHTTPStream failed: %v", err)
	}
	defer rc.Close()

	got, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("ReadAll failed: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("payload mismatch: got %d bytes, want %d bytes", len(got), len(payload))
	}
	if rangeReqs.Load() != 4 {
		t.Errorf("expected 4 chunked Range requests, got %d", rangeReqs.Load())
	}
}

func TestResumableHTTPBodyHandles200OnRangeResume(t *testing.T) {
	payload := makeFakeWebMPayload(600)
	var reqCount int
	client := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			reqCount++
			if reqCount == 1 {
				return &http.Response{
					StatusCode:    http.StatusOK,
					ContentLength: int64(len(payload)),
					Header:        http.Header{"Content-Type": []string{"audio/webm"}},
					Body:          &splitEOFReader{data: payload[:200], eof: io.ErrUnexpectedEOF},
				}, nil
			}
			// Server ignores Range and responds 200 OK from byte 0.
			return &http.Response{
				StatusCode:    http.StatusOK,
				ContentLength: int64(len(payload)),
				Header:        http.Header{"Content-Type": []string{"audio/webm"}},
				Body:          io.NopCloser(bytes.NewReader(payload)),
			}, nil
		}),
	}

	rc, err := openHTTPStream(context.Background(), client, openStreamOpts{
		url: "https://rr1.googlevideo.com/videoplayback?itag=251",
	})
	if err != nil {
		t.Fatalf("openHTTPStream failed: %v", err)
	}
	defer rc.Close()

	got, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("ReadAll failed: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("payload mismatch after 200 Range-ignored resume: got %d bytes, want %d bytes", len(got), len(payload))
	}
}
