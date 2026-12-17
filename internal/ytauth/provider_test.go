package ytauth

import (
	"context"
	"encoding/base64"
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

func (m *mockSessionProvider) Status() SessionStatus                           { return m.status }
func (m *mockSessionProvider) SignIn(context.Context) error                    { return nil }
func (m *mockSessionProvider) SignOut(context.Context) error                   { return nil }
func (m *mockSessionProvider) Cookies(context.Context) ([]*http.Cookie, error) { return nil, nil }
func (m *mockSessionProvider) AuthHeaders(string) http.Header                  { return nil }
func (m *mockSessionProvider) Refresh(context.Context) error {
	m.refreshCount.Add(1)
	return nil
}

func TestStartBackgroundRefresherTriggersWhenStale(t *testing.T) {
	ctx := t.Context()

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

func TestStreamExtractDiagnostics(t *testing.T) {
	diag := newStreamExtractDiagnostics("ZhMVOUpU-OE")
	diag.recordRequest("OPTIONS", "https://rr1---sn-abcd.googlevideo.com/videoplayback?sabr=1&pot=SECRET_POT")
	diag.recordRequest("POST", "https://rr1---sn-abcd.googlevideo.com/videoplayback?expire=1700&sabr=1&ump=1&pot=SECRET_POT&sig=SECRET_SIG&n=SECRET_N")
	diag.recordRequest("POST", "https://rr1---sn-abcd.googlevideo.com/videoplayback?expire=1700&sabr=1&ump=1&pot=SECRET_POT&sig=SECRET_SIG")
	diag.recordRequest("GET", "https://rr1---sn-abcd.googlevideo.com/videoplayback?mime=video%2Fmp4&itag=137")
	diag.recordRejectedNonAudio()
	diag.recordRequest("GET", "https://rr1---sn-abcd.googlevideo.com/videoplayback?mime=audio%2Fwebm&itag=251")
	diag.recordRejectedAdOrMismatch()
	diag.recordSABRCapture(true)
	diag.setActiveVideoID("ZhMVOUpU-OE")
	diag.setPageState("loc=https://music.youtube.com/watch?v=ZhMVOUpU-OE\n\tmp=1\tsabrUrl=1")

	summary := diag.summary()
	for _, want := range []string{
		"expected=ZhMVOUpU-OE",
		"active=ZhMVOUpU-OE",
		"reqs=4",
		"options=1",
		"methods=[GET:2,POST:2]",
		"sabr=2",
		"ump=2",
		"noMime=2",
		"mimes=[audio/webm:1,video/mp4:1]",
		"itags=[137:1,251:1]",
		"rejNonAudio=1",
		"rejAdOrVid=1",
		"sabrCap=1",
		"sabrPoT=true",
		`pageState="loc=https://music.youtube.com/watch?v=ZhMVOUpU-OE mp=1 sabrUrl=1"`,
	} {
		if !strings.Contains(summary, want) {
			t.Errorf("summary missing %q:\n%s", want, summary)
		}
	}

	for _, secret := range []string{"SECRET_POT", "SECRET_SIG", "SECRET_N", "pot=", "sig="} {
		if strings.Contains(summary, secret) {
			t.Errorf("summary leaked sensitive token %q:\n%s", secret, summary)
		}
	}

	longDiag := newStreamExtractDiagnostics("abc123")
	longDiag.setPageState(strings.Repeat("x", 400))
	if got := len(longDiag.lastPageState); got > 320 {
		t.Errorf("expected pageState truncated to <= 320 bytes, got %d", got)
	}
}

func TestParseSABRCaptureMessage(t *testing.T) {
	reqB64 := base64.StdEncoding.EncodeToString([]byte{0x08, 0x01})
	cfgB64 := base64.StdEncoding.EncodeToString([]byte{0xaa, 0xbb})
	payload := `{
		"video_id": "IRSSW7bDWBA",
		"server_url": "https://rr1---sn-abcd.googlevideo.com/videoplayback?expire=1700&sabr=1&rn=0&sig=ABC%2B123&pot=POT1",
		"initial_abr_request_b64": "` + reqB64 + `",
		"ustreamer_config_b64": "` + cfgB64 + `",
		"user_agent": "Mozilla/5.0 Test",
		"audio_formats": [
			{"itag": 251, "last_modified": "1700000000000000", "xtags": "acont=original", "mime_type": "audio/webm; codecs=\"opus\"", "bitrate": 160000, "content_length": 345678, "approx_duration_ms": 180000},
			{"itag": 137, "last_modified": "1700000000000000", "mime_type": "video/mp4; codecs=\"avc1\"", "bitrate": 1000000}
		]
	}`

	sess, ok := parseSABRCaptureMessage(payload, "IRSSW7bDWBA")
	if !ok {
		t.Fatalf("expected valid SABR capture to parse")
	}
	wantURL := "https://rr1---sn-abcd.googlevideo.com/videoplayback?expire=1700&sabr=1&sig=ABC%2B123&pot=POT1"
	if sess.ServerURL != wantURL {
		t.Errorf("ServerURL mismatch:\ngot:  %s\nwant: %s", sess.ServerURL, wantURL)
	}
	if sess.VideoID != "IRSSW7bDWBA" || sess.UserAgent != "Mozilla/5.0 Test" {
		t.Errorf("unexpected session metadata: %+v", sess)
	}
	if len(sess.AudioFormats) != 1 || sess.AudioFormats[0].Itag != 251 || sess.AudioFormats[0].LastModified != 1700000000000000 {
		t.Errorf("unexpected audio formats: %+v", sess.AudioFormats)
	}

	// Mismatched video ID rejected
	if _, ok := parseSABRCaptureMessage(payload, "DIFFERENT_ID"); ok {
		t.Errorf("expected mismatched video ID to be rejected")
	}

	// Non-googlevideo or non-sabr URLs rejected
	badHost := strings.ReplaceAll(payload, "googlevideo.com", "example.com")
	if _, ok := parseSABRCaptureMessage(badHost, "IRSSW7bDWBA"); ok {
		t.Errorf("expected non-googlevideo host to be rejected")
	}
	noSabr := strings.ReplaceAll(payload, "&sabr=1", "")
	if _, ok := parseSABRCaptureMessage(noSabr, "IRSSW7bDWBA"); ok {
		t.Errorf("expected non-sabr URL to be rejected")
	}
}

func TestABRRequestHasPoToken(t *testing.T) {
	// StreamerContext (field 19, wire type 2 = 0x9a 0x01) -> po_token (field 2, wire type 2 = 0x12)
	withPoT := []byte{
		0x0a, 0x02, 0x08, 0x01, // field 1: client_abr_state
		0x9a, 0x01, 0x05, // field 19, len 5
		0x12, 0x03, 'p', 'o', 't', // field 2: po_token="pot"
	}
	if !abrRequestHasPoToken(withPoT) {
		t.Errorf("expected abrRequestHasPoToken=true when po_token is present")
	}

	withoutPoT := []byte{
		0x0a, 0x02, 0x08, 0x01,
		0x9a, 0x01, 0x02,
		0x08, 0x01, // client_info varint placeholder (not po_token)
	}
	if abrRequestHasPoToken(withoutPoT) {
		t.Errorf("expected abrRequestHasPoToken=false when po_token is absent")
	}

	if abrRequestHasPoToken([]byte{0xff, 0xff}) {
		t.Errorf("expected abrRequestHasPoToken=false on malformed protobuf")
	}
}
