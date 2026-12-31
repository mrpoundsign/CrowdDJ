/* Zero-DLL Windows Edge WebView2 COM bridge for CrowdDJ YouTube Music auth & SABR.
 *
 * - Windows: discovers EmbeddedBrowserWebView.dll via EdgeUpdate registry keys
 *   (HKLM then HKCU, KEY_READ | KEY_WOW64_32KEY, channels stable/beta/dev/canary,
 *   value "EBWebView" -> <dir>\EBWebView\<arch>\EmbeddedBrowserWebView.dll) with
 *   WebView2Loader.dll fallback. Runs a self-contained STA Win32 message loop using
 *   raw C COM vtables verified verbatim against go-webview2 v1.0.23.
 * - Linux: clean stubs returning unsupported (0 / -1).
 */

#ifndef _CRT_SECURE_NO_WARNINGS
#define _CRT_SECURE_NO_WARNINGS
#endif
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#ifdef _WIN32
#ifndef WIN32_LEAN_MEAN
#define WIN32_LEAN_MEAN
#endif
#include <windows.h>
#include <objbase.h>
#include <shlwapi.h>
#include <winreg.h>

#define CDJ_WM_SIGNIN_CHECK  (WM_APP + 1)
#define CDJ_WM_REFRESH_DONE  (WM_APP + 2)
#define CDJ_TIMER_SIGNIN     101
#define CDJ_TIMER_REFRESH    102
#define CDJ_TIMER_SABR_FB    103
#define CDJ_TIMER_TIMEOUT    104

static __declspec(thread) char g_ytauth_err[512];

static void set_err(const char *msg) {
    if (!msg) {
        g_ytauth_err[0] = '\0';
        return;
    }
    size_t n = strlen(msg);
    if (n >= sizeof(g_ytauth_err)) {
        n = sizeof(g_ytauth_err) - 1;
    }
    memcpy(g_ytauth_err, msg, n);
    g_ytauth_err[n] = '\0';
}

/* ---------- Verified WebView2 GUIDs (go-webview2 v1.0.23) ---------- */
static const GUID CDJ_IID_IUnknown = {
    0x00000000, 0x0000, 0x0000, { 0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46 }
};
static const GUID CDJ_IID_ICoreWebView2Environment = {
    0xb96d755e, 0x0319, 0x4e92, { 0xa2, 0x96, 0x23, 0x43, 0x6f, 0x46, 0xa1, 0xfc }
};
static const GUID CDJ_IID_ICoreWebView2EnvironmentOptions = {
    0x2fde08a8, 0x1e9a, 0x4766, { 0x8c, 0x05, 0x95, 0xa9, 0xce, 0xb9, 0xd1, 0xc5 }
};
static const GUID CDJ_IID_ICoreWebView2EnvironmentOptions2 = {
    0xff85c98a, 0x1ba7, 0x4a6b, { 0x90, 0xc8, 0x2b, 0x75, 0x2c, 0x89, 0xe9, 0xe2 }
};
static const GUID CDJ_IID_ICoreWebView2_2 = {
    0x9E8F0CF8, 0xE670, 0x4B5E, { 0xB2, 0xBC, 0x73, 0xE0, 0x61, 0xE3, 0x18, 0x4C }
};

/* ---------- Dynamic buffer & JSON helpers ---------- */
typedef struct {
    char *data;
    size_t len;
    size_t cap;
} CdjBuf;

static int buf_reserve(CdjBuf *b, size_t extra) {
    if (b->len + extra + 1 <= b->cap) return 1;
    size_t ncap = b->cap ? b->cap * 2 : 1024;
    while (ncap < b->len + extra + 1) ncap *= 2;
    char *nd = (char *)realloc(b->data, ncap);
    if (!nd) return 0;
    b->data = nd;
    b->cap = ncap;
    return 1;
}

static void buf_append_n(CdjBuf *b, const char *s, size_t n) {
    if (!s || n == 0) return;
    if (!buf_reserve(b, n)) return;
    memcpy(b->data + b->len, s, n);
    b->len += n;
    b->data[b->len] = '\0';
}

static void buf_append_s(CdjBuf *b, const char *s) {
    if (s) buf_append_n(b, s, strlen(s));
}

static void buf_append_json_str(CdjBuf *b, const char *s) {
    buf_append_n(b, "\"", 1);
    if (s) {
        for (const unsigned char *p = (const unsigned char *)s; *p; p++) {
            unsigned char c = *p;
            if (c == '"') buf_append_n(b, "\\\"", 2);
            else if (c == '\\') buf_append_n(b, "\\\\", 2);
            else if (c == '\b') buf_append_n(b, "\\b", 2);
            else if (c == '\f') buf_append_n(b, "\\f", 2);
            else if (c == '\n') buf_append_n(b, "\\n", 2);
            else if (c == '\r') buf_append_n(b, "\\r", 2);
            else if (c == '\t') buf_append_n(b, "\\t", 2);
            else if (c < 0x20) {
                char esc[8];
                snprintf(esc, sizeof(esc), "\\u%04x", (unsigned)c);
                buf_append_n(b, esc, 6);
            } else {
                buf_append_n(b, (const char *)&c, 1);
            }
        }
    }
    buf_append_n(b, "\"", 1);
}

static void buf_free(CdjBuf *b) {
    free(b->data);
    b->data = NULL;
    b->len = 0;
    b->cap = 0;
}

static char *wide_to_utf8(LPCWSTR ws) {
    if (!ws) {
        char *empty = (char *)malloc(1);
        if (empty) empty[0] = '\0';
        return empty;
    }
    int n = WideCharToMultiByte(CP_UTF8, 0, ws, -1, NULL, 0, NULL, NULL);
    if (n <= 0) {
        char *empty = (char *)malloc(1);
        if (empty) empty[0] = '\0';
        return empty;
    }
    char *out = (char *)malloc((size_t)n);
    if (!out) return NULL;
    WideCharToMultiByte(CP_UTF8, 0, ws, -1, out, n, NULL, NULL);
    return out;
}

static WCHAR *utf8_to_wide_len(const uint8_t *s, int32_t len) {
    if (!s || len <= 0) {
        WCHAR *empty = (WCHAR *)malloc(sizeof(WCHAR));
        if (empty) empty[0] = L'\0';
        return empty;
    }
    int wn = MultiByteToWideChar(CP_UTF8, 0, (const char *)s, len, NULL, 0);
    if (wn <= 0) return NULL;
    WCHAR *ws = (WCHAR *)malloc((size_t)(wn + 1) * sizeof(WCHAR));
    if (!ws) return NULL;
    MultiByteToWideChar(CP_UTF8, 0, (const char *)s, len, ws, wn);
    ws[wn] = L'\0';
    return ws;
}

static WCHAR *ole_dup_wstr(LPCWSTR s) {
    if (!s) s = L"";
    size_t n = wcslen(s) + 1;
    WCHAR *p = (WCHAR *)CoTaskMemAlloc(n * sizeof(WCHAR));
    if (p) memcpy(p, s, n * sizeof(WCHAR));
    return p;
}

static int ascii_contains_ci(const char *hay, const char *needle) {
    if (!hay || !needle || !*needle) return 0;
    size_t nl = strlen(needle);
    for (const char *h = hay; *h; h++) {
        size_t i = 0;
        while (i < nl && h[i]) {
            char a = h[i];
            char b = needle[i];
            if (a >= 'A' && a <= 'Z') a = (char)(a + 32);
            if (b >= 'A' && b <= 'Z') b = (char)(b + 32);
            if (a != b) break;
            i++;
        }
        if (i == nl) return 1;
    }
    return 0;
}

static int64_t now_unix_ms(void) {
    FILETIME ft;
    GetSystemTimeAsFileTime(&ft);
    ULARGE_INTEGER ui;
    ui.LowPart = ft.dwLowDateTime;
    ui.HighPart = ft.dwHighDateTime;
    /* Windows epoch (1601) to Unix epoch (1970) in 100ns ticks. */
    const uint64_t epoch_diff = 116444736000000000ULL;
    if (ui.QuadPart < epoch_diff) return 0;
    return (int64_t)((ui.QuadPart - epoch_diff) / 10000ULL);
}

static void ensure_dir_wide(LPCWSTR wdir) {
    if (!wdir || !wdir[0]) return;
    WCHAR tmp[MAX_PATH * 2];
    size_t n = wcslen(wdir);
    if (n >= (sizeof(tmp) / sizeof(tmp[0]))) return;
    memcpy(tmp, wdir, (n + 1) * sizeof(WCHAR));
    for (WCHAR *p = tmp + 1; *p; p++) {
        if (*p == L'\\' || *p == L'/') {
            WCHAR save = *p;
            *p = L'\0';
            if (wcslen(tmp) > 2) CreateDirectoryW(tmp, NULL);
            *p = save;
        }
    }
    CreateDirectoryW(tmp, NULL);
}

