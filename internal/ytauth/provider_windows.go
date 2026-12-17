//go:build windows

package ytauth

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"github.com/mrpoundsign/CrowdDJ/internal/config"
	"github.com/mrpoundsign/CrowdDJ/internal/secrets"
	"github.com/wailsapp/go-webview2/pkg/edge"
	"golang.org/x/sys/windows"
)

const (
	wmDestroy     = 0x0002
	wmSize        = 0x0005
	wmClose       = 0x0010
	wmApp         = 0x8000
	wmRefreshDone = wmApp + 1
	wmSignInCheck = wmApp + 2

	wsOverlappedWindow = 0x00CF0000
	swShow             = 5
	cwUseDefault       = 0x80000000
	idcArrow           = 32512
)

var (
	user32               = windows.NewLazySystemDLL("user32.dll")
	kernel32             = windows.NewLazySystemDLL("kernel32.dll")
	procRegisterClassExW = user32.NewProc("RegisterClassExW")
	procCreateWindowExW  = user32.NewProc("CreateWindowExW")
	procDefWindowProcW   = user32.NewProc("DefWindowProcW")
	procDestroyWindow    = user32.NewProc("DestroyWindow")
	procShowWindow       = user32.NewProc("ShowWindow")
	procUpdateWindow     = user32.NewProc("UpdateWindow")
	procGetMessageW      = user32.NewProc("GetMessageW")
	procTranslateMessage = user32.NewProc("TranslateMessage")
	procDispatchMessageW = user32.NewProc("DispatchMessageW")
	procPostQuitMessage  = user32.NewProc("PostQuitMessage")
	procPostMessageW     = user32.NewProc("PostMessageW")
	procLoadCursorW      = user32.NewProc("LoadCursorW")
	procGetModuleHandleW = kernel32.NewProc("GetModuleHandleW")
)

type wndClassExW struct {
	cbSize        uint32
	style         uint32
	lpfnWndProc   uintptr
	cbClsExtra    int32
	cbWndExtra    int32
	hInstance     windows.Handle
	hIcon         windows.Handle
	hCursor       windows.Handle
	hbrBackground windows.Handle
	lpszMenuName  *uint16
	lpszClassName *uint16
	hIconSm       windows.Handle
}

type point struct {
	x, y int32
}

type msg struct {
	hwnd    windows.Handle
	message uint32
	wParam  uintptr
	lParam  uintptr
	time    uint32
	pt      point
}

type windowsSessionProvider struct {
	store *baseStore
	opMu  sync.Mutex
}

// NewSessionProvider returns the Windows Edge WebView2 SessionProvider.
func NewSessionProvider(store secrets.Store) SessionProvider {
	return &windowsSessionProvider{
		store: newBaseStore(store),
	}
}

func (p *windowsSessionProvider) Status() SessionStatus {
	return p.store.status(true, "Windows Edge WebView2")
}

func (p *windowsSessionProvider) SignIn(ctx context.Context) error {
	p.opMu.Lock()
	defer p.opMu.Unlock()
	return p.runWebViewSession(ctx, true)
}

func (p *windowsSessionProvider) Refresh(ctx context.Context) error {
	p.opMu.Lock()
	defer p.opMu.Unlock()
	return p.runWebViewSession(ctx, false)
}

func (p *windowsSessionProvider) SignOut(ctx context.Context) error {
	p.opMu.Lock()
	defer p.opMu.Unlock()

	if err := p.store.clear(); err != nil {
		return err
	}
	if dir, err := webViewDataDir(); err == nil {
		_ = os.RemoveAll(dir)
	}
	return nil
}

func (p *windowsSessionProvider) Cookies(_ context.Context) ([]*http.Cookie, error) {
	return p.store.cookies(), nil
}

func (p *windowsSessionProvider) AuthHeaders(origin string) http.Header {
	return BuildAuthHeaders(p.store.cookies(), origin, time.Now())
}

// ExtractAudioStreamURL loads the track in a hidden WebView2 instance using the persistent
// session profile and intercepts the BotGuard/PO-Token-signed audio-only googlevideo.com URL.
func (p *windowsSessionProvider) ExtractAudioStreamURL(ctx context.Context, videoID string) (string, string, error) {
	res, err := p.ExtractAudioStream(ctx, videoID)
	if err != nil {
		return "", "", err
	}
	if res.DirectURL != "" {
		return res.DirectURL, res.UserAgent, nil
	}
	return "", "", errors.New("track uses SABR streaming; use ExtractAudioStream")
}

