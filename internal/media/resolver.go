package media

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/kkdai/youtube/v2"
	"github.com/mrpoundsign/CrowdDJ/internal/ytauth"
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
	base            http.RoundTripper
	mu              sync.RWMutex
	meta            map[string]extraVideoMeta
	sessionProvider ytauth.SessionProvider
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

func (t *metaInterceptTransport) setSessionProvider(p ytauth.SessionProvider) {
	t.mu.Lock()
	t.sessionProvider = p
	t.mu.Unlock()
}

func (t *metaInterceptTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	t.mu.RLock()
	sp := t.sessionProvider
	t.mu.RUnlock()

	if sp != nil && req != nil && req.URL != nil && strings.HasSuffix(strings.ToLower(req.URL.Host), "youtube.com") {
		ua := strings.ToLower(req.Header.Get("User-Agent"))
		isMobileClient := strings.Contains(ua, "com.google.android.youtube") ||
			strings.Contains(ua, "com.google.ios.youtube") ||
			strings.Contains(ua, "android")
		if !isMobileClient {
			if cookies, err := sp.Cookies(req.Context()); err == nil && len(cookies) > 0 {
				reqCopy := req.Clone(req.Context())
				if reqCopy.Header.Get("Cookie") == "" {
					reqCopy.Header.Set("Cookie", ytauth.FormatCookieHeader(cookies))
				}
				origin := "https://www.youtube.com"
				if strings.EqualFold(req.URL.Host, "music.youtube.com") {
					origin = "https://music.youtube.com"
				}
				for k, vals := range sp.AuthHeaders(origin) {
					if reqCopy.Header.Get(k) == "" && len(vals) > 0 {
						reqCopy.Header.Set(k, vals[0])
					}
				}
				req = reqCopy
			}
		}
	}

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
		if len(t.meta) >= 512 {
			clear(t.meta)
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

// NativeResolver implements Resolver purely in Go using YouTube Music / YouTube
// InnerTube APIs and github.com/kkdai/youtube/v2.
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

// SetSessionProvider attaches an authenticated YouTube session provider for Premium streams.
func (r *NativeResolver) SetSessionProvider(p ytauth.SessionProvider) {
	if r.transport != nil {
		r.transport.setSessionProvider(p)
	}
}

// NewYtDlpResolver is retained as an alias for NewNativeResolver for backward compatibility.
func NewYtDlpResolver(_ string) (*NativeResolver, error) {
	return NewNativeResolver(), nil
}

var ytClientSwitchMu sync.Mutex

func (r *NativeResolver) newYouTubeClient() *youtube.Client {
	return &youtube.Client{
		HTTPClient:  r.streamClient,
		MaxRoutines: 1,
		ChunkSize:   512 * 1024, // 512KB chunks
	}
}

// getVideoWithAuth tries WebClient first when signed in (unlocking Premium itag 141/774),
// otherwise tries IOSClient then WebClient, falling back to AndroidClient.
func (r *NativeResolver) getVideoWithAuth(ctx context.Context, ytClient *youtube.Client, idOrURL string) (*youtube.Video, error) {
	var signedIn bool
	if r.transport != nil {
		r.transport.mu.RLock()
		sp := r.transport.sessionProvider
		r.transport.mu.RUnlock()
		if sp != nil && sp.Status().SignedIn {
			signedIn = true
		}
	}

	tvClient := youtube.ClientInfo{
		Name:      "TVHTML5",
		Version:   "7.20250101.10.00",
		Key:       youtube.WebClient.Key,
		UserAgent: "Mozilla/5.0 (ChromiumStylePlatform) Cobalt/Version",
	}
	candidates := []youtube.ClientInfo{tvClient, youtube.EmbeddedClient, youtube.WebClient}
	if signedIn {
		candidates = []youtube.ClientInfo{youtube.WebClient, tvClient, youtube.EmbeddedClient}
	}

	for _, ci := range candidates {
		ytClientSwitchMu.Lock()
		prev := youtube.DefaultClient
		youtube.DefaultClient = ci
		video, err := ytClient.GetVideoContext(ctx, idOrURL)
		var usable bool
		if err == nil && video != nil && len(video.Formats) > 0 {
			if f, fmtErr := selectBestAudioFormat(video.Formats); fmtErr == nil {
				if u, urlErr := ytClient.GetStreamURLContext(ctx, video, f); urlErr == nil && u != "" {
					usable = true
				}
			}
		}
		youtube.DefaultClient = prev
		ytClientSwitchMu.Unlock()
		if usable {
			return video, nil
		}
	}

	return ytClient.GetVideoContext(ctx, idOrURL)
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
	ytClient := r.newYouTubeClient()
	var video *youtube.Video
	var err error
	if videoID != "" {
		video, err = r.getVideoWithAuth(ctx, ytClient, videoID)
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
		video, err = r.getVideoWithAuth(ctx, ytClient, videoID)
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

func (r *NativeResolver) streamURLProvider() ytauth.StreamURLProvider {
	if r.transport == nil {
		return nil
	}
	r.transport.mu.RLock()
	sp := r.transport.sessionProvider
	r.transport.mu.RUnlock()
	if p, ok := sp.(ytauth.StreamURLProvider); ok {
		return p
	}
	return nil
}

// GetAudioStreamURL extracts the direct audio stream URL for a given video ID or URL.
func (r *NativeResolver) GetAudioStreamURL(ctx context.Context, videoIDOrURL string) (string, error) {
	trimmed := strings.TrimSpace(videoIDOrURL)
	if trimmed == "" {
		return "", errors.New("empty video ID or URL")
	}

	if sup := r.streamURLProvider(); sup != nil {
		extractCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		streamURL, _, err := sup.ExtractAudioStreamURL(extractCtx, trimmed)
		cancel()
		if err == nil && streamURL != "" {
			return streamURL, nil
		}
	}

	ytClient := r.newYouTubeClient()
	video, err := r.getVideoWithAuth(ctx, ytClient, trimmed)
	if err != nil {
		return "", fmt.Errorf("get video info: %w", err)
	}

	format, err := selectBestAudioFormat(video.Formats)
	if err != nil {
		return "", err
	}

	streamURL, err := ytClient.GetStreamURLContext(ctx, video, format)
	if err != nil {
		return "", fmt.Errorf("get stream url: %w", err)
	}
	return streamURL, nil
}

// OpenAudioStream opens a chunked HTTP stream reader for the best Opus/WebM or AAC audio track of videoIDOrURL.
func (r *NativeResolver) OpenAudioStream(ctx context.Context, videoIDOrURL string) (io.ReadCloser, error) {
	trimmed := strings.TrimSpace(videoIDOrURL)
	if trimmed == "" {
		return nil, errors.New("empty video ID or URL")
	}

	if sup := r.streamURLProvider(); sup != nil {
		extractCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		streamURL, ua, err := sup.ExtractAudioStreamURL(extractCtx, trimmed)
		cancel()
		if err != nil {
			log.Printf("WebView2 ExtractAudioStreamURL(%s) failed: %v", trimmed, err)
		} else if streamURL != "" {
			req, reqErr := http.NewRequestWithContext(ctx, http.MethodGet, streamURL, nil)
			if reqErr == nil {
				if ua != "" {
					req.Header.Set("User-Agent", ua)
				}
				req.Header.Set("Origin", "https://music.youtube.com")
				req.Header.Set("Referer", "https://music.youtube.com/")
				resp, doErr := r.streamClient.Do(req)
				if doErr == nil && resp.StatusCode >= 200 && resp.StatusCode < 300 {
					return &resumableHTTPBody{
						ctx:           ctx,
						client:        r.streamClient,
						url:           streamURL,
						userAgent:     ua,
						body:          resp.Body,
						contentLength: resp.ContentLength,
					}, nil
				}
				if doErr != nil {
					log.Printf("WebView2 stream GET(%s) failed: %v", trimmed, doErr)
				} else if resp != nil {
					log.Printf("WebView2 stream GET(%s) HTTP %d", trimmed, resp.StatusCode)
				}
				if resp != nil && resp.Body != nil {
					_ = resp.Body.Close()
				}
			}
		}
	}

	ytClient := r.newYouTubeClient()
	video, err := r.getVideoWithAuth(ctx, ytClient, trimmed)
	if err != nil {
		return nil, fmt.Errorf("open audio stream: get video info: %w", err)
	}

	format, err := selectBestAudioFormat(video.Formats)
	if err != nil {
		return nil, fmt.Errorf("open audio stream: %w", err)
	}

	streamURL, err := ytClient.GetStreamURLContext(ctx, video, format)
	if err == nil && streamURL != "" {
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodGet, streamURL, nil)
		if reqErr == nil {
			req.Header.Set("User-Agent", youtube.AndroidClient.UserAgent)
			resp, doErr := r.streamClient.Do(req)
			if doErr == nil && resp.StatusCode >= 200 && resp.StatusCode < 300 {
				return resp.Body, nil
			}
			if resp != nil && resp.Body != nil {
				_ = resp.Body.Close()
			}
		}
	}

	stream, _, err := ytClient.GetStreamContext(ctx, video, format)
	if err != nil {
		return nil, fmt.Errorf("open audio stream: %w", err)
	}
	return stream, nil
}

// resumableHTTPBody wraps an HTTP response body and transparently resumes via Range
// requests if the CDN closes the TCP connection mid-stream before ContentLength.
type resumableHTTPBody struct {
	ctx           context.Context
	client        *http.Client
	url           string
	userAgent     string
	body          io.ReadCloser
	offset        int64
	contentLength int64
	retries       int
}

func (r *resumableHTTPBody) Read(p []byte) (int, error) {
	for {
		n, err := r.body.Read(p)
		r.offset += int64(n)
		if n > 0 || err == nil {
			return n, err
		}
		if r.ctx.Err() != nil {
			return 0, r.ctx.Err()
		}
		if errors.Is(err, io.EOF) && (r.contentLength <= 0 || r.offset >= r.contentLength) {
			return 0, io.EOF
		}
		if r.retries >= 3 || r.offset == 0 {
			return 0, err
		}
		r.retries++
		_ = r.body.Close()

		req, reqErr := http.NewRequestWithContext(r.ctx, http.MethodGet, r.url, nil)
		if reqErr != nil {
			return 0, err
		}
		if r.userAgent != "" {
			req.Header.Set("User-Agent", r.userAgent)
		}
		req.Header.Set("Origin", "https://music.youtube.com")
		req.Header.Set("Referer", "https://music.youtube.com/")
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", r.offset))

		resp, doErr := r.client.Do(req)
		if doErr != nil || resp == nil {
			if resp != nil && resp.Body != nil {
				_ = resp.Body.Close()
			}
			return 0, err
		}
		if resp.StatusCode != http.StatusPartialContent && (resp.StatusCode < 200 || resp.StatusCode >= 300) {
			_ = resp.Body.Close()
			return 0, err
		}
		r.body = resp.Body
	}
}

func (r *resumableHTTPBody) Close() error {
	if r.body != nil {
		return r.body.Close()
	}
	return nil
}

// selectBestAudioFormat picks the highest-quality audio stream, preferring Premium 256 kbps
// Opus (itag 774) / AAC (itag 141) when available, then standard WebM/Opus (itag 251/250/249).
func selectBestAudioFormat(formats youtube.FormatList) (*youtube.Format, error) {
	var premiumOpus []youtube.Format
	var premiumAAC []youtube.Format
	var opusWebm []youtube.Format
	var fallbackAudio []youtube.Format

	for _, f := range formats {
		mime := strings.ToLower(f.MimeType)
		isOpusWebm := strings.HasPrefix(mime, "audio/webm") && strings.Contains(mime, "opus")
		isAACMp4 := strings.HasPrefix(mime, "audio/mp4") && strings.Contains(mime, "mp4a")

		switch {
		case isOpusWebm && (f.ItagNo == 774 || f.Bitrate >= 200000):
			premiumOpus = append(premiumOpus, f)
		case isAACMp4 && (f.ItagNo == 141 || f.Bitrate >= 200000):
			premiumAAC = append(premiumAAC, f)
		case isOpusWebm:
			opusWebm = append(opusWebm, f)
		case strings.HasPrefix(mime, "audio/") || (f.Width == 0 && f.AudioChannels > 0):
			fallbackAudio = append(fallbackAudio, f)
		}
	}

	pickHighestBitrate := func(list []youtube.Format) *youtube.Format {
		sort.Slice(list, func(i, j int) bool {
			return list[i].Bitrate > list[j].Bitrate
		})
		chosen := list[0]
		return &chosen
	}

	switch {
	case len(premiumOpus) > 0:
		return pickHighestBitrate(premiumOpus), nil
	case len(premiumAAC) > 0:
		return pickHighestBitrate(premiumAAC), nil
	case len(opusWebm) > 0:
		return pickHighestBitrate(opusWebm), nil
	case len(fallbackAudio) > 0:
		return pickHighestBitrate(fallbackAudio), nil
	default:
		return nil, errors.New("no compatible audio stream format found")
	}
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

// searchVideoID queries YouTube Music's InnerTube WEB_REMIX endpoint for an official
// Song / Art Track first, falling back to regular YouTube WEB search if no Song matches.
func (r *NativeResolver) searchVideoID(ctx context.Context, query string) (string, error) {
	if id, err := r.searchYouTubeMusicID(ctx, query); err == nil && id != "" {
		return id, nil
	}
	return r.searchYouTubeWebID(ctx, query)
}

func (r *NativeResolver) searchYouTubeMusicID(ctx context.Context, query string) (string, error) {
	payload := map[string]any{
		"context": map[string]any{
			"client": map[string]any{
				"hl":            "en",
				"gl":            "US",
				"clientName":    "WEB_REMIX",
				"clientVersion": "1.20250101.01.00",
			},
		},
		"query":  query,
		"params": "EgWKAQIIAWoKEAMQBBAJEAoQBQ==", // Filter: YouTube Music Songs (Art Tracks)
	}

	root, err := r.postInnerTubeSearch(ctx, "https://music.youtube.com/youtubei/v1/search?prettyPrint=false", payload, "https://music.youtube.com")
	if err != nil {
		return "", err
	}
	if id := findFirstMusicSongID(root); id != "" {
		return id, nil
	}
	return "", errors.New("no matching YouTube Music song found for query")
}

func (r *NativeResolver) searchYouTubeWebID(ctx context.Context, query string) (string, error) {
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

	root, err := r.postInnerTubeSearch(ctx, "https://www.youtube.com/youtubei/v1/search?prettyPrint=false", payload, "https://www.youtube.com")
	if err != nil {
		return "", err
	}
	if id := findFirstVideoID(root); id != "" {
		return id, nil
	}
	return "", errors.New("no matching video found for query")
}

func (r *NativeResolver) postInnerTubeSearch(ctx context.Context, endpoint string, payload map[string]any, origin string) (any, error) {
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36")
	if origin != "" {
		req.Header.Set("Origin", origin)
		req.Header.Set("Referer", origin+"/")
	}

	resp, err := r.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("innertube search request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("innertube search HTTP %d", resp.StatusCode)
	}

	var root any
	if err := json.NewDecoder(resp.Body).Decode(&root); err != nil {
		return nil, fmt.Errorf("decode search response: %w", err)
	}
	return root, nil
}

// findFirstMusicSongID extracts the best Song videoId from a WEB_REMIX search tree,
// preferring official Art Tracks (MUSIC_VIDEO_TYPE_ATV) over other song items.
func findFirstMusicSongID(node any) string {
	var firstFallback string
	var walk func(any) string
	walk = func(n any) string {
		switch v := n.(type) {
		case map[string]any:
			if item, ok := v["musicResponsiveListItemRenderer"].(map[string]any); ok {
				id, isATV := extractMusicListItemVideoID(item)
				if id != "" {
					if isATV {
						return id
					}
					if firstFallback == "" {
						firstFallback = id
					}
				}
			}
			for _, child := range v {
				if id := walk(child); id != "" {
					return id
				}
			}
		case []any:
			for _, item := range v {
				if id := walk(item); id != "" {
					return id
				}
			}
		}
		return ""
	}
	if atvID := walk(node); atvID != "" {
		return atvID
	}
	return firstFallback
}

func extractMusicListItemVideoID(item map[string]any) (videoID string, isATV bool) {
	if pid, ok := item["playlistItemData"].(map[string]any); ok {
		if id, ok := pid["videoId"].(string); ok && videoIDPattern.MatchString(id) {
			videoID = id
		}
	}

	// Inspect watchEndpoint nodes inside the item for videoId (fallback) and musicVideoType.
	var inspect func(any)
	inspect = func(n any) {
		switch v := n.(type) {
		case map[string]any:
			if we, ok := v["watchEndpoint"].(map[string]any); ok {
				if videoID == "" {
					if id, ok := we["videoId"].(string); ok && videoIDPattern.MatchString(id) {
						videoID = id
					}
				}
				if cfgs, ok := we["watchEndpointMusicSupportedConfigs"].(map[string]any); ok {
					if mcfg, ok := cfgs["watchEndpointMusicConfig"].(map[string]any); ok {
						if mvt, ok := mcfg["musicVideoType"].(string); ok && mvt == "MUSIC_VIDEO_TYPE_ATV" {
							isATV = true
						}
					}
				}
			}
			for _, child := range v {
				inspect(child)
			}
		case []any:
			for _, child := range v {
				inspect(child)
			}
		}
	}
	inspect(item)
	return videoID, isATV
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