/* ---------- EdgeUpdate Registry Discovery ---------- */
typedef HRESULT (STDAPICALLTYPE *PFN_CreateWebViewEnvInternal)(
    int32_t unknown,
    int32_t runtime_type,
    LPCWSTR user_data_folder,
    void *env_options,
    void *env_completed_handler
);

typedef HRESULT (STDAPICALLTYPE *PFN_CreateCoreWebView2EnvWithOptions)(
    LPCWSTR browser_exe_folder,
    LPCWSTR user_data_folder,
    void *env_options,
    void *env_completed_handler
);

static int parse_ver_ge_min(LPCWSTR ver_str) {
    unsigned a = 0, b = 0, c = 0, d = 0;
    if (swscanf(ver_str, L"%u.%u.%u.%u", &a, &b, &c, &d) < 3) return 0;
    if (a != 86) return a > 86;
    if (b != 0) return b > 0;
    return c >= 616;
}

static int find_embedded_dll_in_folder(LPCWSTR folder, WCHAR *out_path, size_t out_cap) {
#if defined(_M_ARM64) || defined(__aarch64__)
    const WCHAR *arch = L"arm64";
#elif defined(_M_X64) || defined(__x86_64__)
    const WCHAR *arch = L"x64";
#else
    const WCHAR *arch = L"x86";
#endif
    int n = _snwprintf(out_path, out_cap, L"%s\\EBWebView\\%s\\EmbeddedBrowserWebView.dll", folder, arch);
    if (n <= 0 || (size_t)n >= out_cap) return 0;
    DWORD attr = GetFileAttributesW(out_path);
    return (attr != INVALID_FILE_ATTRIBUTES && !(attr & FILE_ATTRIBUTE_DIRECTORY)) ? 1 : 0;
}

static int find_installed_embedded_dll(WCHAR *out_path, size_t out_cap) {
    static const LPCWSTR kChannels[4] = {
        L"Software\\Microsoft\\EdgeUpdate\\ClientState\\{F3017226-FE2A-4295-8BDF-00C3A9A7E4C5}",
        L"Software\\Microsoft\\EdgeUpdate\\ClientState\\{2CD8A007-E189-409D-A2C8-9AF4EF3C72AA}",
        L"Software\\Microsoft\\EdgeUpdate\\ClientState\\{0D50BFEC-CD6A-4F9A-964C-C7416E3ACB10}",
        L"Software\\Microsoft\\EdgeUpdate\\ClientState\\{65C35B14-6C1D-4122-AC46-7148CC9D6497}"
    };
    static const HKEY kRoots[2] = { HKEY_LOCAL_MACHINE, HKEY_CURRENT_USER };
    for (int ch = 0; ch < 4; ch++) {
        for (int r = 0; r < 2; r++) {
            HKEY hk = NULL;
            if (RegOpenKeyExW(kRoots[r], kChannels[ch], 0, KEY_READ | KEY_WOW64_32KEY, &hk) != ERROR_SUCCESS) {
                continue;
            }
            WCHAR folder[MAX_PATH * 2];
            DWORD fbytes = sizeof(folder) - sizeof(WCHAR);
            DWORD ftype = 0;
            LONG q = RegQueryValueExW(hk, L"EBWebView", NULL, &ftype, (LPBYTE)folder, &fbytes);
            RegCloseKey(hk);
            if (q != ERROR_SUCCESS || (ftype != REG_SZ && ftype != REG_EXPAND_SZ)) {
                continue;
            }
            folder[fbytes / sizeof(WCHAR)] = L'\0';
            if (!folder[0]) continue;
            const WCHAR *base = wcsrchr(folder, L'\\');
            base = base ? (base + 1) : folder;
            if (!parse_ver_ge_min(base)) continue;
            if (find_embedded_dll_in_folder(folder, out_path, out_cap)) {
                return 1;
            }
        }
    }
    return 0;
}

static HMODULE g_wv2_dll = NULL;
static PFN_CreateWebViewEnvInternal g_create_internal = NULL;
static PFN_CreateCoreWebView2EnvWithOptions g_create_loader = NULL;
static int g_wv2_probed = 0;

static int load_webview2_runtime(void) {
    if (g_wv2_probed) {
        return (g_create_internal != NULL || g_create_loader != NULL) ? 1 : 0;
    }
    g_wv2_probed = 1;
    WCHAR dll_path[MAX_PATH * 2];
    if (find_installed_embedded_dll(dll_path, MAX_PATH * 2)) {
        g_wv2_dll = LoadLibraryW(dll_path);
        if (g_wv2_dll) {
            g_create_internal = (PFN_CreateWebViewEnvInternal)(void *)
                GetProcAddress(g_wv2_dll, "CreateWebViewEnvironmentWithOptionsInternal");
            if (g_create_internal) return 1;
            FreeLibrary(g_wv2_dll);
            g_wv2_dll = NULL;
        }
    }
    g_wv2_dll = LoadLibraryA("WebView2Loader.dll");
    if (g_wv2_dll) {
        g_create_loader = (PFN_CreateCoreWebView2EnvWithOptions)(void *)
            GetProcAddress(g_wv2_dll, "CreateCoreWebView2EnvironmentWithOptions");
        if (g_create_loader) return 1;
        FreeLibrary(g_wv2_dll);
        g_wv2_dll = NULL;
    }
    set_err("Microsoft Edge WebView2 Runtime (EmbeddedBrowserWebView.dll) not found");
    return 0;
}

/* ---------- Minimal raw COM vtable wrappers (exact go-webview2 slots) ---------- */
typedef struct { void **vtbl; } CdjComObj;

#define COM_CALL0(obj, idx, ret_t) \
    (((ret_t (STDMETHODCALLTYPE *)(void *))(((CdjComObj *)(obj))->vtbl[idx]))(obj))
#define COM_CALL1(obj, idx, ret_t, t1, a1) \
    (((ret_t (STDMETHODCALLTYPE *)(void *, t1))(((CdjComObj *)(obj))->vtbl[idx]))(obj, a1))
#define COM_CALL2(obj, idx, ret_t, t1, a1, t2, a2) \
    (((ret_t (STDMETHODCALLTYPE *)(void *, t1, t2))(((CdjComObj *)(obj))->vtbl[idx]))(obj, a1, a2))

typedef HRESULT (STDMETHODCALLTYPE *PFN_CreateWebResResp)(
    void *this_, void *content, int status_code, LPCWSTR reason, LPCWSTR headers, void **out_resp
);

static ULONG com_addref(void *o) { return o ? COM_CALL0(o, 1, ULONG) : 0; }
static ULONG com_release(void *o) { return o ? COM_CALL0(o, 2, ULONG) : 0; }
static HRESULT com_qi(void *o, const GUID *iid, void **out) {
    return COM_CALL2(o, 0, HRESULT, const GUID *, iid, void **, out);
}

/* ---------- ICoreWebView2EnvironmentOptions + Options2 ---------- */
typedef struct {
    void **vtbl;
    void **vtbl2;
    LONG refs;
    WCHAR *args;
} CdjEnvOptions;

static HRESULT STDMETHODCALLTYPE opt_qi(void *this_, const GUID *iid, void **ppv) {
    if (!ppv) return E_POINTER;
    CdjEnvOptions *o = (CdjEnvOptions *)this_;
    if (IsEqualGUID(iid, &CDJ_IID_IUnknown) || IsEqualGUID(iid, &CDJ_IID_ICoreWebView2EnvironmentOptions)) {
        o->refs++;
        *ppv = &o->vtbl;
        return S_OK;
    }
    if (IsEqualGUID(iid, &CDJ_IID_ICoreWebView2EnvironmentOptions2)) {
        o->refs++;
        *ppv = &o->vtbl2;
        return S_OK;
    }
    *ppv = NULL;
    return E_NOINTERFACE;
}
static ULONG STDMETHODCALLTYPE opt_addref(void *this_) {
    return (ULONG)InterlockedIncrement(&((CdjEnvOptions *)this_)->refs);
}
static ULONG STDMETHODCALLTYPE opt_release(void *this_) {
    return (ULONG)InterlockedDecrement(&((CdjEnvOptions *)this_)->refs);
}
static HRESULT STDMETHODCALLTYPE opt_get_args(void *this_, LPWSTR *val) {
    *val = ole_dup_wstr(((CdjEnvOptions *)this_)->args);
    return S_OK;
}
static HRESULT STDMETHODCALLTYPE opt_nop(void *this_) { (void)this_; return S_FALSE; }
static HRESULT STDMETHODCALLTYPE opt_get_lang(void *this_, LPWSTR *val) {
    (void)this_;
    *val = ole_dup_wstr(L"");
    return S_OK;
}
static HRESULT STDMETHODCALLTYPE opt_get_ver(void *this_, LPWSTR *val) {
    (void)this_;
    *val = ole_dup_wstr(L"86.0.616.0");
    return S_OK;
}
static HRESULT STDMETHODCALLTYPE opt_get_sso(void *this_, BOOL *val) {
    (void)this_;
    *val = FALSE;
    return S_OK;
}
static HRESULT STDMETHODCALLTYPE opt2_qi(void *this_, const GUID *iid, void **ppv) {
    CdjEnvOptions *o = (CdjEnvOptions *)((uint8_t *)this_ - sizeof(void **));
    return opt_qi(o, iid, ppv);
}
static ULONG STDMETHODCALLTYPE opt2_addref(void *this_) {
    CdjEnvOptions *o = (CdjEnvOptions *)((uint8_t *)this_ - sizeof(void **));
    return opt_addref(o);
}
static ULONG STDMETHODCALLTYPE opt2_release(void *this_) {
    CdjEnvOptions *o = (CdjEnvOptions *)((uint8_t *)this_ - sizeof(void **));
    return opt_release(o);
}
static HRESULT STDMETHODCALLTYPE opt2_get_excl(void *this_, BOOL *val) {
    (void)this_;
    *val = FALSE;
    return S_OK;
}

