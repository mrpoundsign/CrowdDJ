package ytauth

import (
	"context"
	"crypto/sha1"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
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

// StoredCookie is a JSON-serializable representation of an HTTP cookie for keyring storage.
type StoredCookie struct {
	Name     string    `json:"name"`
	Value    string    `json:"value"`
	Domain   string    `json:"domain"`
	Path     string    `json:"path"`
	Expires  time.Time `json:"expires,omitempty"`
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
		if idx := strings.IndexByte(part, '='); idx >= 0 {
			key = part[:idx]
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
