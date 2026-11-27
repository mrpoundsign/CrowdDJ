package media

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	desktopChromeUA   = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	maxPlaylistPages  = 25
	maxPlaylistTracks = 2500
)

var (
	playlistIDPattern    = regexp.MustCompile(`^[A-Za-z0-9_-]{2,128}$`)
	delegatedSessionIDRe = regexp.MustCompile(`"DELEGATED_SESSION_ID"\s*:\s*"([^"]+)"`)
	sessionIndexRe       = regexp.MustCompile(`"SESSION_INDEX"\s*:\s*"?([0-9]+)"?`)
)

type playlistClientSpec struct {
	name           string
	version        string
	clientIDHeader string
	origin         string
	browseURL      string
	nextURL        string
}

var (
	ytMusicClientSpec = playlistClientSpec{
		name:           "WEB_REMIX",
		version:        "1.20261101.01.00",
		clientIDHeader: "67",
		origin:         "https://music.youtube.com",
		browseURL:      "https://music.youtube.com/youtubei/v1/browse?prettyPrint=false",
		nextURL:        "https://music.youtube.com/youtubei/v1/next?prettyPrint=false",
	}
	ytWebClientSpec = playlistClientSpec{
		name:           "WEB",
		version:        "2.20250101.00.00",
		clientIDHeader: "1",
		origin:         "https://www.youtube.com",
		browseURL:      "https://www.youtube.com/youtubei/v1/browse?prettyPrint=false",
		nextURL:        "https://www.youtube.com/youtubei/v1/next?prettyPrint=false",
	}
)

// FetchPlaylist extracts track metadata from a YouTube or YouTube Music playlist,
// including YouTube Music radio mixes (RDTMAK5uy_..., RDCLAK5uy_...), personal
// playlists (LM, WL), and private playlists when signed in via ytauth.
func (r *NativeResolver) FetchPlaylist(ctx context.Context, playlistURL string) ([]*Track, error) {
	playlistID, preferMusic, err := parsePlaylistInput(playlistURL)
	if err != nil {
		return nil, err
	}

	browseID := playlistBrowseID(playlistID)
	nextPlaylistID := stripVLPrefix(playlistID)

	clients := []playlistClientSpec{ytWebClientSpec, ytMusicClientSpec}
	if preferMusic {
		clients = []playlistClientSpec{ytMusicClientSpec, ytWebClientSpec}
	}

	tracks, apiAlert, lastErr := r.fetchPlaylistPass(ctx, nextPlaylistID, browseID, clients, nil)
	if len(tracks) > 0 {
		return tracks, nil
	}

	if r.isSignedIn() {
		// Step A: Brand Account / delegated YouTube session headers.
		delegatedHdrs, _ := r.fetchDelegatedSessionHeaders(ctx, clients[0].origin)
		if len(delegatedHdrs) > 0 {
			var dAlert string
			var dErr error
			tracks, dAlert, dErr = r.fetchPlaylistPass(ctx, nextPlaylistID, browseID, clients, delegatedHdrs)
			if len(tracks) > 0 {
				return tracks, nil
			}
			if dAlert != "" {
				apiAlert = dAlert
			}
			if dErr != nil {
				lastErr = dErr
			}
		}

		// Step B: Stale cookies — trigger one WebView session refresh and retry.
		if sp := r.sessionProvider(); sp != nil && sp.Status().Supported {
			refreshCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
			refreshErr := sp.Refresh(refreshCtx)
			cancel()
			if refreshErr == nil {
				if len(delegatedHdrs) == 0 {
					delegatedHdrs, _ = r.fetchDelegatedSessionHeaders(ctx, clients[0].origin)
				}
				var rAlert string
				var rErr error
				tracks, rAlert, rErr = r.fetchPlaylistPass(ctx, nextPlaylistID, browseID, clients, delegatedHdrs)
				if len(tracks) > 0 {
					return tracks, nil
				}
				if rAlert != "" {
					apiAlert = rAlert
				}
				if rErr != nil {
					lastErr = rErr
				}
			}
		}
	}

	if !r.isSignedIn() {
		const signInHint = "if this is a private or personalized YouTube Music playlist, sign in to YouTube Music under the Connections tab"
		if apiAlert != "" {
			return nil, fmt.Errorf("fetch playlist: %s (%s)", apiAlert, signInHint)
		}
		if lastErr != nil {
			return nil, fmt.Errorf("fetch playlist: %w (%s)", lastErr, signInHint)
		}
		return nil, fmt.Errorf("fetch playlist: playlist is empty, private, or unavailable (%s)", signInHint)
	}

	if apiAlert != "" {
		return nil, fmt.Errorf("fetch playlist: %s", apiAlert)
	}
	if lastErr != nil {
		return nil, fmt.Errorf("fetch playlist: %w", lastErr)
	}
	return nil, errors.New("fetch playlist: no tracks found in playlist")
}

