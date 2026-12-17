package media

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/mrpoundsign/CrowdDJ/internal/ytauth"
)

func encodeUMPVarIntTest(v uint32) []byte {
	switch {
	case v < 128:
		return []byte{byte(v)}
	case v < 16384:
		b0 := byte((v & 0x3f) | 0x80)
		b1 := byte(v >> 6)
		return []byte{b0, b1}
	case v < 2097152:
		b0 := byte((v & 0x1f) | 0xc0)
		b1 := byte((v >> 5) & 0xff)
		b2 := byte(v >> 13)
		return []byte{b0, b1, b2}
	case v < 268435456:
		b0 := byte((v & 0x0f) | 0xe0)
		b1 := byte((v >> 4) & 0xff)
		b2 := byte((v >> 12) & 0xff)
		b3 := byte(v >> 20)
		return []byte{b0, b1, b2, b3}
	default:
		var out [5]byte
		out[0] = 0xf0
		binary.LittleEndian.PutUint32(out[1:], v)
		return out[:]
	}
}

func appendUMPPartTest(dst []byte, partType uint32, payload []byte) []byte {
	dst = append(dst, encodeUMPVarIntTest(partType)...)
	dst = append(dst, encodeUMPVarIntTest(uint32(len(payload)))...)
	return append(dst, payload...)
}

func TestUMPVarIntDecode(t *testing.T) {
	vals := []uint32{0, 1, 21, 127, 128, 300, 16383, 16384, 70000, 2097151, 2097152, 30000000, 268435456, 0x12345678}
	for _, want := range vals {
		enc := encodeUMPVarIntTest(want)
		got, err := readUMPVarInt(bufio.NewReader(bytes.NewReader(enc)))
		if err != nil {
			t.Fatalf("readUMPVarInt(%d) failed: %v", want, err)
		}
		if got != want {
			t.Errorf("readUMPVarInt(%d): got %d, want %d (bytes=%x)", want, got, want, enc)
		}
		gotB, n, ok := readUMPVarIntFromBytes(enc)
		if !ok || n != len(enc) || gotB != want {
			t.Errorf("readUMPVarIntFromBytes(%d): got (%d,%d,%v), want (%d,%d,true)", want, gotB, n, ok, want, len(enc))
		}
	}

	if _, err := readUMPVarInt(bufio.NewReader(bytes.NewReader([]byte{0x80}))); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("expected ErrUnexpectedEOF on truncated 2-byte varint, got %v", err)
	}
}

func TestSelectBestSABRFormat(t *testing.T) {
	formats := []ytauth.SABRFormat{
		{Itag: 140, MimeType: `audio/mp4; codecs="mp4a.40.2"`, Bitrate: 129000},
		{Itag: 251, MimeType: `audio/webm; codecs="opus"`, Bitrate: 160000, IsDRC: true},
		{Itag: 251, MimeType: `audio/webm; codecs="opus"`, Bitrate: 158000},
		{Itag: 141, MimeType: `audio/mp4; codecs="mp4a.40.2"`, Bitrate: 256000},
	}

	best, err := selectBestSABRFormat(formats)
	if err != nil {
		t.Fatalf("selectBestSABRFormat failed: %v", err)
	}
	if best.Itag != 141 {
		t.Errorf("expected Premium AAC itag 141, got %d", best.Itag)
	}

	with774 := make([]ytauth.SABRFormat, 0, len(formats)+1)
	with774 = append(with774, formats...)
	with774 = append(with774, ytauth.SABRFormat{Itag: 774, MimeType: `audio/webm; codecs="opus"`, Bitrate: 256000})
	best, err = selectBestSABRFormat(with774)
	if err != nil {
		t.Fatalf("selectBestSABRFormat failed: %v", err)
	}
	if best.Itag != 774 {
		t.Errorf("expected Premium Opus itag 774, got %d", best.Itag)
	}

	stdOnly := []ytauth.SABRFormat{
		{Itag: 251, MimeType: `audio/webm; codecs="opus"`, Bitrate: 160000, IsDRC: true},
		{Itag: 251, MimeType: `audio/webm; codecs="opus"`, Bitrate: 155000},
	}
	best, err = selectBestSABRFormat(stdOnly)
	if err != nil {
		t.Fatalf("selectBestSABRFormat failed: %v", err)
	}
	if best.IsDRC {
		t.Errorf("expected non-DRC variant to be preferred over DRC")
	}
}