// ExtractAudioStream loads the track in a hidden WebView2 instance using the persistent
// session profile and intercepts either a direct audio-only googlevideo.com URL or a
// live SABR streaming session (POST VideoPlaybackAbrRequest + PO-Token + adaptiveFormats).
func (p *windowsSessionProvider) ExtractAudioStream(ctx context.Context, videoID string) (*AudioStreamResult, error) {
	trimmed := strings.TrimSpace(videoID)
	if trimmed == "" {
		return nil, errors.New("empty video ID")
	}

	p.opMu.Lock()
	defer p.opMu.Unlock()

	dataDir, err := webViewDataDir()
	if err != nil {
		return nil, err
	}

	expectedID := trimmed
	targetURL := "https://music.youtube.com/watch?v=" + url.QueryEscape(trimmed)
	if strings.HasPrefix(strings.ToLower(trimmed), "http://") || strings.HasPrefix(strings.ToLower(trimmed), "https://") {
		targetURL = trimmed
		if parsed, parseErr := url.Parse(trimmed); parseErr == nil {
			expectedID = strings.TrimSpace(parsed.Query().Get("v"))
		} else {
			expectedID = ""
		}
	}

	var result *AudioStreamResult
	err = runOnSTAThread(func() error {
		hInstRaw, _, _ := procGetModuleHandleW.Call(0)
		hInst := windows.Handle(hInstRaw)
		if err := ensureWindowClass(hInst); err != nil {
			return err
		}

		titlePtr, err := windows.UTF16PtrFromString("CrowdDJ Audio Stream Resolver")
		if err != nil {
			return err
		}

		hwndRaw, _, callErr := procCreateWindowExW.Call(
			0,
			uintptr(unsafe.Pointer(classNamePtr)),
			uintptr(unsafe.Pointer(titlePtr)),
			wsOverlappedWindow,
			cwUseDefault, cwUseDefault,
			400, 300,
			0, 0, uintptr(hInst), 0,
		)
		if hwndRaw == 0 {
			return fmt.Errorf("CreateWindowExW: %w", callErr)
		}
		hwnd := windows.Handle(hwndRaw)

		chromium := edge.NewChromium()
		chromium.DataPath = dataDir
		chromium.AdditionalBrowserArgs = []string{"--autoplay-policy=no-user-gesture-required"}

		st := &webViewSessionState{
			chromium: chromium,
			hwnd:     hwnd,
			store:    p.store,
		}
		activeSessionsMu.Lock()
		activeSessions[hwnd] = st
		activeSessionsMu.Unlock()
		defer func() {
			activeSessionsMu.Lock()
			delete(activeSessions, hwnd)
			activeSessionsMu.Unlock()
		}()

		var foundOnce sync.Once
		var activeVideoID string
		var pendingMu sync.Mutex
		var pendingSABR *SABRSession
		var pendingHasPoT bool
		var fallbackTimer *time.Timer
		defer func() {
			pendingMu.Lock()
			if fallbackTimer != nil {
				fallbackTimer.Stop()
				fallbackTimer = nil
			}
			pendingMu.Unlock()
		}()
		diag := newStreamExtractDiagnostics(expectedID)

		acceptResult := func(res *AudioStreamResult) {
			if res == nil {
				return
			}
			foundOnce.Do(func() {
				pendingMu.Lock()
				if fallbackTimer != nil {
					fallbackTimer.Stop()
					fallbackTimer = nil
				}
				pendingMu.Unlock()
				result = res
				st.succeeded.Store(true)
				_, _, _ = procPostMessageW.Call(uintptr(hwnd), wmClose, 0, 0)
			})
		}

		chromium.MessageCallback = func(message string, _ *edge.ICoreWebView2, _ *edge.ICoreWebView2WebMessageReceivedEventArgs) {
			switch {
			case strings.HasPrefix(message, "vid:"):
				activeVideoID = strings.TrimPrefix(message, "vid:")
				diag.setActiveVideoID(activeVideoID)
			case strings.HasPrefix(message, "diag:"):
				diag.setPageState(strings.TrimPrefix(message, "diag:"))
			case strings.HasPrefix(message, "sabr:"):
				if activeVideoID == "AD" || (expectedID != "" && activeVideoID != "" && activeVideoID != expectedID) {
					return
				}
				sess, ok := parseSABRCaptureMessage(strings.TrimPrefix(message, "sabr:"), expectedID)
				if !ok {
					return
				}
				hasPoT := abrRequestHasPoToken(sess.InitialABRRequest) || strings.Contains(sess.ServerURL, "pot=")
				diag.recordSABRCapture(hasPoT)
				if len(sess.AudioFormats) > 0 && hasPoT {
					acceptResult(&AudioStreamResult{
						SABR:      sess,
						UserAgent: sess.UserAgent,
					})
					return
				}
				pendingMu.Lock()
				shouldReplace := pendingSABR == nil ||
					(!pendingHasPoT && hasPoT) ||
					(hasPoT == pendingHasPoT && len(sess.AudioFormats) > len(pendingSABR.AudioFormats))
				if shouldReplace {
					pendingSABR = sess
					pendingHasPoT = hasPoT
				}
				if fallbackTimer == nil {
					fallbackTimer = time.AfterFunc(2500*time.Millisecond, func() {
						pendingMu.Lock()
						s := pendingSABR
						pendingMu.Unlock()
						if s != nil {
							acceptResult(&AudioStreamResult{
								SABR:      s,
								UserAgent: s.UserAgent,
							})
						}
					})
				}
				pendingMu.Unlock()
			}
		}

		chromium.WebResourceRequestedCallback = func(request *edge.ICoreWebView2WebResourceRequest, _ *edge.ICoreWebView2WebResourceRequestedEventArgs) {
			if request == nil {
				return
			}
			method, mErr := request.GetMethod()
			rawURI, uriErr := request.GetUri()
			if uriErr == nil && rawURI != "" {
				diag.recordRequest(method, rawURI)
			}
			if mErr == nil && strings.EqualFold(method, http.MethodOptions) {
				return
			}
			if uriErr != nil || rawURI == "" {
				return
			}
			cleanURL, ok := cleanGoogleVideoAudioURL(rawURI)
			if !ok {
				diag.recordRejectedNonAudio()
				return
			}
			// Reject audio streams from ads or a mismatched video ID.
			if activeVideoID == "AD" || (expectedID != "" && activeVideoID != "" && activeVideoID != expectedID) {
				diag.recordRejectedAdOrMismatch()
				return
			}
			var ua string
			if hdrs, hErr := request.GetHeaders(); hErr == nil && hdrs != nil {
				ua, _ = hdrs.GetHeader("User-Agent")
				_ = hdrs.Release()
			}
			acceptResult(&AudioStreamResult{
				DirectURL: cleanURL,
				UserAgent: ua,
			})
		}

		chromium.SetErrorCallback(func(cbErr error) {
			st.setErr(cbErr)
			_, _, _ = procPostMessageW.Call(uintptr(hwnd), wmClose, 0, 0)
		})

		if !chromium.Embed(uintptr(hwnd)) {
			_, _, _ = procDestroyWindow.Call(uintptr(hwnd))
			return errors.New("failed to embed Edge WebView2")
		}

		_ = chromium.Hide()
		chromium.Resize()
		chromium.AddWebResourceRequestedFilter("*googlevideo.com/videoplayback*", edge.COREWEBVIEW2_WEB_RESOURCE_CONTEXT(0))
		// Mute media elements, capture SABR POST sessions, report active video_id/ad state to Go, auto-confirm age/content warnings, and ensure playback starts.
		initScript := fmt.Sprintf(`(function(){
			const expectedID = %q;
			let lastSent = null;
			let lastDiag = null;
			let sabrEmitCount = 0;
			const isSabrUrl = (rawUrl) => {
				try {
					const u = new URL(String(rawUrl || ''), window.location.href);
					return u.hostname.toLowerCase().includes('googlevideo.com') &&
						u.pathname.includes('/videoplayback') &&
						u.searchParams.get('sabr') === '1';
				} catch (_) {
					return false;
				}
			};
			const u8ToB64 = (u8) => {
				if (!u8 || !u8.length) return '';
				const parts = [];
				for (let i = 0; i < u8.length; i += 4096) {
					parts.push(String.fromCharCode.apply(null, u8.subarray(i, i + 4096)));
				}
				return btoa(parts.join(''));
			};
			const collectSabrMeta = () => {
				const mp = document.getElementById('movie_player');
				const isAd = !!(mp && mp.classList && mp.classList.contains('ad-showing'));
				const urlVid = new URLSearchParams(window.location.search).get('v') || '';
				let vid = '';
				let ustreamerConfigB64 = '';
				const audioFormats = [];
				try {
					if (mp && typeof mp.getVideoData === 'function') {
						const vd = mp.getVideoData();
						if (vd && vd.video_id) vid = vd.video_id;
					}
					const pr = (mp && typeof mp.getPlayerResponse === 'function' ? mp.getPlayerResponse() : null) || window.ytInitialPlayerResponse;
					if (pr) {
						if (pr.videoDetails && pr.videoDetails.videoId) {
							vid = String(pr.videoDetails.videoId);
						}
						if (pr.playerConfig && pr.playerConfig.mediaCommonConfig && pr.playerConfig.mediaCommonConfig.mediaUstreamerRequestConfig && pr.playerConfig.mediaCommonConfig.mediaUstreamerRequestConfig.videoPlaybackUstreamerConfig) {
							ustreamerConfigB64 = String(pr.playerConfig.mediaCommonConfig.mediaUstreamerRequestConfig.videoPlaybackUstreamerConfig);
						}
						const af = pr.streamingData && Array.isArray(pr.streamingData.adaptiveFormats) ? pr.streamingData.adaptiveFormats : [];
						for (let i = 0; i < af.length; i++) {
							const f = af[i];
							if (!f || typeof f.mimeType !== 'string') continue;
							if (!f.mimeType.toLowerCase().startsWith('audio/')) continue;
							audioFormats.push({
								itag: Number(f.itag || 0),
								last_modified: String(f.lastModified || '0'),
								xtags: String(f.xtags || ''),
								mime_type: String(f.mimeType || ''),
								bitrate: Number(f.bitrate || 0),
								content_length: Number(f.contentLength || 0),
								approx_duration_ms: Number(f.approxDurationMs || 0),
								audio_track_id: String((f.audioTrack && f.audioTrack.id) || ''),
								is_drc: Boolean(f.isDrc),
								is_vb: Boolean(f.isVb)
							});
						}
					}
				} catch (_) {}
				return {
					isAd: isAd,
					videoId: vid || urlVid,
					ustreamerConfigB64: ustreamerConfigB64,
					audioFormats: audioFormats
				};
			};
			const emitSabr = (rawUrl, u8) => {
				try {
					if (sabrEmitCount >= 6 || !window.chrome || !window.chrome.webview) return;
					const meta = collectSabrMeta();
					if (meta.isAd) return;
					if (expectedID && meta.videoId && meta.videoId !== expectedID) return;
					const absUrl = new URL(String(rawUrl || ''), window.location.href).toString();
					const reqB64 = u8ToB64(u8);
					if (!reqB64 && !meta.ustreamerConfigB64) return;
					sabrEmitCount++;
					window.chrome.webview.postMessage('sabr:' + JSON.stringify({
						video_id: meta.videoId,
						server_url: absUrl,
						initial_abr_request_b64: reqB64,
						ustreamer_config_b64: meta.ustreamerConfigB64,
						user_agent: navigator.userAgent || '',
						audio_formats: meta.audioFormats
					}));
				} catch (_) {}
			};
			const extractBodyBytes = (body, cb) => {
				if (!body) return;
				if (body instanceof Uint8Array) { cb(body); return; }
				if (body instanceof ArrayBuffer) { cb(new Uint8Array(body)); return; }
				if (ArrayBuffer.isView(body)) { cb(new Uint8Array(body.buffer, body.byteOffset, body.byteLength)); return; }
				if (typeof Blob !== 'undefined' && body instanceof Blob) {
					body.arrayBuffer().then(ab => cb(new Uint8Array(ab))).catch(()=>{});
				}
			};
			if (typeof window.fetch === 'function') {
				const origFetch = window.fetch;
				window.fetch = function(input, init) {
					try {
						const reqUrl = typeof input === 'string' ? input : (input && input.url) || '';
						const reqMethod = String((init && init.method) || (typeof Request !== 'undefined' && input instanceof Request && input.method) || 'GET').toUpperCase();
						if (reqMethod === 'POST' && isSabrUrl(reqUrl)) {
							if (init && init.body) {
								extractBodyBytes(init.body, (u8) => emitSabr(reqUrl, u8));
							} else if (typeof Request !== 'undefined' && input instanceof Request) {
								input.clone().arrayBuffer().then(ab => emitSabr(reqUrl, new Uint8Array(ab))).catch(()=>{});
							}
						}
					} catch (_) {}
					return origFetch.apply(this, arguments);
				};
			}
			if (typeof XMLHttpRequest !== 'undefined' && XMLHttpRequest.prototype) {
				const origOpen = XMLHttpRequest.prototype.open;
				const origSend = XMLHttpRequest.prototype.send;
				XMLHttpRequest.prototype.open = function(method, url) {
					this.__cdjMethod = method;
					this.__cdjUrl = url;
					return origOpen.apply(this, arguments);
				};
				XMLHttpRequest.prototype.send = function(body) {
					try {
						if (String(this.__cdjMethod || '').toUpperCase() === 'POST' && isSabrUrl(this.__cdjUrl)) {
							const targetUrl = this.__cdjUrl;
							extractBodyBytes(body, (u8) => emitSabr(targetUrl, u8));
						}
					} catch (_) {}
					return origSend.apply(this, arguments);
				};
			}
			const report = (val) => {
				if (val !== lastSent && window.chrome && window.chrome.webview) {
					lastSent = val;
					window.chrome.webview.postMessage('vid:' + val);
				}
			};
			const reportDiag = (val) => {
				if (val !== lastDiag && window.chrome && window.chrome.webview) {
					lastDiag = val;
					window.chrome.webview.postMessage('diag:' + val);
				}
			};
			const tick = () => {
				const mp = document.getElementById('movie_player');
				const isAd = !!(mp && mp.classList && mp.classList.contains('ad-showing'));
				let vid = '';
				let mpState = 'none';
				try {
					if (mp) {
						mpState = typeof mp.getPlayerState === 'function' ? String(mp.getPlayerState()) : 'noFn';
					}
					if (mp && typeof mp.getVideoData === 'function') {
						const vd = mp.getVideoData();
						if (vd && vd.video_id) vid = vd.video_id;
					}
				} catch (_) {}
				const urlVid = new URLSearchParams(window.location.search).get('v') || '';
				if (isAd) {
					report('AD');
				} else if (vid) {
					report(vid);
				} else if (urlVid) {
					report(urlVid);
				}
				const effectiveVid = vid || urlVid;
				const isTarget = !isAd && (!expectedID || !effectiveVid || effectiveVid === expectedID);
				let anyPaused = false;
				const mediaEls = document.querySelectorAll('video,audio');
				mediaEls.forEach(m => {
					m.muted = true;
					m.volume = 0;
					if (isTarget && m.paused) {
						anyPaused = true;
						if (m.readyState >= 1) { m.play().catch(()=>{}); }
					}
				});
				if (isTarget && anyPaused) {
					const playBtn = document.querySelector('#play-pause-button[title="Play"], ytmusic-player-bar #play-pause-button[aria-label="Play"], .ytp-large-play-button');
					if (playBtn) { playBtn.click(); }
				}
				const btn = document.querySelector('yt-button-renderer#confirm-button button, #confirm-button button, .yt-player-error-message-renderer button');
				if (btn) { btn.click(); }

				let mediaSummary = String(mediaEls.length);
				if (mediaEls.length > 0) {
					const m0 = mediaEls[0];
					const rawSrc = m0.currentSrc || m0.src || '';
					let srcScheme = 'other';
					if (!rawSrc) {
						srcScheme = 'empty';
					} else if (rawSrc.startsWith('blob:')) {
						srcScheme = 'blob';
					} else if (rawSrc.startsWith('http://') || rawSrc.startsWith('https://')) {
						srcScheme = 'http';
					}
					const errCode = m0.error && typeof m0.error.code === 'number' ? m0.error.code : 0;
					mediaSummary += ':rs=' + m0.readyState + ',paused=' + (m0.paused ? '1' : '0') + ',played=' + (m0.currentTime > 0 ? '1' : '0') + ',err=' + errCode + ',src=' + srcScheme;
				}
				let playability = 'none';
				let hasSabrUrl = false;
				let fmtUrl = 0;
				let fmtCipher = 0;
				let fmtNone = 0;
				try {
					const pr = (mp && typeof mp.getPlayerResponse === 'function' ? mp.getPlayerResponse() : null) || window.ytInitialPlayerResponse;
					if (pr && pr.playabilityStatus && pr.playabilityStatus.status) {
						playability = String(pr.playabilityStatus.status);
					}
					if (pr && pr.streamingData) {
						hasSabrUrl = Boolean(pr.streamingData.serverAbrStreamingUrl);
						const af = Array.isArray(pr.streamingData.adaptiveFormats) ? pr.streamingData.adaptiveFormats : [];
						for (let i = 0; i < af.length; i++) {
							const f = af[i];
							if (!f || typeof f.mimeType !== 'string') continue;
							if (!f.mimeType.toLowerCase().startsWith('audio/')) continue;
							if (f.url) {
								fmtUrl++;
							} else if (f.signatureCipher || f.cipher) {
								fmtCipher++;
							} else {
								fmtNone++;
							}
						}
					}
				} catch (_) {}
				let errTxt = '';
				try {
					const errEl = document.querySelector('.yt-player-error-message-renderer, yt-playability-error-supported-renderers');
					if (errEl && errEl.textContent) {
						errTxt = errEl.textContent.replace(/\s+/g, ' ').trim().slice(0, 80);
					}
				} catch (_) {}
				const loc = window.location.origin + window.location.pathname + (urlVid ? '?v=' + urlVid : '');
				reportDiag('loc=' + loc + ' mp=' + mpState + ' ad=' + (isAd ? '1' : '0') + ' media=' + mediaSummary + ' pr=' + playability + ' sabrUrl=' + (hasSabrUrl ? '1' : '0') + ' audioFmts=' + fmtUrl + '/' + fmtCipher + '/' + fmtNone + (errTxt ? ' err=' + errTxt : ''));
			};
			setInterval(tick, 200);
		})();`, expectedID)
		chromium.Init(initScript)
		chromium.Navigate(targetURL)

		stopCancel := make(chan struct{})
		defer close(stopCancel)
		go func() {
			select {
			case <-ctx.Done():
				_, _, _ = procPostMessageW.Call(uintptr(hwnd), wmClose, 0, 0)
			case <-stopCancel:
			}
		}()

		var m msg
		for {
			ret, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
			if int32(ret) <= 0 {
				break
			}
			_, _, _ = procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
			_, _, _ = procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
		}

		chromium.ShuttingDown()

		if st.succeeded.Load() && result != nil {
			return nil
		}
		if !errors.Is(ctx.Err(), context.Canceled) {
			logID := expectedID
			if logID == "" {
				logID = trimmed
			}
			log.Printf("[WebView2] ExtractAudioStream(%s) diagnostic: %s", logID, diag.summary())
		}
		if err := st.getErr(); err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("timed out waiting for audio stream")
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

func webViewDataDir() (string, error) {
	cfgDir, err := config.ConfigDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(cfgDir, "webview2")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	return dir, nil
}

type webViewSessionState struct {
	chromium    *edge.Chromium
	hwnd        windows.Handle
	interactive bool
	store       *baseStore
	succeeded   atomic.Bool
	timerOnce   sync.Once
	mu          sync.Mutex
	resultErr   error
}

func (st *webViewSessionState) setErr(err error) {
	if err == nil {
		return
	}
	st.mu.Lock()
	if st.resultErr == nil {
		st.resultErr = err
	}
	st.mu.Unlock()
}

func (st *webViewSessionState) getErr() error {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.resultErr
}

var (
	activeSessionsMu sync.Mutex
	activeSessions   = make(map[windows.Handle]*webViewSessionState)
	classRegOnce     sync.Once
	classRegErr      error
	classNamePtr     *uint16
	wndProcCallback  = syscall.NewCallback(sessionWndProc)
)

func ensureWindowClass(hInst windows.Handle) error {
	classRegOnce.Do(func() {
		name, err := windows.UTF16PtrFromString("CrowdDJYouTubeAuthWindow")
		if err != nil {
			classRegErr = err
			return
		}
		classNamePtr = name
		cursor, _, _ := procLoadCursorW.Call(0, idcArrow)
		wc := wndClassExW{
			cbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
			lpfnWndProc:   wndProcCallback,
			hInstance:     hInst,
			hCursor:       windows.Handle(cursor),
			lpszClassName: classNamePtr,
		}
		atom, _, callErr := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
		if atom == 0 {
			classRegErr = fmt.Errorf("RegisterClassExW: %w", callErr)
		}
	})
	return classRegErr
}

func sessionWndProc(hwnd windows.Handle, uMsg uint32, wParam, lParam uintptr) uintptr {
	activeSessionsMu.Lock()
	st := activeSessions[hwnd]
	activeSessionsMu.Unlock()

	switch uMsg {
	case wmSize:
		if st != nil && st.chromium != nil {
			st.chromium.Resize()
		}
		return 0
	case wmRefreshDone:
		if st != nil && st.chromium != nil {
			if cookies, err := collectYouTubeCookies(st.chromium); err == nil && HasAuthenticatedCookies(cookies) {
				if saveErr := st.store.saveCookies(cookies, time.Now()); saveErr != nil {
					st.setErr(saveErr)
				} else {
					st.succeeded.Store(true)
				}
			} else if err != nil {
				st.setErr(err)
			} else {
				st.setErr(errors.New("YouTube session is no longer authenticated; please sign in again"))
			}
		}
		_, _, _ = procPostMessageW.Call(uintptr(hwnd), wmClose, 0, 0)
		return 0
	case wmSignInCheck:
		if st != nil && st.chromium != nil {
			if cookies, err := collectYouTubeCookies(st.chromium); err == nil && HasAuthenticatedCookies(cookies) {
				if saveErr := st.store.saveCookies(cookies, time.Now()); saveErr != nil {
					st.setErr(saveErr)
				} else {
					st.succeeded.Store(true)
				}
				_, _, _ = procPostMessageW.Call(uintptr(hwnd), wmClose, 0, 0)
			}
		}
		return 0
	case wmClose:
		_, _, _ = procDestroyWindow.Call(uintptr(hwnd))
		return 0
	case wmDestroy:
		_, _, _ = procPostQuitMessage.Call(0)
		return 0
	}

	ret, _, _ := procDefWindowProcW.Call(uintptr(hwnd), uintptr(uMsg), wParam, lParam)
	return ret
}

// runOnSTAThread runs fn on an OS thread initialized with COINIT_APARTMENTTHREADED (STA).
// If the current pooled OS thread was already initialized as MTA by another library (RPC_E_CHANGED_MODE),
// it holds this OS thread locked while spawning a child goroutine so the Go scheduler assigns a fresh OS thread.
func runOnSTAThread(fn func() error) error {
	return runOnSTAThreadDepth(fn, 0)
}

func runOnSTAThreadDepth(fn func() error, depth int) error {
	ch := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		err := windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED)
		if err != nil && !errors.Is(err, windows.Errno(windows.S_FALSE)) {
			// 0x80010106 == RPC_E_CHANGED_MODE (thread already in COINIT_MULTITHREADED)
			if depth < 8 {
				ch <- runOnSTAThreadDepth(fn, depth+1)
				return
			}
			ch <- fmt.Errorf("CoInitializeEx: %w", err)
			return
		}
		defer windows.CoUninitialize()
		ch <- fn()
	}()
	return <-ch
}

func (p *windowsSessionProvider) runWebViewSession(ctx context.Context, interactive bool) error {
	dataDir, err := webViewDataDir()
	if err != nil {
		return err
	}

	return runOnSTAThread(func() error {
		hInstRaw, _, _ := procGetModuleHandleW.Call(0)
		hInst := windows.Handle(hInstRaw)
		if err := ensureWindowClass(hInst); err != nil {
			return err
		}

		title := "Sign in to YouTube Music — CrowdDJ"
		if !interactive {
			title = "CrowdDJ YouTube Session Refresh"
		}
		titlePtr, err := windows.UTF16PtrFromString(title)
		if err != nil {
			return err
		}

		width, height := uintptr(980), uintptr(720)
		if !interactive {
			width, height = 400, 300
		}

		hwndRaw, _, callErr := procCreateWindowExW.Call(
			0,
			uintptr(unsafe.Pointer(classNamePtr)),
			uintptr(unsafe.Pointer(titlePtr)),
			wsOverlappedWindow,
			cwUseDefault, cwUseDefault,
			width, height,
			0, 0, uintptr(hInst), 0,
		)
		if hwndRaw == 0 {
			return fmt.Errorf("CreateWindowExW: %w", callErr)
		}
		hwnd := windows.Handle(hwndRaw)

		chromium := edge.NewChromium()
		chromium.DataPath = dataDir
		chromium.AdditionalBrowserArgs = []string{"--autoplay-policy=no-user-gesture-required"}

		st := &webViewSessionState{
			chromium:    chromium,
			hwnd:        hwnd,
			interactive: interactive,
			store:       p.store,
		}

		activeSessionsMu.Lock()
		activeSessions[hwnd] = st
		activeSessionsMu.Unlock()
		defer func() {
			activeSessionsMu.Lock()
			delete(activeSessions, hwnd)
			activeSessionsMu.Unlock()
		}()

		chromium.NavigationCompletedCallback = func(sender *edge.ICoreWebView2, _ *edge.ICoreWebView2NavigationCompletedEventArgs) {
			if interactive {
				if sender != nil {
					if src, srcErr := sender.GetSource(); srcErr == nil && strings.Contains(strings.ToLower(src), "music.youtube.com") {
						_, _, _ = procPostMessageW.Call(uintptr(hwnd), wmSignInCheck, 0, 0)
					}
				}
				return
			}
			st.timerOnce.Do(func() {
				time.AfterFunc(2500*time.Millisecond, func() {
					_, _, _ = procPostMessageW.Call(uintptr(hwnd), wmRefreshDone, 0, 0)
				})
			})
		}

		chromium.SetErrorCallback(func(cbErr error) {
			st.setErr(cbErr)
			_, _, _ = procPostMessageW.Call(uintptr(hwnd), wmClose, 0, 0)
		})

		if !chromium.Embed(uintptr(hwnd)) {
			_, _, _ = procDestroyWindow.Call(uintptr(hwnd))
			return errors.New("failed to embed Edge WebView2 (ensure WebView2 Runtime is installed)")
		}

		if interactive {
			_, _, _ = procShowWindow.Call(uintptr(hwnd), swShow)
			_, _, _ = procUpdateWindow.Call(uintptr(hwnd))
			_ = chromium.Show()
			chromium.Resize()
			chromium.Navigate("https://accounts.google.com/ServiceLogin?ltmpl=music&service=youtube&continue=https%3A%2F%2Fmusic.youtube.com%2F")
		} else {
			_ = chromium.Hide()
			chromium.Resize()
			chromium.Navigate("https://music.youtube.com")
		}

		// Cancel listener to close the window if ctx expires or is canceled.
		stopCancel := make(chan struct{})
		defer close(stopCancel)
		go func() {
			select {
			case <-ctx.Done():
				_, _, _ = procPostMessageW.Call(uintptr(hwnd), wmClose, 0, 0)
			case <-stopCancel:
			}
		}()

		var m msg
		for {
			ret, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
			if int32(ret) <= 0 {
				break
			}
			_, _, _ = procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
			_, _, _ = procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
		}

		chromium.ShuttingDown()

		if err := st.getErr(); err != nil {
			return err
		}
		if !st.succeeded.Load() {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if interactive {
				return errors.New("sign-in window closed before YouTube authentication completed")
			}
			return errors.New("YouTube session refresh did not complete")
		}
		return nil
	})
}

func collectYouTubeCookies(chromium *edge.Chromium) ([]*http.Cookie, error) {
	mgr, err := chromium.GetCookieManager()
	if err != nil {
		return nil, fmt.Errorf("get cookie manager: %w", err)
	}
	if mgr == nil {
		return nil, errors.New("cookie manager unavailable")
	}
	defer mgr.Release()

	seen := make(map[string]*http.Cookie)
	for _, targetURL := range []string{"https://music.youtube.com", "https://www.youtube.com"} {
		list, err := getCookiesSafe(mgr, targetURL)
		if err != nil {
			return nil, fmt.Errorf("get cookies for %s: %w", targetURL, err)
		}
		if list == nil {
			continue
		}
		count, err := list.GetCount()
		if err == nil {
			for i := uint32(0); i < count; i++ {
				item, itemErr := list.GetItem(i)
				if itemErr != nil || item == nil {
					continue
				}
				name, _ := item.GetName()
				val, _ := item.GetValue()
				domain, _ := item.GetDomain()
				path, _ := item.GetPath()
				secure, _ := item.GetIsSecure()
				httpOnly, _ := item.GetIsHttpOnly()
				expFloat, _ := item.GetExpires()
				item.Release()

				if name == "" {
					continue
				}
				var expires time.Time
				if expFloat > 0 {
					expires = time.Unix(int64(expFloat), 0)
				}
				key := domain + "|" + path + "|" + name
				seen[key] = &http.Cookie{
					Name:     name,
					Value:    val,
					Domain:   domain,
					Path:     path,
					Expires:  expires,
					Secure:   secure,
					HttpOnly: httpOnly,
				}
			}
		}
		list.Release()
	}

	out := make([]*http.Cookie, 0, len(seen))
	for _, c := range seen {
		out = append(out, c)
	}
	return out, nil
}

type cookieMgrRaw struct {
	vtbl *[16]uintptr
}

type getCookiesHandlerVtbl struct {
	queryInterface uintptr
	addRef         uintptr
	release        uintptr
	invoke         uintptr
}

type getCookiesHandler struct {
	vtbl *getCookiesHandlerVtbl
	done bool
	hr   uintptr
	list *edge.ICoreWebView2CookieList
}

var (
	activeCookieHandlersMu sync.Mutex
	activeCookieHandlers   = make(map[uintptr]*getCookiesHandler)

	cookieHandlerVtbl = getCookiesHandlerVtbl{
		queryInterface: syscall.NewCallback(func(this, riid, ppvObject uintptr) uintptr {
			if ppvObject != 0 {
				*(*uintptr)(unsafe.Pointer(ppvObject)) = this
			}
			return 0
		}),
		addRef: syscall.NewCallback(func(_ uintptr) uintptr {
			return 1
		}),
		release: syscall.NewCallback(func(_ uintptr) uintptr {
			return 1
		}),
		invoke: syscall.NewCallback(func(this, errorCode, listPtr uintptr) uintptr {
			activeCookieHandlersMu.Lock()
			h := activeCookieHandlers[this]
			activeCookieHandlersMu.Unlock()
			if h != nil {
				h.hr = errorCode
				if listPtr != 0 {
					l := (*edge.ICoreWebView2CookieList)(unsafe.Pointer(listPtr))
					l.AddRef()
					h.list = l
				}
				h.done = true
			}
			return 0
		}),
	}
)

// getCookiesSafe calls ICoreWebView2CookieManager::GetCookies (vtable[5]) with a proper
// ICoreWebView2GetCookiesCompletedHandler COM callback, working around go-webview2 v1.0.23's
// broken GetCookies wrapper. Must be called on the WebView2 STA thread.
func getCookiesSafe(mgr *edge.ICoreWebView2CookieManager, uri string) (*edge.ICoreWebView2CookieList, error) {
	uriUTF16, err := windows.UTF16PtrFromString(uri)
	if err != nil {
		return nil, err
	}

	h := &getCookiesHandler{vtbl: &cookieHandlerVtbl}
	hPtr := uintptr(unsafe.Pointer(h))

	activeCookieHandlersMu.Lock()
	activeCookieHandlers[hPtr] = h
	activeCookieHandlersMu.Unlock()
	defer func() {
		activeCookieHandlersMu.Lock()
		delete(activeCookieHandlers, hPtr)
		activeCookieHandlersMu.Unlock()
		runtime.KeepAlive(h)
	}()

	rawMgr := (*cookieMgrRaw)(unsafe.Pointer(mgr))
	hr, _, _ := syscall.SyscallN(
		rawMgr.vtbl[5],
		uintptr(unsafe.Pointer(mgr)),
		uintptr(unsafe.Pointer(uriUTF16)),
		hPtr,
	)
	if int32(hr) < 0 {
		return nil, fmt.Errorf("ICoreWebView2CookieManager::GetCookies hr=0x%08X", uint32(hr))
	}

	// Pump STA messages until Invoke fires so COM marshaling completes.
	var m msg
	for !h.done {
		ret, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(ret) <= 0 {
			break
		}
		_, _, _ = procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		_, _, _ = procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}

	if int32(h.hr) < 0 {
		if h.list != nil {
			h.list.Release()
		}
		return nil, fmt.Errorf("GetCookiesCompleted hr=0x%08X", uint32(h.hr))
	}
	return h.list, nil
}