func (r *NativeResolver) playlistHTTPClient() *http.Client {
	if r.httpClient != nil {
		return r.httpClient
	}
	return http.DefaultClient
}

func (r *NativeResolver) fetchPlaylistPass(
	ctx context.Context,
	nextPlaylistID string,
	browseID string,
	clients []playlistClientSpec,
	extraHeaders http.Header,
) ([]*Track, string, error) {
	var apiAlert string
	var lastErr error

	for _, spec := range clients {
		if ctx.Err() != nil {
			return nil, apiAlert, ctx.Err()
		}
		tracks, alert, err := r.fetchPlaylistViaBrowse(ctx, spec, browseID, extraHeaders)
		if len(tracks) > 0 {
			return tracks, "", nil
		}
		if apiAlert == "" && alert != "" {
			apiAlert = alert
		}
		if err != nil {
			lastErr = err
		}
	}

	if strings.HasPrefix(strings.ToUpper(nextPlaylistID), "RD") {
		for _, spec := range clients {
			if ctx.Err() != nil {
				return nil, apiAlert, ctx.Err()
			}
			tracks, alert, err := r.fetchPlaylistViaNext(ctx, spec, nextPlaylistID, extraHeaders)
			if len(tracks) > 0 {
				return tracks, "", nil
			}
			if apiAlert == "" && alert != "" {
				apiAlert = alert
			}
			if err != nil {
				lastErr = err
			}
		}
	}

	return nil, apiAlert, lastErr
}

func (r *NativeResolver) fetchPlaylistViaBrowse(
	ctx context.Context,
	spec playlistClientSpec,
	browseID string,
	extraHeaders http.Header,
) ([]*Track, string, error) {
	payload := map[string]any{
		"context":  buildInnerTubeClientContext(spec),
		"browseId": browseID,
	}
	root, err := r.postInnerTubePlaylistJSON(ctx, spec.browseURL, spec, payload, extraHeaders)
	if err != nil {
		return nil, "", err
	}

	seenIDs := make(map[string]struct{})
	seenTokens := make(map[string]struct{})
	var tracks []*Track

	items, token := extractBrowsePageItems(root, true)
	tracks = appendParsedPlaylistItems(tracks, items, seenIDs)

	if len(tracks) == 0 {
		if alert := parseBrowseError(root); alert != "" {
			return nil, alert, nil
		}
	}

	page := 1
	for token != "" && page < maxPlaylistPages && len(tracks) < maxPlaylistTracks {
		if ctx.Err() != nil {
			return nil, "", ctx.Err()
		}
		if _, dup := seenTokens[token]; dup {
			break
		}
		seenTokens[token] = struct{}{}
		page++

		contPayload := map[string]any{
			"context":      buildInnerTubeClientContext(spec),
			"continuation": token,
		}
		contRoot, contErr := r.postInnerTubePlaylistJSON(ctx, spec.browseURL, spec, contPayload, extraHeaders)
		if contErr != nil {
			if len(tracks) > 0 {
				break
			}
			return nil, "", contErr
		}

		contItems, nextToken := extractBrowsePageItems(contRoot, false)
		tracks = appendParsedPlaylistItems(tracks, contItems, seenIDs)
		token = nextToken
	}

	return tracks, "", nil
}

func (r *NativeResolver) fetchPlaylistViaNext(
	ctx context.Context,
	spec playlistClientSpec,
	playlistID string,
	extraHeaders http.Header,
) ([]*Track, string, error) {
	payload := map[string]any{
		"context":                       buildInnerTubeClientContext(spec),
		"playlistId":                    playlistID,
		"enablePersistentPlaylistPanel": true,
	}
	root, err := r.postInnerTubePlaylistJSON(ctx, spec.nextURL, spec, payload, extraHeaders)
	if err != nil {
		return nil, "", err
	}

	items := extractNextPanelItems(root)
	seenIDs := make(map[string]struct{})
	tracks := appendParsedPlaylistItems(nil, items, seenIDs)
	if len(tracks) == 0 {
		if alert := parseBrowseError(root); alert != "" {
			return nil, alert, nil
		}
	}
	return tracks, "", nil
}