func TestBuildSABRRequestPreservesBrowserFields(t *testing.T) {
	// Build a realistic browser ClientAbrState with capability field 38 and is_prefetch field 61.
	var browserCAS []byte
	browserCAS = appendProtoBytesField(browserCAS, 38, []byte{0x08, 0x01})
	browserCAS = appendProtoVarintField(browserCAS, 61, 1) // is_prefetch should be stripped

	// Build a realistic browser StreamerContext with client_info(1), po_token(2), field4(4).
	var clientInfo []byte
	clientInfo = appendProtoStringField(clientInfo, 1, "en")
	clientInfo = appendProtoVarintField(clientInfo, 16, 67) // WEB_REMIX
	clientInfo = appendProtoStringField(clientInfo, 17, "1.20261216.01.00")

	var browserSC []byte
	browserSC = appendProtoBytesField(browserSC, 1, clientInfo)
	browserSC = appendProtoBytesField(browserSC, 2, []byte("BROWSER_PO_TOKEN"))
	browserSC = appendProtoBytesField(browserSC, 4, []byte("EXTRA_FIELD_4"))

	initFmt := sabrFormatID{Itag: 251, LastModified: 1700000000000000, XTags: "acont=original"}
	reqBytes := buildSABRRequest(sabrRequestParams{
		BaseClientAbrState:  browserCAS,
		BaseStreamerContext: browserSC,
		UstreamerConfig:     []byte("USTREAMER_CFG"),
		SelectedFormat:      initFmt,
		InitFormat:          &initFmt,
		BufferedRange: &sabrBufferedRange{
			FormatID:          initFmt,
			StartTimeMs:       0,
			DurationMs:        5000,
			StartSegmentIndex: 1,
			EndSegmentIndex:   1,
		},
		PlayerTimeMs:      5000,
		ElapsedWallTimeMs: 420,
		BandwidthBps:      2_000_000,
		PlaybackCookie:    []byte("COOKIE_BYTES"),
		SabrContexts: []sabrContextUpdate{
			{Type: 42, Value: []byte("CTX_VAL")},
		},
		UnsentSabrContexts: []int32{99},
	})

	var sawCAS, sawInitFmt, sawBufRange, sawUstreamer, sawSelAudio, sawSelVideo, sawSC bool
	err := walkProtoFields(reqBytes, func(fieldNum uint32, wireType uint8, _ uint64, payload, _ []byte) error {
		if wireType != protoWireBytes {
			return nil
		}
		switch fieldNum {
		case 1:
			sawCAS = true
			var sawCaps, sawPrefetch, sawTrackType bool
			_ = walkProtoFields(payload, func(fn uint32, _ uint8, v uint64, p, _ []byte) error {
				switch fn {
				case 38:
					sawCaps = bytes.Equal(p, []byte{0x08, 0x01})
				case 61:
					sawPrefetch = true
				case 40:
					sawTrackType = v == uint64(enabledTrackTypeAudio)
				}
				return nil
			})
			if !sawCaps || sawPrefetch || !sawTrackType {
				t.Errorf("unexpected ClientAbrState fields: caps=%v prefetch=%v trackType=%v", sawCaps, sawPrefetch, sawTrackType)
			}
		case 2:
			sawInitFmt = true
		case 3:
			sawBufRange = true
		case 5:
			sawUstreamer = bytes.Equal(payload, []byte("USTREAMER_CFG"))
		case 16:
			fid, dErr := decodeFormatID(payload)
			sawSelAudio = dErr == nil && fid.Itag == 251 && fid.XTags == "acont=original"
		case 17:
			sawSelVideo = true
		case 19:
			sawSC = true
			var sawCI, sawPoT, sawF4, sawCookie, sawCtx, sawUnsent bool
			_ = walkProtoFields(payload, func(fn uint32, _ uint8, v uint64, p, _ []byte) error {
				switch fn {
				case 1:
					sawCI = bytes.Equal(p, clientInfo)
				case 2:
					sawPoT = bytes.Equal(p, []byte("BROWSER_PO_TOKEN"))
				case 3:
					sawCookie = bytes.Equal(p, []byte("COOKIE_BYTES"))
				case 4:
					sawF4 = bytes.Equal(p, []byte("EXTRA_FIELD_4"))
				case 5:
					sawCtx = len(p) > 0
				case 6:
					sawUnsent = v == 99
				}
				return nil
			})
			if !sawCI || !sawPoT || !sawF4 || !sawCookie || !sawCtx || !sawUnsent {
				t.Errorf("unexpected StreamerContext fields: ci=%v pot=%v f4=%v cookie=%v ctx=%v unsent=%v",
					sawCI, sawPoT, sawF4, sawCookie, sawCtx, sawUnsent)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walkProtoFields failed: %v", err)
	}
	if !sawCAS || !sawInitFmt || !sawBufRange || !sawUstreamer || !sawSelAudio || sawSelVideo || !sawSC {
		t.Fatalf("unexpected top-level request fields: cas=%v init=%v buf=%v ust=%v selA=%v selV=%v sc=%v",
			sawCAS, sawInitFmt, sawBufRange, sawUstreamer, sawSelAudio, sawSelVideo, sawSC)
	}
}

func makeFakeSABRInitialRequest() []byte {
	var cas []byte
	cas = appendProtoBytesField(cas, 38, []byte{0x08, 0x01})
	var sc []byte
	sc = appendProtoBytesField(sc, 2, []byte("POT_SECRET"))
	var req []byte
	req = appendProtoBytesField(req, 1, cas)
	req = appendProtoBytesField(req, 5, []byte("USTREAMER"))
	req = appendProtoBytesField(req, 19, sc)
	return req
}

func buildUMPFormatInitMetadata(videoID string, itag int32, endSeg int32) []byte {
	var fid []byte
	fid = appendProtoVarintField(fid, 1, uint64(uint32(itag)))
	var out []byte
	out = appendProtoStringField(out, 1, videoID)
	out = appendProtoBytesField(out, 2, fid)
	out = appendProtoVarintField(out, 4, uint64(uint32(endSeg)))
	out = appendProtoStringField(out, 5, `audio/webm; codecs="opus"`)
	return out
}

func buildUMPMediaHeader(headerID uint32, videoID string, itag int32, isInit bool, segNum int32, startMs, durMs, segLen int64) []byte {
	var fid []byte
	fid = appendProtoVarintField(fid, 1, uint64(uint32(itag)))
	var out []byte
	out = appendProtoVarintField(out, 1, uint64(headerID))
	out = appendProtoStringField(out, 2, videoID)
	out = appendProtoVarintField(out, 3, uint64(uint32(itag)))
	if isInit {
		out = appendProtoVarintField(out, 8, 1)
	}
	out = appendProtoVarintField(out, 9, uint64(uint32(segNum)))
	out = appendProtoVarintField(out, 11, uint64(startMs))
	out = appendProtoVarintField(out, 12, uint64(durMs))
	out = appendProtoBytesField(out, 13, fid)
	out = appendProtoVarintField(out, 14, uint64(segLen))
	return out
}

func TestOpenSABRAudioStreamEndToEnd(t *testing.T) {
	initSeg := makeFakeWebMPayload(64)
	seg1 := []byte("CLUSTER_ONE_DATA_BYTES")
	seg2 := []byte("CLUSTER_TWO_FINAL_BYTES")
	wantFull := append(append(append([]byte(nil), initSeg...), seg1...), seg2...)

	var mu sync.Mutex
	var reqURLs []string
	var sawRedirected bool
	var sawCookieOnReq2 bool
	var sawBufRangeOnReq2 bool
	var sawCtxOnReq2 bool

	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bodyBytes, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read request body: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		reqURLs = append(reqURLs, r.URL.String())
		mu.Unlock()

		w.Header().Set("Content-Type", "application/vnd.yt-ump")

		if r.URL.Path == "/init" {
			var redir []byte
			redir = appendProtoStringField(redir, 1, srvURL+"/stream?expire=1700&sabr=1&sig=SIGNED")

			var ctxUpd []byte
			ctxUpd = appendProtoVarintField(ctxUpd, 1, 7)
			ctxUpd = appendProtoBytesField(ctxUpd, 3, []byte("CTX7"))
			ctxUpd = appendProtoVarintField(ctxUpd, 4, 0) // send_by_default=false initially

			var pol []byte
			pol = appendProtoVarintField(pol, 1, 7) // start_policy=7

			var ump []byte
			ump = appendUMPPartTest(ump, umpPartSabrRedirect, redir)
			ump = appendUMPPartTest(ump, umpPartSabrContextUpdate, ctxUpd)
			ump = appendUMPPartTest(ump, umpPartSabrContextSendingPolicy, pol)
			_, _ = w.Write(ump)
			return
		}

		// Check fields sent to redirected /stream endpoint
		var hasInitFmt, hasBufRange, hasCookie, hasCtx7 bool
		_ = walkProtoFields(bodyBytes, func(fn uint32, wt uint8, _ uint64, p, _ []byte) error {
			if wt != protoWireBytes {
				return nil
			}
			switch fn {
			case 2:
				hasInitFmt = true
			case 3:
				hasBufRange = true
			case 19:
				_ = walkProtoFields(p, func(sfn uint32, _ uint8, _ uint64, sp, _ []byte) error {
					switch sfn {
					case 3:
						hasCookie = bytes.Equal(sp, []byte("PC_V1"))
					case 5:
						hasCtx7 = len(sp) > 0
					}
					return nil
				})
			}
			return nil
		})

		mu.Lock()
		sawRedirected = true
		if !hasInitFmt {
			mu.Unlock()
			// Request after redirect: send FormatInitMetadata + NextRequestPolicy + InitSeg + Seg1 (split across 2 MEDIA parts)
			var nrp []byte
			nrp = appendProtoVarintField(nrp, 4, 1) // 1ms backoff
			nrp = appendProtoBytesField(nrp, 7, []byte("PC_V1"))

			var ump []byte
			ump = appendUMPPartTest(ump, umpPartFormatInitMetadata, buildUMPFormatInitMetadata("IRSSW7bDWBA", 251, 2))
			ump = appendUMPPartTest(ump, umpPartNextRequestPolicy, nrp)
			ump = appendUMPPartTest(ump, umpPartMediaHeader, buildUMPMediaHeader(1, "IRSSW7bDWBA", 251, true, 0, 0, 0, int64(len(initSeg))))
			ump = appendUMPPartTest(ump, umpPartMedia, append([]byte{1}, initSeg...))
			ump = appendUMPPartTest(ump, umpPartMediaEnd, []byte{1})
			ump = appendUMPPartTest(ump, umpPartMediaHeader, buildUMPMediaHeader(2, "IRSSW7bDWBA", 251, false, 1, 0, 2000, int64(len(seg1))))
			ump = appendUMPPartTest(ump, umpPartMedia, append([]byte{2}, seg1[:10]...))
			ump = appendUMPPartTest(ump, umpPartMedia, append([]byte{2}, seg1[10:]...))
			ump = appendUMPPartTest(ump, umpPartMediaEnd, []byte{2})
			_, _ = w.Write(ump)
			return
		}
		if hasCookie {
			sawCookieOnReq2 = true
		}
		if hasBufRange {
			sawBufRangeOnReq2 = true
		}
		if hasCtx7 {
			sawCtxOnReq2 = true
		}
		mu.Unlock()

		// Final request: send Seg2
		var ump []byte
		ump = appendUMPPartTest(ump, umpPartMediaHeader, buildUMPMediaHeader(3, "IRSSW7bDWBA", 251, false, 2, 2000, 2000, int64(len(seg2))))
		ump = appendUMPPartTest(ump, umpPartMedia, append([]byte{3}, seg2...))
		ump = appendUMPPartTest(ump, umpPartMediaEnd, []byte{3})
		_, _ = w.Write(ump)
	}))
	defer srv.Close()
	srvURL = srv.URL

	sess := &ytauth.SABRSession{
		VideoID:           "IRSSW7bDWBA",
		ServerURL:         srv.URL + "/init?expire=1700&sabr=1&sig=SIGNED",
		InitialABRRequest: makeFakeSABRInitialRequest(),
		UserAgent:         "TestAgent/1.0",
		AudioFormats: []ytauth.SABRFormat{
			{Itag: 251, MimeType: `audio/webm; codecs="opus"`, Bitrate: 160000, ApproxDurationMs: 4000},
		},
	}

	rc, err := openSABRAudioStream(context.Background(), srv.Client(), sess, nil)
	if err != nil {
		t.Fatalf("openSABRAudioStream failed: %v", err)
	}
	defer func() { _ = rc.Close() }()

	got, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("ReadAll failed: %v", err)
	}
	if !bytes.Equal(got, wantFull) {
		t.Fatalf("stream mismatch:\ngot:  %x\nwant: %x", got, wantFull)
	}
	if !sawRedirected || !sawCookieOnReq2 || !sawBufRangeOnReq2 || !sawCtxOnReq2 {
		t.Fatalf("missing SABR loop state: redir=%v cookie=%v buf=%v ctx=%v",
			sawRedirected, sawCookieOnReq2, sawBufRangeOnReq2, sawCtxOnReq2)
	}
	if len(reqURLs) != 3 || !strings.Contains(reqURLs[0], "rn=0") || !strings.Contains(reqURLs[1], "rn=1") || !strings.Contains(reqURLs[2], "rn=2") {
		t.Fatalf("expected sequential rn=0..2 requests, got %v", reqURLs)
	}
}

