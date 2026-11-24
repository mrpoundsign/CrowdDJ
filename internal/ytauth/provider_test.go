package ytauth

import (
	"context"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mrpoundsign/CrowdDJ/internal/secrets"
)

func TestComputeSAPISIDHashAndAuthHeaders(t *testing.T) {
	now := time.Unix(1700000000, 0)
	got := ComputeSAPISIDHash("test-sapisid", "https://music.youtube.com", now)
	if !strings.HasPrefix(got, "SAPISIDHASH 1700000000_") || len(got) != len("SAPISIDHASH 1700000000_")+40 {
		t.Fatalf("unexpected SAPISIDHASH format: %q", got)
	}

	cookies := []*http.Cookie{
		{Name: "SID", Value: "sid-val"},
		{Name: "SAPISID", Value: "test-sapisid"},
	}
	if !HasAuthenticatedCookies(cookies) {
		t.Fatalf("expected HasAuthenticatedCookies to return true")
	}

	hdr := BuildAuthHeaders(cookies, "https://music.youtube.com", now)
	if hdr == nil {
		t.Fatalf("expected non-nil AuthHeaders")
	}
	if hdr.Get("Authorization") != got {
		t.Errorf("expected Authorization %q, got %q", got, hdr.Get("Authorization"))
	}
	if hdr.Get("Origin") != "https://music.youtube.com" {
		t.Errorf("unexpected Origin: %q", hdr.Get("Origin"))
	}

	// Multi-scheme Authorization header with __Secure-1PAPISID and __Secure-3PAPISID
	multiCookies := []*http.Cookie{
		{Name: "SAPISID", Value: "test-sapisid"},
		{Name: "__Secure-1PAPISID", Value: "sap-1p"},
		{Name: "__Secure-3PAPISID", Value: "sap-3p"},
	}
	multiHdr := BuildAuthHeaders(multiCookies, "https://music.youtube.com", now)
	if multiHdr == nil {
		t.Fatalf("expected non-nil multi-scheme AuthHeaders")
	}
	authVal := multiHdr.Get("Authorization")
	want1P := computeSIDHash("SAPISID1PHASH", "sap-1p", "https://music.youtube.com", now)
	want3P := computeSIDHash("SAPISID3PHASH", "sap-3p", "https://music.youtube.com", now)
	for _, part := range []string{got, want1P, want3P} {
		if !strings.Contains(authVal, part) {
			t.Errorf("expected Authorization %q to contain %q", authVal, part)
		}
	}

	// Fallback when SAPISID is absent but __Secure-3PAPISID is present
	only3PHdr := BuildAuthHeaders([]*http.Cookie{{Name: "__Secure-3PAPISID", Value: "sap-3p"}}, "https://music.youtube.com", now)
	if only3PHdr == nil {
		t.Fatalf("expected non-nil AuthHeaders with __Secure-3PAPISID fallback")
	}
	if !strings.Contains(only3PHdr.Get("Authorization"), ComputeSAPISIDHash("sap-3p", "https://music.youtube.com", now)) {
		t.Errorf("expected SAPISIDHASH fallback from __Secure-3PAPISID, got %q", only3PHdr.Get("Authorization"))
	}
}

func TestFormatCookieHeaderForHost(t *testing.T) {
	cookies := []*http.Cookie{
		{Name: "PREF", Value: "parent_pref", Domain: ".youtube.com"},
		{Name: "PREF", Value: "music_pref", Domain: "music.youtube.com"},
		{Name: "WWW_ONLY", Value: "www_val", Domain: "www.youtube.com"},
		{Name: "SAPISID", Value: "sap_val", Domain: "youtube.com"},
		{Name: "EXTRA", Value: "empty_dom", Domain: ""},
		{Name: "OTHER", Value: "other_val", Domain: ".google.com"},
	}

	gotMusic := FormatCookieHeaderForHost(cookies, "music.youtube.com")
	if !strings.Contains(gotMusic, "PREF=music_pref") || strings.Contains(gotMusic, "PREF=parent_pref") {
		t.Errorf("expected exact-host music.youtube.com cookie to override parent domain, got %q", gotMusic)
	}
	if strings.Contains(gotMusic, "WWW_ONLY") {
		t.Errorf("expected www.youtube.com cookie excluded for music.youtube.com, got %q", gotMusic)
	}
	if strings.Contains(gotMusic, "OTHER") {
		t.Errorf("expected .google.com cookie excluded for music.youtube.com, got %q", gotMusic)
	}
	if !strings.Contains(gotMusic, "SAPISID=sap_val") || !strings.Contains(gotMusic, "EXTRA=empty_dom") {
		t.Errorf("expected parent-domain and empty-domain cookies included, got %q", gotMusic)
	}

	gotEmptyHost := FormatCookieHeaderForHost(cookies, "")
	if gotEmptyHost != FormatCookieHeader(cookies) {
		t.Errorf("expected empty host to match FormatCookieHeader, got %q vs %q", gotEmptyHost, FormatCookieHeader(cookies))
	}
}