func (r *NativeResolver) postInnerTubePlaylistJSON(
	ctx context.Context,
	endpoint string,
	spec playlistClientSpec,
	payload map[string]any,
	extraHeaders http.Header,
) (map[string]any, error) {
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", desktopChromeUA)
	req.Header.Set("Origin", spec.origin)
	req.Header.Set("Referer", spec.origin+"/")
	req.Header.Set("X-Origin", spec.origin)
	req.Header.Set("X-Youtube-Client-Name", spec.clientIDHeader)
	req.Header.Set("X-Youtube-Client-Version", spec.version)
	for k, vals := range extraHeaders {
		if len(vals) > 0 {
			req.Header.Set(k, vals[0])
		}
	}

	resp, err := r.playlistHTTPClient().Do(req)
	if err != nil {
		return nil, fmt.Errorf("innertube %s request: %w", spec.name, err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("innertube %s HTTP %d", spec.name, resp.StatusCode)
	}

	var root map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&root); err != nil {
		return nil, fmt.Errorf("decode %s response: %w", spec.name, err)
	}
	return root, nil
}

func (r *NativeResolver) fetchDelegatedSessionHeaders(ctx context.Context, origin string) (http.Header, error) {
	targetURL := strings.TrimRight(origin, "/") + "/"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", desktopChromeUA)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")

	resp, err := r.playlistHTTPClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("delegated session probe HTTP %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return nil, err
	}

	var delegatedID, sessionIdx string
	if m := delegatedSessionIDRe.FindSubmatch(body); len(m) >= 2 {
		delegatedID = strings.TrimSpace(string(m[1]))
	}
	if m := sessionIndexRe.FindSubmatch(body); len(m) >= 2 {
		sessionIdx = strings.TrimSpace(string(m[1]))
	}

	if delegatedID == "" && (sessionIdx == "" || sessionIdx == "0") {
		return nil, nil
	}

	h := make(http.Header)
	if delegatedID != "" {
		h.Set("X-Goog-PageId", delegatedID)
	}
	if sessionIdx != "" {
		h.Set("X-Goog-AuthUser", sessionIdx)
	}
	return h, nil
}

func buildInnerTubeClientContext(spec playlistClientSpec) map[string]any {
	return map[string]any{
		"client": map[string]any{
			"hl":            "en",
			"gl":            "US",
			"clientName":    spec.name,
			"clientVersion": spec.version,
		},
	}
}

func parsePlaylistInput(raw string) (playlistID string, preferMusic bool, err error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false, errors.New("empty playlist URL")
	}

	lower := strings.ToLower(trimmed)
	looksLikeURL := strings.HasPrefix(lower, "http://") ||
		strings.HasPrefix(lower, "https://") ||
		strings.HasPrefix(lower, "music.youtube.com/") ||
		strings.HasPrefix(lower, "www.youtube.com/") ||
		strings.HasPrefix(lower, "youtube.com/") ||
		strings.HasPrefix(lower, "m.youtube.com/") ||
		strings.HasPrefix(lower, "youtu.be/")

	switch {
	case looksLikeURL:
		parseTarget := trimmed
		if !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://") {
			parseTarget = "https://" + trimmed
		}
		u, parseErr := url.Parse(parseTarget)
		if parseErr != nil {
			return "", false, fmt.Errorf("invalid playlist URL: %w", parseErr)
		}
		if strings.EqualFold(u.Hostname(), "music.youtube.com") {
			preferMusic = true
		}
		playlistID = strings.TrimSpace(u.Query().Get("list"))
		if playlistID == "" && strings.HasPrefix(u.Path, "/browse/") {
			seg := strings.TrimPrefix(u.Path, "/browse/")
			if idx := strings.IndexByte(seg, '/'); idx >= 0 {
				seg = seg[:idx]
			}
			seg = strings.TrimSpace(seg)
			if strings.HasPrefix(seg, "VL") || strings.HasPrefix(seg, "MPREb_") || strings.HasPrefix(seg, "FEmusic_") {
				playlistID = seg
			}
		}
	case strings.Contains(trimmed, "list="):
		var qPart string
		if _, after, ok := strings.Cut(trimmed, "?"); ok {
			qPart = after
		} else {
			qPart = strings.TrimPrefix(trimmed, "&")
		}
		vals, qErr := url.ParseQuery(qPart)
		if qErr == nil {
			playlistID = strings.TrimSpace(vals.Get("list"))
		}
	default:
		playlistID = trimmed
	}

	if !playlistIDPattern.MatchString(playlistID) {
		return "", false, errors.New("invalid playlist ID or URL")
	}

	coreID := stripVLPrefix(playlistID)
	if strings.HasPrefix(coreID, "RDTMAK5uy_") ||
		strings.HasPrefix(coreID, "RDCLAK5uy_") ||
		strings.HasPrefix(coreID, "OLAK5uy_") ||
		strings.HasPrefix(coreID, "MPREb_") ||
		strings.HasPrefix(coreID, "FEmusic_") ||
		coreID == "LM" {
		preferMusic = true
	}

	return playlistID, preferMusic, nil
}

