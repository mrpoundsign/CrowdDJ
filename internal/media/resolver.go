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
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kkdai/youtube/v2"
	"github.com/mrpoundsign/CrowdDJ/internal/audio"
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

	if req != nil && req.URL != nil {
		host := strings.ToLower(req.URL.Hostname())
		if host == "youtube.com" || strings.HasSuffix(host, ".youtube.com") {
			ua := strings.ToLower(req.Header.Get("User-Agent"))
			isMobileClient := strings.Contains(ua, "com.google.android.youtube") ||
				strings.Contains(ua, "com.google.ios.youtube") ||
				strings.Contains(ua, "android")

			var reqCopy *http.Request
			ensureCopy := func() *http.Request {
				if reqCopy == nil {
					reqCopy = req.Clone(req.Context())
				}
				return reqCopy
			}

			// kkdai/youtube/v2 hardcodes X-Youtube-Client-Name: 3 (ANDROID) for all clients;
			// align it with non-mobile clients so InnerTube does not reject with HTTP 400.
			if !isMobileClient && strings.Contains(req.URL.Path, "/youtubei/v1/") && req.Header.Get("X-Youtube-Client-Name") == "3" {
				cver := strings.TrimSpace(req.Header.Get("X-Youtube-Client-Version"))
				clientID := "1"
				switch {
				case strings.Contains(ua, "cobalt") || strings.HasPrefix(cver, "7."):
					clientID = "7"
				case strings.HasPrefix(cver, "1.1970"):
					clientID = "56"
				}
				ensureCopy().Header.Set("X-Youtube-Client-Name", clientID)
			}

			if sp != nil && !isMobileClient {
				if cookies, err := sp.Cookies(req.Context()); err == nil && len(cookies) > 0 {
					rc := ensureCopy()
					if rc.Header.Get("Cookie") == "" {
						rc.Header.Set("Cookie", ytauth.FormatCookieHeaderForHost(cookies, host))
					}
					origin := "https://www.youtube.com"
					if host == "music.youtube.com" {
						origin = "https://music.youtube.com"
					}
					for k, vals := range sp.AuthHeaders(origin) {
						if rc.Header.Get(k) == "" && len(vals) > 0 {
							rc.Header.Set(k, vals[0])
						}
					}
				}
			}

			if reqCopy != nil {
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

func (r *NativeResolver) sessionProvider() ytauth.SessionProvider {
	if r.transport == nil {
		return nil
	}
	r.transport.mu.RLock()
	sp := r.transport.sessionProvider
	r.transport.mu.RUnlock()
	return sp
}

func (r *NativeResolver) isSignedIn() bool {
	sp := r.sessionProvider()
	return sp != nil && sp.Status().SignedIn
}

func tvHTML5ClientInfo() youtube.ClientInfo {
	return youtube.ClientInfo{
		Name:      "TVHTML5",
		Version:   "7.20261201.10.00",
		Key:       youtube.WebClient.Key,
		UserAgent: "Mozilla/5.0 (ChromiumStylePlatform) Cobalt/Version",
	}
}

func isPlayabilityError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, youtube.ErrVideoPrivate) || errors.Is(err, youtube.ErrLoginRequired) || errors.Is(err, youtube.ErrBotCheck) {
		return true
	}
	var psErr *youtube.ErrPlayabiltyStatus
	return errors.As(err, &psErr)
}

func (r *NativeResolver) resolveCandidateStreamURL(ctx context.Context, ci youtube.ClientInfo, idOrURL string) (*youtube.Video, *youtube.Format, string, error) {
	ytClientSwitchMu.Lock()
	prev := youtube.DefaultClient
	youtube.DefaultClient = ci
	ytClient := r.newYouTubeClient()
	video, err := ytClient.GetVideoContext(ctx, idOrURL)
	var format *youtube.Format
	var streamURL string
	if err == nil && video != nil && len(video.Formats) > 0 {
		format, err = selectBestAudioFormat(video.Formats)
		if err == nil {
			streamURL, err = ytClient.GetStreamURLContext(ctx, video, format)
			if err == nil && streamURL == "" {
				err = errors.New("empty stream url")
			}
		}
	} else if err == nil {
		err = youtube.ErrNoFormat
	}
	youtube.DefaultClient = prev
	ytClientSwitchMu.Unlock()
	if err != nil {
		return nil, nil, "", err
	}
	return video, format, streamURL, nil
}

// getVideoWithAuth tries WebClient first when signed in (unlocking Premium itag 141/774),
// otherwise tries TVHTML5, EmbeddedClient, WebClient, and AndroidClient using a fresh
// youtube.Client per attempt so DefaultClient pointer aliasing cannot occur.
func (r *NativeResolver) getVideoWithAuth(ctx context.Context, _ *youtube.Client, idOrURL string) (*youtube.Video, error) {
	tvClient := tvHTML5ClientInfo()
	candidates := []youtube.ClientInfo{tvClient, youtube.EmbeddedClient, youtube.WebClient, youtube.AndroidClient}
	if r.isSignedIn() {
		candidates = []youtube.ClientInfo{youtube.WebClient, tvClient, youtube.EmbeddedClient, youtube.AndroidClient}
	}

	var playabilityErr error
	var lastErr error
	for _, ci := range candidates {
		video, _, _, err := r.resolveCandidateStreamURL(ctx, ci, idOrURL)
		if err == nil && video != nil {
			return video, nil
		}
		if err != nil {
			if isPlayabilityError(err) && playabilityErr == nil {
				playabilityErr = err
			} else {
				lastErr = err
			}
		}
	}
	if playabilityErr != nil {
		return nil, playabilityErr
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, errors.New("get video info: no playable formats found")
}

type limitToMusicCtxKey struct{}

// WithLimitToMusic attaches the LimitToMusic search preference to ctx.
func WithLimitToMusic(ctx context.Context, limit bool) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, limitToMusicCtxKey{}, limit)
}