static void *g_env_opt_vtbl[11] = {
    (void *)opt_qi, (void *)opt_addref, (void *)opt_release,
    (void *)opt_get_args, (void *)opt_nop,
    (void *)opt_get_lang, (void *)opt_nop,
    (void *)opt_get_ver,  (void *)opt_nop,
    (void *)opt_get_sso,  (void *)opt_nop
};
static void *g_env_opt2_vtbl[5] = {
    (void *)opt2_qi, (void *)opt2_addref, (void *)opt2_release,
    (void *)opt2_get_excl, (void *)opt_nop
};

/* ---------- Session state ---------- */
typedef enum {
    MODE_SIGNIN = 1,
    MODE_REFRESH = 2,
    MODE_SABR = 3
} CdjMode;

typedef struct CdjSession CdjSession;

typedef struct {
    void **vtbl;
    CdjSession *sess;
} CdjHandler;

struct CdjSession {
    CdjMode mode;
    HWND hwnd;
    void *env;
    void *ctrl;
    void *wv;
    int inited;
    int interactive;
    int succeeded;
    int finished;
    int timer_armed;
    int sabr_fallback_armed;
    char expected_vid[64];
    char active_vid[64];
    char start_url[1024];
    char last_diag[512];
    uint32_t blocked_reqs;
    uint32_t allowed_reqs;
    CdjBuf result_json;
    CdjBuf pending_sabr_json;
    int pending_has_pot;
    char err_msg[512];
    CdjHandler env_h;
    CdjHandler ctrl_h;
    CdjHandler nav_h;
    CdjHandler msg_h;
    CdjHandler req_h;
};

static CdjSession *g_active_sess = NULL;
static SRWLOCK g_session_lock = SRWLOCK_INIT;
static SRWLOCK g_cancel_lock = SRWLOCK_INIT;
static HWND g_active_hwnd = NULL;
static volatile LONG g_active_cancelled = 0;

static int is_session_cancelled(void) {
    AcquireSRWLockShared(&g_cancel_lock);
    LONG c = g_active_cancelled;
    ReleaseSRWLockShared(&g_cancel_lock);
    return c != 0;
}

static void sess_set_err(CdjSession *s, const char *msg) {
    if (s->err_msg[0] != '\0') return;
    snprintf(s->err_msg, sizeof(s->err_msg), "%s", msg ? msg : "WebView2 error");
}

static void sess_resize(CdjSession *s) {
    if (!s->ctrl || !s->hwnd) return;
    RECT rc;
    if (GetClientRect(s->hwnd, &rc)) {
        COM_CALL1(s->ctrl, 6, HRESULT, RECT, rc); /* put_Bounds slot 6 */
    }
}

/* ---------- Async GetCookies handler (slot 5) ---------- */
typedef struct {
    void **vtbl;
    int done;
    HRESULT hr;
    void *list;
} CdjGetCookiesH;

static HRESULT STDMETHODCALLTYPE gch_qi(void *this_, const GUID *iid, void **ppv) {
    (void)iid;
    if (ppv) *ppv = this_;
    return S_OK;
}
static ULONG STDMETHODCALLTYPE gch_addref(void *this_) { (void)this_; return 1; }
static ULONG STDMETHODCALLTYPE gch_release(void *this_) { (void)this_; return 1; }
static HRESULT STDMETHODCALLTYPE gch_invoke(void *this_, HRESULT hr, void *list_ptr) {
    CdjGetCookiesH *h = (CdjGetCookiesH *)this_;
    h->hr = hr;
    if (list_ptr) {
        com_addref(list_ptr);
        h->list = list_ptr;
    }
    h->done = 1;
    return S_OK;
}
static void *g_gch_vtbl[4] = {
    (void *)gch_qi, (void *)gch_addref, (void *)gch_release, (void *)gch_invoke
};

static void *get_cookies_sta(void *mgr, LPCWSTR uri) {
    CdjGetCookiesH h = { g_gch_vtbl, 0, S_OK, NULL };
    HRESULT hr = COM_CALL2(mgr, 5, HRESULT, LPCWSTR, uri, void *, &h);
    if (FAILED(hr)) return NULL;
    MSG m;
    int guard = 0;
    while (!h.done && guard < 2000) {
        guard++;
        if (PeekMessageW(&m, NULL, 0, 0, PM_REMOVE)) {
            TranslateMessage(&m);
            DispatchMessageW(&m);
        } else {
            Sleep(5);
        }
    }
    if (FAILED(h.hr)) {
        if (h.list) com_release(h.list);
        return NULL;
    }
    return h.list;
}

static int collect_cookies_json(CdjSession *s, CdjBuf *out_json, int *out_auth_ok) {
    *out_auth_ok = 0;
    if (!s->wv) return 0;
    void *wv2_2 = NULL;
    if (FAILED(com_qi(s->wv, &CDJ_IID_ICoreWebView2_2, &wv2_2)) || !wv2_2) return 0;
    void *mgr = NULL;
    HRESULT hr = COM_CALL1(wv2_2, 66, HRESULT, void **, &mgr); /* get_CookieManager slot 66 */
    com_release(wv2_2);
    if (FAILED(hr) || !mgr) return 0;

    static const LPCWSTR kUrls[2] = { L"https://music.youtube.com", L"https://www.youtube.com" };
    int has_sapisid = 0, has_sid = 0, first = 1;
    buf_append_s(out_json, "{\"cookies\":[");
    for (int u = 0; u < 2; u++) {
        void *list = get_cookies_sta(mgr, kUrls[u]);
        if (!list) continue;
        UINT32 count = 0;
        if (SUCCEEDED(COM_CALL1(list, 3, HRESULT, UINT32 *, &count))) {
            for (UINT32 i = 0; i < count; i++) {
                void *ck = NULL;
                if (FAILED(COM_CALL2(list, 4, HRESULT, UINT32, i, void **, &ck)) || !ck) continue;
                LPWSTR wn = NULL, wv = NULL, wd = NULL, wp = NULL;
                double exp_sec = 0.0;
                BOOL http_only = FALSE, secure = FALSE;
                (void)COM_CALL1(ck, 3, HRESULT, LPWSTR *, &wn);
                (void)COM_CALL1(ck, 4, HRESULT, LPWSTR *, &wv);
                (void)COM_CALL1(ck, 6, HRESULT, LPWSTR *, &wd);
                (void)COM_CALL1(ck, 7, HRESULT, LPWSTR *, &wp);
                (void)COM_CALL1(ck, 8, HRESULT, double *, &exp_sec);
                (void)COM_CALL1(ck, 10, HRESULT, BOOL *, &http_only);
                (void)COM_CALL1(ck, 14, HRESULT, BOOL *, &secure);
                com_release(ck);

                char *name = wide_to_utf8(wn);
                char *val = wide_to_utf8(wv);
                char *dom = wide_to_utf8(wd);
                char *path = wide_to_utf8(wp);
                if (wn) CoTaskMemFree(wn);
                if (wv) CoTaskMemFree(wv);
                if (wd) CoTaskMemFree(wd);
                if (wp) CoTaskMemFree(wp);

                if (name && name[0] && val && val[0]) {
                    if (strcmp(name, "SAPISID") == 0 ||
                        strcmp(name, "__Secure-3PAPISID") == 0 ||
                        strcmp(name, "__Secure-1PAPISID") == 0) {
                        has_sapisid = 1;
                    }
                    if (strcmp(name, "SID") == 0 ||
                        strcmp(name, "__Secure-1PSID") == 0 ||
                        strcmp(name, "__Secure-3PSID") == 0) {
                        has_sid = 1;
                    }
                }
                if (name && name[0]) {
                    if (!first) buf_append_n(out_json, ",", 1);
                    first = 0;
                    int64_t exp_ms = exp_sec > 0.0 ? (int64_t)(exp_sec * 1000.0) : 0;
                    char num[64];
                    snprintf(num, sizeof(num), "%lld", (long long)exp_ms);
                    buf_append_s(out_json, "{\"name\":");
                    buf_append_json_str(out_json, name);
                    buf_append_s(out_json, ",\"value\":");
                    buf_append_json_str(out_json, val ? val : "");
                    buf_append_s(out_json, ",\"domain\":");
                    buf_append_json_str(out_json, dom ? dom : "");
                    buf_append_s(out_json, ",\"path\":");
                    buf_append_json_str(out_json, (path && path[0]) ? path : "/");
                    buf_append_s(out_json, ",\"expires_ms\":");
                    buf_append_s(out_json, num);
                    buf_append_s(out_json, secure ? ",\"secure\":true" : ",\"secure\":false");
                    buf_append_s(out_json, http_only ? ",\"http_only\":true}" : ",\"http_only\":false}");
                }
                free(name); free(val); free(dom); free(path);
            }
        }
        com_release(list);
    }
    com_release(mgr);
    char ts[64];
    snprintf(ts, sizeof(ts), "%lld", (long long)now_unix_ms());
    buf_append_s(out_json, "],\"refreshed_at_ms\":");
    buf_append_s(out_json, ts);
    buf_append_n(out_json, "}", 1);
    *out_auth_ok = (has_sapisid && has_sid);
    return 1;
}