func stripVLPrefix(id string) string {
	if len(id) > 2 && strings.HasPrefix(id, "VL") {
		return id[2:]
	}
	return id
}

func playlistBrowseID(playlistID string) string {
	if strings.HasPrefix(playlistID, "VL") ||
		strings.HasPrefix(playlistID, "MPREb_") ||
		strings.HasPrefix(playlistID, "FE") {
		return playlistID
	}
	return "VL" + playlistID
}

func parseBrowseError(root map[string]any) string {
	if root == nil {
		return ""
	}
	if alerts, ok := root["alerts"].([]any); ok {
		for _, rawAlert := range alerts {
			alertMap, ok := rawAlert.(map[string]any)
			if !ok {
				continue
			}
			ar, ok := alertMap["alertRenderer"].(map[string]any)
			if !ok {
				continue
			}
			if typ, _ := ar["type"].(string); strings.EqualFold(typ, "ERROR") {
				if msg := extractJSONText(ar["text"]); msg != "" {
					return msg
				}
			}
		}
	}

	if errMap, ok := root["error"].(map[string]any); ok {
		if msg, _ := errMap["message"].(string); strings.TrimSpace(msg) != "" {
			return strings.TrimSpace(msg)
		}
	}

	if msg := findSignInMessageRendererText(root["contents"]); msg != "" {
		return msg
	}
	return ""
}

func findSignInMessageRendererText(contents any) string {
	cMap, ok := contents.(map[string]any)
	if !ok {
		return ""
	}
	var tabNodes []any
	if sc, ok := cMap["singleColumnBrowseResultsRenderer"].(map[string]any); ok {
		tabNodes, _ = sc["tabs"].([]any)
	} else if tc, ok := cMap["twoColumnBrowseResultsRenderer"].(map[string]any); ok {
		tabNodes, _ = tc["tabs"].([]any)
	}
	for _, rawTab := range tabNodes {
		tabMap, ok := rawTab.(map[string]any)
		if !ok {
			continue
		}
		secList := mapPath(tabMap, "tabRenderer", "content", "sectionListRenderer")
		sections, _ := secList["contents"].([]any)
		for _, rawSec := range sections {
			secMap, ok := rawSec.(map[string]any)
			if !ok {
				continue
			}
			isrContents, _ := mapPath(secMap, "itemSectionRenderer")["contents"].([]any)
			for _, rawItem := range isrContents {
				itemMap, ok := rawItem.(map[string]any)
				if !ok {
					continue
				}
				if mr, ok := itemMap["messageRenderer"].(map[string]any); ok {
					if msg := extractJSONText(mr["text"]); msg != "" {
						return msg
					}
				}
			}
		}
	}
	return ""
}

