package ytauth

import (
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mrpoundsign/CrowdDJ/internal/secrets"
)

const (
	// SecretKeyCookies is the keyring key for the serialized YouTube session cookie bundle.
	SecretKeyCookies = "youtube_music_cookies"

	// DefaultStaleAfter triggers a startup hidden refresh when the stored session is older than 6 hours.
	DefaultStaleAfter = 6 * time.Hour

	// DefaultRefreshInterval runs a periodic hidden refresh every 12 hours while CrowdDJ stays open.
	DefaultRefreshInterval = 12 * time.Hour
)

// ErrUnsupportedPlatform is returned when interactive WebView sign-in is not yet implemented on this OS.
var ErrUnsupportedPlatform = errors.New("YouTube WebView sign-in is not yet supported on this operating system")

// SessionStatus describes the current state of the YouTube Music authenticated session.
type SessionStatus struct {
	SignedIn      bool
	LastRefreshed time.Time
	Supported     bool
	PlatformNote  string
}

// SessionProvider abstracts OS-specific WebView login and background session refresh
// while persisting YouTube cookies in CrowdDJ's OS keyring.
type SessionProvider interface {
	Status() SessionStatus
	SignIn(ctx context.Context) error
	Refresh(ctx context.Context) error
	SignOut(ctx context.Context) error
	Cookies(ctx context.Context) ([]*http.Cookie, error)
	AuthHeaders(origin string) http.Header
}

// StreamURLProvider is an optional interface for SessionProviders that can resolve
// full-length, BotGuard/PO-Token-signed audio-only stream URLs via an embedded browser.
type StreamURLProvider interface {
	ExtractAudioStreamURL(ctx context.Context, videoID string) (streamURL string, userAgent string, err error)
}

// SABRFormat describes an adaptive audio format entry available in a SABR session.
type SABRFormat struct {
	Itag             int32  `json:"itag"`
	LastModified     uint64 `json:"last_modified"`
	XTags            string `json:"xtags,omitempty"`
	MimeType         string `json:"mime_type"`
	Bitrate          int    `json:"bitrate"`
	ContentLength    int64  `json:"content_length"`
	ApproxDurationMs int64  `json:"approx_duration_ms"`
	AudioTrackID     string `json:"audio_track_id,omitempty"`
	IsDRC            bool   `json:"is_drc,omitempty"`
	IsVB             bool   `json:"is_vb,omitempty"`
}

// SABRSession carries the browser-minted SABR streaming parameters and PO token
// needed to stream audio-only UMP segments directly from Go.
type SABRSession struct {
	VideoID           string       `json:"video_id"`
	ServerURL         string       `json:"server_url"`
	UstreamerConfig   []byte       `json:"ustreamer_config,omitempty"`
	InitialABRRequest []byte       `json:"initial_abr_request,omitempty"`
	UserAgent         string       `json:"user_agent,omitempty"`
	AudioFormats      []SABRFormat `json:"audio_formats,omitempty"`
}

// AudioStreamResult holds either a direct non-SABR audio URL or a captured SABR session.
type AudioStreamResult struct {
	DirectURL string
	UserAgent string
	SABR      *SABRSession
}

// SABRStreamProvider is an optional interface for SessionProviders that can resolve
// either a direct audio URL or a live SABR streaming session via an embedded browser.
type SABRStreamProvider interface {
	ExtractAudioStream(ctx context.Context, videoID string) (*AudioStreamResult, error)
}

// StoredCookie is a JSON-serializable representation of an HTTP cookie for keyring storage.
type StoredCookie struct {
	Name     string    `json:"name"`
	Value    string    `json:"value"`
	Domain   string    `json:"domain"`
	Path     string    `json:"path"`
	Expires  time.Time `json:"expires"`
	Secure   bool      `json:"secure"`
	HttpOnly bool      `json:"http_only"`
}

// CookieBundle is the JSON payload persisted in secrets.Store.
type CookieBundle struct {
	Cookies     []StoredCookie `json:"cookies"`
	RefreshedAt time.Time      `json:"refreshed_at"`
}

// HasAuthenticatedCookies reports whether cookies contain the required Google/YouTube auth tokens.
func HasAuthenticatedCookies(cookies []*http.Cookie) bool {
	var hasSAPISID, hasSID bool
	for _, c := range cookies {
		if c == nil || c.Value == "" {
			continue
		}
		switch c.Name {
		case "SAPISID", "__Secure-3PAPISID", "__Secure-1PAPISID":
			hasSAPISID = true
		case "SID", "__Secure-1PSID", "__Secure-3PSID":
			hasSID = true
		}
	}
	return hasSAPISID && hasSID
}