/* ---------- Common IUnknown for CdjHandler ---------- */
static HRESULT STDMETHODCALLTYPE h_qi(void *this_, const GUID *iid, void **ppv) {
    (void)iid;
    if (ppv) *ppv = this_;
    return S_OK;
}
static ULONG STDMETHODCALLTYPE h_addref(void *this_) { (void)this_; return 1; }
static ULONG STDMETHODCALLTYPE h_release(void *this_) { (void)this_; return 1; }

/* ---------- NavigationCompleted ---------- */
static HRESULT STDMETHODCALLTYPE nav_invoke(void *this_, void *sender, void *args) {
    (void)args;
    CdjSession *s = ((CdjHandler *)this_)->sess;
    if (!s || s->finished) return S_OK;
    if (s->mode == MODE_SIGNIN) {
        LPWSTR wsrc = NULL;
        if (sender && SUCCEEDED(COM_CALL1(sender, 4, HRESULT, LPWSTR *, &wsrc)) && wsrc) {
            char *src = wide_to_utf8(wsrc);
            CoTaskMemFree(wsrc);
            if (src && ascii_contains_ci(src, "music.youtube.com")) {
                PostMessageW(s->hwnd, CDJ_WM_SIGNIN_CHECK, 0, 0);
            }
            free(src);
        }
    } else if (s->mode == MODE_REFRESH && !s->timer_armed) {
        s->timer_armed = 1;
        SetTimer(s->hwnd, CDJ_TIMER_REFRESH, 2500, NULL);
    }
    return S_OK;
}
static void *g_nav_vtbl[4] = { (void *)h_qi, (void *)h_addref, (void *)h_release, (void *)nav_invoke };

/* ---------- WebMessageReceived (SABR capture) ---------- */
static HRESULT STDMETHODCALLTYPE msg_invoke(void *this_, void *sender, void *args) {
    (void)sender;
    CdjSession *s = ((CdjHandler *)this_)->sess;
    if (!s || s->finished || s->mode != MODE_SABR || !args) return S_OK;
    LPWSTR wmsg = NULL;
    if (FAILED(COM_CALL1(args, 5, HRESULT, LPWSTR *, &wmsg)) || !wmsg) return S_OK;
    char *msg = wide_to_utf8(wmsg);
    CoTaskMemFree(wmsg);
    if (!msg) return S_OK;
    if (strncmp(msg, "vid:", 4) == 0) {
        snprintf(s->active_vid, sizeof(s->active_vid), "%s", msg + 4);
    } else if (strncmp(msg, "diag:", 5) == 0) {
        snprintf(s->last_diag, sizeof(s->last_diag), "%s", msg + 5);
    } else if (strncmp(msg, "sabr:", 5) == 0) {
        const char *payload = msg + 5;
        if (strcmp(s->active_vid, "AD") != 0 &&
            (!s->expected_vid[0] || !s->active_vid[0] || strcmp(s->active_vid, s->expected_vid) == 0)) {
            int has_pot = ascii_contains_ci(payload, "pot=") || ascii_contains_ci(payload, "po_token");
            int has_fmts = ascii_contains_ci(payload, "\"audio_formats\":[{");
            if (has_fmts && has_pot) {
                s->result_json.len = 0;
                buf_append_s(&s->result_json, "{\"sabr\":");
                buf_append_s(&s->result_json, payload);
                buf_append_n(&s->result_json, "}", 1);
                s->succeeded = 1;
                s->finished = 1;
                PostMessageW(s->hwnd, WM_CLOSE, 0, 0);
            } else {
                if (s->pending_sabr_json.len == 0 || (!s->pending_has_pot && has_pot)) {
                    s->pending_sabr_json.len = 0;
                    buf_append_s(&s->pending_sabr_json, "{\"sabr\":");
                    buf_append_s(&s->pending_sabr_json, payload);
                    buf_append_n(&s->pending_sabr_json, "}", 1);
                    s->pending_has_pot = has_pot;
                }
                if (!s->sabr_fallback_armed) {
                    s->sabr_fallback_armed = 1;
                    SetTimer(s->hwnd, CDJ_TIMER_SABR_FB, 2500, NULL);
                }
            }
        }
    }
    free(msg);
    return S_OK;
}
static void *g_msg_vtbl[4] = { (void *)h_qi, (void *)h_addref, (void *)h_release, (void *)msg_invoke };

/* ---------- Subresource blocking helpers (MODE_SABR) ---------- */
static void respond_empty(CdjSession *s, void *args, int status, LPCWSTR reason, LPCWSTR headers) {
    if (!s || !s->env || !args) return;
    PFN_CreateWebResResp create_resp =
        (PFN_CreateWebResResp)(((CdjComObj *)(s->env))->vtbl[4]); /* CreateWebResourceResponse slot 4 */
    void *resp = NULL;
    if (SUCCEEDED(create_resp(s->env, NULL, status, reason, headers, &resp)) && resp) {
        (void)COM_CALL1(args, 5, HRESULT, void *, resp); /* PutResponse slot 5 */
        com_release(resp);
    }
}

static int should_block_sabr_url(const char *uri) {
    if (!uri || !uri[0]) return 0;
    if (ascii_contains_ci(uri, "googlevideo.com") &&
        ascii_contains_ci(uri, "/videoplayback") &&
        (ascii_contains_ci(uri, "mime=video%2F") || ascii_contains_ci(uri, "mime=video/")) &&
        !ascii_contains_ci(uri, "sabr=1")) {
        return 1;
    }
    static const char *kBlockedSubstrings[] = {
        "i.ytimg.com",
        "yt3.ggpht.com",
        "lh3.googleusercontent.com",
        "fonts.googleapis.com",
        "fonts.gstatic.com",
        "doubleclick.net",
        "googlesyndication.com",
        "googleadservices.com",
        "google-analytics.com",
        "play.google.com/log",
        "/pagead/",
        "/ptracking",
        "/api/stats/",
        "/youtubei/v1/log_event",
        "/youtubei/v1/att/log",
        "/youtubei/v1/next",
        "/youtubei/v1/browse",
        "/youtubei/v1/guide",
        "/youtubei/v1/notification/",
        "/youtubei/v1/feedback",
        "/youtubei/v1/account/",
        "/youtubei/v1/music/get_search_suggestions",
        "/youtubei/v1/music/get_queue"
    };
    for (size_t i = 0; i < sizeof(kBlockedSubstrings) / sizeof(kBlockedSubstrings[0]); i++) {
        if (ascii_contains_ci(uri, kBlockedSubstrings[i])) {
            return 1;
        }
    }
    return 0;
}