func extractBrowsePageItems(root map[string]any, isInitial bool) ([]any, string) {
	if root == nil {
		return nil, ""
	}
	if !isInitial {
		if actions, ok := root["onResponseReceivedActions"].([]any); ok {
			var items []any
			var token string
			for _, rawAct := range actions {
				actMap, ok := rawAct.(map[string]any)
				if !ok {
					continue
				}
				var actItems []any
				if appAct, ok := actMap["appendContinuationItemsAction"].(map[string]any); ok {
					actItems, _ = appAct["continuationItems"].([]any)
				} else if relAct, ok := actMap["reloadContinuationItemsCommand"].(map[string]any); ok {
					actItems, _ = relAct["continuationItems"].([]any)
				}
				if len(actItems) > 0 {
					items = append(items, actItems...)
					if t := extractContinuationTokenFromItems(actItems); t != "" {
						token = t
					}
				}
			}
			if len(items) > 0 || token != "" {
				return items, token
			}
		}
		if cc, ok := root["continuationContents"].(map[string]any); ok {
			for _, key := range []string{"musicPlaylistShelfContinuation", "playlistVideoListContinuation", "musicShelfContinuation"} {
				if shelf, ok := cc[key].(map[string]any); ok {
					return extractShelfItemsAndToken(shelf)
				}
			}
			if slc, ok := cc["sectionListContinuation"].(map[string]any); ok {
				if sections, ok := slc["contents"].([]any); ok {
					if items, tok, found := extractFromSectionList(sections, true); found {
						return items, tok
					}
				}
			}
		}
		return nil, ""
	}

	contents, ok := root["contents"].(map[string]any)
	if !ok {
		return nil, ""
	}

	if tc, ok := contents["twoColumnBrowseResultsRenderer"].(map[string]any); ok {
		if secSections, ok := mapPath(tc, "secondaryContents", "sectionListRenderer")["contents"].([]any); ok {
			if items, tok, found := extractFromSectionList(secSections, false); found {
				return items, tok
			}
		}
		if tabs, ok := tc["tabs"].([]any); ok {
			for _, rawTab := range tabs {
				tabMap, ok := rawTab.(map[string]any)
				if !ok {
					continue
				}
				if sections, ok := mapPath(tabMap, "tabRenderer", "content", "sectionListRenderer")["contents"].([]any); ok {
					if items, tok, found := extractFromSectionList(sections, true); found {
						return items, tok
					}
				}
			}
		}
		// Fallback: musicShelfRenderer in secondaryContents if no musicPlaylistShelfRenderer was present (e.g. album pages).
		if secSections, ok := mapPath(tc, "secondaryContents", "sectionListRenderer")["contents"].([]any); ok {
			if items, tok, found := extractMusicShelfFromSections(secSections); found {
				return items, tok
			}
		}
	}

	if sc, ok := contents["singleColumnBrowseResultsRenderer"].(map[string]any); ok {
		if tabs, ok := sc["tabs"].([]any); ok {
			for _, rawTab := range tabs {
				tabMap, ok := rawTab.(map[string]any)
				if !ok {
					continue
				}
				if sections, ok := mapPath(tabMap, "tabRenderer", "content", "sectionListRenderer")["contents"].([]any); ok {
					if items, tok, found := extractFromSectionList(sections, false); found {
						return items, tok
					}
				}
			}
			for _, rawTab := range tabs {
				tabMap, ok := rawTab.(map[string]any)
				if !ok {
					continue
				}
				if sections, ok := mapPath(tabMap, "tabRenderer", "content", "sectionListRenderer")["contents"].([]any); ok {
					if items, tok, found := extractMusicShelfFromSections(sections); found {
						return items, tok
					}
				}
			}
		}
	}

	return nil, ""
}

func extractFromSectionList(sections []any, allowWebFormats bool) ([]any, string, bool) {
	for _, rawSec := range sections {
		secMap, ok := rawSec.(map[string]any)
		if !ok {
			continue
		}
		if mps, ok := secMap["musicPlaylistShelfRenderer"].(map[string]any); ok {
			items, tok := extractShelfItemsAndToken(mps)
			return items, tok, true
		}
		if isr, ok := secMap["itemSectionRenderer"].(map[string]any); ok {
			isrContents, _ := isr["contents"].([]any)
			for _, rawItem := range isrContents {
				itemMap, ok := rawItem.(map[string]any)
				if !ok {
					continue
				}
				if mps, ok := itemMap["musicPlaylistShelfRenderer"].(map[string]any); ok {
					items, tok := extractShelfItemsAndToken(mps)
					return items, tok, true
				}
				if allowWebFormats {
					if pvl, ok := itemMap["playlistVideoListRenderer"].(map[string]any); ok {
						items, tok := extractShelfItemsAndToken(pvl)
						return items, tok, true
					}
				}
			}
			if allowWebFormats && sectionHasLockupViewModel(isrContents) {
				tok := extractContinuationTokenFromItems(isrContents)
				return isrContents, tok, true
			}
		}
	}
	return nil, "", false
}

func extractMusicShelfFromSections(sections []any) ([]any, string, bool) {
	for _, rawSec := range sections {
		secMap, ok := rawSec.(map[string]any)
		if !ok {
			continue
		}
		if ms, ok := secMap["musicShelfRenderer"].(map[string]any); ok {
			items, tok := extractShelfItemsAndToken(ms)
			return items, tok, true
		}
		if isr, ok := secMap["itemSectionRenderer"].(map[string]any); ok {
			isrContents, _ := isr["contents"].([]any)
			for _, rawItem := range isrContents {
				itemMap, ok := rawItem.(map[string]any)
				if !ok {
					continue
				}
				if ms, ok := itemMap["musicShelfRenderer"].(map[string]any); ok {
					items, tok := extractShelfItemsAndToken(ms)
					return items, tok, true
				}
			}
		}
	}
	return nil, "", false
}

func sectionHasLockupViewModel(items []any) bool {
	for _, rawItem := range items {
		itemMap, ok := rawItem.(map[string]any)
		if ok {
			if _, hasLVM := itemMap["lockupViewModel"]; hasLVM {
				return true
			}
		}
	}
	return false
}

func extractShelfItemsAndToken(shelf map[string]any) ([]any, string) {
	items, _ := shelf["contents"].([]any)
	token := extractContinuationTokenFromItems(items)
	if token == "" {
		token = extractContinuationTokenFromContinuations(shelf["continuations"])
	}
	return items, token
}