// computeSIDHash computes a YouTube InnerTube authorization hash token (e.g. SAPISIDHASH, SAPISID1PHASH, SAPISID3PHASH).
func computeSIDHash(scheme, sapisid, origin string, now time.Time) string {
	ts := now.Unix()
	sum := sha1.Sum([]byte(fmt.Sprintf("%d %s %s", ts, sapisid, origin)))
	return fmt.Sprintf("%s %d_%x", scheme, ts, sum)
}

// ComputeSAPISIDHash computes YouTube InnerTube's SAPISIDHASH authorization header value.
func ComputeSAPISIDHash(sapisid, origin string, now time.Time) string {
	return computeSIDHash("SAPISIDHASH", sapisid, origin, now)
}

// BuildAuthHeaders builds YouTube InnerTube authentication headers (Authorization + Origin + X-Goog-AuthUser)
// from a cookie slice. Returns nil if no SAPISID-family cookie is present.
func BuildAuthHeaders(cookies []*http.Cookie, origin string, now time.Time) http.Header {
	var sapisid, sapisid1p, sapisid3p string
	for _, c := range cookies {
		if c == nil || c.Value == "" {
			continue
		}
		switch c.Name {
		case "SAPISID":
			if sapisid == "" {
				sapisid = c.Value
			}
		case "__Secure-1PAPISID":
			if sapisid1p == "" {
				sapisid1p = c.Value
			}
		case "__Secure-3PAPISID":
			if sapisid3p == "" {
				sapisid3p = c.Value
			}
		}
	}

	primary := sapisid
	if primary == "" {
		primary = sapisid3p
	}
	if primary == "" {
		primary = sapisid1p
	}
	if primary == "" {
		return nil
	}

	authParts := []string{ComputeSAPISIDHash(primary, origin, now)}
	if sapisid1p != "" {
		authParts = append(authParts, computeSIDHash("SAPISID1PHASH", sapisid1p, origin, now))
	}
	if sapisid3p != "" {
		authParts = append(authParts, computeSIDHash("SAPISID3PHASH", sapisid3p, origin, now))
	}

	h := make(http.Header)
	h.Set("Authorization", strings.Join(authParts, " "))
	h.Set("X-Origin", origin)
	h.Set("Origin", origin)
	h.Set("X-Goog-AuthUser", "0")
	return h
}

// FormatCookieHeader serializes cookies into an HTTP Cookie request header value, deduplicating by name.
func FormatCookieHeader(cookies []*http.Cookie) string {
	if len(cookies) == 0 {
		return ""
	}
	seen := make(map[string]struct{}, len(cookies))
	parts := make([]string, 0, len(cookies))
	for _, c := range cookies {
		if c == nil || c.Name == "" {
			continue
		}
		if _, exists := seen[c.Name]; exists {
			continue
		}
		seen[c.Name] = struct{}{}
		parts = append(parts, c.Name+"="+c.Value)
	}
	return strings.Join(parts, "; ")
}

// FormatCookieHeaderForHost serializes cookies matching host into an HTTP Cookie request header value.
// Exact-host cookies take precedence over parent-domain cookies when deduplicating by cookie name.
func FormatCookieHeaderForHost(cookies []*http.Cookie, host string) string {
	normalizedHost := strings.ToLower(strings.TrimSpace(host))
	if normalizedHost == "" {
		return FormatCookieHeader(cookies)
	}
	if len(cookies) == 0 {
		return ""
	}

	seen := make(map[string]struct{}, len(cookies))
	parts := make([]string, 0, len(cookies))

	addCookie := func(c *http.Cookie) {
		if _, exists := seen[c.Name]; exists {
			return
		}
		seen[c.Name] = struct{}{}
		parts = append(parts, c.Name+"="+c.Value)
	}

	// Pass 1: exact-host cookies take precedence over parent-domain cookies.
	for _, c := range cookies {
		if c == nil || c.Name == "" {
			continue
		}
		dom := strings.ToLower(strings.TrimSpace(c.Domain))
		if dom == normalizedHost {
			addCookie(c)
		}
	}

	// Pass 2: empty-domain or parent-domain suffix cookies.
	for _, c := range cookies {
		if c == nil || c.Name == "" {
			continue
		}
		dom := strings.ToLower(strings.TrimSpace(c.Domain))
		if dom == "" {
			addCookie(c)
			continue
		}
		trimmedDom := strings.TrimPrefix(dom, ".")
		if trimmedDom == "" {
			continue
		}
		if trimmedDom == normalizedHost || strings.HasSuffix(normalizedHost, "."+trimmedDom) {
			addCookie(c)
		}
	}

	return strings.Join(parts, "; ")
}