func TestBaseStoreKeyringPersistence(t *testing.T) {
	mem := secrets.NewMemoryStore()
	bs := newBaseStore(mem)

	if st := bs.status(true, "test"); st.SignedIn {
		t.Fatalf("expected initial status SignedIn=false")
	}

	now := time.Now().Truncate(time.Second)
	err := bs.saveCookies([]*http.Cookie{
		{Name: "SAPISID", Value: "sap123", Domain: ".youtube.com", Path: "/"},
		{Name: "SID", Value: "sid123", Domain: ".youtube.com", Path: "/"},
	}, now)
	if err != nil {
		t.Fatalf("saveCookies failed: %v", err)
	}

	// Reload in a fresh baseStore backed by the same MemoryStore.
	bs2 := newBaseStore(mem)
	st := bs2.status(true, "test")
	if !st.SignedIn {
		t.Fatalf("expected reloaded status SignedIn=true")
	}
	if !st.LastRefreshed.Equal(now) {
		t.Errorf("expected LastRefreshed %v, got %v", now, st.LastRefreshed)
	}
	if got := FormatCookieHeader(bs2.cookies()); !strings.Contains(got, "SAPISID=sap123") {
		t.Errorf("unexpected cookie header: %q", got)
	}

	if err := bs2.clear(); err != nil {
		t.Fatalf("clear failed: %v", err)
	}
	if st := bs2.status(true, "test"); st.SignedIn {
		t.Fatalf("expected SignedIn=false after clear")
	}
}

type mockSessionProvider struct {
	status       SessionStatus
	refreshCount atomic.Int32
}

func (m *mockSessionProvider) Status() SessionStatus                      { return m.status }
func (m *mockSessionProvider) SignIn(context.Context) error               { return nil }
func (m *mockSessionProvider) SignOut(context.Context) error              { return nil }
func (m *mockSessionProvider) Cookies(context.Context) ([]*http.Cookie, error) { return nil, nil }
func (m *mockSessionProvider) AuthHeaders(string) http.Header             { return nil }
func (m *mockSessionProvider) Refresh(context.Context) error {
	m.refreshCount.Add(1)
	return nil
}

func TestStartBackgroundRefresherTriggersWhenStale(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	mock := &mockSessionProvider{
		status: SessionStatus{
			SignedIn:      true,
			Supported:     true,
			LastRefreshed: time.Now().Add(-8 * time.Hour),
		},
	}

	StartBackgroundRefresher(ctx, mock, 6*time.Hour, 0)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if mock.refreshCount.Load() == 1 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("expected stale session to trigger startup refresh, count=%d", mock.refreshCount.Load())
}

func TestLiveWebViewSignInTimeout(t *testing.T) {
	if os.Getenv("CROWDDJ_LIVE_WEBVIEW_TEST") == "" {
		t.Skip("set CROWDDJ_LIVE_WEBVIEW_TEST=1 to run")
	}
	p := NewSessionProvider(secrets.NewMemoryStore())
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	err := p.SignIn(ctx)
	t.Logf("SignIn returned: %v", err)

	rCtx, rCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer rCancel()
	rErr := p.Refresh(rCtx)
	t.Logf("Refresh returned: %v", rErr)
}

func TestCleanGoogleVideoAudioURL(t *testing.T) {
	raw := "https://rr1---sn-abcd.googlevideo.com/videoplayback?expire=1700&mime=audio%2Fwebm&alr=yes&range=0-65535&rn=1&rbuf=0&ump=1&srfvp=1&sig=ABC%2B123%3D&pot=PoT%2Fval&n=xyz&sparams=expire%2Cmime"
	cleaned, ok := cleanGoogleVideoAudioURL(raw)
	if !ok {
		t.Fatalf("expected valid googlevideo audio URL to pass")
	}
	want := "https://rr1---sn-abcd.googlevideo.com/videoplayback?expire=1700&mime=audio%2Fwebm&sig=ABC%2B123%3D&pot=PoT%2Fval&n=xyz&sparams=expire%2Cmime"
	if cleaned != want {
		t.Errorf("cleaned URL mismatch:\ngot:  %s\nwant: %s", cleaned, want)
	}

	rejected := []struct {
		name string
		url  string
	}{
		{"non_googlevideo", "https://example.com/videoplayback?mime=audio/webm"},
		{"video_mime", "https://rr1.googlevideo.com/videoplayback?mime=video/mp4"},
		{"sabr_stream", "https://rr1.googlevideo.com/videoplayback?mime=audio/webm&sabr=1"},
	}
	for _, tc := range rejected {
		if got, ok := cleanGoogleVideoAudioURL(tc.url); ok {
			t.Errorf("%s: expected rejection, got ok=true url=%q", tc.name, got)
		}
	}
}