func extractContinuationTokenFromItems(items []any) string {
	for _, rawItem := range items {
		itemMap, ok := rawItem.(map[string]any)
		if !ok {
			continue
		}
		if cir, ok := itemMap["continuationItemRenderer"].(map[string]any); ok {
			if tok, _ := mapPath(cir, "continuationEndpoint", "continuationCommand")["token"].(string); tok != "" {
				return tok
			}
		}
		if civ, ok := itemMap["continuationItemViewModel"].(map[string]any); ok {
			if tok, _ := mapPath(civ, "continuationCommand", "innertubeCommand", "continuationCommand")["token"].(string); tok != "" {
				return tok
			}
			if tok, _ := mapPath(civ, "continuationCommand", "continuationCommand")["token"].(string); tok != "" {
				return tok
			}
		}
	}
	return ""
}

func extractContinuationTokenFromContinuations(rawConts any) string {
	conts, ok := rawConts.([]any)
	if !ok {
		return ""
	}
	for _, rawC := range conts {
		cMap, ok := rawC.(map[string]any)
		if !ok {
			continue
		}
		if tok, _ := mapPath(cMap, "nextContinuationData")["continuation"].(string); tok != "" {
			return tok
		}
	}
	return ""
}

func extractNextPanelItems(root map[string]any) []any {
	if root == nil {
		return nil
	}
	contents, ok := root["contents"].(map[string]any)
	if !ok {
		return nil
	}
	if tabs, ok := mapPath(contents, "singleColumnMusicWatchNextResultsRenderer", "tabbedRenderer", "watchNextTabbedResultsRenderer")["tabs"].([]any); ok {
		for _, rawTab := range tabs {
			tabMap, ok := rawTab.(map[string]any)
			if !ok {
				continue
			}
			if items, ok := mapPath(tabMap, "tabRenderer", "content", "musicQueueRenderer", "content", "playlistPanelRenderer")["contents"].([]any); ok {
				return items
			}
		}
	}
	if items, ok := mapPath(contents, "twoColumnWatchNextResults", "playlist", "playlist")["contents"].([]any); ok {
		return items
	}
	return nil
}

func appendParsedPlaylistItems(tracks []*Track, items []any, seenIDs map[string]struct{}) []*Track {
	for _, rawItem := range items {
		if len(tracks) >= maxPlaylistTracks {
			break
		}
		itemMap, ok := rawItem.(map[string]any)
		if !ok {
			continue
		}
		var track *Track
		switch {
		case itemMap["musicResponsiveListItemRenderer"] != nil:
			if m, ok := itemMap["musicResponsiveListItemRenderer"].(map[string]any); ok {
				track = parseMusicResponsiveListItem(m)
			}
		case itemMap["playlistVideoRenderer"] != nil:
			if m, ok := itemMap["playlistVideoRenderer"].(map[string]any); ok {
				track = parsePlaylistVideoRenderer(m)
			}
		case itemMap["lockupViewModel"] != nil:
			if m, ok := itemMap["lockupViewModel"].(map[string]any); ok {
				track = parseLockupViewModel(m)
			}
		case itemMap["playlistPanelVideoRenderer"] != nil:
			if m, ok := itemMap["playlistPanelVideoRenderer"].(map[string]any); ok {
				track = parsePlaylistPanelVideoRenderer(m)
			}
		}
		if track == nil || track.ID == "" {
			continue
		}
		if _, dup := seenIDs[track.ID]; dup {
			continue
		}
		seenIDs[track.ID] = struct{}{}
		tracks = append(tracks, track)
	}
	return tracks
}

func newPlaylistTrack(id, title, artist string, duration time.Duration, thumbURL string) *Track {
	if thumbURL == "" {
		thumbURL = "https://i.ytimg.com/vi/" + id + "/hqdefault.jpg"
	}
	return &Track{
		ID:           id,
		Title:        strings.TrimSpace(title),
		Artist:       strings.TrimSpace(artist),
		Duration:     duration,
		ThumbnailURL: thumbURL,
		WebpageURL:   "https://www.youtube.com/watch?v=" + id,
		IsBackup:     true,
		Requester:    "Backup Playlist",
		AddedAt:      time.Now(),
	}
}

