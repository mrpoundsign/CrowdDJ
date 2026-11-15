package media

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/kkdai/youtube/v2"
	"github.com/mrpoundsign/CrowdDJ/internal/config"
	"github.com/mrpoundsign/CrowdDJ/internal/proc"
)

// Resolver resolves search queries or URLs into Track metadata and audio streams.
type Resolver interface {
	Resolve(ctx context.Context, query string) (*Track, error)
	GetAudioStreamURL(ctx context.Context, videoIDOrURL string) (string, error)
	OpenAudioStream(ctx context.Context, videoIDOrURL string) (io.ReadCloser, error)
	FetchPlaylist(ctx context.Context, playlistURL string) ([]*Track, error)
}

var (
	videoIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{11}$`)
	watchResponseR = regexp.MustCompile(`var ytInitialPlayerResponse\s*=\s*(\{.+?\});`)
)

// extraVideoMeta holds fields present in YouTube's InnerTube player response
// that are not exposed directly on youtube.Video.
type extraVideoMeta struct {
	Category      string
	Tags          []string
	IsLiveContent bool
	ViewCount     int64
}

// metaInterceptTransport wraps http.RoundTripper to capture extra metadata fields
// (Category, Keywords/Tags, IsLiveContent) from InnerTube player JSON responses
// without making duplicate network requests.
type metaInterceptTransport struct {
	base http.RoundTripper
	mu   sync.RWMutex
	meta map[string]extraVideoMeta
}

func newMetaInterceptTransport(base http.RoundTripper) *metaInterceptTransport {
	if base == nil {
		base = http.DefaultTransport
	}
	return &metaInterceptTransport{
		base: base,
		meta: make(map[string]extraVideoMeta),
	}
}

func (t *metaInterceptTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	if err != nil || resp == nil || resp.Body == nil {
		return resp, err
	}

	u := req.URL.String()
	isPlayerAPI := strings.Contains(u, "/youtubei/v1/player")
	isWatchPage := strings.Contains(u, "youtube.com/watch")

	if !isPlayerAPI && !isWatchPage {
		return resp, nil
	}

	bodyBytes, readErr := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if readErr != nil {
		return nil, readErr
	}
	resp.Body = io.NopCloser(bytes.NewReader(bodyBytes))

	jsonSlice := bodyBytes
	if isWatchPage {
		if m := watchResponseR.FindSubmatch(bodyBytes); len(m) >= 2 {
			jsonSlice = m[1]
		} else {
			return resp, nil
		}
	}

	var parsed struct {
		VideoDetails struct {
			VideoID       string   `json:"videoId"`
			Keywords      []string `json:"keywords"`
			ViewCount     string   `json:"viewCount"`
			IsLiveContent bool     `json:"isLiveContent"`
		} `json:"videoDetails"`
		Microformat struct {
			PlayerMicroformatRenderer struct {
				Category  string `json:"category"`
				ViewCount string `json:"viewCount"`
			} `json:"playerMicroformatRenderer"`
		} `json:"microformat"`
	}

	if json.Unmarshal(jsonSlice, &parsed) == nil && parsed.VideoDetails.VideoID != "" {
		vid := parsed.VideoDetails.VideoID
		t.mu.Lock()
		existing := t.meta[vid]
		if parsed.Microformat.PlayerMicroformatRenderer.Category != "" {
			existing.Category = parsed.Microformat.PlayerMicroformatRenderer.Category
		}
		if len(parsed.VideoDetails.Keywords) > 0 {
			existing.Tags = parsed.VideoDetails.Keywords
		}
		if parsed.VideoDetails.IsLiveContent {
			existing.IsLiveContent = true
		}
		if vc, err := strconv.ParseInt(parsed.VideoDetails.ViewCount, 10, 64); err == nil && vc > 0 {
			existing.ViewCount = vc
		} else if vc, err := strconv.ParseInt(parsed.Microformat.PlayerMicroformatRenderer.ViewCount, 10, 64); err == nil && vc > 0 {
			existing.ViewCount = vc
		}
		t.meta[vid] = existing
		t.mu.Unlock()
	}

	return resp, nil
}

func (t *metaInterceptTransport) getMeta(videoID string) extraVideoMeta {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.meta[videoID]
}

// NativeResolver implements Resolver purely in Go using YouTube's InnerTube API
// and github.com/kkdai/youtube/v2, with yt-dlp unthrottled streaming when available.
type NativeResolver struct {
	httpClient   *http.Client // For API/metadata requests (30s timeout)
	streamClient *http.Client // For continuous audio playback (Timeout: 0)
	transport    *metaInterceptTransport
}

// NewNativeResolver creates a YouTube resolver with separated metadata and streaming clients.
func NewNativeResolver() *NativeResolver {
	tr := newMetaInterceptTransport(http.DefaultTransport)
	return &NativeResolver{
		httpClient: &http.Client{
			Transport: tr,
			Timeout:   30 * time.Second,
		},
		streamClient: &http.Client{
			Transport: tr,
			Timeout:   0, // No client-level deadline so audio streams play to completion
		},
		transport: tr,
	}
}

// NewYtDlpResolver is retained as an alias for NewNativeResolver for backward compatibility.
func NewYtDlpResolver(_ string) (*NativeResolver, error) {
	return NewNativeResolver(), nil
}

func (r *NativeResolver) newYouTubeClient() *youtube.Client {
	return &youtube.Client{
		HTTPClient:  r.streamClient,
		MaxRoutines: 1,
		ChunkSize:   512 * 1024, // 512KB chunks
	}
}

// Resolve fetches track metadata for a query (YouTube URL, video ID, or search keywords).
func (r *NativeResolver) Resolve(ctx context.Context, query string) (*Track, error) {
	trimmed := strings.TrimSpace(query)
	if trimmed == "" {
		return nil, errors.New("empty query")
	}

	var videoID string
	if isDirectVideoTarget(trimmed) {
		if id, err := youtube.ExtractVideoID(trimmed); err == nil && videoIDPattern.MatchString(id) {
			videoID = id
		}
	}

	// If not a direct URL/ID (or if direct ID lookup fails), search via InnerTube
	var video *youtube.Video
	var err error
	if videoID != "" {
		video, err = r.newYouTubeClient().GetVideoContext(ctx, videoID)
	}

	if video == nil || err != nil {
		searchedID, searchErr := r.searchVideoID(ctx, trimmed)
		if searchErr != nil {
			if err != nil {
				return nil, fmt.Errorf("resolve failed: %w", err)
			}
			return nil, fmt.Errorf("search failed: %w", searchErr)
		}
		videoID = searchedID
		video, err = r.newYouTubeClient().GetVideoContext(ctx, videoID)
		if err != nil {
			return nil, fmt.Errorf("fetch video metadata (%s): %w", videoID, err)
		}
	}

	if video.ID == "" {
		return nil, errors.New("no matching video found")
	}

	extra := r.transport.getMeta(video.ID)
	if extra.IsLiveContent || video.Duration == 0 {
		return nil, errors.New("live streams cannot be requested")
	}

	viewCount := int64(video.Views)
	if viewCount == 0 && extra.ViewCount > 0 {
		viewCount = extra.ViewCount
	}

	thumbURL := bestThumbnailURL(video.Thumbnails, video.ID)

	return &Track{
		ID:           video.ID,
		Title:        video.Title,
		Artist:       video.Author,
		Duration:     video.Duration,
		ThumbnailURL: thumbURL,
		WebpageURL:   "https://www.youtube.com/watch?v=" + video.ID,
		Category:     extra.Category,
		ViewCount:    viewCount,
		Tags:         extra.Tags,
		AddedAt:      time.Now(),
	}, nil
}

// findYtDlpBinary locates yt-dlp either in CrowdDJ's AppData bin directory or on the system PATH.
func findYtDlpBinary() string {
	if dir, err := config.ConfigDir(); err == nil {
		candidates := []string{
			filepath.Join(dir, "bin", "yt-dlp.exe"),
			filepath.Join(dir, "bin", "yt-dlp"),
		}
		for _, c := range candidates {
			if fi, err := os.Stat(c); err == nil && !fi.IsDir() {
				return c
			}
		}
	}
	if p, err := exec.LookPath("yt-dlp"); err == nil {
		return p
	}
	return ""
}

// getYtDlpStreamURL invokes yt-dlp to extract the deciphered, unthrottled direct audio stream URL.
func getYtDlpStreamURL(ctx context.Context, binPath, target string) (string, error) {
	trimmed := strings.TrimSpace(target)
	if trimmed == "" {
		return "", errors.New("empty target")
	}
	if !strings.HasPrefix(strings.ToLower(trimmed), "http://") && !strings.HasPrefix(strings.ToLower(trimmed), "https://") {
		trimmed = "https://www.youtube.com/watch?v=" + trimmed
	}

	cmd := exec.CommandContext(ctx, binPath,
		"-g",
		"-f", "bestaudio[ext=webm]/bestaudio/best",
		"--no-warnings",
		trimmed,
	)
	proc.HideWindow(cmd)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("yt-dlp stream url: %w (%s)", err, strings.TrimSpace(stderr.String()))
	}

	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) == "" {
		return "", errors.New("yt-dlp returned no stream URL")
	}
	return strings.TrimSpace(lines[0]), nil
}

// GetAudioStreamURL extracts the direct audio stream URL for a given video ID or URL.
func (r *NativeResolver) GetAudioStreamURL(ctx context.Context, videoIDOrURL string) (string, error) {
	trimmed := strings.TrimSpace(videoIDOrURL)
	if trimmed == "" {
		return "", errors.New("empty video ID or URL")
	}

	// 1. Try yt-dlp first if available to get deciphered, unthrottled streaming URL
	var ytDlpErr error
	if ytBin := findYtDlpBinary(); ytBin != "" {
		var streamURL string
		streamURL, ytDlpErr = getYtDlpStreamURL(ctx, ytBin, trimmed)
		if ytDlpErr == nil && streamURL != "" {
			return streamURL, nil
		}
	}

	// 2. Fall back to pure-Go youtube client
	ytClient := r.newYouTubeClient()
	video, err := ytClient.GetVideoContext(ctx, trimmed)
	if err != nil {
		if ytDlpErr != nil && strings.TrimSpace(ytDlpErr.Error()) != "" {
			return "", fmt.Errorf("get video info: %w — %v", err, ytDlpErr)
		}
		return "", fmt.Errorf("get video info: %w", err)
	}

	format, err := selectBestAudioFormat(video.Formats)
	if err != nil {
		if ytDlpErr != nil && strings.TrimSpace(ytDlpErr.Error()) != "" {
			return "", fmt.Errorf("%w — %v", err, ytDlpErr)
		}
		return "", err
	}

	streamURL, err := ytClient.GetStreamURLContext(ctx, video, format)
	if err != nil {
		if ytDlpErr != nil && strings.TrimSpace(ytDlpErr.Error()) != "" {
			return "", fmt.Errorf("get stream url: %w — %v", err, ytDlpErr)
		}
		return "", fmt.Errorf("get stream url: %w", err)
	}
	return streamURL, nil
}

// OpenAudioStream opens a chunked HTTP stream reader for the best Opus/WebM audio track of videoIDOrURL.
func (r *NativeResolver) OpenAudioStream(ctx context.Context, videoIDOrURL string) (io.ReadCloser, error) {
	trimmed := strings.TrimSpace(videoIDOrURL)
	if trimmed == "" {
		return nil, errors.New("empty video ID or URL")
	}

	// 1. If yt-dlp is available, retrieve the unthrottled direct stream URL and open an HTTP streaming body
	var ytDlpErr error
	if ytBin := findYtDlpBinary(); ytBin != "" {
		var streamURL string
		streamURL, ytDlpErr = getYtDlpStreamURL(ctx, ytBin, trimmed)
		if ytDlpErr == nil && streamURL != "" {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, streamURL, nil)
			if err == nil {
				req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36")
				resp, doErr := r.streamClient.Do(req)
				if doErr == nil && resp.StatusCode >= 200 && resp.StatusCode < 300 {
					return resp.Body, nil
				}
				if resp != nil && resp.Body != nil {
					_ = resp.Body.Close()
				}
			}
		}
	}

	// 2. Fall back to pure-Go youtube client
	ytClient := r.newYouTubeClient()
	video, err := ytClient.GetVideoContext(ctx, trimmed)
	if err != nil {
		if ytDlpErr != nil && strings.TrimSpace(ytDlpErr.Error()) != "" {
			return nil, fmt.Errorf("open audio stream: get video info: %w — %v", err, ytDlpErr)
		}
		return nil, fmt.Errorf("open audio stream: get video info: %w", err)
	}

	format, err := selectBestAudioFormat(video.Formats)
	if err != nil {
		if ytDlpErr != nil && strings.TrimSpace(ytDlpErr.Error()) != "" {
			return nil, fmt.Errorf("open audio stream: %w — %v", err, ytDlpErr)
		}
		return nil, err
	}

	stream, _, err := ytClient.GetStreamContext(ctx, video, format)
	if err != nil {
		if ytDlpErr != nil && strings.TrimSpace(ytDlpErr.Error()) != "" {
			return nil, fmt.Errorf("open audio stream: %w — %v", err, ytDlpErr)
		}
		return nil, fmt.Errorf("open audio stream: %w", err)
	}
	return stream, nil
}

// selectBestAudioFormat picks the highest-bitrate WebM/Opus audio format (e.g. itag 251/250/249).
func selectBestAudioFormat(formats youtube.FormatList) (*youtube.Format, error) {
	var opusWebm []youtube.Format
	var fallbackAudio []youtube.Format

	for _, f := range formats {
		mime := strings.ToLower(f.MimeType)
		if strings.HasPrefix(mime, "audio/webm") && strings.Contains(mime, "opus") {
			opusWebm = append(opusWebm, f)
		} else if strings.HasPrefix(mime, "audio/") || (f.Width == 0 && f.AudioChannels > 0) {
			fallbackAudio = append(fallbackAudio, f)
		}
	}

	if len(opusWebm) > 0 {
		sort.Slice(opusWebm, func(i, j int) bool {
			return opusWebm[i].Bitrate > opusWebm[j].Bitrate
		})
		chosen := opusWebm[0]
		return &chosen, nil
	}

	if len(fallbackAudio) > 0 {
		sort.Slice(fallbackAudio, func(i, j int) bool {
			return fallbackAudio[i].Bitrate > fallbackAudio[j].Bitrate
		})
		chosen := fallbackAudio[0]
		return &chosen, nil
	}

	return nil, errors.New("no compatible audio stream format found")
}

// FetchPlaylist extracts track metadata list from a public YouTube or YouTube Music playlist.
func (r *NativeResolver) FetchPlaylist(ctx context.Context, playlistURL string) ([]*Track, error) {
	trimmed := strings.TrimSpace(playlistURL)
	if trimmed == "" {
		return nil, errors.New("empty playlist URL")
	}

	ytClient := r.newYouTubeClient()
	pl, err := ytClient.GetPlaylistContext(ctx, trimmed)
	if err != nil {
		return nil, fmt.Errorf("fetch playlist: %w", err)
	}

	tracks := make([]*Track, 0, len(pl.Videos))
	for _, entry := range pl.Videos {
		if entry == nil || entry.ID == "" {
			continue
		}
		tracks = append(tracks, &Track{
			ID:           entry.ID,
			Title:        entry.Title,
			Artist:       entry.Author,
			Duration:     entry.Duration,
			ThumbnailURL: bestThumbnailURL(entry.Thumbnails, entry.ID),
			WebpageURL:   "https://www.youtube.com/watch?v=" + entry.ID,
			IsBackup:     true,
			Requester:    "Backup Playlist",
			AddedAt:      time.Now(),
		})
	}

	if len(tracks) == 0 {
		return nil, errors.New("no tracks found in playlist")
	}

	return tracks, nil
}

// searchVideoID queries YouTube's InnerTube /youtubei/v1/search endpoint and returns the top matching video ID.
func (r *NativeResolver) searchVideoID(ctx context.Context, query string) (string, error) {
	payload := map[string]any{
		"context": map[string]any{
			"client": map[string]any{
				"hl":            "en",
				"gl":            "US",
				"clientName":    "WEB",
				"clientVersion": "2.20250101.00.00",
			},
		},
		"query":  query,
		"params": "EgIQAQ==", // Filter: Videos only
	}

	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://www.youtube.com/youtubei/v1/search?prettyPrint=false", bytes.NewReader(bodyBytes))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36")

	resp, err := r.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("innertube search request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("innertube search HTTP %d", resp.StatusCode)
	}

	var root any
	if err := json.NewDecoder(resp.Body).Decode(&root); err != nil {
		return "", fmt.Errorf("decode search response: %w", err)
	}

	if id := findFirstVideoID(root); id != "" {
		return id, nil
	}

	return "", errors.New("no matching video found for query")
}

func findFirstVideoID(node any) string {
	switch v := node.(type) {
	case map[string]any:
		if vr, ok := v["videoRenderer"].(map[string]any); ok {
			if id, ok := vr["videoId"].(string); ok && videoIDPattern.MatchString(id) {
				// Skip live broadcasts if lengthText is missing
				if _, hasLength := vr["lengthText"]; hasLength {
					return id
				}
			}
		}
		for _, child := range v {
			if id := findFirstVideoID(child); id != "" {
				return id
			}
		}
	case []any:
		for _, item := range v {
			if id := findFirstVideoID(item); id != "" {
				return id
			}
		}
	}
	return ""
}

func isDirectVideoTarget(s string) bool {
	lower := strings.ToLower(s)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") ||
		strings.Contains(lower, "youtube.com/") || strings.Contains(lower, "youtu.be/") {
		return true
	}
	// Bare 11-char ID without spaces
	return videoIDPattern.MatchString(s) && !strings.ContainsAny(s, " \t\r\n")
}

func bestThumbnailURL(thumbs youtube.Thumbnails, videoID string) string {
	bestURL := ""
	var bestWidth uint
	for _, t := range thumbs {
		if t.URL != "" && t.Width >= bestWidth {
			bestWidth = t.Width
			bestURL = t.URL
		}
	}
	if bestURL == "" && videoID != "" {
		return "https://i.ytimg.com/vi/" + videoID + "/hqdefault.jpg"
	}
	return bestURL
}

// MockResolver implements Resolver for automated tests without network or external binaries.
type MockResolver struct {
	Tracks        map[string]*Track
	StreamURL     string
	Err           error
	StreamErrByID map[string]error
}

// NewMockResolver returns a mock resolver populated with sample tracks.
func NewMockResolver() *MockResolver {
	return &MockResolver{
		Tracks: map[string]*Track{
			"rick": {
				ID:        "dQw4w9WgXcQ",
				Title:     "Never Gonna Give You Up",
				Artist:    "Rick Astley",
				Duration:  213 * time.Second,
				Category:  "Music",
				ViewCount: 1500000000,
				Tags:      []string{"80s", "pop", "rick astley"},
			},
			"bohemian": {
				ID:        "fJ9rUzIMcZQ",
				Title:     "Bohemian Rhapsody",
				Artist:    "Queen",
				Duration:  359 * time.Second,
				Category:  "Music",
				ViewCount: 1800000000,
				Tags:      []string{"rock", "queen"},
			},
			"longsong": {
				ID:        "longSongID",
				Title:     "10 Hour Relaxing Loop",
				Artist:    "Ambient",
				Duration:  600 * time.Minute,
				Category:  "Entertainment",
				ViewCount: 50000,
			},
		},
		StreamURL:     "http://127.0.0.1:0/mock.opus",
		StreamErrByID: make(map[string]error),
	}
}

func (m *MockResolver) Resolve(ctx context.Context, query string) (*Track, error) {
	if m.Err != nil {
		return nil, m.Err
	}
	q := strings.ToLower(query)
	for key, track := range m.Tracks {
		if strings.Contains(q, key) || strings.Contains(strings.ToLower(track.Title), q) {
			copy := *track
			return &copy, nil
		}
	}
	// Fallback generic track
	return &Track{
		ID:        "genericID",
		Title:     query,
		Artist:    "Unknown Artist",
		Duration:  180 * time.Second,
		Category:  "Music",
		ViewCount: 10000,
	}, nil
}

func (m *MockResolver) GetAudioStreamURL(ctx context.Context, videoIDOrURL string) (string, error) {
	if m.StreamErrByID != nil {
		if err, ok := m.StreamErrByID[videoIDOrURL]; ok && err != nil {
			return "", err
		}
	}
	if m.Err != nil {
		return "", m.Err
	}
	return m.StreamURL, nil
}

func (m *MockResolver) OpenAudioStream(ctx context.Context, videoIDOrURL string) (io.ReadCloser, error) {
	if m.StreamErrByID != nil {
		if err, ok := m.StreamErrByID[videoIDOrURL]; ok && err != nil {
			return nil, err
		}
	}
	if m.Err != nil {
		return nil, m.Err
	}
	return io.NopCloser(bytes.NewReader(nil)), nil
}

func (m *MockResolver) FetchPlaylist(ctx context.Context, playlistURL string) ([]*Track, error) {
	if m.Err != nil {
		return nil, m.Err
	}
	var res []*Track
	for _, t := range m.Tracks {
		copy := *t
		copy.IsBackup = true
		copy.Requester = "Backup Playlist"
		res = append(res, &copy)
	}
	return res, nil
}
