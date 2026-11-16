//go:build windows

package ytauth

import (
	"context"
	"errors"
	"fmt"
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
	trimmed := strings.TrimSpace(videoID)
	if trimmed == "" {
		return "", "", errors.New("empty video ID")
	}

	p.opMu.Lock()
	defer p.opMu.Unlock()

	dataDir, err := webViewDataDir()
	if err != nil {
		return "", "", err
	}

	targetURL := "https://music.youtube.com/watch?v=" + url.QueryEscape(trimmed)
	if strings.HasPrefix(strings.ToLower(trimmed), "http://") || strings.HasPrefix(strings.ToLower(trimmed), "https://") {
		targetURL = trimmed
	}

	type extractRes struct {
		streamURL string
		userAgent string
		err       error
	}
	done := make(chan extractRes, 1)

	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		if err := windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED); err != nil && !errors.Is(err, windows.Errno(windows.S_FALSE)) {
			done <- extractRes{err: fmt.Errorf("CoInitializeEx: %w", err)}
			return
		}
		defer windows.CoUninitialize()

		hInstRaw, _, _ := procGetModuleHandleW.Call(0)
		hInst := windows.Handle(hInstRaw)
		if err := ensureWindowClass(hInst); err != nil {
			done <- extractRes{err: err}
			return
		}

		titlePtr, err := windows.UTF16PtrFromString("CrowdDJ Audio Stream Resolver")
		if err != nil {
			done <- extractRes{err: err}
			return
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
			done <- extractRes{err: fmt.Errorf("CreateWindowExW: %w", callErr)}
			return
		}
		hwnd := windows.Handle(hwndRaw)

		chromium := edge.NewChromium()
		chromium.DataPath = dataDir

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

		var foundURL, foundUA string
		var foundOnce sync.Once

		chromium.WebResourceRequestedCallback = func(request *edge.ICoreWebView2WebResourceRequest, _ *edge.ICoreWebView2WebResourceRequestedEventArgs) {
			if request == nil {
				return
			}
			rawURI, uriErr := request.GetUri()
			if uriErr != nil || rawURI == "" {
				return
			}
			cleanURL, ok := cleanGoogleVideoAudioURL(rawURI)
			if !ok {
				return
			}
			var ua string
			if hdrs, hErr := request.GetHeaders(); hErr == nil && hdrs != nil {
				ua, _ = hdrs.GetHeader("User-Agent")
				_ = hdrs.Release()
			}
			foundOnce.Do(func() {
				foundURL = cleanURL
				foundUA = ua
				st.succeeded.Store(true)
				_, _, _ = procPostMessageW.Call(uintptr(hwnd), wmClose, 0, 0)
			})
		}

		chromium.SetErrorCallback(func(cbErr error) {
			st.setErr(cbErr)
			_, _, _ = procPostMessageW.Call(uintptr(hwnd), wmClose, 0, 0)
		})

		if !chromium.Embed(uintptr(hwnd)) {
			_, _, _ = procDestroyWindow.Call(uintptr(hwnd))
			done <- extractRes{err: errors.New("failed to embed Edge WebView2")}
			return
		}

		_ = chromium.Hide()
		chromium.Resize()
		chromium.AddWebResourceRequestedFilter("*googlevideo.com/videoplayback*", edge.COREWEBVIEW2_WEB_RESOURCE_CONTEXT(0))
		// Mute any media element immediately so the hidden WebView2 never plays audio out loud.
		chromium.Init(`(function(){
			const muteAll = () => document.querySelectorAll('video,audio').forEach(m => { m.muted = true; m.volume = 0; });
			new MutationObserver(muteAll).observe(document.documentElement || document, {childList:true, subtree:true});
		})();`)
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

		if st.succeeded.Load() && foundURL != "" {
			done <- extractRes{streamURL: foundURL, userAgent: foundUA}
			return
		}
		if err := st.getErr(); err != nil {
			done <- extractRes{err: err}
			return
		}
		if ctx.Err() != nil {
			done <- extractRes{err: ctx.Err()}
			return
		}
		done <- extractRes{err: errors.New("timed out waiting for audio stream URL")}
	}()

	res := <-done
	return res.streamURL, res.userAgent, res.err
}

// cleanGoogleVideoAudioURL validates that rawURI is a googlevideo.com audio playback URL
// and strips client-side MSE chunking parameters (range, rn, rbuf) so a single HTTP GET
// streams the full track from byte 0 to EOF.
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
	q.Del("range")
	q.Del("rn")
	q.Del("rbuf")
	q.Del("ump")
	q.Del("srfvp")
	u.RawQuery = q.Encode()
	return u.String(), true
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

func (p *windowsSessionProvider) runWebViewSession(ctx context.Context, interactive bool) error {
	dataDir, err := webViewDataDir()
	if err != nil {
		return err
	}

	done := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		if err := windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED); err != nil && !errors.Is(err, windows.Errno(windows.S_FALSE)) {
			done <- fmt.Errorf("CoInitializeEx: %w", err)
			return
		}
		defer windows.CoUninitialize()

		hInstRaw, _, _ := procGetModuleHandleW.Call(0)
		hInst := windows.Handle(hInstRaw)
		if err := ensureWindowClass(hInst); err != nil {
			done <- err
			return
		}

		title := "Sign in to YouTube Music — CrowdDJ"
		if !interactive {
			title = "CrowdDJ YouTube Session Refresh"
		}
		titlePtr, err := windows.UTF16PtrFromString(title)
		if err != nil {
			done <- err
			return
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
			done <- fmt.Errorf("CreateWindowExW: %w", callErr)
			return
		}
		hwnd := windows.Handle(hwndRaw)

		chromium := edge.NewChromium()
		chromium.DataPath = dataDir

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
			done <- errors.New("failed to embed Edge WebView2 (ensure WebView2 Runtime is installed)")
			return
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
			done <- err
			return
		}
		if !st.succeeded.Load() {
			if ctx.Err() != nil {
				done <- ctx.Err()
				return
			}
			if interactive {
				done <- errors.New("sign-in window closed before YouTube authentication completed")
				return
			}
			done <- errors.New("YouTube session refresh did not complete")
			return
		}
		done <- nil
	}()

	return <-done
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