func TestOpenSABRAudioStreamErrors(t *testing.T) {
	t.Run("sabr_error_part", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/vnd.yt-ump")
			var se []byte
			se = appendProtoStringField(se, 1, "TOO_MANY_REQUESTS")
			se = appendProtoVarintField(se, 2, 429)
			var ump []byte
			ump = appendUMPPartTest(ump, umpPartSabrError, se)
			_, _ = w.Write(ump)
		}))
		defer srv.Close()

		sess := &ytauth.SABRSession{
			VideoID:           "vid1",
			ServerURL:         srv.URL + "/videoplayback?sabr=1",
			InitialABRRequest: makeFakeSABRInitialRequest(),
			AudioFormats:      []ytauth.SABRFormat{{Itag: 251, MimeType: `audio/webm; codecs="opus"`, Bitrate: 160000}},
		}
		_, err := openSABRAudioStream(context.Background(), srv.Client(), sess, nil)
		if err == nil || !strings.Contains(err.Error(), "TOO_MANY_REQUESTS") {
			t.Fatalf("expected SABR error message, got %v", err)
		}
	})

	t.Run("non_audio_container_rejected", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/vnd.yt-ump")
			bad := []byte("NOTAUDIO_BYTES")
			var ump []byte
			ump = appendUMPPartTest(ump, umpPartMediaHeader, buildUMPMediaHeader(1, "vid1", 251, true, 0, 0, 0, int64(len(bad))))
			ump = appendUMPPartTest(ump, umpPartMedia, append([]byte{1}, bad...))
			ump = appendUMPPartTest(ump, umpPartMediaEnd, []byte{1})
			_, _ = w.Write(ump)
		}))
		defer srv.Close()

		sess := &ytauth.SABRSession{
			VideoID:           "vid1",
			ServerURL:         srv.URL + "/videoplayback?sabr=1",
			InitialABRRequest: makeFakeSABRInitialRequest(),
			AudioFormats:      []ytauth.SABRFormat{{Itag: 251, MimeType: `audio/webm; codecs="opus"`, Bitrate: 160000}},
		}
		_, err := openSABRAudioStream(context.Background(), srv.Client(), sess, nil)
		if err == nil || !strings.Contains(err.Error(), "unsupported SABR audio container header") {
			t.Fatalf("expected unsupported container error, got %v", err)
		}
	})

	t.Run("http_403", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusForbidden)
		}))
		defer srv.Close()

		sess := &ytauth.SABRSession{
			VideoID:           "vid1",
			ServerURL:         srv.URL + "/videoplayback?sabr=1",
			InitialABRRequest: makeFakeSABRInitialRequest(),
			AudioFormats:      []ytauth.SABRFormat{{Itag: 251, MimeType: `audio/webm; codecs="opus"`, Bitrate: 160000}},
		}
		_, err := openSABRAudioStream(context.Background(), srv.Client(), sess, nil)
		if err == nil || !strings.Contains(err.Error(), "403") {
			t.Fatalf("expected HTTP 403 error, got %v", err)
		}
	})
}