/* ---------- WebResourceRequested (Direct googlevideo audio URL + Diet blocking) ---------- */
static HRESULT STDMETHODCALLTYPE req_invoke(void *this_, void *sender, void *args) {
    (void)sender;
    CdjSession *s = ((CdjHandler *)this_)->sess;
    if (!s || s->finished || s->mode != MODE_SABR || !args) return S_OK;
    void *req = NULL;
    if (FAILED(COM_CALL1(args, 3, HRESULT, void **, &req)) || !req) return S_OK;
    LPWSTR wmethod = NULL, wuri = NULL;
    (void)COM_CALL1(req, 5, HRESULT, LPWSTR *, &wmethod);
    (void)COM_CALL1(req, 3, HRESULT, LPWSTR *, &wuri);
    char *method = wide_to_utf8(wmethod);
    char *uri = wide_to_utf8(wuri);
    if (wmethod) CoTaskMemFree(wmethod);
    if (wuri) CoTaskMemFree(wuri);

    if (method && _stricmp(method, "OPTIONS") != 0 && uri &&
        ascii_contains_ci(uri, "googlevideo.com") &&
        (ascii_contains_ci(uri, "mime=audio%2F") || ascii_contains_ci(uri, "mime=audio/")) &&
        !ascii_contains_ci(uri, "sabr=1") &&
        strcmp(s->active_vid, "AD") != 0 &&
        (!s->expected_vid[0] || !s->active_vid[0] || strcmp(s->active_vid, s->expected_vid) == 0)) {
        char *ua = NULL;
        void *hdrs = NULL;
        if (SUCCEEDED(COM_CALL1(req, 9, HRESULT, void **, &hdrs)) && hdrs) {
            LPWSTR wua = NULL;
            if (SUCCEEDED(COM_CALL2(hdrs, 3, HRESULT, LPCWSTR, L"User-Agent", LPWSTR *, &wua)) && wua) {
                ua = wide_to_utf8(wua);
                CoTaskMemFree(wua);
            }
            com_release(hdrs);
        }
        s->allowed_reqs++;
        s->result_json.len = 0;
        buf_append_s(&s->result_json, "{\"direct_url\":");
        buf_append_json_str(&s->result_json, uri);
        buf_append_s(&s->result_json, ",\"user_agent\":");
        buf_append_json_str(&s->result_json, ua ? ua : "");
        buf_append_n(&s->result_json, "}", 1);
        free(ua);
        s->succeeded = 1;
        s->finished = 1;
        PostMessageW(s->hwnd, WM_CLOSE, 0, 0);
        free(method);
        free(uri);
        com_release(req);
        return S_OK;
    }

    UINT32 rctx = 0;
    (void)COM_CALL1(args, 7, HRESULT, UINT32 *, &rctx); /* GetResourceContext slot 7 */
    if (rctx == 1 || rctx == 6) {
        s->allowed_reqs++;
    } else if (rctx == 3 || rctx == 5 || rctx == 9 || rctx == 12 || rctx == 14 || rctx == 15) {
        respond_empty(s, args, 204, L"No Content", L"");
        s->blocked_reqs++;
    } else if (rctx == 2) {
        respond_empty(s, args, 200, L"OK", L"Content-Type: text/css");
        s->blocked_reqs++;
    } else if (uri != NULL && should_block_sabr_url(uri)) {
        respond_empty(s, args, 204, L"No Content", L"");
        s->blocked_reqs++;
    } else {
        s->allowed_reqs++;
    }
    free(method);
    free(uri);
    com_release(req);
    return S_OK;
}
static void *g_req_vtbl[4] = { (void *)h_qi, (void *)h_addref, (void *)h_release, (void *)req_invoke };

/* ---------- SABR mute + capture init script ---------- */
static void install_sabr_script(CdjSession *s) {
    char js[8192];
    int js_len = snprintf(js, sizeof(js),
        "(function(){const expectedID='%s';let lastSent=null,lastDiag=null,cnt=0;"
        "const isSabr=u=>{try{const p=new URL(String(u||''),location.href);"
        "return p.hostname.toLowerCase().includes('googlevideo.com')&&p.pathname.includes('/videoplayback')&&p.searchParams.get('sabr')==='1';}catch(_){return false;}};"
        "const u8b=u8=>{if(!u8||!u8.length)return '';let p=[];for(let i=0;i<u8.length;i+=4096)p.push(String.fromCharCode.apply(null,u8.subarray(i,i+4096)));return btoa(p.join(''));};"
        "const meta=()=>{const mp=document.getElementById('movie_player');const isAd=!!(mp&&mp.classList&&mp.classList.contains('ad-showing'));"
        "const uv=new URLSearchParams(location.search).get('v')||'';let vid='',uc='';const af=[];"
        "try{if(mp&&mp.getVideoData){const vd=mp.getVideoData();if(vd&&vd.video_id)vid=vd.video_id;}"
        "const pr=(mp&&mp.getPlayerResponse?mp.getPlayerResponse():null)||window.ytInitialPlayerResponse;"
        "if(pr){if(pr.videoDetails&&pr.videoDetails.videoId)vid=String(pr.videoDetails.videoId);"
        "if(pr.playerConfig&&pr.playerConfig.mediaCommonConfig&&pr.playerConfig.mediaCommonConfig.mediaUstreamerRequestConfig)"
        "uc=String(pr.playerConfig.mediaCommonConfig.mediaUstreamerRequestConfig.videoPlaybackUstreamerConfig||'');"
        "const arr=pr.streamingData&&Array.isArray(pr.streamingData.adaptiveFormats)?pr.streamingData.adaptiveFormats:[];"
        "for(const f of arr){if(!f||typeof f.mimeType!=='string'||!f.mimeType.toLowerCase().startsWith('audio/'))continue;"
        "af.push({itag:Number(f.itag||0),last_modified:String(f.lastModified||'0'),xtags:String(f.xtags||''),"
        "mime_type:String(f.mimeType||''),bitrate:Number(f.bitrate||0),content_length:Number(f.contentLength||0),"
        "approx_duration_ms:Number(f.approxDurationMs||0),audio_track_id:String((f.audioTrack&&f.audioTrack.id)||''),"
        "is_drc:Boolean(f.isDrc),is_vb:Boolean(f.isVb)});}}}catch(_){}return{isAd,videoId:vid||uv,uc,af};};"
        "const emit=(u,u8)=>{try{if(cnt>=6||!window.chrome||!window.chrome.webview)return;const m=meta();"
        "if(m.isAd)return;if(expectedID&&m.videoId&&m.videoId!==expectedID)return;const reqB=u8b(u8);if(!reqB&&!m.uc)return;cnt++;"
        "window.chrome.webview.postMessage('sabr:'+JSON.stringify({video_id:m.videoId,server_url:new URL(String(u||''),location.href).toString(),"
        "initial_abr_request_b64:reqB,ustreamer_config_b64:m.uc,user_agent:navigator.userAgent||'',audio_formats:m.af}));}catch(_){}};"
        "const ext=(b,cb)=>{if(!b)return;if(b instanceof Uint8Array)cb(b);else if(b instanceof ArrayBuffer)cb(new Uint8Array(b));"
        "else if(ArrayBuffer.isView(b))cb(new Uint8Array(b.buffer,b.byteOffset,b.byteLength));"
        "else if(typeof Blob!=='undefined'&&b instanceof Blob)b.arrayBuffer().then(ab=>cb(new Uint8Array(ab))).catch(()=>{});};"
        "if(typeof window.fetch==='function'){const of=window.fetch;window.fetch=function(inp,init){try{"
        "const u=typeof inp==='string'?inp:(inp&&inp.url)||'';const mt=String((init&&init.method)||(typeof Request!=='undefined'&&inp instanceof Request&&inp.method)||'GET').toUpperCase();"
        "if(mt==='POST'&&isSabr(u)){if(init&&init.body)ext(init.body,u8=>emit(u,u8));"
        "else if(typeof Request!=='undefined'&&inp instanceof Request)inp.clone().arrayBuffer().then(ab=>emit(u,new Uint8Array(ab))).catch(()=>{});}}catch(_){}return of.apply(this,arguments);};}"
        "if(typeof XMLHttpRequest!=='undefined'&&XMLHttpRequest.prototype){const oo=XMLHttpRequest.prototype.open,os=XMLHttpRequest.prototype.send;"
        "XMLHttpRequest.prototype.open=function(m,u){this.__cdjM=m;this.__cdjU=u;return oo.apply(this,arguments);};"
        "XMLHttpRequest.prototype.send=function(b){try{if(String(this.__cdjM||'').toUpperCase()==='POST'&&isSabr(this.__cdjU)){const tu=this.__cdjU;ext(b,u8=>emit(tu,u8));}}catch(_){}return os.apply(this,arguments);};}"
        "const rdiag=v=>{if(v!==lastDiag&&window.chrome&&window.chrome.webview){lastDiag=v;window.chrome.webview.postMessage('diag:'+v);}};"
        "setInterval(()=>{const mp=document.getElementById('movie_player');const isAd=!!(mp&&mp.classList&&mp.classList.contains('ad-showing'));"
        "let vid='',mpS='none';try{if(mp){mpS=typeof mp.getPlayerState==='function'?String(mp.getPlayerState()):'noFn';"
        "if(mp.getVideoData){const vd=mp.getVideoData();if(vd&&vd.video_id)vid=vd.video_id;}}}catch(_){}"
        "const uv=new URLSearchParams(location.search).get('v')||'';const val=isAd?'AD':(vid||uv);"
        "if(val&&val!==lastSent&&window.chrome&&window.chrome.webview){lastSent=val;window.chrome.webview.postMessage('vid:'+val);}"
        "const eff=vid||uv;const isT=!isAd&&(!expectedID||!eff||eff===expectedID);let anyP=false;"
        "const els=document.querySelectorAll('video,audio');els.forEach(m=>{m.muted=true;m.volume=0;if(isT&&m.paused){anyP=true;if(m.readyState>=1)m.play().catch(()=>{});}});"
        "if(isT&&anyP){const pb=document.querySelector('#play-pause-button[title=\"Play\"], ytmusic-player-bar #play-pause-button[aria-label=\"Play\"], .ytp-large-play-button');if(pb)pb.click();}"
        "const b=document.querySelector('yt-button-renderer#confirm-button button, #confirm-button button, .yt-player-error-message-renderer button');if(b)b.click();"
        "let ms=String(els.length);if(els.length>0){const m0=els[0];const rs=m0.currentSrc||m0.src||'';const sc=!rs?'empty':(rs.startsWith('blob:')?'blob':(rs.startsWith('http')?'http':'other'));"
        "const ec=m0.error&&typeof m0.error.code==='number'?m0.error.code:0;ms+=':rs='+m0.readyState+',paused='+(m0.paused?'1':'0')+',played='+(m0.currentTime>0?'1':'0')+',err='+ec+',src='+sc;}"
        "let pl='none',su=0,fu=0,fc=0,fn=0;try{const pr=(mp&&mp.getPlayerResponse?mp.getPlayerResponse():null)||window.ytInitialPlayerResponse;"
        "if(pr&&pr.playabilityStatus&&pr.playabilityStatus.status)pl=String(pr.playabilityStatus.status);"
        "if(pr&&pr.streamingData){su=pr.streamingData.serverAbrStreamingUrl?1:0;const af=Array.isArray(pr.streamingData.adaptiveFormats)?pr.streamingData.adaptiveFormats:[];"
        "for(const f of af){if(!f||typeof f.mimeType!=='string'||!f.mimeType.toLowerCase().startsWith('audio/'))continue;if(f.url)fu++;else if(f.signatureCipher||f.cipher)fc++;else fn++;}}}catch(_){}"
        "let et='';try{const ee=document.querySelector('.yt-player-error-message-renderer, yt-playability-error-supported-renderers');if(ee&&ee.textContent)et=ee.textContent.replace(/\\s+/g,' ').trim().slice(0,80);}catch(_){}"
        "rdiag('loc='+location.origin+location.pathname+(uv?'?v='+uv:'')+' mp='+mpS+' ad='+(isAd?'1':'0')+' media='+ms+' pr='+pl+' sabrUrl='+su+' audioFmts='+fu+'/'+fc+'/'+fn+(et?' err='+et:''));},200);})();",
        s->expected_vid);
    if (js_len <= 0 || (size_t)js_len >= sizeof(js)) {
        sess_set_err(s, "WebView2 SABR script exceeded buffer");
        return;
    }
    WCHAR *wjs = utf8_to_wide_len((const uint8_t *)js, (int32_t)js_len);
    if (wjs) {
        (void)COM_CALL2(s->wv, 27, HRESULT, LPCWSTR, wjs, void *, NULL); /* AddScriptToExecuteOnDocumentCreated */
        free(wjs);
    }
}