func parseMusicResponsiveListItem(m map[string]any) *Track {
	if policy, _ := m["musicItemRendererDisplayPolicy"].(string); policy == "MUSIC_ITEM_RENDERER_DISPLAY_POLICY_GREY_OUT" {
		return nil
	}

	videoID, _ := mapPath(m, "playlistItemData")["videoId"].(string)
	if videoID == "" {
		videoID, _ = mapPath(m, "overlay", "musicItemThumbnailOverlayRenderer", "content", "musicPlayButtonRenderer", "playNavigationEndpoint", "watchEndpoint")["videoId"].(string)
	}

	flexCols, _ := m["flexColumns"].([]any)
	if videoID == "" && len(flexCols) > 0 {
		if fc0, ok := flexCols[0].(map[string]any); ok {
			runs, _ := mapPath(fc0, "musicResponsiveListItemFlexColumnRenderer", "text")["runs"].([]any)
			for _, rawRun := range runs {
				runMap, ok := rawRun.(map[string]any)
				if !ok {
					continue
				}
				if vid, _ := mapPath(runMap, "navigationEndpoint", "watchEndpoint")["videoId"].(string); vid != "" {
					videoID = vid
					break
				}
			}
		}
	}
	if videoID == "" {
		return nil
	}

	var title, subtitle string
	if len(flexCols) > 0 {
		if fc0, ok := flexCols[0].(map[string]any); ok {
			title = extractJSONText(mapPath(fc0, "musicResponsiveListItemFlexColumnRenderer")["text"])
		}
	}
	if len(flexCols) > 1 {
		if fc1, ok := flexCols[1].(map[string]any); ok {
			subtitle = extractJSONText(mapPath(fc1, "musicResponsiveListItemFlexColumnRenderer")["text"])
		}
	}
	artist := extractArtistFromSubtitle(subtitle)

	var duration time.Duration
	if fixedCols, ok := m["fixedColumns"].([]any); ok {
		for _, rawFC := range fixedCols {
			fcMap, ok := rawFC.(map[string]any)
			if !ok {
				continue
			}
			txt := extractJSONText(mapPath(fcMap, "musicResponsiveListItemFixedColumnRenderer")["text"])
			if d := parseDurationText(txt); d > 0 {
				duration = d
				break
			}
		}
	}
	if duration == 0 {
		for _, rawFC := range flexCols[min(1, len(flexCols)):] {
			fcMap, ok := rawFC.(map[string]any)
			if !ok {
				continue
			}
			txt := extractJSONText(mapPath(fcMap, "musicResponsiveListItemFlexColumnRenderer")["text"])
			for part := range strings.SplitSeq(txt, "•") {
				if d := parseDurationText(part); d > 0 {
					duration = d
					break
				}
			}
			if duration > 0 {
				break
			}
		}
	}

	thumbs := mapPath(m, "thumbnail", "musicThumbnailRenderer", "thumbnail")["thumbnails"]
	thumbURL := bestThumbnailFromAnySlice(thumbs, videoID)
	return newPlaylistTrack(videoID, title, artist, duration, thumbURL)
}

func parsePlaylistVideoRenderer(m map[string]any) *Track {
	videoID, _ := m["videoId"].(string)
	if videoID == "" {
		return nil
	}
	title := extractJSONText(m["title"])
	artist := extractJSONText(m["shortBylineText"])

	var duration time.Duration
	if lenSecStr, _ := m["lengthSeconds"].(string); lenSecStr != "" {
		if secs, err := strconv.Atoi(strings.TrimSpace(lenSecStr)); err == nil && secs > 0 {
			duration = time.Duration(secs) * time.Second
		}
	}
	if duration == 0 {
		duration = parseDurationText(extractJSONText(m["lengthText"]))
	}

	thumbURL := bestThumbnailFromAnySlice(mapPath(m, "thumbnail")["thumbnails"], videoID)
	return newPlaylistTrack(videoID, title, artist, duration, thumbURL)
}

func parseLockupViewModel(m map[string]any) *Track {
	contentID, _ := m["contentId"].(string)
	contentType, _ := m["contentType"].(string)
	if contentID == "" {
		return nil
	}
	if contentType != "LOCKUP_CONTENT_TYPE_VIDEO" && (contentType != "" || !videoIDPattern.MatchString(contentID)) {
		return nil
	}

	metaVM := mapPath(m, "metadata", "lockupMetadataViewModel")
	title, _ := mapPath(metaVM, "title")["content"].(string)

	var artist string
	if rows, ok := mapPath(metaVM, "metadata", "contentMetadataViewModel")["metadataRows"].([]any); ok && len(rows) > 0 {
		if row0, ok := rows[0].(map[string]any); ok {
			if parts, ok := row0["metadataParts"].([]any); ok && len(parts) > 0 {
				if part0, ok := parts[0].(map[string]any); ok {
					artist, _ = mapPath(part0, "text")["content"].(string)
				}
			}
		}
	}

	var duration time.Duration
	if overlays, ok := mapPath(m, "contentImage", "thumbnailViewModel")["overlays"].([]any); ok {
		for _, rawOv := range overlays {
			ovMap, ok := rawOv.(map[string]any)
			if !ok {
				continue
			}
			badges, _ := mapPath(ovMap, "thumbnailBottomOverlayViewModel")["badges"].([]any)
			for _, rawBadge := range badges {
				badgeMap, ok := rawBadge.(map[string]any)
				if !ok {
					continue
				}
				badgeText, _ := mapPath(badgeMap, "thumbnailBadgeViewModel")["text"].(string)
				if d := parseDurationText(badgeText); d > 0 {
					duration = d
					break
				}
			}
			if duration > 0 {
				break
			}
		}
	}

	sources := mapPath(m, "contentImage", "thumbnailViewModel", "image")["sources"]
	thumbURL := bestThumbnailFromAnySlice(sources, contentID)
	return newPlaylistTrack(contentID, title, artist, duration, thumbURL)
}