type mockSABRSessionProvider struct {
	res *ytauth.AudioStreamResult
}

func (m *mockSABRSessionProvider) Status() ytauth.SessionStatus { return ytauth.SessionStatus{} }
func (m *mockSABRSessionProvider) SignIn(context.Context) error  { return nil }
func (m *mockSABRSessionProvider) Refresh(context.Context) error { return nil }
func (m *mockSABRSessionProvider) SignOut(context.Context) error { return nil }
func (m *mockSABRSessionProvider) Cookies(context.Context) ([]*http.Cookie, error) {
	return nil, nil
}
func (m *mockSABRSessionProvider) AuthHeaders(string) http.Header { return nil }
func (m *mockSABRSessionProvider) ExtractAudioStream(context.Context, string) (*ytauth.AudioStreamResult, error) {
	return m.res, nil
}

func TestNativeResolverOpenAudioStreamSABR(t *testing.T) {
	initSeg := makeFakeWebMPayload(32)
	seg1 := []byte("AUDIO_PAYLOAD_1")
	want := append(append([]byte(nil), initSeg...), seg1...)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/vnd.yt-ump")
		var ump []byte
		ump = appendUMPPartTest(ump, umpPartFormatInitMetadata, buildUMPFormatInitMetadata("IRSSW7bDWBA", 251, 1))
		ump = appendUMPPartTest(ump, umpPartMediaHeader, buildUMPMediaHeader(1, "IRSSW7bDWBA", 251, true, 0, 0, 0, int64(len(initSeg))))
		ump = appendUMPPartTest(ump, umpPartMedia, append([]byte{1}, initSeg...))
		ump = appendUMPPartTest(ump, umpPartMediaEnd, []byte{1})
		ump = appendUMPPartTest(ump, umpPartMediaHeader, buildUMPMediaHeader(2, "IRSSW7bDWBA", 251, false, 1, 0, 2000, int64(len(seg1))))
		ump = appendUMPPartTest(ump, umpPartMedia, append([]byte{2}, seg1...))
		ump = appendUMPPartTest(ump, umpPartMediaEnd, []byte{2})
		_, _ = w.Write(ump)
	}))
	defer srv.Close()

	res := NewNativeResolver()
	res.SetSessionProvider(&mockSABRSessionProvider{
		res: &ytauth.AudioStreamResult{
			SABR: &ytauth.SABRSession{
				VideoID:           "IRSSW7bDWBA",
				ServerURL:         srv.URL + "/videoplayback?sabr=1",
				InitialABRRequest: makeFakeSABRInitialRequest(),
				AudioFormats: []ytauth.SABRFormat{
					{Itag: 251, MimeType: `audio/webm; codecs="opus"`, Bitrate: 160000},
				},
			},
		},
	})

	rc, err := res.OpenAudioStream(context.Background(), "IRSSW7bDWBA")
	if err != nil {
		t.Fatalf("OpenAudioStream(SABR) failed: %v", err)
	}
	defer func() { _ = rc.Close() }()

	got, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("ReadAll failed: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("SABR stream mismatch: got %d bytes, want %d bytes", len(got), len(want))
	}
}