/* ---------- ControllerCompleted ---------- */
static HRESULT STDMETHODCALLTYPE ctrl_invoke(void *this_, HRESULT hr, void *ctrl) {
    CdjSession *s = ((CdjHandler *)this_)->sess;
    if (FAILED(hr) || !ctrl) {
        sess_set_err(s, "Failed creating WebView2 controller");
        PostMessageW(s->hwnd, WM_CLOSE, 0, 0);
        return S_OK;
    }
    com_addref(ctrl);
    s->ctrl = ctrl;
    void *wv = NULL;
    if (FAILED(COM_CALL1(ctrl, 25, HRESULT, void **, &wv)) || !wv) { /* get_CoreWebView2 slot 25 */
        sess_set_err(s, "Failed obtaining CoreWebView2");
        PostMessageW(s->hwnd, WM_CLOSE, 0, 0);
        return S_OK;
    }
    s->wv = wv;
    if (!s->interactive) {
        void *settings = NULL;
        if (SUCCEEDED(COM_CALL1(wv, 3, HRESULT, void **, &settings)) && settings) { /* GetSettings slot 3 */
            (void)COM_CALL1(settings, 8, HRESULT, BOOL, FALSE);  /* PutAreDefaultScriptDialogsEnabled slot 8 */
            (void)COM_CALL1(settings, 10, HRESULT, BOOL, FALSE); /* PutIsStatusBarEnabled slot 10 */
            (void)COM_CALL1(settings, 12, HRESULT, BOOL, FALSE); /* PutAreDevToolsEnabled slot 12 */
            (void)COM_CALL1(settings, 14, HRESULT, BOOL, FALSE); /* PutAreDefaultContextMenusEnabled slot 14 */
            (void)COM_CALL1(settings, 18, HRESULT, BOOL, FALSE); /* PutIsZoomControlEnabled slot 18 */
            com_release(settings);
        }
    }
    int64_t tok = 0;
    s->nav_h.vtbl = g_nav_vtbl; s->nav_h.sess = s;
    (void)COM_CALL2(wv, 15, HRESULT, void *, &s->nav_h, int64_t *, &tok); /* AddNavigationCompleted slot 15 */

    if (s->mode == MODE_SABR) {
        s->msg_h.vtbl = g_msg_vtbl; s->msg_h.sess = s;
        s->req_h.vtbl = g_req_vtbl; s->req_h.sess = s;
        (void)COM_CALL2(wv, 34, HRESULT, void *, &s->msg_h, int64_t *, &tok); /* AddWebMessageReceived slot 34 */
        (void)COM_CALL2(wv, 55, HRESULT, void *, &s->req_h, int64_t *, &tok); /* AddWebResourceRequested slot 55 */
        (void)COM_CALL2(wv, 57, HRESULT, LPCWSTR, L"*", UINT32, 0); /* AddWebResourceRequestedFilter slot 57 (ALL) */
        install_sabr_script(s);
    }

    (void)COM_CALL1(ctrl, 4, HRESULT, BOOL, s->interactive ? TRUE : FALSE); /* put_IsVisible slot 4 */
    sess_resize(s);
    if (s->interactive) {
        ShowWindow(s->hwnd, SW_SHOW);
        UpdateWindow(s->hwnd);
    }
    WCHAR *wurl = utf8_to_wide_len((const uint8_t *)s->start_url, (int32_t)strlen(s->start_url));
    if (wurl) {
        (void)COM_CALL1(wv, 5, HRESULT, LPCWSTR, wurl); /* Navigate slot 5 */
        free(wurl);
    }
    if (s->mode == MODE_SIGNIN) {
        SetTimer(s->hwnd, CDJ_TIMER_SIGNIN, 1500, NULL);
    }
    s->inited = 1;
    return S_OK;
}
static void *g_ctrl_vtbl[4] = { (void *)h_qi, (void *)h_addref, (void *)h_release, (void *)ctrl_invoke };

/* ---------- EnvironmentCompleted ---------- */
static HRESULT STDMETHODCALLTYPE env_invoke(void *this_, HRESULT hr, void *env) {
    CdjSession *s = ((CdjHandler *)this_)->sess;
    if (FAILED(hr) || !env) {
        sess_set_err(s, "Failed creating WebView2 environment");
        PostMessageW(s->hwnd, WM_CLOSE, 0, 0);
        return S_OK;
    }
    void *qi_env = NULL;
    if (SUCCEEDED(com_qi(env, &CDJ_IID_ICoreWebView2Environment, &qi_env)) && qi_env) {
        s->env = qi_env;
    } else {
        com_addref(env);
        s->env = env;
    }
    s->ctrl_h.vtbl = g_ctrl_vtbl;
    s->ctrl_h.sess = s;
    HRESULT chr = COM_CALL2(s->env, 3, HRESULT, HWND, s->hwnd, void *, &s->ctrl_h); /* CreateCoreWebView2Controller slot 3 */
    if (FAILED(chr)) {
        sess_set_err(s, "CreateCoreWebView2Controller failed");
        PostMessageW(s->hwnd, WM_CLOSE, 0, 0);
    }
    return S_OK;
}
static void *g_env_vtbl[4] = { (void *)h_qi, (void *)h_addref, (void *)h_release, (void *)env_invoke };