func parsePlaylistPanelVideoRenderer(m map[string]any) *Track {
	videoID, _ := m["videoId"].(string)
	if videoID == "" {
		return nil
	}
	title := extractJSONText(m["title"])
	artist := extractArtistFromSubtitle(extractJSONText(m["shortBylineText"]))
	if artist == "" {
		artist = extractArtistFromSubtitle(extractJSONText(m["longBylineText"]))
	}
	duration := parseDurationText(extractJSONText(m["lengthText"]))
	thumbURL := bestThumbnailFromAnySlice(mapPath(m, "thumbnail")["thumbnails"], videoID)
	return newPlaylistTrack(videoID, title, artist, duration, thumbURL)
}

func extractArtistFromSubtitle(subtitle string) string {
	trimmed := strings.TrimSpace(subtitle)
	if trimmed == "" {
		return ""
	}
	parts := strings.Split(trimmed, "•")
	if len(parts) == 1 {
		return trimmed
	}
	first := strings.TrimSpace(parts[0])
	switch strings.ToLower(first) {
	case "song", "video", "episode", "podcast":
		return strings.TrimSpace(parts[1])
	default:
		return first
	}
}

func parseDurationText(s string) time.Duration {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return 0
	}
	parts := strings.Split(trimmed, ":")
	if len(parts) != 2 && len(parts) != 3 {
		return 0
	}

	vals := make([]int, len(parts))
	for i, part := range parts {
		if part == "" {
			return 0
		}
		for _, ch := range part {
			if ch < '0' || ch > '9' {
				return 0
			}
		}
		v, err := strconv.Atoi(part)
		if err != nil || v < 0 {
			return 0
		}
		vals[i] = v
	}

	var totalSecs int
	if len(vals) == 2 {
		if vals[1] >= 60 {
			return 0
		}
		totalSecs = vals[0]*60 + vals[1]
	} else {
		if vals[1] >= 60 || vals[2] >= 60 {
			return 0
		}
		totalSecs = vals[0]*3600 + vals[1]*60 + vals[2]
	}
	if totalSecs <= 0 {
		return 0
	}
	return time.Duration(totalSecs) * time.Second
}

func bestThumbnailFromAnySlice(raw any, videoID string) string {
	list, ok := raw.([]any)
	bestURL := ""
	bestWidth := 0.0
	if ok {
		for _, item := range list {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			u, _ := m["url"].(string)
			if u == "" {
				continue
			}
			w, _ := m["width"].(float64)
			if w >= bestWidth {
				bestWidth = w
				bestURL = u
			}
		}
	}
	if bestURL == "" && videoID != "" {
		return "https://i.ytimg.com/vi/" + videoID + "/hqdefault.jpg"
	}
	return bestURL
}

func extractJSONText(node any) string {
	m, ok := node.(map[string]any)
	if !ok || m == nil {
		return ""
	}
	if simple, ok := m["simpleText"].(string); ok && simple != "" {
		return simple
	}
	if content, ok := m["content"].(string); ok && content != "" {
		return content
	}
	if runs, ok := m["runs"].([]any); ok && len(runs) > 0 {
		var b strings.Builder
		for _, rawRun := range runs {
			if runMap, ok := rawRun.(map[string]any); ok {
				if txt, _ := runMap["text"].(string); txt != "" {
					b.WriteString(txt)
				}
			}
		}
		return b.String()
	}
	return ""
}

func mapPath(root any, keys ...string) map[string]any {
	cur, ok := root.(map[string]any)
	if !ok {
		return nil
	}
	for _, k := range keys {
		if cur == nil {
			return nil
		}
		next, ok := cur[k].(map[string]any)
		if !ok {
			return nil
		}
		cur = next
	}
	return cur
}