// baseStore manages cached cookie bundle loading/saving against secrets.Store.
type baseStore struct {
	store secrets.Store
	mu    sync.RWMutex
	cache *CookieBundle
}

func newBaseStore(store secrets.Store) *baseStore {
	b := &baseStore{store: store}
	b.loadFromKeyring()
	return b
}

func (b *baseStore) loadFromKeyring() {
	if b.store == nil {
		return
	}
	raw, err := b.store.Get(SecretKeyCookies)
	if err != nil || strings.TrimSpace(raw) == "" {
		return
	}
	var bundle CookieBundle
	if err := json.Unmarshal([]byte(raw), &bundle); err != nil {
		return
	}
	b.mu.Lock()
	b.cache = &bundle
	b.mu.Unlock()
}

func (b *baseStore) saveCookies(cookies []*http.Cookie, refreshedAt time.Time) error {
	stored := make([]StoredCookie, 0, len(cookies))
	for _, c := range cookies {
		if c == nil || c.Name == "" {
			continue
		}
		stored = append(stored, StoredCookie{
			Name:     c.Name,
			Value:    c.Value,
			Domain:   c.Domain,
			Path:     c.Path,
			Expires:  c.Expires,
			Secure:   c.Secure,
			HttpOnly: c.HttpOnly,
		})
	}
	bundle := CookieBundle{
		Cookies:     stored,
		RefreshedAt: refreshedAt,
	}
	if b.store != nil {
		data, err := json.Marshal(bundle)
		if err != nil {
			return err
		}
		if err := b.store.Set(SecretKeyCookies, string(data)); err != nil {
			return err
		}
	}
	b.mu.Lock()
	b.cache = &bundle
	b.mu.Unlock()
	return nil
}

func (b *baseStore) clear() error {
	b.mu.Lock()
	b.cache = nil
	b.mu.Unlock()
	if b.store != nil {
		err := b.store.Delete(SecretKeyCookies)
		if errors.Is(err, secrets.ErrNotFound) {
			return nil
		}
		return err
	}
	return nil
}

func (b *baseStore) cookies() []*http.Cookie {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if b.cache == nil || len(b.cache.Cookies) == 0 {
		return nil
	}
	out := make([]*http.Cookie, 0, len(b.cache.Cookies))
	for _, sc := range b.cache.Cookies {
		out = append(out, &http.Cookie{
			Name:     sc.Name,
			Value:    sc.Value,
			Domain:   sc.Domain,
			Path:     sc.Path,
			Expires:  sc.Expires,
			Secure:   sc.Secure,
			HttpOnly: sc.HttpOnly,
		})
	}
	return out
}

func (b *baseStore) status(supported bool, note string) SessionStatus {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if b.cache == nil {
		return SessionStatus{Supported: supported, PlatformNote: note}
	}
	cookies := make([]*http.Cookie, 0, len(b.cache.Cookies))
	for _, sc := range b.cache.Cookies {
		cookies = append(cookies, &http.Cookie{Name: sc.Name, Value: sc.Value})
	}
	return SessionStatus{
		SignedIn:      HasAuthenticatedCookies(cookies),
		LastRefreshed: b.cache.RefreshedAt,
		Supported:     supported,
		PlatformNote:  note,
	}
}

// StartBackgroundRefresher runs an immediate Refresh if signed in and older than staleAfter,
// and then refreshes every interval until ctx is canceled.
func StartBackgroundRefresher(ctx context.Context, p SessionProvider, staleAfter, interval time.Duration) {
	if p == nil {
		return
	}
	st := p.Status()
	if !st.Supported {
		return
	}

	if st.SignedIn && (st.LastRefreshed.IsZero() || time.Since(st.LastRefreshed) > staleAfter) {
		go func() {
			rCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
			defer cancel()
			if err := p.Refresh(rCtx); err != nil {
				log.Printf("YouTube session startup refresh warning: %v", err)
			}
		}()
	}

	if interval <= 0 {
		return
	}

	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if !p.Status().SignedIn {
					continue
				}
				rCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
				if err := p.Refresh(rCtx); err != nil {
					log.Printf("YouTube session periodic refresh warning: %v", err)
				}
				cancel()
			}
		}
	}()
}