/* ---------- Win32 Window Procedure ---------- */
static LRESULT CALLBACK cdj_wv2_wndproc(HWND hwnd, UINT umsg, WPARAM wp, LPARAM lp) {
    CdjSession *s = g_active_sess;
    if (umsg == WM_SIZE && s && s->hwnd == hwnd) {
        sess_resize(s);
        return 0;
    }
    if ((umsg == CDJ_WM_SIGNIN_CHECK || (umsg == WM_TIMER && wp == CDJ_TIMER_SIGNIN)) && s && s->hwnd == hwnd && !s->finished) {
        CdjBuf jb = {0};
        int auth_ok = 0;
        if (collect_cookies_json(s, &jb, &auth_ok) && auth_ok) {
            s->result_json = jb;
            s->succeeded = 1;
            s->finished = 1;
            KillTimer(hwnd, CDJ_TIMER_SIGNIN);
            PostMessageW(hwnd, WM_CLOSE, 0, 0);
        } else {
            buf_free(&jb);
        }
        return 0;
    }
    if ((umsg == CDJ_WM_REFRESH_DONE || (umsg == WM_TIMER && wp == CDJ_TIMER_REFRESH)) && s && s->hwnd == hwnd && !s->finished) {
        KillTimer(hwnd, CDJ_TIMER_REFRESH);
        CdjBuf jb = {0};
        int auth_ok = 0;
        if (collect_cookies_json(s, &jb, &auth_ok) && auth_ok) {
            s->result_json = jb;
            s->succeeded = 1;
        } else {
            buf_free(&jb);
            sess_set_err(s, "YouTube session is not authenticated; please sign in again");
        }
        s->finished = 1;
        PostMessageW(hwnd, WM_CLOSE, 0, 0);
        return 0;
    }
    if (umsg == WM_TIMER && wp == CDJ_TIMER_SABR_FB && s && s->hwnd == hwnd && !s->finished) {
        KillTimer(hwnd, CDJ_TIMER_SABR_FB);
        if (s->pending_sabr_json.len > 0) {
            s->result_json = s->pending_sabr_json;
            s->pending_sabr_json.data = NULL;
            s->pending_sabr_json.len = 0;
            s->pending_sabr_json.cap = 0;
            s->succeeded = 1;
            s->finished = 1;
            PostMessageW(hwnd, WM_CLOSE, 0, 0);
        }
        return 0;
    }
    if (umsg == WM_TIMER && wp == CDJ_TIMER_TIMEOUT && s && s->hwnd == hwnd && !s->finished) {
        KillTimer(hwnd, CDJ_TIMER_TIMEOUT);
        char msg_buf[512];
        if (s->last_diag[0]) {
            snprintf(msg_buf, sizeof(msg_buf), "WebView2 session timed out (%.400s blocked=%u allowed=%u)",
                s->last_diag, (unsigned)s->blocked_reqs, (unsigned)s->allowed_reqs);
        } else {
            snprintf(msg_buf, sizeof(msg_buf), "WebView2 session timed out (blocked=%u allowed=%u)",
                (unsigned)s->blocked_reqs, (unsigned)s->allowed_reqs);
        }
        sess_set_err(s, msg_buf);
        s->finished = 1;
        PostMessageW(hwnd, WM_CLOSE, 0, 0);
        return 0;
    }
    if (umsg == WM_CLOSE) {
        if (s && s->hwnd == hwnd && !s->succeeded && is_session_cancelled()) {
            sess_set_err(s, "aborted");
            s->finished = 1;
        }
        DestroyWindow(hwnd);
        return 0;
    }
    if (umsg == WM_DESTROY) {
        PostQuitMessage(0);
        return 0;
    }
    return DefWindowProcW(hwnd, umsg, wp, lp);
}

static int ensure_wv2_class(HINSTANCE hinst) {
    static int registered = 0;
    if (registered) return 1;
    WNDCLASSEXW wc;
    memset(&wc, 0, sizeof(wc));
    wc.cbSize = sizeof(wc);
    wc.lpfnWndProc = cdj_wv2_wndproc;
    wc.hInstance = hinst;
    wc.hCursor = LoadCursorW(NULL, MAKEINTRESOURCEW(32512));
    wc.lpszClassName = L"CrowdDJBloodWebView2";
    if (!RegisterClassExW(&wc) && GetLastError() != ERROR_CLASS_ALREADY_EXISTS) {
        return 0;
    }
    registered = 1;
    return 1;
}

typedef struct {
    CdjMode mode;
    const uint8_t *data_dir;
    int32_t dir_len;
    const char *start_url;
    const char *expected_vid;
    uint8_t *out_json;
    int32_t out_cap;
    int32_t ret;
    char err_msg[512];
} CdjStaArgs;

static void sta_set_err(CdjStaArgs *a, const char *msg) {
    snprintf(a->err_msg, sizeof(a->err_msg), "%s", msg ? msg : "WebView2 error");
}

static DWORD WINAPI run_wv2_session_sta_thread(LPVOID param) {
    CdjStaArgs *a = (CdjStaArgs *)param;
    a->ret = -1;
    a->err_msg[0] = '\0';

    if (is_session_cancelled()) {
        sta_set_err(a, "aborted");
        return 0;
    }

    WCHAR *wdir = utf8_to_wide_len(a->data_dir, a->dir_len);
    if (!wdir || !wdir[0]) {
        free(wdir);
        sta_set_err(a, "empty WebView2 data directory");
        return 0;
    }
    ensure_dir_wide(wdir);

    HRESULT co_hr = CoInitializeEx(NULL, COINIT_APARTMENTTHREADED);
    if (FAILED(co_hr) && co_hr != S_FALSE) {
        free(wdir);
        sta_set_err(a, "CoInitializeEx(COINIT_APARTMENTTHREADED) failed");
        return 0;
    }
    int did_co = (co_hr == S_OK || co_hr == S_FALSE);

    HINSTANCE hinst = GetModuleHandleW(NULL);
    if (!ensure_wv2_class(hinst)) {
        free(wdir);
        if (did_co) CoUninitialize();
        sta_set_err(a, "RegisterClassExW failed");
        return 0;
    }

    int interactive = (a->mode == MODE_SIGNIN);
    LPCWSTR title = interactive
        ? L"Sign in to YouTube Music \u2014 CrowdDJ"
        : L"CrowdDJ WebView2";
    HWND hwnd = CreateWindowExW(
        0, L"CrowdDJBloodWebView2", title, WS_OVERLAPPEDWINDOW,
        CW_USEDEFAULT, CW_USEDEFAULT,
        interactive ? 980 : 160, interactive ? 720 : 90,
        NULL, NULL, hinst, NULL);
    if (!hwnd) {
        free(wdir);
        if (did_co) CoUninitialize();
        sta_set_err(a, "CreateWindowExW failed");
        return 0;
    }

    AcquireSRWLockExclusive(&g_cancel_lock);
    int cancelled_early = (g_active_cancelled != 0);
    if (!cancelled_early) {
        g_active_hwnd = hwnd;
    }
    ReleaseSRWLockExclusive(&g_cancel_lock);
    if (cancelled_early) {
        DestroyWindow(hwnd);
        free(wdir);
        if (did_co) CoUninitialize();
        sta_set_err(a, "aborted");
        return 0;
    }

    CdjSession s;
    memset(&s, 0, sizeof(s));
    s.mode = a->mode;
    s.hwnd = hwnd;
    s.interactive = interactive;
    snprintf(s.start_url, sizeof(s.start_url), "%s", a->start_url);
    if (a->expected_vid) snprintf(s.expected_vid, sizeof(s.expected_vid), "%s", a->expected_vid);
    s.env_h.vtbl = g_env_vtbl;
    s.env_h.sess = &s;
    g_active_sess = &s;

    static const WCHAR kDefaultBrowserArgs[] =
        L"--autoplay-policy=no-user-gesture-required";
    static const WCHAR kLeanBrowserArgs[] =
        L"--autoplay-policy=no-user-gesture-required "
        L"--mute-audio "
        L"--disable-gpu --disable-gpu-compositing --disable-software-rasterizer "
        L"--blink-settings=imagesEnabled=false "
        L"--disable-extensions --disable-background-networking --disable-sync "
        L"--disable-component-update --disable-default-apps --disable-translate "
        L"--renderer-process-limit=1 --js-flags=--max-old-space-size=128 "
        L"--disable-features=Translate,BackForwardCache,MediaRouter,OptimizationHints,"
        L"PreloadMediaEngagementData,SpareRendererForSitePerProcess,"
        L"msEdgeShoppingAssist,msEdgeSidebarV2,msEdgeCollections";

    CdjEnvOptions opts = {
        g_env_opt_vtbl, g_env_opt2_vtbl, 1,
        (WCHAR *)(interactive ? kDefaultBrowserArgs : kLeanBrowserArgs)
    };
    SetTimer(hwnd, CDJ_TIMER_TIMEOUT, interactive ? 300000 : 18000, NULL);

    HRESULT hr = E_FAIL;
    if (g_create_internal) {
        hr = g_create_internal(1, 0, wdir, &opts, &s.env_h);
    } else if (g_create_loader) {
        hr = g_create_loader(NULL, wdir, &opts, &s.env_h);
    }
    if (!interactive && hr == (HRESULT)0x8007139F) {
        opts.args = (WCHAR *)kDefaultBrowserArgs;
        if (g_create_internal) {
            hr = g_create_internal(1, 0, wdir, &opts, &s.env_h);
        } else if (g_create_loader) {
            hr = g_create_loader(NULL, wdir, &opts, &s.env_h);
        }
    }
    if (FAILED(hr)) {
        AcquireSRWLockExclusive(&g_cancel_lock);
        if (g_active_hwnd == hwnd) g_active_hwnd = NULL;
        ReleaseSRWLockExclusive(&g_cancel_lock);
        DestroyWindow(hwnd);
        g_active_sess = NULL;
        free(wdir);
        if (did_co) CoUninitialize();
        sta_set_err(a, "CreateWebViewEnvironmentWithOptionsInternal failed");
        return 0;
    }

    MSG m;
    while (GetMessageW(&m, NULL, 0, 0) > 0) {
        TranslateMessage(&m);
        DispatchMessageW(&m);
    }

    AcquireSRWLockExclusive(&g_cancel_lock);
    if (g_active_hwnd == hwnd) g_active_hwnd = NULL;
    ReleaseSRWLockExclusive(&g_cancel_lock);

    if (s.ctrl) { COM_CALL0(s.ctrl, 24, HRESULT); com_release(s.ctrl); } /* Close slot 24 */
    if (s.wv) com_release(s.wv);
    if (s.env) com_release(s.env);
    g_active_sess = NULL;
    free(wdir);
    if (did_co) CoUninitialize();

    if (s.succeeded && s.result_json.len > 0) {
        if ((int32_t)s.result_json.len > a->out_cap) {
            sta_set_err(a, "WebView2 JSON output exceeds buffer capacity");
        } else {
            memcpy(a->out_json, s.result_json.data, s.result_json.len);
            a->ret = (int32_t)s.result_json.len;
        }
    } else if (s.err_msg[0]) {
        sta_set_err(a, s.err_msg);
    } else if (is_session_cancelled()) {
        sta_set_err(a, "aborted");
    } else if (interactive) {
        sta_set_err(a, "sign-in window closed before YouTube authentication completed");
    } else if (s.last_diag[0]) {
        char msg_buf[512];
        snprintf(msg_buf, sizeof(msg_buf), "WebView2 session did not return data (%.400s blocked=%u allowed=%u)",
            s.last_diag, (unsigned)s.blocked_reqs, (unsigned)s.allowed_reqs);
        sta_set_err(a, msg_buf);
    } else {
        char msg_buf[512];
        snprintf(msg_buf, sizeof(msg_buf), "WebView2 session did not return data (blocked=%u allowed=%u)",
            (unsigned)s.blocked_reqs, (unsigned)s.allowed_reqs);
        sta_set_err(a, msg_buf);
    }
    buf_free(&s.result_json);
    buf_free(&s.pending_sabr_json);
    return 0;
}