func limitToMusicFromContext(ctx context.Context) bool {
	if ctx != nil {
		if limit, ok := ctx.Value(limitToMusicCtxKey{}).(bool); ok {
			return limit
		}
	}
	return true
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

	var extra extraVideoMeta
	if r.transport != nil {
		extra = r.transport.getMeta(video.ID)
	}
	if extra.Category == "" && r.httpClient != nil {
		if cat, isLive, catErr := r.fetchVideoCategory(ctx, video.ID); catErr == nil {
			if cat != "" {
				extra.Category = cat
			}
			if isLive {
				extra.IsLiveContent = true
			}
		}
	}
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

func (r *NativeResolver) sabrStreamProvider() ytauth.SABRStreamProvider {
	if r.transport == nil {
		return nil
	}
	r.transport.mu.RLock()
	sp := r.transport.sessionProvider
	r.transport.mu.RUnlock()
	if p, ok := sp.(ytauth.SABRStreamProvider); ok {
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

	tvClient := tvHTML5ClientInfo()
	candidates := []youtube.ClientInfo{youtube.AndroidClient, tvClient, youtube.EmbeddedClient, youtube.WebClient}
	if r.isSignedIn() {
		candidates = []youtube.ClientInfo{youtube.WebClient, youtube.AndroidClient, tvClient, youtube.EmbeddedClient}
	}

	var playabilityErr error
	var lastErr error
	for _, ci := range candidates {
		_, _, streamURL, err := r.resolveCandidateStreamURL(ctx, ci, trimmed)
		if err == nil && streamURL != "" {
			return streamURL, nil
		}
		if err != nil {
			if isPlayabilityError(err) && playabilityErr == nil {
				playabilityErr = err
			} else {
				lastErr = err
			}
		}
	}
	if playabilityErr != nil {
		return "", fmt.Errorf("get video info: %w", playabilityErr)
	}
	if lastErr != nil {
		return "", fmt.Errorf("get stream url: %w", lastErr)
	}
	return "", errors.New("get stream url: no compatible audio stream format found")
}

// OpenAudioStream opens a resumable HTTP stream reader for the best Opus/WebM or AAC audio track of videoIDOrURL.
func (r *NativeResolver) OpenAudioStream(ctx context.Context, videoIDOrURL string) (io.ReadCloser, error) {
	trimmed := strings.TrimSpace(videoIDOrURL)
	if trimmed == "" {
		return nil, errors.New("empty video ID or URL")
	}

	sabrSup := r.sabrStreamProvider()
	sup := r.streamURLProvider()
	if sabrSup != nil {
		extractCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		res, err := sabrSup.ExtractAudioStream(extractCtx, trimmed)
		cancel()
		if err != nil {
			log.Printf("WebView2 ExtractAudioStream(%s) failed: %v", trimmed, err)
		} else if res != nil {
			switch {
			case res.DirectURL != "":
				body, openErr := openHTTPStream(ctx, r.streamClient, openStreamOpts{
					url:       res.DirectURL,
					userAgent: res.UserAgent,
					origin:    "https://music.youtube.com",
					referer:   "https://music.youtube.com/",
					chunkSize: 0,
					refreshURL: func(rCtx context.Context) (string, string, error) {
						refreshed, rErr := sabrSup.ExtractAudioStream(rCtx, trimmed)
						if rErr != nil {
							return "", "", rErr
						}
						if refreshed == nil || refreshed.DirectURL == "" {
							return "", "", errors.New("refreshed stream did not return direct URL")
						}
						return refreshed.DirectURL, refreshed.UserAgent, nil
					},
				})
				if openErr == nil {
					return body, nil
				}
				log.Printf("WebView2 stream open(%s) failed: %v", trimmed, openErr)
			case res.SABR != nil:
				body, openErr := openSABRAudioStream(ctx, r.streamClient, res.SABR, func(rCtx context.Context) (*ytauth.SABRSession, error) {
					refreshed, rErr := sabrSup.ExtractAudioStream(rCtx, trimmed)
					if rErr != nil {
						return nil, rErr
					}
					if refreshed == nil || refreshed.SABR == nil {
						return nil, errors.New("refreshed stream did not return SABR session")
					}
					return refreshed.SABR, nil
				})
				if openErr == nil {
					return body, nil
				}
				log.Printf("WebView2 SABR stream open(%s) failed: %v", trimmed, openErr)
			}
		}
	} else if sup != nil {
		extractCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		streamURL, ua, err := sup.ExtractAudioStreamURL(extractCtx, trimmed)
		cancel()
		if err != nil {
			log.Printf("WebView2 ExtractAudioStreamURL(%s) failed: %v", trimmed, err)
		} else if streamURL != "" {
			body, openErr := openHTTPStream(ctx, r.streamClient, openStreamOpts{
				url:       streamURL,
				userAgent: ua,
				origin:    "https://music.youtube.com",
				referer:   "https://music.youtube.com/",
				chunkSize: 0,
				refreshURL: func(rCtx context.Context) (string, string, error) {
					return sup.ExtractAudioStreamURL(rCtx, trimmed)
				},
			})
			if openErr == nil {
				return body, nil
			}
			log.Printf("WebView2 stream open(%s) failed: %v", trimmed, openErr)
		}
	}

	tvClient := tvHTML5ClientInfo()
	candidates := []youtube.ClientInfo{youtube.AndroidClient, tvClient, youtube.EmbeddedClient, youtube.WebClient}
	if sabrSup == nil && sup == nil && r.isSignedIn() {
		candidates = []youtube.ClientInfo{youtube.WebClient, youtube.AndroidClient, tvClient, youtube.EmbeddedClient}
	}

	var streamOpenErr error
	var playabilityErr error
	var resolveErr error
	for _, ci := range candidates {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		_, format, streamURL, err := r.resolveCandidateStreamURL(ctx, ci, trimmed)
		if err != nil {
			if isPlayabilityError(err) && playabilityErr == nil {
				playabilityErr = err
			} else {
				resolveErr = err
			}
			log.Printf("InnerTube %s resolve(%s) failed: %v", ci.Name, trimmed, err)
			continue
		}

		origin, referer := "", ""
		if !strings.EqualFold(ci.Name, youtube.AndroidClient.Name) {
			origin = "https://www.youtube.com"
			referer = "https://www.youtube.com/"
		}

		clientInfo := ci
		var clen int64
		if format != nil {
			clen = format.ContentLength
		}
		body, openErr := openHTTPStream(ctx, r.streamClient, openStreamOpts{
			url:           streamURL,
			userAgent:     clientInfo.UserAgent,
			origin:        origin,
			referer:       referer,
			chunkSize:     1024 * 1024, // 1 MiB bounded Range chunks
			contentLength: clen,
			refreshURL: func(rCtx context.Context) (string, string, error) {
				_, _, newURL, rErr := r.resolveCandidateStreamURL(rCtx, clientInfo, trimmed)
				if rErr != nil {
					return "", "", rErr
				}
				return newURL, clientInfo.UserAgent, nil
			},
		})
		if openErr == nil {
			return body, nil
		}
		log.Printf("InnerTube %s stream open(%s) failed: %v", ci.Name, trimmed, openErr)
		streamOpenErr = openErr
	}

	if streamOpenErr != nil {
		return nil, fmt.Errorf("open audio stream: %w", streamOpenErr)
	}
	if playabilityErr != nil {
		return nil, fmt.Errorf("open audio stream: %w", playabilityErr)
	}
	if resolveErr != nil {
		return nil, fmt.Errorf("open audio stream: %w", resolveErr)
	}
	return nil, errors.New("open audio stream: all YouTube clients failed")
}

const maxALRRedirects = 5

type httpStatusError struct {
	StatusCode int
}

func (e *httpStatusError) Error() string {
	return fmt.Sprintf("unexpected status code: %d", e.StatusCode)
}

type prefixReadCloser struct {
	prefix []byte
	off    int
	rc     io.ReadCloser
}

func (p *prefixReadCloser) Read(b []byte) (int, error) {
	if p.off < len(p.prefix) {
		n := copy(b, p.prefix[p.off:])
		p.off += n
		return n, nil
	}
	if p.rc == nil {
		return 0, io.EOF
	}
	return p.rc.Read(b)
}

func (p *prefixReadCloser) Close() error {
	if p.rc != nil {
		return p.rc.Close()
	}
	return nil
}

func stripStreamQueryParams(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil || u.RawQuery == "" {
		return rawURL
	}
	drop := map[string]struct{}{
		"range": {},
		"rn":    {},
		"rbuf":  {},
		"ump":   {},
		"srfvp": {},
		"alr":   {},
	}
	parts := strings.Split(u.RawQuery, "&")
	kept := make([]string, 0, len(parts))
	for _, part := range parts {
		if part == "" {
			continue
		}
		key := part
		if before, _, ok := strings.Cut(part, "="); ok {
			key = before
		}
		if unescaped, uErr := url.QueryUnescape(key); uErr == nil {
			key = unescaped
		}
		if _, shouldDrop := drop[strings.ToLower(key)]; shouldDrop {
			continue
		}
		kept = append(kept, part)
	}
	u.RawQuery = strings.Join(kept, "&")
	return u.String()
}

func extractQueryParam(rawURL, key string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	return u.Query().Get(key)
}

func extractQueryContentLength(rawURL string) int64 {
	raw := extractQueryParam(rawURL, "clen")
	if raw == "" {
		return 0
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

func isCompatibleStreamURL(oldURL, newURL string) bool {
	oldItag := extractQueryParam(oldURL, "itag")
	newItag := extractQueryParam(newURL, "itag")
	if oldItag != "" && newItag != "" && oldItag != newItag {
		return false
	}
	oldClen := extractQueryContentLength(oldURL)
	newClen := extractQueryContentLength(newURL)
	if oldClen > 0 && newClen > 0 && oldClen != newClen {
		return false
	}
	return true
}

func parseContentRange(header string) (start, end, total int64, ok bool) {
	trimmed := strings.TrimSpace(header)
	if len(trimmed) < 6 || !strings.EqualFold(trimmed[:6], "bytes ") {
		return 0, 0, 0, false
	}
	rest := strings.TrimSpace(trimmed[6:])
	slash := strings.IndexByte(rest, '/')
	if slash <= 0 {
		return 0, 0, 0, false
	}
	rangePart := strings.TrimSpace(rest[:slash])
	totalPart := strings.TrimSpace(rest[slash+1:])

	dash := strings.IndexByte(rangePart, '-')
	if dash <= 0 {
		return 0, 0, 0, false
	}
	sVal, err1 := strconv.ParseInt(strings.TrimSpace(rangePart[:dash]), 10, 64)
	eVal, err2 := strconv.ParseInt(strings.TrimSpace(rangePart[dash+1:]), 10, 64)
	if err1 != nil || err2 != nil || sVal < 0 || eVal < sVal {
		return 0, 0, 0, false
	}

	if totalPart == "*" {
		return sVal, eVal, -1, true
	}
	tVal, err3 := strconv.ParseInt(totalPart, 10, 64)
	if err3 != nil || tVal <= 0 {
		return 0, 0, 0, false
	}
	return sVal, eVal, tVal, true
}

func doAudioGETWithALR(ctx context.Context, client *http.Client, rawURL, userAgent, origin, referer, rangeHeader string) (*http.Response, []byte, string, error) {
	if client == nil {
		client = http.DefaultClient
	}
	curURL := stripStreamQueryParams(rawURL)

	for hop := range maxALRRedirects {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, curURL, nil)
		if err != nil {
			return nil, nil, curURL, err
		}
		if userAgent != "" {
			req.Header.Set("User-Agent", userAgent)
		}
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		if referer != "" {
			req.Header.Set("Referer", referer)
		}
		if rangeHeader != "" {
			req.Header.Set("Range", rangeHeader)
		}

		resp, err := client.Do(req)
		if err != nil {
			return nil, nil, curURL, err
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			_ = resp.Body.Close()
			return nil, nil, curURL, &httpStatusError{StatusCode: resp.StatusCode}
		}

		var hdr [8]byte
		n, readErr := io.ReadFull(resp.Body, hdr[:])
		if readErr != nil && !errors.Is(readErr, io.EOF) && !errors.Is(readErr, io.ErrUnexpectedEOF) {
			_ = resp.Body.Close()
			return nil, nil, curURL, readErr
		}
		peek := append([]byte(nil), hdr[:n]...)

		contentType := strings.ToLower(resp.Header.Get("Content-Type"))
		isALR := (n >= 7 && (bytes.HasPrefix(peek, []byte("https://")) || bytes.HasPrefix(peek, []byte("http://")))) ||
			(strings.HasPrefix(contentType, "text/plain") && n > 0)
		if isALR {
			rest, restErr := io.ReadAll(io.LimitReader(resp.Body, 8192))
			_ = resp.Body.Close()
			if restErr != nil {
				return nil, nil, curURL, fmt.Errorf("read googlevideo ALR redirect: %w", restErr)
			}
			redirectRaw := strings.TrimSpace(string(append(peek, rest...)))
			parsed, parseErr := url.Parse(redirectRaw)
			if parseErr != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
				return nil, nil, curURL, errors.New("invalid googlevideo ALR redirect body")
			}
			nextURL := stripStreamQueryParams(redirectRaw)
			log.Printf("Following googlevideo ALR redirect (%d/%d) to %s", hop+1, maxALRRedirects, parsed.Host)
			curURL = nextURL
			continue
		}

		return resp, peek, curURL, nil
	}

	return nil, nil, curURL, fmt.Errorf("too many googlevideo ALR redirects (%d)", maxALRRedirects)
}

type openStreamOpts struct {
	url           string
	userAgent     string
	origin        string
	referer       string
	chunkSize     int64
	contentLength int64
	refreshURL    func(ctx context.Context) (string, string, error)
}

func openHTTPStream(ctx context.Context, client *http.Client, opts openStreamOpts) (*resumableHTTPBody, error) {
	rangeHeader := ""
	if opts.chunkSize > 0 {
		end := opts.chunkSize - 1
		if opts.contentLength > 0 && end >= opts.contentLength {
			end = opts.contentLength - 1
		}
		rangeHeader = fmt.Sprintf("bytes=0-%d", end)
	}

	resp, peek, finalURL, err := doAudioGETWithALR(ctx, client, opts.url, opts.userAgent, opts.origin, opts.referer, rangeHeader)
	if err != nil {
		return nil, err
	}

	if !audio.IsSupportedContainerHeader(peek) {
		ct := resp.Header.Get("Content-Type")
		status := resp.StatusCode
		_ = resp.Body.Close()
		log.Printf("Rejected non-audio stream response (status=%d content-type=%q header=%x)", status, ct, peek)
		return nil, fmt.Errorf("unsupported audio container header: %x", peek)
	}

	var contentLength int64
	var crEnd int64 = -1
	if resp.StatusCode == http.StatusPartialContent {
		if _, endPos, total, ok := parseContentRange(resp.Header.Get("Content-Range")); ok {
			crEnd = endPos
			if total > 0 {
				contentLength = total
			}
		}
	} else if resp.ContentLength > 0 {
		contentLength = resp.ContentLength
	}
	if contentLength <= 0 && opts.contentLength > 0 {
		contentLength = opts.contentLength
	}
	if contentLength <= 0 {
		contentLength = extractQueryContentLength(finalURL)
	}

	chunkSize := opts.chunkSize
	var chunkEnd int64
	if chunkSize > 0 {
		switch resp.StatusCode {
		case http.StatusPartialContent:
			switch {
			case crEnd >= 0:
				chunkEnd = crEnd
			case resp.ContentLength > 0:
				chunkEnd = resp.ContentLength - 1
			default:
				chunkEnd = chunkSize - 1
			}
		case http.StatusOK:
			chunkSize = 0
		}
	}

	return &resumableHTTPBody{
		ctx:           ctx,
		client:        client,
		url:           finalURL,
		userAgent:     opts.userAgent,
		origin:        opts.origin,
		referer:       opts.referer,
		body:          &prefixReadCloser{prefix: peek, rc: resp.Body},
		contentLength: contentLength,
		chunkSize:     chunkSize,
		chunkEnd:      chunkEnd,
		maxRetries:    5,
		refreshURL:    opts.refreshURL,
	}, nil
}

// resumableHTTPBody wraps an HTTP response body and transparently resumes via Range
// requests if the CDN closes the TCP connection mid-stream before ContentLength or at chunk boundaries.
type resumableHTTPBody struct {
	ctx              context.Context
	client           *http.Client
	url              string
	userAgent        string
	origin           string
	referer          string
	body             io.ReadCloser
	offset           int64
	contentLength    int64
	chunkSize        int64
	chunkEnd         int64
	retries          int
	maxRetries       int
	bytesSinceResume int64
	needsResume      bool
	lastErr          error
	refreshURL       func(ctx context.Context) (string, string, error)
	refreshed        bool
}

func (r *resumableHTTPBody) Read(p []byte) (int, error) {
	for {
		if r.needsResume {
			if err := r.resume(); err != nil {
				return 0, err
			}
			r.needsResume = false
		}
		if r.body == nil {
			return 0, io.EOF
		}

		n, err := r.body.Read(p)
		r.offset += int64(n)
		if n > 0 {
			r.bytesSinceResume += int64(n)
			if r.bytesSinceResume >= 64*1024 {
				r.retries = 0
				r.refreshed = false
			}
		}
		if err == nil {
			return n, nil
		}
		if r.ctx.Err() != nil {
			return n, r.ctx.Err()
		}

		isTrueEOF := errors.Is(err, io.EOF) &&
			((r.contentLength > 0 && r.offset >= r.contentLength) ||
				(r.contentLength <= 0 && r.chunkSize <= 0) ||
				(r.contentLength <= 0 && r.chunkSize > 0 && r.offset <= r.chunkEnd))
		if isTrueEOF {
			return n, io.EOF
		}

		r.lastErr = err
		if n > 0 {
			r.needsResume = true
			return n, nil
		}

		if resumeErr := r.resume(); resumeErr != nil {
			if errors.Is(resumeErr, io.EOF) {
				return 0, io.EOF
			}
			return 0, resumeErr
		}
	}
}

func (r *resumableHTTPBody) resume() error {
	if r.body != nil {
		_ = r.body.Close()
		r.body = nil
	}

	isPlannedChunk := r.chunkSize > 0 && errors.Is(r.lastErr, io.EOF) && r.offset > r.chunkEnd
	wasPlannedChunk := isPlannedChunk
	lastErr := r.lastErr

	maxRetries := r.maxRetries
	if maxRetries <= 0 {
		maxRetries = 5
	}

	for {
		if !isPlannedChunk {
			r.retries++
			if r.retries > maxRetries {
				if lastErr != nil {
					return lastErr
				}
				return io.ErrUnexpectedEOF
			}
			if !testing.Testing() {
				backoff := min(time.Duration(r.retries)*200*time.Millisecond, 1500*time.Millisecond)
				timer := time.NewTimer(backoff)
				select {
				case <-r.ctx.Done():
					timer.Stop()
					return r.ctx.Err()
				case <-timer.C:
				}
			}
		}
		isPlannedChunk = false

		if r.contentLength > 0 && r.offset >= r.contentLength {
			return io.EOF
		}

		rangeHeader := fmt.Sprintf("bytes=%d-", r.offset)
		var reqEnd int64
		if r.chunkSize > 0 {
			reqEnd = r.offset + r.chunkSize - 1
			if r.contentLength > 0 && reqEnd >= r.contentLength {
				reqEnd = r.contentLength - 1
			}
			rangeHeader = fmt.Sprintf("bytes=%d-%d", r.offset, reqEnd)
		}

		resp, peek, finalURL, err := doAudioGETWithALR(r.ctx, r.client, r.url, r.userAgent, r.origin, r.referer, rangeHeader)
		if err != nil {
			if statusErr, ok := errors.AsType[*httpStatusError](err); ok {
				if statusErr.StatusCode == http.StatusRequestedRangeNotSatisfiable &&
					((r.contentLength > 0 && r.offset >= r.contentLength) || (r.contentLength <= 0 && wasPlannedChunk)) {
					return io.EOF
				}
				if (statusErr.StatusCode == http.StatusForbidden || statusErr.StatusCode == http.StatusGone) &&
					r.refreshURL != nil && !r.refreshed {
					refreshCtx, cancel := context.WithTimeout(r.ctx, 20*time.Second)
					newURL, newUA, refreshErr := r.refreshURL(refreshCtx)
					cancel()
					r.refreshed = true
					if refreshErr == nil && newURL != "" && isCompatibleStreamURL(r.url, newURL) {
						r.url = stripStreamQueryParams(newURL)
						if newUA != "" {
							r.userAgent = newUA
						}
						if r.retries > 0 {
							r.retries--
						}
						isPlannedChunk = true
						continue
					}
				}
			}
			lastErr = err
			continue
		}

		r.url = finalURL
		if resp.StatusCode == http.StatusPartialContent {
			if _, endPos, total, ok := parseContentRange(resp.Header.Get("Content-Range")); ok {
				if r.contentLength <= 0 && total > 0 {
					r.contentLength = total
				}
				if r.chunkSize > 0 {
					switch {
					case endPos >= 0:
						r.chunkEnd = endPos
					case resp.ContentLength > 0:
						r.chunkEnd = r.offset + resp.ContentLength - 1
					default:
						r.chunkEnd = reqEnd
					}
				}
			} else if r.chunkSize > 0 {
				if resp.ContentLength > 0 {
					r.chunkEnd = r.offset + resp.ContentLength - 1
				} else {
					r.chunkEnd = reqEnd
				}
			}
			r.body = &prefixReadCloser{prefix: peek, rc: resp.Body}
			r.bytesSinceResume = 0
			return nil
		}

		if resp.StatusCode == http.StatusOK {
			full := &prefixReadCloser{prefix: peek, rc: resp.Body}
			if r.offset <= 32*1024*1024 {
				if _, skipErr := io.CopyN(io.Discard, full, r.offset); skipErr == nil {
					r.body = full
					r.chunkSize = 0
					r.bytesSinceResume = 0
					return nil
				} else {
					lastErr = skipErr
				}
			} else {
				lastErr = fmt.Errorf("server ignored Range header at offset %d", r.offset)
			}
			_ = full.Close()
			continue
		}

		_ = resp.Body.Close()
		lastErr = &httpStatusError{StatusCode: resp.StatusCode}
	}
}

func (r *resumableHTTPBody) Close() error {
	if r.body != nil {
		err := r.body.Close()
		r.body = nil
		return err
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

const maxSearchCandidates = 8

// searchVideoID queries regular YouTube's InnerTube WEB search endpoint, filtering
// candidates by YouTube's "Music" category whenever LimitToMusic is enabled.
func (r *NativeResolver) searchVideoID(ctx context.Context, query string) (string, error) {
	ids, err := r.searchYouTubeWebIDs(ctx, query, maxSearchCandidates)
	if err != nil {
		return "", err
	}
	if len(ids) == 0 {
		return "", errors.New("no matching video found for query")
	}
	if !limitToMusicFromContext(ctx) {
		return ids[0], nil
	}

	cat0, isLive0, err0 := r.fetchVideoCategory(ctx, ids[0])
	sawCategory := err0 == nil && strings.TrimSpace(cat0) != ""
	if err0 == nil && !isLive0 && IsMusicCategory(cat0) {
		return ids[0], nil
	}

	if len(ids) > 1 {
		type catResult struct {
			cat    string
			isLive bool
			err    error
		}
		results := make([]catResult, len(ids)-1)
		var wg sync.WaitGroup
		for i, id := range ids[1:] {
			wg.Add(1)
			go func(idx int, videoID string) {
				defer wg.Done()
				cat, isLive, catErr := r.fetchVideoCategory(ctx, videoID)
				results[idx] = catResult{cat: cat, isLive: isLive, err: catErr}
			}(i, id)
		}
		wg.Wait()

		for i, res := range results {
			if res.err == nil && strings.TrimSpace(res.cat) != "" {
				sawCategory = true
			}
			if res.err == nil && !res.isLive && IsMusicCategory(res.cat) {
				return ids[i+1], nil
			}
		}
	}

	if sawCategory {
		return "", errors.New("no matching video found in YouTube's Music category")
	}
	return ids[0], nil
}

func (r *NativeResolver) searchYouTubeWebIDs(ctx context.Context, query string, limit int) ([]string, error) {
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
		return nil, err
	}
	ids := findVideoIDs(root, limit)
	if len(ids) == 0 {
		return nil, errors.New("no matching video found for query")
	}
	return ids, nil
}

func (r *NativeResolver) fetchVideoCategory(ctx context.Context, videoID string) (category string, isLive bool, err error) {
	if r.transport != nil {
		extra := r.transport.getMeta(videoID)
		if extra.Category != "" {
			return extra.Category, extra.IsLiveContent, nil
		}
	}
	if r.httpClient == nil {
		return "", false, errors.New("http client unavailable")
	}

	payload := map[string]any{
		"videoId": videoID,
		"context": map[string]any{
			"client": map[string]any{
				"hl":            "en",
				"gl":            "US",
				"clientName":    "WEB",
				"clientVersion": "2.20250101.00.00",
			},
		},
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return "", false, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://www.youtube.com/youtubei/v1/player?prettyPrint=false", bytes.NewReader(bodyBytes))
	if err != nil {
		return "", false, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36")
	req.Header.Set("Origin", "https://www.youtube.com")
	req.Header.Set("Referer", "https://www.youtube.com/")

	resp, err := r.httpClient.Do(req)
	if err != nil {
		return "", false, fmt.Errorf("innertube player category request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", false, fmt.Errorf("innertube player category HTTP %d", resp.StatusCode)
	}

	var parsed struct {
		VideoDetails struct {
			IsLiveContent bool   `json:"isLiveContent"`
			LengthSeconds string `json:"lengthSeconds"`
		} `json:"videoDetails"`
		Microformat struct {
			PlayerMicroformatRenderer struct {
				Category string `json:"category"`
			} `json:"playerMicroformatRenderer"`
		} `json:"microformat"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return "", false, fmt.Errorf("decode player category response: %w", err)
	}

	live := parsed.VideoDetails.IsLiveContent || strings.TrimSpace(parsed.VideoDetails.LengthSeconds) == "0"
	return strings.TrimSpace(parsed.Microformat.PlayerMicroformatRenderer.Category), live, nil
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
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("innertube search HTTP %d", resp.StatusCode)
	}

	var root any
	if err := json.NewDecoder(resp.Body).Decode(&root); err != nil {
		return nil, fmt.Errorf("decode search response: %w", err)
	}
	return root, nil
}

// findVideoIDs extracts up to limit unique non-live videoIds in deterministic search order.
func findVideoIDs(node any, limit int) []string {
	if limit <= 0 {
		return nil
	}
	seen := make(map[string]struct{})
	var ids []string

	var walk func(any)
	walk = func(n any) {
		if len(ids) >= limit {
			return
		}
		switch v := n.(type) {
		case map[string]any:
			if vr, ok := v["videoRenderer"].(map[string]any); ok {
				if id, ok := vr["videoId"].(string); ok && videoIDPattern.MatchString(id) {
					// Skip live broadcasts if lengthText is missing
					if _, hasLength := vr["lengthText"]; hasLength {
						if _, dup := seen[id]; !dup {
							seen[id] = struct{}{}
							ids = append(ids, id)
							if len(ids) >= limit {
								return
							}
						}
					}
				}
			}
			if primary, hasPrimary := v["primaryContents"]; hasPrimary {
				walk(primary)
				if len(ids) >= limit {
					return
				}
			}
			keys := make([]string, 0, len(v))
			for k := range v {
				if k == "primaryContents" || k == "secondaryContents" || k == "reelShelfRenderer" {
					continue
				}
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				walk(v[k])
				if len(ids) >= limit {
					return
				}
			}
		case []any:
			for _, item := range v {
				walk(item)
				if len(ids) >= limit {
					return
				}
			}
		}
	}
	walk(node)
	return ids
}

func findFirstVideoID(node any) string {
	ids := findVideoIDs(node, 1)
	if len(ids) > 0 {
		return ids[0]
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