// cleanGoogleVideoAudioURL validates that rawURI is a googlevideo.com audio playback URL
// and strips client-side MSE/redirect parameters (range, rn, rbuf, ump, srfvp, alr) so a
// single HTTP GET streams the full track from byte 0 to EOF while preserving exact query encoding.
func cleanGoogleVideoAudioURL(rawURI string) (string, bool) {
	u, err := url.Parse(rawURI)
	if err != nil || !strings.Contains(strings.ToLower(u.Host), "googlevideo.com") {
		return "", false
	}
	q := u.Query()
	mime := strings.ToLower(q.Get("mime"))
	if !strings.HasPrefix(mime, "audio/") {
		return "", false
	}
	if q.Get("sabr") == "1" {
		return "", false
	}
	u.RawQuery = stripQueryParams(u.RawQuery, "range", "rn", "rbuf", "ump", "srfvp", "alr")
	return u.String(), true
}

// stripQueryParams removes any query parameter whose name matches one of dropKeys
// (case-insensitive) without reordering or re-encoding the remaining signed parameters.
func stripQueryParams(rawQuery string, dropKeys ...string) string {
	if rawQuery == "" || len(dropKeys) == 0 {
		return rawQuery
	}
	drop := make(map[string]struct{}, len(dropKeys))
	for _, k := range dropKeys {
		drop[strings.ToLower(k)] = struct{}{}
	}
	parts := strings.Split(rawQuery, "&")
	kept := make([]string, 0, len(parts))
	for _, part := range parts {
		if part == "" {
			continue
		}
		key := part
		if before, _, ok := strings.Cut(part, "="); ok {
			key = before
		}
		if unescaped, err := url.QueryUnescape(key); err == nil {
			key = unescaped
		}
		if _, shouldDrop := drop[strings.ToLower(key)]; shouldDrop {
			continue
		}
		kept = append(kept, part)
	}
	return strings.Join(kept, "&")
}

type streamExtractDiagnostics struct {
	expectedID           string
	totalReqs            int
	optionsReqs          int
	methods              map[string]int
	sabrCount            int
	umpCount             int
	missingMimeCount     int
	mimes                map[string]int
	itags                map[string]int
	rejectedNonAudio     int
	rejectedAdOrMismatch int
	sabrCaptures         int
	sabrHasPoToken       bool
	lastActiveVideoID    string
	lastPageState        string
}

func newStreamExtractDiagnostics(expectedID string) *streamExtractDiagnostics {
	return &streamExtractDiagnostics{
		expectedID: sanitizeDiagText(expectedID, 32),
		methods:    make(map[string]int),
		mimes:      make(map[string]int),
		itags:      make(map[string]int),
	}
}

func (d *streamExtractDiagnostics) recordRequest(method, rawURI string) {
	m := strings.ToUpper(strings.TrimSpace(method))
	if m == "" {
		m = "UNKNOWN"
	}
	if m == http.MethodOptions {
		d.optionsReqs++
		return
	}
	d.totalReqs++
	d.methods[m]++

	u, err := url.Parse(rawURI)
	if err != nil {
		return
	}
	q := u.Query()
	if q.Get("sabr") == "1" {
		d.sabrCount++
	}
	if q.Get("ump") == "1" {
		d.umpCount++
	}
	mime := strings.ToLower(strings.TrimSpace(q.Get("mime")))
	if mime == "" {
		d.missingMimeCount++
	} else if len(mime) <= 64 {
		if _, exists := d.mimes[mime]; exists || len(d.mimes) < 8 {
			d.mimes[mime]++
		}
	}
	itag := strings.TrimSpace(q.Get("itag"))
	if isShortDigits(itag, 6) {
		if _, exists := d.itags[itag]; exists || len(d.itags) < 8 {
			d.itags[itag]++
		}
	}
}

func (d *streamExtractDiagnostics) recordRejectedNonAudio() {
	d.rejectedNonAudio++
}

func (d *streamExtractDiagnostics) recordRejectedAdOrMismatch() {
	d.rejectedAdOrMismatch++
}