static int32_t run_wv2_session(
    CdjMode mode,
    const uint8_t *data_dir, int32_t dir_len,
    const char *start_url,
    const char *expected_vid,
    uint8_t *out_json, int32_t out_cap
) {
    if (!load_webview2_runtime()) return -1;
    if (!out_json || out_cap <= 0) {
        set_err("invalid output buffer");
        return -1;
    }

    /* Serialize WebView2 sessions separately from g_cancel_lock so cancel never blocks. */
    AcquireSRWLockExclusive(&g_session_lock);

    /* Reset cancel state cleanly at the start of every new session. */
    AcquireSRWLockExclusive(&g_cancel_lock);
    g_active_cancelled = 0;
    g_active_hwnd = NULL;
    ReleaseSRWLockExclusive(&g_cancel_lock);

    CdjStaArgs args;
    memset(&args, 0, sizeof(args));
    args.mode = mode;
    args.data_dir = data_dir;
    args.dir_len = dir_len;
    args.start_url = start_url;
    args.expected_vid = expected_vid;
    args.out_json = out_json;
    args.out_cap = out_cap;
    args.ret = -1;

    HANDLE th = CreateThread(NULL, 0, run_wv2_session_sta_thread, &args, 0, NULL);
    if (!th) {
        ReleaseSRWLockExclusive(&g_session_lock);
        set_err("CreateThread for WebView2 STA failed");
        return -1;
    }
    WaitForSingleObject(th, INFINITE);
    CloseHandle(th);
    ReleaseSRWLockExclusive(&g_session_lock);

    if (args.ret <= 0 && args.err_msg[0]) {
        set_err(args.err_msg);
    }
    return args.ret;
}

int32_t cdj_ytauth_cancel(void) {
    AcquireSRWLockExclusive(&g_cancel_lock);
    g_active_cancelled = 1;
    HWND hw = g_active_hwnd;
    if (hw != NULL) {
        PostMessageW(hw, WM_CLOSE, 0, 0);
    }
    ReleaseSRWLockExclusive(&g_cancel_lock);
    return 1;
}

int32_t cdj_ytauth_available(void) {
    return load_webview2_runtime() ? 1 : 0;
}

int32_t cdj_ytauth_signin(
    const uint8_t *data_dir, int32_t dir_len,
    uint8_t *out_json, int32_t out_cap
) {
    return run_wv2_session(
        MODE_SIGNIN, data_dir, dir_len,
        "https://accounts.google.com/ServiceLogin?ltmpl=music&service=youtube&continue=https%3A%2F%2Fmusic.youtube.com%2F",
        NULL, out_json, out_cap);
}

int32_t cdj_ytauth_refresh(
    const uint8_t *data_dir, int32_t dir_len,
    uint8_t *out_json, int32_t out_cap
) {
    return run_wv2_session(
        MODE_REFRESH, data_dir, dir_len,
        "https://music.youtube.com",
        NULL, out_json, out_cap);
}

int32_t cdj_ytauth_extract_sabr(
    const uint8_t *data_dir, int32_t dir_len,
    const uint8_t *video_id, int32_t video_id_len,
    uint8_t *out_json, int32_t out_cap
) {
    if (!video_id || video_id_len <= 0 || video_id_len >= 60) {
        set_err("invalid video ID");
        return -1;
    }
    char vid[64];
    memcpy(vid, video_id, (size_t)video_id_len);
    vid[video_id_len] = '\0';
    char url[256];
    snprintf(url, sizeof(url), "https://music.youtube.com/watch?v=%s", vid);
    return run_wv2_session(MODE_SABR, data_dir, dir_len, url, vid, out_json, out_cap);
}

int32_t cdj_ytauth_last_error(uint8_t *out, int32_t cap) {
    if (!out || cap <= 0) return 0;
    size_t n = strlen(g_ytauth_err);
    if ((int32_t)n > cap) n = (size_t)cap;
    if (n > 0) memcpy(out, g_ytauth_err, n);
    return (int32_t)n;
}

#else

static _Thread_local char g_ytauth_err[512];

static void set_err(const char *msg) {
    if (!msg) {
        g_ytauth_err[0] = '\0';
        return;
    }
    size_t n = strlen(msg);
    if (n >= sizeof(g_ytauth_err)) {
        n = sizeof(g_ytauth_err) - 1;
    }
    memcpy(g_ytauth_err, msg, n);
    g_ytauth_err[n] = '\0';
}

int32_t cdj_ytauth_available(void) {
    set_err("YouTube WebView2 sign-in is only supported on Windows");
    return 0;
}

int32_t cdj_ytauth_signin(
    const uint8_t *data_dir, int32_t dir_len,
    uint8_t *out_json, int32_t out_cap
) {
    (void)data_dir; (void)dir_len; (void)out_json; (void)out_cap;
    set_err("YouTube WebView2 sign-in is not supported on this platform");
    return -1;
}

int32_t cdj_ytauth_refresh(
    const uint8_t *data_dir, int32_t dir_len,
    uint8_t *out_json, int32_t out_cap
) {
    (void)data_dir; (void)dir_len; (void)out_json; (void)out_cap;
    set_err("YouTube WebView2 refresh is not supported on this platform");
    return -1;
}

int32_t cdj_ytauth_extract_sabr(
    const uint8_t *data_dir, int32_t dir_len,
    const uint8_t *video_id, int32_t video_id_len,
    uint8_t *out_json, int32_t out_cap
) {
    (void)data_dir; (void)dir_len; (void)video_id; (void)video_id_len;
    (void)out_json; (void)out_cap;
    set_err("YouTube WebView2 SABR extraction is not supported on this platform");
    return -1;
}

int32_t cdj_ytauth_cancel(void) {
    return 1;
}

int32_t cdj_ytauth_last_error(uint8_t *out, int32_t cap) {
    if (!out || cap <= 0) return 0;
    size_t n = strlen(g_ytauth_err);
    if ((int32_t)n > cap) n = (size_t)cap;
    if (n > 0) memcpy(out, g_ytauth_err, n);
    return (int32_t)n;
}

#endif