func (d *streamExtractDiagnostics) recordSABRCapture(hasPoToken bool) {
	d.sabrCaptures++
	if hasPoToken {
		d.sabrHasPoToken = true
	}
}

func (d *streamExtractDiagnostics) setActiveVideoID(id string) {
	d.lastActiveVideoID = sanitizeDiagText(id, 32)
}

func (d *streamExtractDiagnostics) setPageState(state string) {
	d.lastPageState = sanitizeDiagText(state, 320)
}

func (d *streamExtractDiagnostics) summary() string {
	expected := d.expectedID
	if expected == "" {
		expected = "none"
	}
	active := d.lastActiveVideoID
	if active == "" {
		active = "none"
	}
	pageState := d.lastPageState
	if pageState == "" {
		pageState = "none"
	}
	return fmt.Sprintf(
		"expected=%s active=%s reqs=%d options=%d methods=[%s] sabr=%d ump=%d noMime=%d mimes=[%s] itags=[%s] rejNonAudio=%d rejAdOrVid=%d sabrCap=%d sabrPoT=%t pageState=%q",
		expected,
		active,
		d.totalReqs,
		d.optionsReqs,
		formatCountMap(d.methods),
		d.sabrCount,
		d.umpCount,
		d.missingMimeCount,
		formatCountMap(d.mimes),
		formatCountMap(d.itags),
		d.rejectedNonAudio,
		d.rejectedAdOrMismatch,
		d.sabrCaptures,
		d.sabrHasPoToken,
		pageState,
	)
}

func isShortDigits(s string, maxLen int) bool {
	if s == "" || len(s) > maxLen {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func sanitizeDiagText(s string, maxLen int) string {
	if s == "" {
		return ""
	}
	cleaned := strings.Join(strings.Fields(s), " ")
	if maxLen <= 0 || len(cleaned) <= maxLen {
		return cleaned
	}
	cut := 0
	for i := range cleaned {
		if i > maxLen {
			break
		}
		cut = i
	}
	if cut == 0 {
		return cleaned[:maxLen]
	}
	return cleaned[:cut]
}

func formatCountMap(m map[string]int) string {
	if len(m) == 0 {
		return "none"
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+":"+strconv.Itoa(m[k]))
	}
	return strings.Join(parts, ",")
}

type sabrCaptureFormatJSON struct {
	Itag             int32           `json:"itag"`
	LastModified     json.RawMessage `json:"last_modified"`
	XTags            string          `json:"xtags"`
	MimeType         string          `json:"mime_type"`
	Bitrate          int             `json:"bitrate"`
	ContentLength    int64           `json:"content_length"`
	ApproxDurationMs int64           `json:"approx_duration_ms"`
	AudioTrackID     string          `json:"audio_track_id"`
	IsDRC            bool            `json:"is_drc"`
	IsVB             bool            `json:"is_vb"`
}

type sabrCapturePayloadJSON struct {
	VideoID           string                 `json:"video_id"`
	ServerURL         string                 `json:"server_url"`
	InitialABRReqB64  string                 `json:"initial_abr_request_b64"`
	UstreamerCfgB64   string                 `json:"ustreamer_config_b64"`
	UserAgent         string                 `json:"user_agent"`
	AudioFormats      []sabrCaptureFormatJSON `json:"audio_formats"`
}

func parseJSONUint64(raw json.RawMessage) uint64 {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return 0
	}
	if strings.HasPrefix(trimmed, `"`) && strings.HasSuffix(trimmed, `"`) {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return 0
		}
		v, err := strconv.ParseUint(strings.TrimSpace(s), 10, 64)
		if err != nil {
			return 0
		}
		return v
	}
	v, err := strconv.ParseUint(trimmed, 10, 64)
	if err != nil {
		return 0
	}
	return v
}

func decodeBase64Flexible(s string) ([]byte, error) {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return nil, nil
	}
	for _, enc := range []*base64.Encoding{
		base64.StdEncoding,
		base64.RawStdEncoding,
		base64.URLEncoding,
		base64.RawURLEncoding,
	} {
		if b, err := enc.DecodeString(trimmed); err == nil {
			return b, nil
		}
	}
	return nil, errors.New("invalid base64 payload")
}

func parseSABRCaptureMessage(payload, expectedID string) (*SABRSession, bool) {
	var raw sabrCapturePayloadJSON
	if err := json.Unmarshal([]byte(payload), &raw); err != nil {
		return nil, false
	}

	u, err := url.Parse(strings.TrimSpace(raw.ServerURL))
	if err != nil {
		return nil, false
	}
	scheme := strings.ToLower(u.Scheme)
	if (scheme != "http" && scheme != "https") ||
		!strings.Contains(strings.ToLower(u.Host), "googlevideo.com") ||
		!strings.Contains(u.Path, "/videoplayback") ||
		u.Query().Get("sabr") != "1" {
		return nil, false
	}
	u.RawQuery = stripQueryParams(u.RawQuery, "rn")

	vid := strings.TrimSpace(raw.VideoID)
	exp := strings.TrimSpace(expectedID)
	if exp != "" && vid != "" && vid != exp {
		return nil, false
	}
	if vid == "" {
		vid = exp
	}

	initReq, err := decodeBase64Flexible(raw.InitialABRReqB64)
	if err != nil {
		return nil, false
	}
	ustreamerCfg, err := decodeBase64Flexible(raw.UstreamerCfgB64)
	if err != nil {
		return nil, false
	}
	if len(initReq) == 0 && len(ustreamerCfg) == 0 {
		return nil, false
	}

	formats := make([]SABRFormat, 0, len(raw.AudioFormats))
	for _, af := range raw.AudioFormats {
		if af.Itag <= 0 || !strings.HasPrefix(strings.ToLower(strings.TrimSpace(af.MimeType)), "audio/") {
			continue
		}
		formats = append(formats, SABRFormat{
			Itag:             af.Itag,
			LastModified:     parseJSONUint64(af.LastModified),
			XTags:            af.XTags,
			MimeType:         af.MimeType,
			Bitrate:          af.Bitrate,
			ContentLength:    af.ContentLength,
			ApproxDurationMs: af.ApproxDurationMs,
			AudioTrackID:     af.AudioTrackID,
			IsDRC:            af.IsDRC,
			IsVB:             af.IsVB,
		})
	}

	return &SABRSession{
		VideoID:           vid,
		ServerURL:         u.String(),
		UstreamerConfig:   ustreamerCfg,
		InitialABRRequest: initReq,
		UserAgent:         strings.TrimSpace(raw.UserAgent),
		AudioFormats:      formats,
	}, true
}

func readProtoVarintRaw(b []byte) (uint64, int, bool) {
	var v uint64
	for i := 0; i < len(b) && i < 10; i++ {
		c := b[i]
		v |= uint64(c&0x7F) << (7 * i)
		if c&0x80 == 0 {
			return v, i + 1, true
		}
	}
	return 0, 0, false
}

func skipProtoField(b []byte, wireType uint8) (int, bool) {
	switch wireType {
	case 0:
		_, n, ok := readProtoVarintRaw(b)
		return n, ok
	case 1:
		if len(b) < 8 {
			return 0, false
		}
		return 8, true
	case 2:
		l, n, ok := readProtoVarintRaw(b)
		if !ok || l > uint64(len(b)-n) {
			return 0, false
		}
		return n + int(l), true
	case 5:
		if len(b) < 4 {
			return 0, false
		}
		return 4, true
	default:
		return 0, false
	}
}

func abrRequestHasPoToken(raw []byte) bool {
	off := 0
	for off < len(raw) {
		tag, n, ok := readProtoVarintRaw(raw[off:])
		if !ok {
			return false
		}
		off += n
		fieldNum := tag >> 3
		wireType := uint8(tag & 0x07)
		if fieldNum == 19 && wireType == 2 {
			l, ln, lok := readProtoVarintRaw(raw[off:])
			if !lok || l > uint64(len(raw)-off-ln) {
				return false
			}
			sc := raw[off+ln : off+ln+int(l)]
			scOff := 0
			for scOff < len(sc) {
				scTag, sn, sok := readProtoVarintRaw(sc[scOff:])
				if !sok {
					break
				}
				scOff += sn
				scField := scTag >> 3
				scWire := uint8(scTag & 0x07)
				if scField == 2 && scWire == 2 {
					ptLen, pn, pok := readProtoVarintRaw(sc[scOff:])
					if pok && ptLen > 0 && ptLen <= uint64(len(sc)-scOff-pn) {
						return true
					}
					return false
				}
				step, sk := skipProtoField(sc[scOff:], scWire)
				if !sk {
					break
				}
				scOff += step
			}
			off += ln + int(l)
			continue
		}
		step, sk := skipProtoField(raw[off:], wireType)
		if !sk {
			return false
		}
		off += step
	}
	return false
}
