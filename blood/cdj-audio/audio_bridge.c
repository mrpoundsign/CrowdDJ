// CrowdDJ native audio & platform C bridge.
// Windows:
//   - winmm 48 kHz stereo float32 playback (open, write, pause, resume, instant flush, close)
//   - Windows Media Foundation AAC MFT decoder (CMSAACDecMFT) + IMFSourceReader local-file decoder
//   - Dynamic LoadLibraryA("opus.dll") Opus decoder (graceful unavailable if absent)
//   - Shell helpers: open_url, clipboard_set, pick_audio_file, single_instance mutex
// Linux:
//   - Dynamic dlopen("libopus.so.0") Opus decoder (graceful unavailable if absent)
//   - Clean stubs returning 0/-1 for Windows-only APIs so Linux builds & tests pass 100%.

#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#ifdef _WIN32
#define WIN32_LEAN_AND_MEAN
#include <windows.h>
#include <mmsystem.h>
#include <commdlg.h>
#include <shellapi.h>
#include <objbase.h>
#include <ctype.h>

#ifndef WAVE_FORMAT_IEEE_FLOAT
#define WAVE_FORMAT_IEEE_FLOAT 3
#endif

// =========================================================================
// Windows winmm 48 kHz stereo float32 output
// =========================================================================

#define CDJ_RING_SLOTS 6

static SRWLOCK g_out_mu = SRWLOCK_INIT;
static HWAVEOUT g_hwo = NULL;
static WAVEHDR g_out_hdrs[CDJ_RING_SLOTS];
static uint8_t *g_out_bufs[CDJ_RING_SLOTS];
static size_t g_out_caps[CDJ_RING_SLOTS];
static int g_out_next = 0;
static int g_out_is_pcm16 = 0;
static char g_out_last_err[256] = "";
static char g_out_active_info[256] = "";
static volatile LONG g_out_abort = 0;

static int cdj_str_eq_ci(const char *a, const char *b) {
    if (!a || !b) return 0;
    while (*a && *b) {
        if (tolower((unsigned char)*a) != tolower((unsigned char)*b)) return 0;
        a++;
        b++;
    }
    return (*a == '\0' && *b == '\0') ? 1 : 0;
}

static int cdj_str_contains_ci(const char *hay, const char *needle) {
    if (!hay || !needle || !needle[0]) return 1;
    size_t nlen = strlen(needle);
    for (const char *p = hay; *p; p++) {
        size_t i = 0;
        while (i < nlen && p[i] && tolower((unsigned char)p[i]) == tolower((unsigned char)needle[i])) {
            i++;
        }
        if (i == nlen) return 1;
    }
    return 0;
}

int32_t cdj_winaudio_available(void) {
    return 1;
}

int32_t cdj_winaudio_device_count(void) {
    return (int32_t)waveOutGetNumDevs();
}

int32_t cdj_winaudio_device_name(int32_t idx, uint8_t *dst, int32_t cap) {
    if (!dst || cap <= 0 || idx < 0) return 0;
    WAVEOUTCAPSA caps;
    memset(&caps, 0, sizeof(caps));
    if (waveOutGetDevCapsA((UINT_PTR)idx, &caps, sizeof(caps)) != MMSYSERR_NOERROR) {
        return 0;
    }
    int32_t len = (int32_t)strlen(caps.szPname);
    if (len > cap) len = cap;
    memcpy(dst, caps.szPname, (size_t)len);
    return len;
}

static void cdj_close_out_locked(void) {
    if (!g_hwo) return;
    waveOutReset(g_hwo);
    for (int i = 0; i < CDJ_RING_SLOTS; i++) {
        if (g_out_hdrs[i].dwFlags & WHDR_PREPARED) {
            waveOutUnprepareHeader(g_hwo, &g_out_hdrs[i], sizeof(WAVEHDR));
        }
        if (g_out_bufs[i]) {
            free(g_out_bufs[i]);
            g_out_bufs[i] = NULL;
        }
        g_out_caps[i] = 0;
        memset(&g_out_hdrs[i], 0, sizeof(WAVEHDR));
    }
    waveOutClose(g_hwo);
    g_hwo = NULL;
    g_out_next = 0;
}

static int32_t cdj_copy_cstr(const char *src, uint8_t *dst, int32_t cap) {
    if (!src || !dst || cap <= 0) return 0;
    size_t len = strlen(src);
    if (len > (size_t)cap) len = (size_t)cap;
    if (len > 0) memcpy(dst, src, len);
    return (int32_t)len;
}

static int32_t cdj_copy_cstr_nul(const char *src, uint8_t *dst, int32_t cap) {
    if (!dst || cap <= 0) return 0;
    if (!src) {
        dst[0] = '\0';
        return 0;
    }
    size_t len = strlen(src);
    if (len >= (size_t)cap) len = (size_t)(cap - 1);
    if (len > 0) memcpy(dst, src, len);
    dst[len] = '\0';
    return (int32_t)len;
}

static MMRESULT cdj_open_waveout_handle(HWAVEOUT *out_hwo, UINT id, int32_t sample_rate, int pcm16) {
    WAVEFORMATEX wfx;
    memset(&wfx, 0, sizeof(wfx));
    if (pcm16) {
        wfx.wFormatTag = WAVE_FORMAT_PCM;
        wfx.nChannels = 2;
        wfx.nSamplesPerSec = (DWORD)sample_rate;
        wfx.wBitsPerSample = 16;
    } else {
        wfx.wFormatTag = WAVE_FORMAT_IEEE_FLOAT;
        wfx.nChannels = 2;
        wfx.nSamplesPerSec = (DWORD)sample_rate;
        wfx.wBitsPerSample = 32;
    }
    wfx.nBlockAlign = (WORD)(wfx.nChannels * (wfx.wBitsPerSample / 8));
    wfx.nAvgBytesPerSec = wfx.nSamplesPerSec * wfx.nBlockAlign;
    return waveOutOpen(out_hwo, id, &wfx, 0, 0, CALLBACK_NULL);
}

static void cdj_match_waveout_device(const char *req_name, UINT *out_dev_id, char *matched_name, size_t matched_cap) {
    *out_dev_id = WAVE_MAPPER;
    snprintf(matched_name, matched_cap, "%s", "WAVE_MAPPER");
    if (!req_name || !req_name[0] || cdj_str_eq_ci(req_name, "Default Audio Device")) {
        return;
    }
    UINT n = waveOutGetNumDevs();
    // Pass 1: exact case-insensitive match.
    for (UINT i = 0; i < n; i++) {
        WAVEOUTCAPSA caps;
        memset(&caps, 0, sizeof(caps));
        if (waveOutGetDevCapsA(i, &caps, sizeof(caps)) == MMSYSERR_NOERROR) {
            if (cdj_str_eq_ci(caps.szPname, req_name)) {
                *out_dev_id = i;
                snprintf(matched_name, matched_cap, "%s", caps.szPname);
                return;
            }
        }
    }
    // Pass 2: bidirectional substring match (handles 31-char szPname truncation).
    for (UINT i = 0; i < n; i++) {
        WAVEOUTCAPSA caps;
        memset(&caps, 0, sizeof(caps));
        if (waveOutGetDevCapsA(i, &caps, sizeof(caps)) == MMSYSERR_NOERROR) {
            size_t plen = strlen(caps.szPname);
            if (cdj_str_contains_ci(caps.szPname, req_name) ||
                (plen >= 8 && cdj_str_contains_ci(req_name, caps.szPname))) {
                *out_dev_id = i;
                snprintf(matched_name, matched_cap, "%s", caps.szPname);
                return;
            }
        }
    }
}

static int cdj_open_waveout_with_fallback(
    const char *req_name,
    int32_t sample_rate,
    HWAVEOUT *out_hwo,
    int *out_is_pcm16,
    char *info_buf,
    size_t info_cap,
    char *err_buf,
    size_t err_cap
) {
    UINT dev_id = WAVE_MAPPER;
    char matched_name[64];
    cdj_match_waveout_device(req_name, &dev_id, matched_name, sizeof(matched_name));

    MMRESULT rc_dev_f32 = cdj_open_waveout_handle(out_hwo, dev_id, sample_rate, 0);
    MMRESULT rc_dev_p16 = MMSYSERR_NOERROR;
    MMRESULT rc_map_f32 = MMSYSERR_NOERROR;
    MMRESULT rc_map_p16 = MMSYSERR_NOERROR;
    int opened = 0;
    int is_pcm16 = 0;
    int used_mapper_fallback = 0;

    if (rc_dev_f32 == MMSYSERR_NOERROR) {
        is_pcm16 = 0;
        opened = 1;
    } else {
        rc_dev_p16 = cdj_open_waveout_handle(out_hwo, dev_id, sample_rate, 1);
        if (rc_dev_p16 == MMSYSERR_NOERROR) {
            is_pcm16 = 1;
            opened = 1;
        } else if (dev_id != WAVE_MAPPER) {
            rc_map_f32 = cdj_open_waveout_handle(out_hwo, WAVE_MAPPER, sample_rate, 0);
            if (rc_map_f32 == MMSYSERR_NOERROR) {
                is_pcm16 = 0;
                opened = 1;
                used_mapper_fallback = 1;
            } else {
                rc_map_p16 = cdj_open_waveout_handle(out_hwo, WAVE_MAPPER, sample_rate, 1);
                if (rc_map_p16 == MMSYSERR_NOERROR) {
                    is_pcm16 = 1;
                    opened = 1;
                    used_mapper_fallback = 1;
                }
            }
        }
    }

    if (!opened) {
        *out_hwo = NULL;
        *out_is_pcm16 = 0;
        if (dev_id != WAVE_MAPPER) {
            snprintf(
                err_buf,
                err_cap,
                "waveOutOpen failed req=\"%s\" dev_id=%u (\"%s\"): f32=%u pcm16=%u mapper_f32=%u mapper_pcm16=%u",
                req_name,
                (unsigned)dev_id,
                matched_name,
                (unsigned)rc_dev_f32,
                (unsigned)rc_dev_p16,
                (unsigned)rc_map_f32,
                (unsigned)rc_map_p16);
        } else {
            snprintf(
                err_buf,
                err_cap,
                "waveOutOpen failed req=\"%s\" dev=WAVE_MAPPER: f32=%u pcm16=%u",
                req_name,
                (unsigned)rc_dev_f32,
                (unsigned)rc_dev_p16);
        }
        return 0;
    }

    *out_is_pcm16 = is_pcm16;
    const char *fmt_str = is_pcm16 ? "pcm16" : "f32";
    if (used_mapper_fallback) {
        snprintf(
            info_buf,
            info_cap,
            "dev=WAVE_MAPPER (fallback from \"%s\") fmt=%s rate=%d",
            matched_name,
            fmt_str,
            (int)sample_rate);
    } else if (dev_id == WAVE_MAPPER) {
        snprintf(info_buf, info_cap, "dev=WAVE_MAPPER fmt=%s rate=%d", fmt_str, (int)sample_rate);
    } else {
        snprintf(info_buf, info_cap, "dev=\"%s\" fmt=%s rate=%d", matched_name, fmt_str, (int)sample_rate);
    }
    return 1;
}

int32_t cdj_winaudio_last_error(uint8_t *dst, int32_t cap) {
    AcquireSRWLockExclusive(&g_out_mu);
    int32_t n = cdj_copy_cstr(g_out_last_err, dst, cap);
    ReleaseSRWLockExclusive(&g_out_mu);
    return n;
}

int32_t cdj_winaudio_active_info(uint8_t *dst, int32_t cap) {
    AcquireSRWLockExclusive(&g_out_mu);
    int32_t n = cdj_copy_cstr(g_out_active_info, dst, cap);
    ReleaseSRWLockExclusive(&g_out_mu);
    return n;
}

int32_t cdj_winaudio_open(const char *dev_name, int32_t sample_rate) {
    if (sample_rate <= 0) sample_rate = 48000;
    const char *req_name = (dev_name && dev_name[0]) ? dev_name : "";

    AcquireSRWLockExclusive(&g_out_mu);
    cdj_close_out_locked();
    InterlockedExchange(&g_out_abort, 0);
    g_out_last_err[0] = '\0';
    g_out_active_info[0] = '\0';
    g_out_is_pcm16 = 0;

    if (!cdj_open_waveout_with_fallback(
            req_name,
            sample_rate,
            &g_hwo,
            &g_out_is_pcm16,
            g_out_active_info,
            sizeof(g_out_active_info),
            g_out_last_err,
            sizeof(g_out_last_err))) {
        ReleaseSRWLockExclusive(&g_out_mu);
        return 0;
    }

    for (int i = 0; i < CDJ_RING_SLOTS; i++) {
        memset(&g_out_hdrs[i], 0, sizeof(WAVEHDR));
        size_t init_bytes = 2048 * sizeof(float);
        g_out_bufs[i] = (uint8_t *)malloc(init_bytes);
        g_out_caps[i] = g_out_bufs[i] ? init_bytes : 0;
    }
    g_out_next = 0;
    ReleaseSRWLockExclusive(&g_out_mu);
    return 1;
}

// Isolated one-shot chime playback: uses ONLY local stack HWAVEOUT + single WAVEHDR.
// Never touches g_hwo, g_out_hdrs, g_out_mu, or g_out_abort (safe during active playback).
int32_t cdj_winaudio_play_chime(const char *dev_name, const float *stereo, int32_t num_floats, uint8_t *out_info, int32_t info_cap) {
    if (!stereo || num_floats <= 0) {
        cdj_copy_cstr_nul("empty chime buffer", out_info, info_cap);
        return 0;
    }
    const char *req_name = (dev_name && dev_name[0]) ? dev_name : "";
    HWAVEOUT hwo = NULL;
    int is_pcm16 = 0;
    char info[256];
    char err[256];
    info[0] = '\0';
    err[0] = '\0';

    if (!cdj_open_waveout_with_fallback(req_name, 48000, &hwo, &is_pcm16, info, sizeof(info), err, sizeof(err))) {
        cdj_copy_cstr_nul(err, out_info, info_cap);
        return 0;
    }

    size_t need_bytes = is_pcm16
        ? ((size_t)num_floats * sizeof(int16_t))
        : ((size_t)num_floats * sizeof(float));
    uint8_t *buf = (uint8_t *)malloc(need_bytes);
    if (!buf) {
        waveOutClose(hwo);
        cdj_copy_cstr_nul("chime buffer alloc failed", out_info, info_cap);
        return 0;
    }
    if (is_pcm16) {
        int16_t *dst16 = (int16_t *)buf;
        for (int32_t i = 0; i < num_floats; i++) {
            float v = stereo[i];
            if (!(v == v) || (v - v) != 0.0f) {
                v = 0.0f;
            } else if (v > 1.0f) {
                v = 1.0f;
            } else if (v < -1.0f) {
                v = -1.0f;
            }
            dst16[i] = (int16_t)(v * 32767.0f);
        }
    } else {
        memcpy(buf, stereo, need_bytes);
    }

    WAVEHDR hdr;
    memset(&hdr, 0, sizeof(hdr));
    hdr.lpData = (LPSTR)buf;
    hdr.dwBufferLength = (DWORD)need_bytes;

    MMRESULT p_rc = waveOutPrepareHeader(hwo, &hdr, sizeof(hdr));
    if (p_rc != MMSYSERR_NOERROR) {
        free(buf);
        waveOutClose(hwo);
        snprintf(err, sizeof(err), "chime waveOutPrepareHeader failed: rc=%u", (unsigned)p_rc);
        cdj_copy_cstr_nul(err, out_info, info_cap);
        return 0;
    }
    MMRESULT w_rc = waveOutWrite(hwo, &hdr, sizeof(hdr));
    if (w_rc != MMSYSERR_NOERROR) {
        waveOutUnprepareHeader(hwo, &hdr, sizeof(hdr));
        free(buf);
        waveOutClose(hwo);
        snprintf(err, sizeof(err), "chime waveOutWrite failed: rc=%u", (unsigned)w_rc);
        cdj_copy_cstr_nul(err, out_info, info_cap);
        return 0;
    }

    // Bounded wait (2500 ms max) so a stalled driver can never hang the UI/caller.
    DWORD start_ms = GetTickCount();
    while (!(hdr.dwFlags & WHDR_DONE) && (DWORD)(GetTickCount() - start_ms) < 2500u) {
        Sleep(5);
    }
    if (!(hdr.dwFlags & WHDR_DONE)) {
        waveOutReset(hwo);
    }
    if (hdr.dwFlags & WHDR_PREPARED) {
        waveOutUnprepareHeader(hwo, &hdr, sizeof(hdr));
    }
    free(buf);
    waveOutClose(hwo);
    cdj_copy_cstr_nul(info, out_info, info_cap);
    return 1;
}

int32_t cdj_winaudio_clear_abort(void) {
    InterlockedExchange(&g_out_abort, 0);
    return 1;
}

int32_t cdj_winaudio_write_f32(const float *stereo, int32_t num_floats) {
    if (!stereo || num_floats <= 0) return 0;
    if (InterlockedCompareExchange(&g_out_abort, 0, 0) != 0) return 0;

    for (;;) {
        if (InterlockedCompareExchange(&g_out_abort, 0, 0) != 0) return 0;
        AcquireSRWLockExclusive(&g_out_mu);
        if (!g_hwo) {
            ReleaseSRWLockExclusive(&g_out_mu);
            return 0;
        }
        int slot = g_out_next;
        if (!(g_out_hdrs[slot].dwFlags & WHDR_INQUEUE)) {
            if (g_out_hdrs[slot].dwFlags & WHDR_PREPARED) {
                waveOutUnprepareHeader(g_hwo, &g_out_hdrs[slot], sizeof(WAVEHDR));
            }
            size_t need_bytes = g_out_is_pcm16
                ? ((size_t)num_floats * sizeof(int16_t))
                : ((size_t)num_floats * sizeof(float));
            if (g_out_caps[slot] < need_bytes) {
                uint8_t *nb = (uint8_t *)realloc(g_out_bufs[slot], need_bytes);
                if (!nb) {
                    snprintf(g_out_last_err, sizeof(g_out_last_err), "realloc(%zu) failed", need_bytes);
                    ReleaseSRWLockExclusive(&g_out_mu);
                    return 0;
                }
                g_out_bufs[slot] = nb;
                g_out_caps[slot] = need_bytes;
            }
            if (g_out_is_pcm16) {
                int16_t *dst16 = (int16_t *)g_out_bufs[slot];
                for (int32_t i = 0; i < num_floats; i++) {
                    float v = stereo[i];
                    if (!(v == v) || (v - v) != 0.0f) {
                        v = 0.0f;
                    } else if (v > 1.0f) {
                        v = 1.0f;
                    } else if (v < -1.0f) {
                        v = -1.0f;
                    }
                    dst16[i] = (int16_t)(v * 32767.0f);
                }
            } else {
                memcpy(g_out_bufs[slot], stereo, need_bytes);
            }
            memset(&g_out_hdrs[slot], 0, sizeof(WAVEHDR));
            g_out_hdrs[slot].lpData = (LPSTR)g_out_bufs[slot];
            g_out_hdrs[slot].dwBufferLength = (DWORD)need_bytes;
            MMRESULT p_rc = waveOutPrepareHeader(g_hwo, &g_out_hdrs[slot], sizeof(WAVEHDR));
            if (p_rc != MMSYSERR_NOERROR) {
                snprintf(g_out_last_err, sizeof(g_out_last_err), "waveOutPrepareHeader failed: rc=%u", (unsigned)p_rc);
                ReleaseSRWLockExclusive(&g_out_mu);
                return 0;
            }
            MMRESULT w_rc = waveOutWrite(g_hwo, &g_out_hdrs[slot], sizeof(WAVEHDR));
            if (w_rc != MMSYSERR_NOERROR) {
                snprintf(g_out_last_err, sizeof(g_out_last_err), "waveOutWrite failed: rc=%u", (unsigned)w_rc);
                waveOutUnprepareHeader(g_hwo, &g_out_hdrs[slot], sizeof(WAVEHDR));
                ReleaseSRWLockExclusive(&g_out_mu);
                return 0;
            }
            g_out_next = (slot + 1) % CDJ_RING_SLOTS;
            ReleaseSRWLockExclusive(&g_out_mu);
            return 1;
        }
        ReleaseSRWLockExclusive(&g_out_mu);
        Sleep(2);
    }
}

int32_t cdj_winaudio_pause(void) {
    AcquireSRWLockExclusive(&g_out_mu);
    int32_t ok = 0;
    if (g_hwo && waveOutPause(g_hwo) == MMSYSERR_NOERROR) {
        ok = 1;
    }
    ReleaseSRWLockExclusive(&g_out_mu);
    return ok;
}

int32_t cdj_winaudio_resume(void) {
    AcquireSRWLockExclusive(&g_out_mu);
    int32_t ok = 0;
    if (g_hwo && waveOutRestart(g_hwo) == MMSYSERR_NOERROR) {
        ok = 1;
    }
    ReleaseSRWLockExclusive(&g_out_mu);
    return ok;
}

int32_t cdj_winaudio_flush(void) {
    InterlockedExchange(&g_out_abort, 1);
    AcquireSRWLockExclusive(&g_out_mu);
    if (g_hwo) {
        waveOutReset(g_hwo);
    }
    ReleaseSRWLockExclusive(&g_out_mu);
    return 1;
}

int32_t cdj_winaudio_drain(void) {
    for (;;) {
        if (InterlockedCompareExchange(&g_out_abort, 0, 0) != 0) return 0;
        AcquireSRWLockExclusive(&g_out_mu);
        if (!g_hwo) {
            ReleaseSRWLockExclusive(&g_out_mu);
            return 0;
        }
        int busy = 0;
        for (int i = 0; i < CDJ_RING_SLOTS; i++) {
            if (g_out_hdrs[i].dwFlags & WHDR_INQUEUE) {
                busy = 1;
                break;
            }
        }
        ReleaseSRWLockExclusive(&g_out_mu);
        if (!busy) return 1;
        Sleep(5);
    }
}

int32_t cdj_winaudio_close(void) {
    InterlockedExchange(&g_out_abort, 1);
    AcquireSRWLockExclusive(&g_out_mu);
    cdj_close_out_locked();
    ReleaseSRWLockExclusive(&g_out_mu);
    return 1;
}

// =========================================================================
// Windows Media Foundation AAC MFT + IMFSourceReader (raw COM vtable calls)
// =========================================================================

typedef struct CdjComObj {
    void **vtbl;
} CdjComObj;

typedef struct CdjMftOutputDataBuffer {
    uint32_t dwStreamID;
    uint32_t _pad0;
    CdjComObj *pSample;
    uint32_t dwStatus;
    uint32_t _pad1;
    CdjComObj *pEvents;
} CdjMftOutputDataBuffer;

#define CDJ_MF_VERSION 0x00020070UL
#define CDJ_MF_STARTUP_NOSOCKET 0x1UL
#define CDJ_MFT_MSG_COMMAND_FLUSH          0x00000000UL
#define CDJ_MFT_MSG_BEGIN_STREAMING 0x10000000UL
#define CDJ_MF_E_TRANSFORM_NEED_MORE_INPUT 0xC00D6D72UL
#define CDJ_MF_E_TRANSFORM_STREAM_CHANGE   0xC00D6D61UL
#define CDJ_MF_SR_FIRST_AUDIO_STREAM 0xFFFFFFFDUL
#define CDJ_MF_SR_ALL_STREAMS        0xFFFFFFFEUL
#define CDJ_MF_SRF_ENDOFSTREAM             0x00000002UL
#define CDJ_MF_SRF_CURRENTMEDIATYPECHANGED 0x00000020UL

static const GUID CDJ_CLSID_CMSAACDecMFT = {0x32D186A7, 0x218F, 0x4C75, {0x88, 0x76, 0xDD, 0x77, 0x27, 0x3A, 0x89, 0x99}};
static const GUID CDJ_IID_IMFTransform   = {0xBF94C121, 0x5B05, 0x4E6F, {0x80, 0x00, 0xBA, 0x59, 0x89, 0x61, 0x41, 0x4D}};

static const GUID CDJ_MF_MT_MAJOR_TYPE       = {0x48EBA18E, 0xF8C9, 0x4687, {0xBF, 0x11, 0x0A, 0x74, 0xC9, 0xF9, 0x6A, 0x8F}};
static const GUID CDJ_MF_MT_SUBTYPE          = {0xF7E34C9A, 0x42E8, 0x4714, {0xB7, 0x4B, 0xCB, 0x29, 0xD7, 0x2C, 0x35, 0xE5}};
static const GUID CDJ_MF_MT_AUDIO_CHANNELS   = {0x37E48BF5, 0x645E, 0x4C5B, {0x89, 0xDE, 0xAD, 0xA9, 0xE2, 0x9B, 0x69, 0x6A}};
static const GUID CDJ_MF_MT_AUDIO_SR         = {0x5FAEEAE7, 0x0290, 0x4C31, {0x9E, 0x8A, 0xC5, 0x34, 0xF6, 0x8D, 0x9D, 0xBA}};
static const GUID CDJ_MF_MT_AUDIO_BPS        = {0xF2DEB57F, 0x40FA, 0x4764, {0xAA, 0x33, 0xED, 0x4F, 0x2D, 0x1F, 0xF6, 0x69}};
static const GUID CDJ_MF_MT_AAC_PAYLOAD_TYPE = {0xBFBABE79, 0x7434, 0x4D1C, {0x94, 0xF0, 0x72, 0xA3, 0xB9, 0xE1, 0x71, 0x88}};
static const GUID CDJ_MF_MT_USER_DATA        = {0xB6BC765F, 0x4C3B, 0x40A4, {0xBD, 0x51, 0x25, 0x35, 0xB6, 0x68, 0x06, 0xE2}};

static const GUID CDJ_MF_MEDIATYPE_AUDIO     = {0x73647561, 0x0000, 0x0010, {0x80, 0x00, 0x00, 0xAA, 0x00, 0x38, 0x9B, 0x71}};
static const GUID CDJ_MF_AUDIO_FORMAT_AAC    = {0x00001610, 0x0000, 0x0010, {0x80, 0x00, 0x00, 0xAA, 0x00, 0x38, 0x9B, 0x71}};
static const GUID CDJ_MF_AUDIO_FORMAT_RAWAAC = {0x000000FF, 0x0000, 0x0010, {0x80, 0x00, 0x00, 0xAA, 0x00, 0x38, 0x9B, 0x71}};
static const GUID CDJ_MF_AUDIO_FORMAT_FLOAT  = {0x00000003, 0x0000, 0x0010, {0x80, 0x00, 0x00, 0xAA, 0x00, 0x38, 0x9B, 0x71}};
static const GUID CDJ_MF_AUDIO_FORMAT_PCM    = {0x00000001, 0x0000, 0x0010, {0x80, 0x00, 0x00, 0xAA, 0x00, 0x38, 0x9B, 0x71}};

// Dynamic function pointers for MF (loaded safely from mfplat.dll / mfreadwrite.dll)
typedef HRESULT (WINAPI *fn_MFStartup)(ULONG, DWORD);
typedef HRESULT (WINAPI *fn_MFShutdown)(void);
typedef HRESULT (WINAPI *fn_MFCreateMediaType)(CdjComObj **);
typedef HRESULT (WINAPI *fn_MFCreateSample)(CdjComObj **);
typedef HRESULT (WINAPI *fn_MFCreateMemoryBuffer)(DWORD, CdjComObj **);
typedef HRESULT (WINAPI *fn_MFCreateSourceReaderFromURL)(LPCWSTR, CdjComObj *, CdjComObj **);

static HMODULE g_mfplat = NULL;
static HMODULE g_mfreadwrite = NULL;
static fn_MFStartup g_MFStartup = NULL;
static fn_MFShutdown g_MFShutdown = NULL;
static fn_MFCreateMediaType g_MFCreateMediaType = NULL;
static fn_MFCreateSample g_MFCreateSample = NULL;
static fn_MFCreateMemoryBuffer g_MFCreateMemoryBuffer = NULL;
static fn_MFCreateSourceReaderFromURL g_MFCreateSourceReaderFromURL = NULL;

static int cdj_mf_load_dlls(void) {
    if (g_MFStartup && g_MFCreateMediaType && g_MFCreateSample && g_MFCreateMemoryBuffer) {
        return 1;
    }
    if (!g_mfplat) g_mfplat = LoadLibraryA("mfplat.dll");
    if (!g_mfreadwrite) g_mfreadwrite = LoadLibraryA("mfreadwrite.dll");
    if (!g_mfplat) return 0;
    g_MFStartup = (fn_MFStartup)GetProcAddress(g_mfplat, "MFStartup");
    g_MFShutdown = (fn_MFShutdown)GetProcAddress(g_mfplat, "MFShutdown");
    g_MFCreateMediaType = (fn_MFCreateMediaType)GetProcAddress(g_mfplat, "MFCreateMediaType");
    g_MFCreateSample = (fn_MFCreateSample)GetProcAddress(g_mfplat, "MFCreateSample");
    g_MFCreateMemoryBuffer = (fn_MFCreateMemoryBuffer)GetProcAddress(g_mfplat, "MFCreateMemoryBuffer");
    if (g_mfreadwrite) {
        g_MFCreateSourceReaderFromURL = (fn_MFCreateSourceReaderFromURL)GetProcAddress(g_mfreadwrite, "MFCreateSourceReaderFromURL");
    }
    return (g_MFStartup && g_MFShutdown && g_MFCreateMediaType && g_MFCreateSample && g_MFCreateMemoryBuffer) ? 1 : 0;
}

static void cdj_com_release(CdjComObj *p) {
    if (p && p->vtbl && p->vtbl[2]) {
        ((ULONG (STDMETHODCALLTYPE *)(CdjComObj *))p->vtbl[2])(p);
    }
}

static HRESULT cdj_mf_set_guid(CdjComObj *a, const GUID *k, const GUID *v) {
    return ((HRESULT (STDMETHODCALLTYPE *)(CdjComObj *, const GUID *, const GUID *))a->vtbl[24])(a, k, v);
}

static HRESULT cdj_mf_set_u32(CdjComObj *a, const GUID *k, UINT32 v) {
    return ((HRESULT (STDMETHODCALLTYPE *)(CdjComObj *, const GUID *, UINT32))a->vtbl[21])(a, k, v);
}

static HRESULT cdj_mf_set_blob(CdjComObj *a, const GUID *k, const uint8_t *d, UINT32 len) {
    return ((HRESULT (STDMETHODCALLTYPE *)(CdjComObj *, const GUID *, const uint8_t *, UINT32))a->vtbl[26])(a, k, d, len);
}

static HRESULT cdj_mf_get_guid(CdjComObj *a, const GUID *k, GUID *out) {
    return ((HRESULT (STDMETHODCALLTYPE *)(CdjComObj *, const GUID *, GUID *))a->vtbl[10])(a, k, out);
}

static HRESULT cdj_mf_get_u32(CdjComObj *a, const GUID *k, UINT32 *out) {
    return ((HRESULT (STDMETHODCALLTYPE *)(CdjComObj *, const GUID *, UINT32 *))a->vtbl[7])(a, k, out);
}

static int cdj_guid_eq(const GUID *a, const GUID *b) {
    return memcmp(a, b, sizeof(GUID)) == 0;
}

// AAC MFT state
static CdjComObj *g_aac_mft = NULL;
static int g_aac_out_float = 1;
static int32_t g_aac_out_rate = 48000;
static int32_t g_aac_out_channels = 2;
static int g_aac_mf_started = 0;
static int g_aac_com_inited = 0;

int32_t cdj_mf_aac_available(void) {
    return cdj_mf_load_dlls();
}

int32_t cdj_mf_aac_sample_rate(void) {
    return g_aac_mft ? g_aac_out_rate : 0;
}

int32_t cdj_mf_aac_channels(void) {
    return g_aac_mft ? g_aac_out_channels : 0;
}

static int cdj_mf_aac_pick_output_type(CdjComObj *mft, int32_t fallback_rate, int32_t fallback_ch) {
    CdjComObj *chosen_out = NULL;
    g_aac_out_float = 0;
    for (DWORD idx = 0; idx < 16; idx++) {
        CdjComObj *cand = NULL;
        HRESULT hr = ((HRESULT (STDMETHODCALLTYPE *)(CdjComObj *, DWORD, DWORD, CdjComObj **))mft->vtbl[14])(mft, 0, idx, &cand);
        if (FAILED(hr) || !cand) break;
        GUID sub;
        if (SUCCEEDED(cdj_mf_get_guid(cand, &CDJ_MF_MT_SUBTYPE, &sub))) {
            if (cdj_guid_eq(&sub, &CDJ_MF_AUDIO_FORMAT_FLOAT)) {
                if (chosen_out) cdj_com_release(chosen_out);
                chosen_out = cand;
                g_aac_out_float = 1;
                break;
            }
            if (cdj_guid_eq(&sub, &CDJ_MF_AUDIO_FORMAT_PCM) && !chosen_out) {
                chosen_out = cand;
                g_aac_out_float = 0;
                continue;
            }
        }
        cdj_com_release(cand);
    }
    if (!chosen_out) return 0;

    UINT32 out_sr = 0, out_ch = 0;
    if (SUCCEEDED(cdj_mf_get_u32(chosen_out, &CDJ_MF_MT_AUDIO_SR, &out_sr)) && out_sr > 0) {
        g_aac_out_rate = (int32_t)out_sr;
    } else {
        g_aac_out_rate = fallback_rate > 0 ? fallback_rate : 48000;
    }
    if (SUCCEEDED(cdj_mf_get_u32(chosen_out, &CDJ_MF_MT_AUDIO_CHANNELS, &out_ch)) && out_ch > 0) {
        g_aac_out_channels = (int32_t)out_ch;
    } else {
        g_aac_out_channels = fallback_ch > 0 ? fallback_ch : 2;
    }

    HRESULT hr = ((HRESULT (STDMETHODCALLTYPE *)(CdjComObj *, DWORD, CdjComObj *, DWORD))mft->vtbl[16])(mft, 0, chosen_out, 0);
    cdj_com_release(chosen_out);
    return SUCCEEDED(hr) ? 1 : 0;
}

int32_t cdj_mf_aac_flush(void) {
    if (!g_aac_mft) return 0;
    ((HRESULT (STDMETHODCALLTYPE *)(CdjComObj *, ULONG, ULONG_PTR))g_aac_mft->vtbl[23])(g_aac_mft, CDJ_MFT_MSG_COMMAND_FLUSH, 0);
    return 1;
}

void cdj_mf_aac_close(void) {
    if (g_aac_mft) {
        cdj_com_release(g_aac_mft);
        g_aac_mft = NULL;
    }
    g_aac_out_rate = 48000;
    g_aac_out_channels = 2;
    if (g_aac_mf_started && g_MFShutdown) {
        g_MFShutdown();
        g_aac_mf_started = 0;
    }
    if (g_aac_com_inited) {
        CoUninitialize();
        g_aac_com_inited = 0;
    }
}

int32_t cdj_mf_aac_open(int32_t sample_rate, int32_t channels, const uint8_t *asc, int32_t asc_len) {
    cdj_mf_aac_close();
    if (!cdj_mf_load_dlls()) return 0;
    if (sample_rate <= 0) sample_rate = 44100;
    if (channels <= 0) channels = 2;

    HRESULT chr = CoInitializeEx(NULL, COINIT_MULTITHREADED);
    if (SUCCEEDED(chr)) {
        g_aac_com_inited = 1;
    }

    HRESULT hr = g_MFStartup(CDJ_MF_VERSION, CDJ_MF_STARTUP_NOSOCKET);
    if (FAILED(hr)) {
        cdj_mf_aac_close();
        return 0;
    }
    g_aac_mf_started = 1;

    CdjComObj *mft = NULL;
    hr = CoCreateInstance(&CDJ_CLSID_CMSAACDecMFT, NULL, CLSCTX_INPROC_SERVER, &CDJ_IID_IMFTransform, (void **)&mft);
    if (FAILED(hr) || !mft) {
        cdj_mf_aac_close();
        return 0;
    }
    g_aac_mft = mft;

    CdjComObj *in_type = NULL;
    hr = ((HRESULT (STDMETHODCALLTYPE *)(CdjComObj *, DWORD, DWORD, CdjComObj **))mft->vtbl[13])(mft, 0, 0, &in_type);
    if (FAILED(hr) || !in_type) {
        hr = g_MFCreateMediaType(&in_type);
        if (FAILED(hr) || !in_type) {
            cdj_mf_aac_close();
            return 0;
        }
    }

    if (FAILED(cdj_mf_set_guid(in_type, &CDJ_MF_MT_MAJOR_TYPE, &CDJ_MF_MEDIATYPE_AUDIO)) ||
        FAILED(cdj_mf_set_guid(in_type, &CDJ_MF_MT_SUBTYPE, &CDJ_MF_AUDIO_FORMAT_AAC)) ||
        FAILED(cdj_mf_set_u32(in_type, &CDJ_MF_MT_AUDIO_SR, (UINT32)sample_rate)) ||
        FAILED(cdj_mf_set_u32(in_type, &CDJ_MF_MT_AUDIO_CHANNELS, (UINT32)channels)) ||
        FAILED(cdj_mf_set_u32(in_type, &CDJ_MF_MT_AAC_PAYLOAD_TYPE, 0))) {
        cdj_com_release(in_type);
        cdj_mf_aac_close();
        return 0;
    }

    // 12-byte HEAACWAVEINFO prefix + AudioSpecificConfig
    int32_t ud_len = 12 + (asc && asc_len > 0 ? asc_len : 0);
    uint8_t *ud = (uint8_t *)calloc((size_t)ud_len, 1);
    if (!ud) {
        cdj_com_release(in_type);
        cdj_mf_aac_close();
        return 0;
    }
    ud[2] = 0xFE; // wAudioProfileLevelIndication unspecified
    if (asc && asc_len > 0) {
        memcpy(ud + 12, asc, (size_t)asc_len);
    }
    cdj_mf_set_blob(in_type, &CDJ_MF_MT_USER_DATA, ud, (UINT32)ud_len);
    free(ud);

    hr = ((HRESULT (STDMETHODCALLTYPE *)(CdjComObj *, DWORD, CdjComObj *, DWORD))mft->vtbl[15])(mft, 0, in_type, 0);
    if (FAILED(hr)) {
        // Fallback: MFAudioFormat_RAW_AAC1 + raw ASC
        cdj_mf_set_guid(in_type, &CDJ_MF_MT_SUBTYPE, &CDJ_MF_AUDIO_FORMAT_RAWAAC);
        if (asc && asc_len > 0) {
            cdj_mf_set_blob(in_type, &CDJ_MF_MT_USER_DATA, asc, (UINT32)asc_len);
        }
        hr = ((HRESULT (STDMETHODCALLTYPE *)(CdjComObj *, DWORD, CdjComObj *, DWORD))mft->vtbl[15])(mft, 0, in_type, 0);
    }
    cdj_com_release(in_type);
    if (FAILED(hr)) {
        cdj_mf_aac_close();
        return 0;
    }

    // Prefer IEEE Float output, else PCM16, and record negotiated rate/channels.
    if (!cdj_mf_aac_pick_output_type(mft, sample_rate, channels)) {
        cdj_mf_aac_close();
        return 0;
    }

    ((HRESULT (STDMETHODCALLTYPE *)(CdjComObj *, ULONG, ULONG_PTR))mft->vtbl[23])(mft, CDJ_MFT_MSG_BEGIN_STREAMING, 0);
    return 1;
}

int32_t cdj_mf_aac_decode_f32(const uint8_t *frame, int32_t frame_len, float *out_pcm, int32_t out_cap_floats) {
    if (!g_aac_mft || !frame || frame_len <= 0 || !out_pcm || out_cap_floats <= 0) return -1;

    CdjComObj *buf = NULL;
    HRESULT hr = g_MFCreateMemoryBuffer((DWORD)frame_len, &buf);
    if (FAILED(hr) || !buf) return -1;

    BYTE *dst = NULL;
    hr = ((HRESULT (STDMETHODCALLTYPE *)(CdjComObj *, BYTE **, DWORD *, DWORD *))buf->vtbl[3])(buf, &dst, NULL, NULL);
    if (FAILED(hr) || !dst) {
        cdj_com_release(buf);
        return -1;
    }
    memcpy(dst, frame, (size_t)frame_len);
    ((HRESULT (STDMETHODCALLTYPE *)(CdjComObj *))buf->vtbl[4])(buf);
    ((HRESULT (STDMETHODCALLTYPE *)(CdjComObj *, DWORD))buf->vtbl[6])(buf, (DWORD)frame_len);

    CdjComObj *in_sample = NULL;
    hr = g_MFCreateSample(&in_sample);
    if (FAILED(hr) || !in_sample) {
        cdj_com_release(buf);
        return -1;
    }
    ((HRESULT (STDMETHODCALLTYPE *)(CdjComObj *, CdjComObj *))in_sample->vtbl[42])(in_sample, buf);
    cdj_com_release(buf);

    hr = ((HRESULT (STDMETHODCALLTYPE *)(CdjComObj *, DWORD, CdjComObj *, DWORD))g_aac_mft->vtbl[24])(g_aac_mft, 0, in_sample, 0);
    cdj_com_release(in_sample);
    if (FAILED(hr)) return -1;

    int32_t written = 0;
    for (;;) {
        CdjComObj *out_sample = NULL;
        if (FAILED(g_MFCreateSample(&out_sample)) || !out_sample) break;
        CdjComObj *out_buf = NULL;
        if (FAILED(g_MFCreateMemoryBuffer(65536, &out_buf)) || !out_buf) {
            cdj_com_release(out_sample);
            break;
        }
        ((HRESULT (STDMETHODCALLTYPE *)(CdjComObj *, CdjComObj *))out_sample->vtbl[42])(out_sample, out_buf);
        cdj_com_release(out_buf);

        CdjMftOutputDataBuffer odb;
        memset(&odb, 0, sizeof(odb));
        odb.pSample = out_sample;
        DWORD status = 0;
        hr = ((HRESULT (STDMETHODCALLTYPE *)(CdjComObj *, DWORD, DWORD, CdjMftOutputDataBuffer *, DWORD *))g_aac_mft->vtbl[25])(g_aac_mft, 0, 1, &odb, &status);
        if ((uint32_t)hr == CDJ_MF_E_TRANSFORM_STREAM_CHANGE) {
            cdj_com_release(out_sample);
            if (!cdj_mf_aac_pick_output_type(g_aac_mft, g_aac_out_rate, g_aac_out_channels)) {
                break;
            }
            continue;
        }
        if ((uint32_t)hr == CDJ_MF_E_TRANSFORM_NEED_MORE_INPUT || FAILED(hr)) {
            cdj_com_release(out_sample);
            break;
        }

        CdjComObj *contig = NULL;
        if (SUCCEEDED(((HRESULT (STDMETHODCALLTYPE *)(CdjComObj *, CdjComObj **))out_sample->vtbl[41])(out_sample, &contig)) && contig) {
            BYTE *pdata = NULL;
            DWORD cur_len = 0;
            if (SUCCEEDED(((HRESULT (STDMETHODCALLTYPE *)(CdjComObj *, BYTE **, DWORD *, DWORD *))contig->vtbl[3])(contig, &pdata, NULL, &cur_len)) && pdata && cur_len > 0) {
                if (g_aac_out_float) {
                    int32_t n = (int32_t)(cur_len / 4);
                    if (n > out_cap_floats - written) n = out_cap_floats - written;
                    if (n > 0) {
                        memcpy(out_pcm + written, pdata, (size_t)n * sizeof(float));
                        written += n;
                    }
                } else {
                    const int16_t *s16 = (const int16_t *)pdata;
                    int32_t n = (int32_t)(cur_len / 2);
                    if (n > out_cap_floats - written) n = out_cap_floats - written;
                    for (int32_t i = 0; i < n; i++) {
                        out_pcm[written + i] = (float)s16[i] / 32768.0f;
                    }
                    written += n;
                }
                ((HRESULT (STDMETHODCALLTYPE *)(CdjComObj *))contig->vtbl[4])(contig);
            }
            cdj_com_release(contig);
        }
        cdj_com_release(out_sample);
        if (written >= out_cap_floats) break;
    }
    return written;
}

// IMFSourceReader local file decoder (decodes MP4/M4A/AAC, MP3, WAV, FLAC, Opus -> 48kHz stereo f32)
static CdjComObj *g_sr = NULL;
static int g_sr_mf_started = 0;
static int g_sr_com_inited = 0;
static int g_sr_is_float = 1;
static int g_sr_channels = 2;
static int g_sr_rate = 48000;
static int g_sr_eof = 0;
static float *g_sr_pending = NULL;
static int32_t g_sr_pending_len = 0;
static int32_t g_sr_pending_pos = 0;
static int32_t g_sr_pending_cap = 0;

typedef struct CdjPropVariant {
    uint16_t vt;
    uint16_t r1;
    uint16_t r2;
    uint16_t r3;
    int64_t hval;
    int64_t pad;
} CdjPropVariant;

static const GUID CDJ_GUID_NULL = {0, 0, 0, {0, 0, 0, 0, 0, 0, 0, 0}};

int32_t cdj_mf_reader_seek_ms(int64_t pos_ms) {
    if (!g_sr) return 0;
    if (pos_ms < 0) pos_ms = 0;
    CdjPropVariant pv;
    memset(&pv, 0, sizeof(pv));
    pv.vt = 20; // VT_I8
    pv.hval = pos_ms * 10000LL;
    // Verified in Windows SDK 10.0.26100.0 mfreadwrite.h: IMFSourceReader::SetCurrentPosition is vtbl[8].
    // (vtbl[5]=GetNativeMediaType, [6]=GetCurrentMediaType, [7]=SetCurrentMediaType, [8]=SetCurrentPosition, [9]=ReadSample)
    HRESULT hr = ((HRESULT (STDMETHODCALLTYPE *)(CdjComObj *, const GUID *, const void *))g_sr->vtbl[8])(g_sr, &CDJ_GUID_NULL, &pv);
    if (SUCCEEDED(hr)) {
        g_sr_pending_pos = 0;
        g_sr_pending_len = 0;
        g_sr_eof = 0;
        return 1;
    }
    return 0;
}

void cdj_mf_reader_close(void) {
    if (g_sr) {
        cdj_com_release(g_sr);
        g_sr = NULL;
    }
    if (g_sr_mf_started && g_MFShutdown) {
        g_MFShutdown();
        g_sr_mf_started = 0;
    }
    if (g_sr_com_inited) {
        CoUninitialize();
        g_sr_com_inited = 0;
    }
    if (g_sr_pending) {
        free(g_sr_pending);
        g_sr_pending = NULL;
    }
    g_sr_pending_len = 0;
    g_sr_pending_pos = 0;
    g_sr_pending_cap = 0;
    g_sr_eof = 0;
}

static void cdj_sr_refresh_media_type(CdjComObj *sr) {
    g_sr_is_float = 1;
    g_sr_channels = 2;
    g_sr_rate = 48000;
    CdjComObj *cur_mt = NULL;
    if (SUCCEEDED(((HRESULT (STDMETHODCALLTYPE *)(CdjComObj *, DWORD, CdjComObj **))sr->vtbl[6])(sr, CDJ_MF_SR_FIRST_AUDIO_STREAM, &cur_mt)) && cur_mt) {
        GUID sub;
        UINT32 ch = 0, rate = 0;
        if (SUCCEEDED(cdj_mf_get_guid(cur_mt, &CDJ_MF_MT_SUBTYPE, &sub))) {
            g_sr_is_float = cdj_guid_eq(&sub, &CDJ_MF_AUDIO_FORMAT_FLOAT) ? 1 : 0;
        }
        if (SUCCEEDED(cdj_mf_get_u32(cur_mt, &CDJ_MF_MT_AUDIO_CHANNELS, &ch)) && ch > 0) {
            g_sr_channels = (int)ch;
        }
        if (SUCCEEDED(cdj_mf_get_u32(cur_mt, &CDJ_MF_MT_AUDIO_SR, &rate)) && rate > 0) {
            g_sr_rate = (int)rate;
        }
        cdj_com_release(cur_mt);
    }
}

int32_t cdj_mf_reader_open(const char *path_utf8) {
    cdj_mf_reader_close();
    if (!path_utf8 || !path_utf8[0]) return 0;
    if (!cdj_mf_load_dlls() || !g_MFCreateSourceReaderFromURL) return 0;

    int wlen = MultiByteToWideChar(CP_UTF8, 0, path_utf8, -1, NULL, 0);
    if (wlen <= 0 || wlen > 4096) return 0;
    WCHAR *wpath = (WCHAR *)malloc((size_t)wlen * sizeof(WCHAR));
    if (!wpath) return 0;
    MultiByteToWideChar(CP_UTF8, 0, path_utf8, -1, wpath, wlen);

    HRESULT chr = CoInitializeEx(NULL, COINIT_MULTITHREADED);
    if (SUCCEEDED(chr)) g_sr_com_inited = 1;

    HRESULT hr = g_MFStartup(CDJ_MF_VERSION, CDJ_MF_STARTUP_NOSOCKET);
    if (FAILED(hr)) {
        free(wpath);
        cdj_mf_reader_close();
        return 0;
    }
    g_sr_mf_started = 1;

    CdjComObj *sr = NULL;
    hr = g_MFCreateSourceReaderFromURL(wpath, NULL, &sr);
    free(wpath);
    if (FAILED(hr) || !sr) {
        cdj_mf_reader_close();
        return 0;
    }
    g_sr = sr;

    // Select only the first audio stream (ignore any video stream in MP4/WebM).
    ((HRESULT (STDMETHODCALLTYPE *)(CdjComObj *, DWORD, BOOL))sr->vtbl[4])(sr, CDJ_MF_SR_ALL_STREAMS, FALSE);
    ((HRESULT (STDMETHODCALLTYPE *)(CdjComObj *, DWORD, BOOL))sr->vtbl[4])(sr, CDJ_MF_SR_FIRST_AUDIO_STREAM, TRUE);

    // Prefer 48 kHz stereo float, then unconstrained float, then unconstrained PCM16.
    // Unconstrained requests let native decoders emit their source rate/channels,
    // which cdj_mf_reader_read_f32 resamples to 48 kHz stereo float32 cleanly.
    CdjComObj *mt = NULL;
    if (SUCCEEDED(g_MFCreateMediaType(&mt)) && mt) {
        cdj_mf_set_guid(mt, &CDJ_MF_MT_MAJOR_TYPE, &CDJ_MF_MEDIATYPE_AUDIO);
        cdj_mf_set_guid(mt, &CDJ_MF_MT_SUBTYPE, &CDJ_MF_AUDIO_FORMAT_FLOAT);
        cdj_mf_set_u32(mt, &CDJ_MF_MT_AUDIO_SR, 48000);
        cdj_mf_set_u32(mt, &CDJ_MF_MT_AUDIO_CHANNELS, 2);
        cdj_mf_set_u32(mt, &CDJ_MF_MT_AUDIO_BPS, 32);
        hr = ((HRESULT (STDMETHODCALLTYPE *)(CdjComObj *, DWORD, DWORD *, CdjComObj *))sr->vtbl[7])(sr, CDJ_MF_SR_FIRST_AUDIO_STREAM, NULL, mt);
        cdj_com_release(mt);
        if (FAILED(hr) && SUCCEEDED(g_MFCreateMediaType(&mt)) && mt) {
            cdj_mf_set_guid(mt, &CDJ_MF_MT_MAJOR_TYPE, &CDJ_MF_MEDIATYPE_AUDIO);
            cdj_mf_set_guid(mt, &CDJ_MF_MT_SUBTYPE, &CDJ_MF_AUDIO_FORMAT_FLOAT);
            hr = ((HRESULT (STDMETHODCALLTYPE *)(CdjComObj *, DWORD, DWORD *, CdjComObj *))sr->vtbl[7])(sr, CDJ_MF_SR_FIRST_AUDIO_STREAM, NULL, mt);
            if (FAILED(hr)) {
                cdj_mf_set_guid(mt, &CDJ_MF_MT_SUBTYPE, &CDJ_MF_AUDIO_FORMAT_PCM);
                hr = ((HRESULT (STDMETHODCALLTYPE *)(CdjComObj *, DWORD, DWORD *, CdjComObj *))sr->vtbl[7])(sr, CDJ_MF_SR_FIRST_AUDIO_STREAM, NULL, mt);
            }
            cdj_com_release(mt);
        }
        if (FAILED(hr)) {
            cdj_mf_reader_close();
            return 0;
        }
    }

    cdj_sr_refresh_media_type(sr);
    return 1;
}

static void cdj_sr_push_pending(const float *stereo, int32_t count) {
    if (count <= 0) return;
    if (g_sr_pending_pos > 0 && g_sr_pending_pos == g_sr_pending_len) {
        g_sr_pending_pos = 0;
        g_sr_pending_len = 0;
    }
    int32_t need = g_sr_pending_len + count;
    if (need > g_sr_pending_cap) {
        int32_t new_cap = g_sr_pending_cap ? g_sr_pending_cap * 2 : 16384;
        while (new_cap < need) new_cap *= 2;
        float *nb = (float *)realloc(g_sr_pending, (size_t)new_cap * sizeof(float));
        if (!nb) return;
        g_sr_pending = nb;
        g_sr_pending_cap = new_cap;
    }
    memcpy(g_sr_pending + g_sr_pending_len, stereo, (size_t)count * sizeof(float));
    g_sr_pending_len += count;
}

int32_t cdj_mf_reader_read_f32(float *out_pcm, int32_t out_cap_floats) {
    if (!g_sr || !out_pcm || out_cap_floats <= 0) return -1;

    while (g_sr_pending_pos >= g_sr_pending_len && !g_sr_eof) {
        DWORD actual_idx = 0;
        DWORD flags = 0;
        LONGLONG ts = 0;
        CdjComObj *sample = NULL;
        HRESULT hr = ((HRESULT (STDMETHODCALLTYPE *)(CdjComObj *, DWORD, DWORD, DWORD *, DWORD *, LONGLONG *, CdjComObj **))g_sr->vtbl[9])(
            g_sr, CDJ_MF_SR_FIRST_AUDIO_STREAM, 0, &actual_idx, &flags, &ts, &sample);
        if (FAILED(hr)) return -1;
        if (flags & CDJ_MF_SRF_CURRENTMEDIATYPECHANGED) {
            cdj_sr_refresh_media_type(g_sr);
        }
        if (flags & CDJ_MF_SRF_ENDOFSTREAM) {
            g_sr_eof = 1;
        }
        if (!sample) continue;

        CdjComObj *contig = NULL;
        if (SUCCEEDED(((HRESULT (STDMETHODCALLTYPE *)(CdjComObj *, CdjComObj **))sample->vtbl[41])(sample, &contig)) && contig) {
            BYTE *pdata = NULL;
            DWORD cur_len = 0;
            if (SUCCEEDED(((HRESULT (STDMETHODCALLTYPE *)(CdjComObj *, BYTE **, DWORD *, DWORD *))contig->vtbl[3])(contig, &pdata, NULL, &cur_len)) && pdata && cur_len > 0) {
                int ch = g_sr_channels > 0 ? g_sr_channels : 2;
                int bps = g_sr_is_float ? 4 : 2;
                int frames = (int)(cur_len / (DWORD)(ch * bps));
                if (frames > 0) {
                    float *tmp = (float *)malloc((size_t)frames * 2 * sizeof(float));
                    if (tmp) {
                        for (int f = 0; f < frames; f++) {
                            float l = 0.0f, r = 0.0f;
                            if (g_sr_is_float) {
                                const float *pf = (const float *)pdata;
                                l = pf[f * ch];
                                r = (ch >= 2) ? pf[f * ch + 1] : l;
                            } else {
                                const int16_t *ps = (const int16_t *)pdata;
                                l = (float)ps[f * ch] / 32768.0f;
                                r = (ch >= 2) ? (float)ps[f * ch + 1] / 32768.0f : l;
                            }
                            tmp[f * 2] = l;
                            tmp[f * 2 + 1] = r;
                        }
                        if (g_sr_rate != 48000 && g_sr_rate > 0) {
                            int dst_frames = (int)(((int64_t)frames * 48000) / g_sr_rate);
                            if (dst_frames > 0) {
                                float *rs = (float *)malloc((size_t)dst_frames * 2 * sizeof(float));
                                if (rs) {
                                    double ratio = (double)g_sr_rate / 48000.0;
                                    for (int i = 0; i < dst_frames; i++) {
                                        double pos = (double)i * ratio;
                                        int idx = (int)pos;
                                        float frac = (float)(pos - (double)idx);
                                        if (idx >= frames - 1) {
                                            rs[i * 2] = tmp[(frames - 1) * 2];
                                            rs[i * 2 + 1] = tmp[(frames - 1) * 2 + 1];
                                        } else {
                                            rs[i * 2] = tmp[idx * 2] * (1.0f - frac) + tmp[(idx + 1) * 2] * frac;
                                            rs[i * 2 + 1] = tmp[idx * 2 + 1] * (1.0f - frac) + tmp[(idx + 1) * 2 + 1] * frac;
                                        }
                                    }
                                    cdj_sr_push_pending(rs, dst_frames * 2);
                                    free(rs);
                                }
                            }
                        } else {
                            cdj_sr_push_pending(tmp, frames * 2);
                        }
                        free(tmp);
                    }
                }
                ((HRESULT (STDMETHODCALLTYPE *)(CdjComObj *))contig->vtbl[4])(contig);
            }
            cdj_com_release(contig);
        }
        cdj_com_release(sample);
    }

    int32_t avail = g_sr_pending_len - g_sr_pending_pos;
    if (avail <= 0) return 0;
    int32_t take = avail < out_cap_floats ? avail : out_cap_floats;
    take &= ~1; // keep stereo frames aligned
    if (take <= 0) return 0;
    memcpy(out_pcm, g_sr_pending + g_sr_pending_pos, (size_t)take * sizeof(float));
    g_sr_pending_pos += take;
    if (g_sr_pending_pos >= g_sr_pending_len) {
        g_sr_pending_pos = 0;
        g_sr_pending_len = 0;
    }
    return take;
}

// =========================================================================
// Windows Shell Helpers
// =========================================================================

static HANDLE g_single_mutex = NULL;

int32_t cdj_win_single_instance_acquire(const char *name) {
    if (g_single_mutex) return 1;
    HANDLE h = CreateMutexA(NULL, TRUE, (name && name[0]) ? name : "Local\\CrowdDJ-Blood-SingleInstance");
    if (!h) return 1;
    if (GetLastError() == ERROR_ALREADY_EXISTS) {
        CloseHandle(h);
        return 0;
    }
    g_single_mutex = h;
    return 1;
}

int32_t cdj_win_single_instance_release(void) {
    if (g_single_mutex) {
        CloseHandle(g_single_mutex);
        g_single_mutex = NULL;
    }
    return 1;
}

static DWORD WINAPI cdj_exit_watchdog_thread(LPVOID param) {
    DWORD ms = (DWORD)(uintptr_t)param;
    Sleep(ms);
    ExitProcess(0);
    return 0;
}

int32_t cdj_win_arm_exit_watchdog(int32_t timeout_ms) {
    int32_t ms = timeout_ms;
    if (ms < 500) ms = 500;
    if (ms > 15000) ms = 15000;
    HANDLE h = CreateThread(NULL, 0, cdj_exit_watchdog_thread, (LPVOID)(uintptr_t)(DWORD)ms, 0, NULL);
    if (!h) return 0;
    CloseHandle(h);
    return 1;
}

int32_t cdj_win_clipboard_set(const char *utf8, int32_t len) {
    if (!utf8 || len < 0) return 0;
    int wlen = MultiByteToWideChar(CP_UTF8, 0, utf8, len, NULL, 0);
    if (wlen < 0) return 0;
    SIZE_T bytes = (SIZE_T)(wlen + 1) * sizeof(WCHAR);
    HGLOBAL hmem = GlobalAlloc(GMEM_MOVEABLE, bytes);
    if (!hmem) return 0;
    WCHAR *dst = (WCHAR *)GlobalLock(hmem);
    if (!dst) { GlobalFree(hmem); return 0; }
    if (wlen > 0) {
        MultiByteToWideChar(CP_UTF8, 0, utf8, len, dst, wlen);
    }
    dst[wlen] = L'\0';
    GlobalUnlock(hmem);
    if (!OpenClipboard(NULL)) { GlobalFree(hmem); return 0; }
    EmptyClipboard();
    if (!SetClipboardData(CF_UNICODETEXT, hmem)) {
        CloseClipboard();
        GlobalFree(hmem);
        return 0;
    }
    CloseClipboard();
    return 1;
}

int32_t cdj_win_open_url(const char *utf8, int32_t len) {
    if (!utf8 || len <= 0) return 0;
    int is_http = (len > 7 && strncmp(utf8, "http://", 7) == 0);
    int is_https = (len > 8 && strncmp(utf8, "https://", 8) == 0);
    if (!is_http && !is_https) return 0;
    int wlen = MultiByteToWideChar(CP_UTF8, 0, utf8, len, NULL, 0);
    if (wlen <= 0 || wlen > 4096) return 0;
    WCHAR *wurl = (WCHAR *)HeapAlloc(GetProcessHeap(), 0, (SIZE_T)(wlen + 1) * sizeof(WCHAR));
    if (!wurl) return 0;
    MultiByteToWideChar(CP_UTF8, 0, utf8, len, wurl, wlen);
    wurl[wlen] = L'\0';
    HINSTANCE r = ShellExecuteW(NULL, L"open", wurl, NULL, NULL, SW_SHOWNORMAL);
    HeapFree(GetProcessHeap(), 0, wurl);
    return ((intptr_t)r > 32) ? 1 : 0;
}

int32_t cdj_win_pick_audio_file(uint8_t *out_utf8, int32_t out_cap) {
    if (!out_utf8 || out_cap <= 0) return 0;
    WCHAR wfile[4096];
    wfile[0] = L'\0';
    OPENFILENAMEW ofn;
    memset(&ofn, 0, sizeof(ofn));
    ofn.lStructSize = sizeof(ofn);
    ofn.lpstrFilter = L"Audio Files\0*.mp3;*.m4a;*.mp4;*.wav;*.flac;*.ogg;*.opus;*.webm;*.aac\0All Files\0*.*\0\0";
    ofn.lpstrFile = wfile;
    ofn.nMaxFile = 4096;
    ofn.Flags = OFN_FILEMUSTEXIST | OFN_PATHMUSTEXIST | OFN_NOCHANGEDIR;
    if (!GetOpenFileNameW(&ofn)) {
        return 0;
    }
    int n = WideCharToMultiByte(CP_UTF8, 0, wfile, -1, (char *)out_utf8, out_cap, NULL, NULL);
    if (n <= 1) return 0;
    return n - 1;
}

int32_t cdj_open_url(const char *utf8, int32_t len) {
    return cdj_win_open_url(utf8, len);
}

int32_t cdj_clipboard_set(const char *utf8, int32_t len) {
    return cdj_win_clipboard_set(utf8, len);
}

#elif defined(__APPLE__)
// =========================================================================
// macOS native backends:
//   - CoreAudio / AudioQueue 48 kHz stereo float32 output + device enum
//   - AudioToolbox AudioConverter AAC decoder
//   - AudioToolbox ExtAudioFile local file reader & seek
//   - Shell helpers (open, pbcopy, osascript file picker, flock, watchdog)
// =========================================================================

#include <AudioToolbox/AudioToolbox.h>
#include <CoreAudio/CoreAudio.h>
#include <CoreFoundation/CoreFoundation.h>
#include <ctype.h>
#include <dlfcn.h>
#include <errno.h>
#include <fcntl.h>
#include <pthread.h>
#include <sys/file.h>
#include <sys/wait.h>
#include <time.h>
#include <unistd.h>

#ifdef kAudioObjectPropertyElementMain
#define CDJ_AUDIO_ELEM_MAIN kAudioObjectPropertyElementMain
#else
#define CDJ_AUDIO_ELEM_MAIN kAudioObjectPropertyElementMaster
#endif

static int cdj_mac_str_eq_ci(const char *a, const char *b) {
    if (!a || !b) return 0;
    while (*a && *b) {
        if (tolower((unsigned char)*a) != tolower((unsigned char)*b)) return 0;
        a++;
        b++;
    }
    return (*a == '\0' && *b == '\0') ? 1 : 0;
}

static int cdj_mac_str_contains_ci(const char *hay, const char *needle) {
    if (!hay || !needle || !needle[0]) return 1;
    size_t nlen = strlen(needle);
    for (const char *p = hay; *p; p++) {
        size_t i = 0;
        while (i < nlen && p[i] && tolower((unsigned char)p[i]) == tolower((unsigned char)needle[i])) {
            i++;
        }
        if (i == nlen) return 1;
    }
    return 0;
}

static int32_t cdj_mac_copy_cstr(const char *src, uint8_t *dst, int32_t cap) {
    if (!src || !dst || cap <= 0) return 0;
    size_t len = strlen(src);
    if (len > (size_t)cap) len = (size_t)cap;
    if (len > 0) memcpy(dst, src, len);
    return (int32_t)len;
}

static int32_t cdj_mac_copy_cstr_nul(const char *src, uint8_t *dst, int32_t cap) {
    if (!dst || cap <= 0) return 0;
    if (!src) {
        dst[0] = '\0';
        return 0;
    }
    size_t len = strlen(src);
    if (len >= (size_t)cap) len = (size_t)(cap - 1);
    if (len > 0) memcpy(dst, src, len);
    dst[len] = '\0';
    return (int32_t)len;
}

// ---------- CoreAudio HAL output device enumeration ----------

typedef struct CdjMacDev {
    AudioDeviceID id;
    char name[256];
    char uid[256];
} CdjMacDev;

static pthread_mutex_t g_mac_dev_mu = PTHREAD_MUTEX_INITIALIZER;
static CdjMacDev *g_mac_devs = NULL;
static int32_t g_mac_dev_count = 0;

static void cdj_mac_refresh_devices_locked(void) {
    free(g_mac_devs);
    g_mac_devs = NULL;
    g_mac_dev_count = 0;

    AudioObjectPropertyAddress devs_addr = {
        kAudioHardwarePropertyDevices,
        kAudioObjectPropertyScopeGlobal,
        CDJ_AUDIO_ELEM_MAIN
    };
    UInt32 data_sz = 0;
    if (AudioObjectGetPropertyDataSize(kAudioObjectSystemObject, &devs_addr, 0, NULL, &data_sz) != noErr || data_sz == 0) {
        return;
    }
    UInt32 n_ids = data_sz / (UInt32)sizeof(AudioDeviceID);
    AudioDeviceID *ids = (AudioDeviceID *)malloc(data_sz);
    if (!ids) return;
    if (AudioObjectGetPropertyData(kAudioObjectSystemObject, &devs_addr, 0, NULL, &data_sz, ids) != noErr) {
        free(ids);
        return;
    }

    CdjMacDev *list = (CdjMacDev *)calloc(n_ids, sizeof(CdjMacDev));
    if (!list) {
        free(ids);
        return;
    }

    int32_t count = 0;
    for (UInt32 i = 0; i < n_ids; i++) {
        AudioObjectPropertyAddress cfg_addr = {
            kAudioDevicePropertyStreamConfiguration,
            kAudioDevicePropertyScopeOutput,
            CDJ_AUDIO_ELEM_MAIN
        };
        UInt32 cfg_sz = 0;
        if (AudioObjectGetPropertyDataSize(ids[i], &cfg_addr, 0, NULL, &cfg_sz) != noErr || cfg_sz < sizeof(AudioBufferList)) {
            continue;
        }
        AudioBufferList *abl = (AudioBufferList *)malloc(cfg_sz);
        if (!abl) continue;
        UInt32 out_ch = 0;
        if (AudioObjectGetPropertyData(ids[i], &cfg_addr, 0, NULL, &cfg_sz, abl) == noErr) {
            for (UInt32 b = 0; b < abl->mNumberBuffers; b++) {
                out_ch += abl->mBuffers[b].mNumberChannels;
            }
        }
        free(abl);
        if (out_ch == 0) continue;

        char name[256];
        char uid[256];
        name[0] = '\0';
        uid[0] = '\0';

        CFStringRef cf_name = NULL;
        UInt32 prop_sz = (UInt32)sizeof(cf_name);
        AudioObjectPropertyAddress name_addr = {
            kAudioDevicePropertyDeviceNameCFString,
            kAudioObjectPropertyScopeGlobal,
            CDJ_AUDIO_ELEM_MAIN
        };
        if (AudioObjectGetPropertyData(ids[i], &name_addr, 0, NULL, &prop_sz, &cf_name) == noErr && cf_name) {
            CFStringGetCString(cf_name, name, (CFIndex)sizeof(name), kCFStringEncodingUTF8);
            CFRelease(cf_name);
        }

        CFStringRef cf_uid = NULL;
        prop_sz = (UInt32)sizeof(cf_uid);
        AudioObjectPropertyAddress uid_addr = {
            kAudioDevicePropertyDeviceUID,
            kAudioObjectPropertyScopeGlobal,
            CDJ_AUDIO_ELEM_MAIN
        };
        if (AudioObjectGetPropertyData(ids[i], &uid_addr, 0, NULL, &prop_sz, &cf_uid) == noErr && cf_uid) {
            CFStringGetCString(cf_uid, uid, (CFIndex)sizeof(uid), kCFStringEncodingUTF8);
            CFRelease(cf_uid);
        }

        if (name[0]) {
            list[count].id = ids[i];
            snprintf(list[count].name, sizeof(list[count].name), "%s", name);
            snprintf(list[count].uid, sizeof(list[count].uid), "%s", uid);
            count++;
        }
    }

    free(ids);
    g_mac_devs = list;
    g_mac_dev_count = count;
}

static int cdj_mac_find_device(const char *req_name, char *out_name, size_t out_name_cap, char *out_uid, size_t out_uid_cap) {
    out_name[0] = '\0';
    out_uid[0] = '\0';
    if (!req_name || !req_name[0] || cdj_mac_str_eq_ci(req_name, "Default Audio Device")) {
        return 0;
    }
    int found = 0;
    pthread_mutex_lock(&g_mac_dev_mu);
    cdj_mac_refresh_devices_locked();
    // Pass 1: exact case-insensitive match on name or UID.
    for (int32_t i = 0; i < g_mac_dev_count; i++) {
        if (cdj_mac_str_eq_ci(g_mac_devs[i].name, req_name) || cdj_mac_str_eq_ci(g_mac_devs[i].uid, req_name)) {
            snprintf(out_name, out_name_cap, "%s", g_mac_devs[i].name);
            snprintf(out_uid, out_uid_cap, "%s", g_mac_devs[i].uid);
            found = 1;
            break;
        }
    }
    // Pass 2: bidirectional case-insensitive substring match.
    if (!found) {
        for (int32_t i = 0; i < g_mac_dev_count; i++) {
            size_t nlen = strlen(g_mac_devs[i].name);
            if (cdj_mac_str_contains_ci(g_mac_devs[i].name, req_name) ||
                (nlen >= 8 && cdj_mac_str_contains_ci(req_name, g_mac_devs[i].name))) {
                snprintf(out_name, out_name_cap, "%s", g_mac_devs[i].name);
                snprintf(out_uid, out_uid_cap, "%s", g_mac_devs[i].uid);
                found = 1;
                break;
            }
        }
    }
    pthread_mutex_unlock(&g_mac_dev_mu);
    return found;
}

// ---------- AudioQueue 48 kHz stereo float32 output ----------

#define CDJ_MAC_AQ_SLOTS 6
#define CDJ_MAC_AQ_BUF_BYTES 16384u

typedef struct CdjMacAq {
    AudioQueueRef queue;
    AudioQueueBufferRef bufs[CDJ_MAC_AQ_SLOTS];
    int in_use[CDJ_MAC_AQ_SLOTS];
    int in_flight;
    int next_slot;
    int abort;
    int32_t sample_rate;
    pthread_mutex_t mu;
    pthread_cond_t cv;
} CdjMacAq;

static CdjMacAq g_mac_aq = {
    NULL, {NULL, NULL, NULL, NULL, NULL, NULL}, {0, 0, 0, 0, 0, 0},
    0, 0, 0, 48000, PTHREAD_MUTEX_INITIALIZER, PTHREAD_COND_INITIALIZER
};
static pthread_mutex_t g_mac_aq_life_mu = PTHREAD_MUTEX_INITIALIZER;
static char g_mac_last_err[256] = "";
static char g_mac_active_info[256] = "";

static void cdj_mac_set_err(const char *msg) {
    pthread_mutex_lock(&g_mac_aq.mu);
    snprintf(g_mac_last_err, sizeof(g_mac_last_err), "%s", msg ? msg : "");
    pthread_mutex_unlock(&g_mac_aq.mu);
}

static void cdj_mac_aq_cb(void *user_data, AudioQueueRef q, AudioQueueBufferRef buf) {
    (void)q;
    CdjMacAq *aq = (CdjMacAq *)user_data;
    pthread_mutex_lock(&aq->mu);
    for (int i = 0; i < CDJ_MAC_AQ_SLOTS; i++) {
        if (aq->bufs[i] == buf) {
            if (aq->in_use[i]) {
                aq->in_use[i] = 0;
                if (aq->in_flight > 0) aq->in_flight--;
            }
            break;
        }
    }
    pthread_cond_broadcast(&aq->cv);
    pthread_mutex_unlock(&aq->mu);
}

static void cdj_mac_aq_close_instance(CdjMacAq *aq) {
    pthread_mutex_lock(&aq->mu);
    aq->abort = 1;
    AudioQueueRef q = aq->queue;
    aq->queue = NULL;
    pthread_cond_broadcast(&aq->cv);
    pthread_mutex_unlock(&aq->mu);

    if (q) {
        AudioQueueStop(q, true);
        AudioQueueDispose(q, true);
    }

    pthread_mutex_lock(&aq->mu);
    for (int i = 0; i < CDJ_MAC_AQ_SLOTS; i++) {
        aq->bufs[i] = NULL;
        aq->in_use[i] = 0;
    }
    aq->in_flight = 0;
    aq->next_slot = 0;
    pthread_mutex_unlock(&aq->mu);
}

static int cdj_mac_aq_open_instance(
    CdjMacAq *aq,
    const char *req_name,
    int32_t sample_rate,
    char *info_buf,
    size_t info_cap,
    char *err_buf,
    size_t err_cap
) {
    if (sample_rate <= 0) sample_rate = 48000;
    AudioStreamBasicDescription asbd;
    memset(&asbd, 0, sizeof(asbd));
    asbd.mSampleRate = (Float64)sample_rate;
    asbd.mFormatID = kAudioFormatLinearPCM;
    asbd.mFormatFlags = kAudioFormatFlagIsFloat | kAudioFormatFlagIsPacked;
    asbd.mBytesPerPacket = 8;
    asbd.mFramesPerPacket = 1;
    asbd.mBytesPerFrame = 8;
    asbd.mChannelsPerFrame = 2;
    asbd.mBitsPerChannel = 32;

    AudioQueueRef q = NULL;
    OSStatus st = AudioQueueNewOutput(&asbd, cdj_mac_aq_cb, aq, NULL, NULL, 0, &q);
    if (st != noErr || !q) {
        snprintf(err_buf, err_cap, "AudioQueueNewOutput failed: osstatus=%d", (int)st);
        return 0;
    }

    char matched_name[256];
    char matched_uid[256];
    int used_custom = 0;
    int used_fallback = 0;
    if (cdj_mac_find_device(req_name, matched_name, sizeof(matched_name), matched_uid, sizeof(matched_uid)) && matched_uid[0]) {
        CFStringRef uid_cf = CFStringCreateWithCString(kCFAllocatorDefault, matched_uid, kCFStringEncodingUTF8);
        if (uid_cf) {
            OSStatus dst = AudioQueueSetProperty(q, kAudioQueueProperty_CurrentDevice, &uid_cf, (UInt32)sizeof(uid_cf));
            CFRelease(uid_cf);
            if (dst == noErr) {
                used_custom = 1;
            } else {
                used_fallback = 1;
            }
        }
    }

    for (int i = 0; i < CDJ_MAC_AQ_SLOTS; i++) {
        st = AudioQueueAllocateBuffer(q, CDJ_MAC_AQ_BUF_BYTES, &aq->bufs[i]);
        if (st != noErr || !aq->bufs[i]) {
            AudioQueueDispose(q, true);
            for (int j = 0; j < CDJ_MAC_AQ_SLOTS; j++) aq->bufs[j] = NULL;
            snprintf(err_buf, err_cap, "AudioQueueAllocateBuffer failed: osstatus=%d", (int)st);
            return 0;
        }
        aq->in_use[i] = 0;
    }

    pthread_mutex_lock(&aq->mu);
    aq->queue = q;
    aq->in_flight = 0;
    aq->next_slot = 0;
    aq->abort = 0;
    aq->sample_rate = sample_rate;
    pthread_mutex_unlock(&aq->mu);

    st = AudioQueueStart(q, NULL);
    if (st != noErr) {
        cdj_mac_aq_close_instance(aq);
        snprintf(err_buf, err_cap, "AudioQueueStart failed: osstatus=%d", (int)st);
        return 0;
    }

    if (used_custom) {
        snprintf(info_buf, info_cap, "dev=\"%s\" fmt=f32 rate=%d", matched_name, (int)sample_rate);
    } else if (used_fallback) {
        snprintf(info_buf, info_cap, "dev=CoreAudio-Default (fallback from \"%s\") fmt=f32 rate=%d", matched_name, (int)sample_rate);
    } else {
        snprintf(info_buf, info_cap, "dev=CoreAudio-Default fmt=f32 rate=%d", (int)sample_rate);
    }
    return 1;
}

static int32_t cdj_mac_aq_write_f32(CdjMacAq *aq, const float *stereo, int32_t num_floats) {
    if (!stereo || num_floats <= 0) return 0;
    const uint8_t *src = (const uint8_t *)stereo;
    size_t rem = (size_t)num_floats * sizeof(float);

    while (rem > 0) {
        pthread_mutex_lock(&aq->mu);
        while (aq->queue && !aq->abort && aq->in_use[aq->next_slot]) {
            pthread_cond_wait(&aq->cv, &aq->mu);
        }
        if (!aq->queue || aq->abort) {
            pthread_mutex_unlock(&aq->mu);
            return 0;
        }
        int slot = aq->next_slot;
        AudioQueueRef q = aq->queue;
        AudioQueueBufferRef buf = aq->bufs[slot];
        size_t take = rem < CDJ_MAC_AQ_BUF_BYTES ? rem : CDJ_MAC_AQ_BUF_BYTES;
        memcpy(buf->mAudioData, src, take);
        buf->mAudioDataByteSize = (UInt32)take;
        aq->in_use[slot] = 1;
        aq->in_flight++;
        aq->next_slot = (slot + 1) % CDJ_MAC_AQ_SLOTS;
        pthread_mutex_unlock(&aq->mu);

        OSStatus st = AudioQueueEnqueueBuffer(q, buf, 0, NULL);
        if (st != noErr) {
            pthread_mutex_lock(&aq->mu);
            if (aq->in_use[slot]) {
                aq->in_use[slot] = 0;
                if (aq->in_flight > 0) aq->in_flight--;
            }
            pthread_cond_broadcast(&aq->cv);
            pthread_mutex_unlock(&aq->mu);
            return 0;
        }
        src += take;
        rem -= take;
    }
    return 1;
}

static int cdj_mac_aq_wait_idle(CdjMacAq *aq, int32_t max_ms) {
    struct timespec deadline;
    clock_gettime(CLOCK_REALTIME, &deadline);
    deadline.tv_sec += (time_t)(max_ms / 1000);
    deadline.tv_nsec += (long)(max_ms % 1000) * 1000000L;
    if (deadline.tv_nsec >= 1000000000L) {
        deadline.tv_sec += 1;
        deadline.tv_nsec -= 1000000000L;
    }

    pthread_mutex_lock(&aq->mu);
    while (aq->queue && !aq->abort && aq->in_flight > 0) {
        int rc = pthread_cond_timedwait(&aq->cv, &aq->mu, &deadline);
        if (rc == ETIMEDOUT) break;
    }
    int idle = (!aq->abort && aq->in_flight == 0) ? 1 : 0;
    pthread_mutex_unlock(&aq->mu);
    return idle;
}

int32_t cdj_winaudio_available(void) { return 1; }

int32_t cdj_winaudio_device_count(void) {
    pthread_mutex_lock(&g_mac_dev_mu);
    cdj_mac_refresh_devices_locked();
    int32_t n = g_mac_dev_count;
    pthread_mutex_unlock(&g_mac_dev_mu);
    return n;
}

int32_t cdj_winaudio_device_name(int32_t idx, uint8_t *dst, int32_t cap) {
    if (!dst || cap <= 0 || idx < 0) return 0;
    pthread_mutex_lock(&g_mac_dev_mu);
    if (!g_mac_devs) {
        cdj_mac_refresh_devices_locked();
    }
    int32_t len = 0;
    if (idx < g_mac_dev_count) {
        len = cdj_mac_copy_cstr(g_mac_devs[idx].name, dst, cap);
    }
    pthread_mutex_unlock(&g_mac_dev_mu);
    return len;
}

int32_t cdj_winaudio_last_error(uint8_t *dst, int32_t cap) {
    pthread_mutex_lock(&g_mac_aq.mu);
    int32_t n = cdj_mac_copy_cstr(g_mac_last_err, dst, cap);
    pthread_mutex_unlock(&g_mac_aq.mu);
    return n;
}

int32_t cdj_winaudio_active_info(uint8_t *dst, int32_t cap) {
    pthread_mutex_lock(&g_mac_aq.mu);
    int32_t n = cdj_mac_copy_cstr(g_mac_active_info, dst, cap);
    pthread_mutex_unlock(&g_mac_aq.mu);
    return n;
}

int32_t cdj_winaudio_open(const char *dev_name, int32_t sample_rate) {
    pthread_mutex_lock(&g_mac_aq_life_mu);
    cdj_mac_aq_close_instance(&g_mac_aq);
    char info[256];
    char err[256];
    info[0] = '\0';
    err[0] = '\0';
    int ok = cdj_mac_aq_open_instance(&g_mac_aq, dev_name ? dev_name : "", sample_rate, info, sizeof(info), err, sizeof(err));
    pthread_mutex_lock(&g_mac_aq.mu);
    if (ok) {
        snprintf(g_mac_active_info, sizeof(g_mac_active_info), "%s", info);
        g_mac_last_err[0] = '\0';
    } else {
        g_mac_active_info[0] = '\0';
        snprintf(g_mac_last_err, sizeof(g_mac_last_err), "%s", err);
    }
    pthread_mutex_unlock(&g_mac_aq.mu);
    pthread_mutex_unlock(&g_mac_aq_life_mu);
    return ok;
}

int32_t cdj_winaudio_clear_abort(void) {
    pthread_mutex_lock(&g_mac_aq.mu);
    g_mac_aq.abort = 0;
    pthread_mutex_unlock(&g_mac_aq.mu);
    return 1;
}

int32_t cdj_winaudio_write_f32(const float *stereo, int32_t num_floats) {
    int32_t ok = cdj_mac_aq_write_f32(&g_mac_aq, stereo, num_floats);
    if (!ok) {
        pthread_mutex_lock(&g_mac_aq.mu);
        if (!g_mac_aq.abort && g_mac_last_err[0] == '\0') {
            snprintf(g_mac_last_err, sizeof(g_mac_last_err), "AudioQueueEnqueueBuffer failed");
        }
        pthread_mutex_unlock(&g_mac_aq.mu);
    }
    return ok;
}

int32_t cdj_winaudio_pause(void) {
    pthread_mutex_lock(&g_mac_aq.mu);
    AudioQueueRef q = g_mac_aq.queue;
    pthread_mutex_unlock(&g_mac_aq.mu);
    return (q && AudioQueuePause(q) == noErr) ? 1 : 0;
}

int32_t cdj_winaudio_resume(void) {
    pthread_mutex_lock(&g_mac_aq.mu);
    AudioQueueRef q = g_mac_aq.queue;
    pthread_mutex_unlock(&g_mac_aq.mu);
    return (q && AudioQueueStart(q, NULL) == noErr) ? 1 : 0;
}

int32_t cdj_winaudio_flush(void) {
    pthread_mutex_lock(&g_mac_aq.mu);
    g_mac_aq.abort = 1;
    AudioQueueRef q = g_mac_aq.queue;
    pthread_cond_broadcast(&g_mac_aq.cv);
    pthread_mutex_unlock(&g_mac_aq.mu);
    if (q) {
        AudioQueueReset(q);
    }
    return 1;
}

int32_t cdj_winaudio_drain(void) {
    pthread_mutex_lock(&g_mac_aq.mu);
    AudioQueueRef q = g_mac_aq.queue;
    pthread_mutex_unlock(&g_mac_aq.mu);
    if (!q) return 0;
    AudioQueueFlush(q);
    return cdj_mac_aq_wait_idle(&g_mac_aq, 2500);
}

int32_t cdj_winaudio_close(void) {
    pthread_mutex_lock(&g_mac_aq_life_mu);
    cdj_mac_aq_close_instance(&g_mac_aq);
    pthread_mutex_unlock(&g_mac_aq_life_mu);
    return 1;
}

// Isolated one-shot chime playback on macOS: local AudioQueueRef, never touches g_mac_aq.
int32_t cdj_winaudio_play_chime(const char *dev_name, const float *stereo, int32_t num_floats, uint8_t *out_info, int32_t info_cap) {
    if (!stereo || num_floats <= 0) {
        cdj_mac_copy_cstr_nul("empty chime buffer", out_info, info_cap);
        return 0;
    }
    CdjMacAq chime;
    memset(&chime, 0, sizeof(chime));
    pthread_mutex_init(&chime.mu, NULL);
    pthread_cond_init(&chime.cv, NULL);

    char info[256];
    char err[256];
    info[0] = '\0';
    err[0] = '\0';
    if (!cdj_mac_aq_open_instance(&chime, dev_name ? dev_name : "", 48000, info, sizeof(info), err, sizeof(err))) {
        pthread_cond_destroy(&chime.cv);
        pthread_mutex_destroy(&chime.mu);
        cdj_mac_copy_cstr_nul(err, out_info, info_cap);
        return 0;
    }
    int ok = cdj_mac_aq_write_f32(&chime, stereo, num_floats);
    if (ok) {
        AudioQueueFlush(chime.queue);
        cdj_mac_aq_wait_idle(&chime, 2500);
    }
    cdj_mac_aq_close_instance(&chime);
    pthread_cond_destroy(&chime.cv);
    pthread_mutex_destroy(&chime.mu);
    if (ok) {
        cdj_mac_copy_cstr_nul(info, out_info, info_cap);
        return 1;
    }
    cdj_mac_copy_cstr_nul("chime AudioQueueEnqueueBuffer failed", out_info, info_cap);
    return 0;
}

// ---------- AudioToolbox AudioConverter AAC decoder ----------

#define CDJ_MAC_AAC_NO_DATA ((OSStatus)0x63646A21) /* 'cdj!' */

static AudioConverterRef g_mac_aac = NULL;
static int32_t g_mac_aac_sr = 48000;
static int32_t g_mac_aac_ch = 2;

typedef struct CdjMacAacFeed {
    const uint8_t *data;
    UInt32 len;
    int consumed;
    AudioStreamPacketDescription aspd;
} CdjMacAacFeed;

static OSStatus cdj_mac_aac_in_proc(
    AudioConverterRef conv,
    UInt32 *io_num_packets,
    AudioBufferList *io_data,
    AudioStreamPacketDescription **out_desc,
    void *user_data
) {
    (void)conv;
    CdjMacAacFeed *feed = (CdjMacAacFeed *)user_data;
    if (!feed || feed->consumed || !feed->data || feed->len == 0) {
        *io_num_packets = 0;
        return CDJ_MAC_AAC_NO_DATA;
    }
    feed->consumed = 1;
    *io_num_packets = 1;
    io_data->mBuffers[0].mNumberChannels = (UInt32)g_mac_aac_ch;
    io_data->mBuffers[0].mDataByteSize = feed->len;
    io_data->mBuffers[0].mData = (void *)feed->data;
    if (out_desc) {
        feed->aspd.mStartOffset = 0;
        feed->aspd.mVariableFramesInPacket = 0;
        feed->aspd.mDataByteSize = feed->len;
        *out_desc = &feed->aspd;
    }
    return noErr;
}

static size_t cdj_mac_write_esds_desc(uint8_t *dst, uint8_t tag, const uint8_t *payload, size_t plen) {
    dst[0] = tag;
    dst[1] = 0x80u;
    dst[2] = 0x80u;
    dst[3] = 0x80u;
    dst[4] = (uint8_t)(plen & 0x7Fu);
    if (plen > 0 && payload) memcpy(dst + 5, payload, plen);
    return 5 + plen;
}

static void cdj_mac_set_aac_magic_cookie(AudioConverterRef conv, const uint8_t *asc, int32_t asc_len) {
    if (!asc || asc_len <= 0 || asc_len > 64) return;
    uint8_t dsi[72];
    size_t dsi_len = cdj_mac_write_esds_desc(dsi, 0x05u, asc, (size_t)asc_len);

    uint8_t dcd_body[96];
    memset(dcd_body, 0, 13);
    dcd_body[0] = 0x40u; // objectTypeIndication: MPEG-4 Audio
    dcd_body[1] = 0x15u; // streamType: AudioStream
    memcpy(dcd_body + 13, dsi, dsi_len);

    uint8_t dcd[112];
    size_t dcd_len = cdj_mac_write_esds_desc(dcd, 0x04u, dcd_body, 13 + dsi_len);

    uint8_t sl_byte = 0x02u;
    uint8_t sl[8];
    size_t sl_len = cdj_mac_write_esds_desc(sl, 0x06u, &sl_byte, 1);

    uint8_t es_body[140];
    es_body[0] = 0; es_body[1] = 1; es_body[2] = 0; // ES_ID=1, flags=0
    memcpy(es_body + 3, dcd, dcd_len);
    memcpy(es_body + 3 + dcd_len, sl, sl_len);

    uint8_t esds[160];
    size_t esds_len = cdj_mac_write_esds_desc(esds, 0x03u, es_body, 3 + dcd_len + sl_len);
    AudioConverterSetProperty(conv, kAudioConverterDecompressionMagicCookie, (UInt32)esds_len, esds);
}

int32_t cdj_mf_aac_available(void) { return 1; }
int32_t cdj_mf_aac_sample_rate(void) { return g_mac_aac ? g_mac_aac_sr : 0; }
int32_t cdj_mf_aac_channels(void) { return g_mac_aac ? g_mac_aac_ch : 0; }

void cdj_mf_aac_close(void) {
    if (g_mac_aac) {
        AudioConverterDispose(g_mac_aac);
        g_mac_aac = NULL;
    }
    g_mac_aac_sr = 48000;
    g_mac_aac_ch = 2;
}

int32_t cdj_mf_aac_open(int32_t sample_rate, int32_t channels, const uint8_t *asc, int32_t asc_len) {
    cdj_mf_aac_close();
    if (sample_rate <= 0) sample_rate = 44100;
    if (channels <= 0) channels = 2;

    AudioStreamBasicDescription in_asbd;
    memset(&in_asbd, 0, sizeof(in_asbd));
    in_asbd.mSampleRate = (Float64)sample_rate;
    in_asbd.mFormatID = kAudioFormatMPEG4AAC;
    in_asbd.mChannelsPerFrame = (UInt32)channels;
    in_asbd.mFramesPerPacket = 1024;

    AudioStreamBasicDescription out_asbd;
    memset(&out_asbd, 0, sizeof(out_asbd));
    out_asbd.mSampleRate = (Float64)sample_rate;
    out_asbd.mFormatID = kAudioFormatLinearPCM;
    out_asbd.mFormatFlags = kAudioFormatFlagIsFloat | kAudioFormatFlagIsPacked;
    out_asbd.mBytesPerPacket = (UInt32)(channels * 4);
    out_asbd.mFramesPerPacket = 1;
    out_asbd.mBytesPerFrame = (UInt32)(channels * 4);
    out_asbd.mChannelsPerFrame = (UInt32)channels;
    out_asbd.mBitsPerChannel = 32;

    OSStatus st = AudioConverterNew(&in_asbd, &out_asbd, &g_mac_aac);
    if (st != noErr || !g_mac_aac) {
        g_mac_aac = NULL;
        cdj_mac_set_err("AudioConverterNew failed");
        return 0;
    }
    if (asc && asc_len > 0) {
        cdj_mac_set_aac_magic_cookie(g_mac_aac, asc, asc_len);
    }
    g_mac_aac_sr = sample_rate;
    g_mac_aac_ch = channels;
    return 1;
}

int32_t cdj_mf_aac_decode_f32(const uint8_t *frame, int32_t frame_len, float *out_pcm, int32_t out_cap_floats) {
    if (!g_mac_aac || !frame || frame_len <= 0 || !out_pcm || out_cap_floats <= 0) return -1;
    int32_t ch = g_mac_aac_ch > 0 ? g_mac_aac_ch : 2;
    UInt32 max_frames = (UInt32)(out_cap_floats / ch);
    if (max_frames == 0) return 0;

    CdjMacAacFeed feed;
    memset(&feed, 0, sizeof(feed));
    feed.data = frame;
    feed.len = (UInt32)frame_len;
    feed.consumed = 0;

    AudioBufferList abl;
    abl.mNumberBuffers = 1;
    abl.mBuffers[0].mNumberChannels = (UInt32)ch;
    abl.mBuffers[0].mDataByteSize = max_frames * (UInt32)(ch * 4);
    abl.mBuffers[0].mData = out_pcm;

    UInt32 io_packets = max_frames;
    OSStatus st = AudioConverterFillComplexBuffer(g_mac_aac, cdj_mac_aac_in_proc, &feed, &io_packets, &abl, NULL);
    if (io_packets > 0) {
        return (int32_t)(io_packets * (UInt32)ch);
    }
    if (st == noErr || st == CDJ_MAC_AAC_NO_DATA) {
        return 0;
    }
    return -1;
}

int32_t cdj_mf_aac_flush(void) {
    if (!g_mac_aac) return 0;
    return (AudioConverterReset(g_mac_aac) == noErr) ? 1 : 0;
}

// ---------- AudioToolbox ExtAudioFile local reader & seek ----------

static ExtAudioFileRef g_mac_eaf = NULL;
static double g_mac_eaf_src_rate = 48000.0;

void cdj_mf_reader_close(void) {
    if (g_mac_eaf) {
        ExtAudioFileDispose(g_mac_eaf);
        g_mac_eaf = NULL;
    }
    g_mac_eaf_src_rate = 48000.0;
}

int32_t cdj_mf_reader_open(const char *path_utf8) {
    cdj_mf_reader_close();
    if (!path_utf8 || !path_utf8[0]) return 0;

    CFURLRef url = CFURLCreateFromFileSystemRepresentation(
        kCFAllocatorDefault, (const UInt8 *)path_utf8, (CFIndex)strlen(path_utf8), false);
    if (!url) return 0;
    OSStatus st = ExtAudioFileOpenURL(url, &g_mac_eaf);
    CFRelease(url);
    if (st != noErr || !g_mac_eaf) {
        g_mac_eaf = NULL;
        return 0;
    }

    AudioStreamBasicDescription file_asbd;
    memset(&file_asbd, 0, sizeof(file_asbd));
    UInt32 prop_sz = (UInt32)sizeof(file_asbd);
    if (ExtAudioFileGetProperty(g_mac_eaf, kExtAudioFileProperty_FileDataFormat, &prop_sz, &file_asbd) == noErr &&
        file_asbd.mSampleRate > 0.0) {
        g_mac_eaf_src_rate = file_asbd.mSampleRate;
    } else {
        g_mac_eaf_src_rate = 48000.0;
    }

    AudioStreamBasicDescription client_asbd;
    memset(&client_asbd, 0, sizeof(client_asbd));
    client_asbd.mSampleRate = 48000.0;
    client_asbd.mFormatID = kAudioFormatLinearPCM;
    client_asbd.mFormatFlags = kAudioFormatFlagIsFloat | kAudioFormatFlagIsPacked;
    client_asbd.mBytesPerPacket = 8;
    client_asbd.mFramesPerPacket = 1;
    client_asbd.mBytesPerFrame = 8;
    client_asbd.mChannelsPerFrame = 2;
    client_asbd.mBitsPerChannel = 32;

    st = ExtAudioFileSetProperty(g_mac_eaf, kExtAudioFileProperty_ClientDataFormat, (UInt32)sizeof(client_asbd), &client_asbd);
    if (st != noErr) {
        cdj_mf_reader_close();
        return 0;
    }
    return 1;
}

int32_t cdj_mf_reader_read_f32(float *out_pcm, int32_t out_cap_floats) {
    if (!g_mac_eaf || !out_pcm || out_cap_floats < 2) return -1;
    UInt32 io_frames = (UInt32)(out_cap_floats / 2);
    AudioBufferList abl;
    abl.mNumberBuffers = 1;
    abl.mBuffers[0].mNumberChannels = 2;
    abl.mBuffers[0].mDataByteSize = io_frames * 8u;
    abl.mBuffers[0].mData = out_pcm;
    OSStatus st = ExtAudioFileRead(g_mac_eaf, &io_frames, &abl);
    if (st != noErr) return -1;
    return (int32_t)(io_frames * 2u);
}

int32_t cdj_mf_reader_seek_ms(int64_t pos_ms) {
    if (!g_mac_eaf) return 0;
    if (pos_ms < 0) pos_ms = 0;
    SInt64 frame = (SInt64)((double)pos_ms * g_mac_eaf_src_rate / 1000.0);
    return (ExtAudioFileSeek(g_mac_eaf, frame) == noErr) ? 1 : 0;
}

// ---------- macOS Shell Helpers ----------

static int g_mac_lock_fd = -1;

int32_t cdj_open_url(const char *utf8, int32_t len) {
    if (!utf8 || len <= 0 || len > 4096) return 0;
    int is_http = (len > 7 && strncmp(utf8, "http://", 7) == 0);
    int is_https = (len > 8 && strncmp(utf8, "https://", 8) == 0);
    if (!is_http && !is_https) return 0;
    char *url = (char *)malloc((size_t)len + 1);
    if (!url) return 0;
    memcpy(url, utf8, (size_t)len);
    url[len] = '\0';

    pid_t pid = fork();
    if (pid == 0) {
        char *argv[3];
        argv[0] = (char *)"open";
        argv[1] = url;
        argv[2] = NULL;
        execv("/usr/bin/open", argv);
        _exit(127);
    }
    free(url);
    if (pid < 0) return 0;
    int status = 0;
    while (waitpid(pid, &status, 0) < 0 && errno == EINTR) {}
    return (WIFEXITED(status) && WEXITSTATUS(status) == 0) ? 1 : 0;
}

int32_t cdj_win_open_url(const char *utf8, int32_t len) {
    return cdj_open_url(utf8, len);
}

int32_t cdj_clipboard_set(const char *utf8, int32_t len) {
    if (!utf8 || len < 0) return 0;
    int pfd[2];
    if (pipe(pfd) != 0) return 0;
    pid_t pid = fork();
    if (pid == 0) {
        close(pfd[1]);
        dup2(pfd[0], STDIN_FILENO);
        close(pfd[0]);
        char *argv[2];
        argv[0] = (char *)"pbcopy";
        argv[1] = NULL;
        execv("/usr/bin/pbcopy", argv);
        _exit(127);
    }
    close(pfd[0]);
    if (pid < 0) {
        close(pfd[1]);
        return 0;
    }
    size_t off = 0;
    size_t total = (size_t)len;
    while (off < total) {
        ssize_t w = write(pfd[1], utf8 + off, total - off);
        if (w < 0) {
            if (errno == EINTR) continue;
            break;
        }
        off += (size_t)w;
    }
    close(pfd[1]);
    int status = 0;
    while (waitpid(pid, &status, 0) < 0 && errno == EINTR) {}
    return (off == total && WIFEXITED(status) && WEXITSTATUS(status) == 0) ? 1 : 0;
}

int32_t cdj_win_clipboard_set(const char *utf8, int32_t len) {
    return cdj_clipboard_set(utf8, len);
}

int32_t cdj_win_pick_audio_file(uint8_t *out_utf8, int32_t out_cap) {
    if (!out_utf8 || out_cap <= 0) return 0;
    FILE *fp = popen(
        "/usr/bin/osascript -e 'POSIX path of (choose file of type {\"public.audio\"} with prompt \"Select an audio file\")' 2>/dev/null",
        "r");
    if (!fp) return 0;
    char buf[4096];
    buf[0] = '\0';
    size_t got = fread(buf, 1, sizeof(buf) - 1, fp);
    buf[got] = '\0';
    int rc = pclose(fp);
    if (rc != 0 || got == 0) return 0;
    while (got > 0 && (buf[got - 1] == '\n' || buf[got - 1] == '\r')) {
        buf[--got] = '\0';
    }
    if (got == 0) return 0;
    size_t copy_len = got;
    if (copy_len > (size_t)out_cap) copy_len = (size_t)out_cap;
    memcpy(out_utf8, buf, copy_len);
    return (int32_t)copy_len;
}

int32_t cdj_win_single_instance_acquire(const char *name) {
    (void)name;
    if (g_mac_lock_fd >= 0) return 1;
    const char *tmp = getenv("TMPDIR");
    if (!tmp || !tmp[0]) tmp = "/tmp";
    char path[512];
    size_t tlen = strlen(tmp);
    const char *sep = (tlen > 0 && tmp[tlen - 1] == '/') ? "" : "/";
    snprintf(path, sizeof(path), "%s%scrowddj.lock", tmp, sep);
    int fd = open(path, O_CREAT | O_RDWR, 0600);
    if (fd < 0) return 1;
    if (flock(fd, LOCK_EX | LOCK_NB) != 0) {
        close(fd);
        return (errno == EWOULDBLOCK) ? 0 : 1;
    }
    g_mac_lock_fd = fd;
    return 1;
}

int32_t cdj_win_single_instance_release(void) {
    if (g_mac_lock_fd >= 0) {
        flock(g_mac_lock_fd, LOCK_UN);
        close(g_mac_lock_fd);
        g_mac_lock_fd = -1;
    }
    return 1;
}

static void *cdj_mac_watchdog_thread(void *arg) {
    int32_t ms = (int32_t)(intptr_t)arg;
    struct timespec ts;
    ts.tv_sec = (time_t)(ms / 1000);
    ts.tv_nsec = (long)(ms % 1000) * 1000000L;
    nanosleep(&ts, NULL);
    _exit(0);
    return NULL;
}

int32_t cdj_win_arm_exit_watchdog(int32_t timeout_ms) {
    int32_t ms = timeout_ms;
    if (ms < 500) ms = 500;
    if (ms > 15000) ms = 15000;
    pthread_t th;
    pthread_attr_t attr;
    pthread_attr_init(&attr);
    pthread_attr_setdetachstate(&attr, PTHREAD_CREATE_DETACHED);
    int rc = pthread_create(&th, &attr, cdj_mac_watchdog_thread, (void *)(intptr_t)ms);
    pthread_attr_destroy(&attr);
    return (rc == 0) ? 1 : 0;
}

#else
// =========================================================================
// Linux / non-Windows stubs for winmm, Media Foundation, and Win shell APIs
// =========================================================================

#include <dlfcn.h>

int32_t cdj_winaudio_available(void) { return 0; }
int32_t cdj_winaudio_device_count(void) { return 0; }
int32_t cdj_winaudio_device_name(int32_t idx, uint8_t *dst, int32_t cap) { (void)idx; (void)dst; (void)cap; return 0; }
int32_t cdj_winaudio_open(const char *dev_name, int32_t sample_rate) { (void)dev_name; (void)sample_rate; return 0; }
int32_t cdj_winaudio_clear_abort(void) { return 0; }
int32_t cdj_winaudio_write_f32(const float *stereo, int32_t num_floats) { (void)stereo; (void)num_floats; return 0; }
int32_t cdj_winaudio_pause(void) { return 0; }
int32_t cdj_winaudio_resume(void) { return 0; }
int32_t cdj_winaudio_flush(void) { return 0; }
int32_t cdj_winaudio_drain(void) { return 0; }
int32_t cdj_winaudio_close(void) { return 0; }
int32_t cdj_winaudio_last_error(uint8_t *dst, int32_t cap) { (void)dst; (void)cap; return 0; }
int32_t cdj_winaudio_active_info(uint8_t *dst, int32_t cap) { (void)dst; (void)cap; return 0; }
int32_t cdj_winaudio_play_chime(const char *dev_name, const float *stereo, int32_t num_floats, uint8_t *out_info, int32_t info_cap) {
    (void)dev_name; (void)stereo; (void)num_floats;
    if (out_info && info_cap > 0) {
        out_info[0] = '\0';
    }
    return 0;
}

int32_t cdj_mf_aac_available(void) { return 0; }
int32_t cdj_mf_aac_sample_rate(void) { return 0; }
int32_t cdj_mf_aac_channels(void) { return 0; }
int32_t cdj_mf_aac_open(int32_t sample_rate, int32_t channels, const uint8_t *asc, int32_t asc_len) {
    (void)sample_rate; (void)channels; (void)asc; (void)asc_len;
    return 0;
}
int32_t cdj_mf_aac_decode_f32(const uint8_t *frame, int32_t frame_len, float *out_pcm, int32_t out_cap_floats) {
    (void)frame; (void)frame_len; (void)out_pcm; (void)out_cap_floats;
    return -1;
}
int32_t cdj_mf_aac_flush(void) { return 0; }
void cdj_mf_aac_close(void) {}

int32_t cdj_mf_reader_open(const char *path_utf8) { (void)path_utf8; return 0; }
int32_t cdj_mf_reader_read_f32(float *out_pcm, int32_t out_cap_floats) { (void)out_pcm; (void)out_cap_floats; return -1; }
int32_t cdj_mf_reader_seek_ms(int64_t pos_ms) { (void)pos_ms; return 0; }
void cdj_mf_reader_close(void) {}

int32_t cdj_win_open_url(const char *utf8, int32_t len) { (void)utf8; (void)len; return 0; }
int32_t cdj_win_clipboard_set(const char *utf8, int32_t len) { (void)utf8; (void)len; return 0; }
int32_t cdj_win_pick_audio_file(uint8_t *out_utf8, int32_t out_cap) { (void)out_utf8; (void)out_cap; return 0; }
int32_t cdj_win_single_instance_acquire(const char *name) { (void)name; return 1; }
int32_t cdj_win_single_instance_release(void) { return 1; }
int32_t cdj_win_arm_exit_watchdog(int32_t timeout_ms) { (void)timeout_ms; return 1; }

int32_t cdj_open_url(const char *utf8, int32_t len) {
    // Safe no-op in headless Linux builds; validates scheme only.
    if (!utf8 || len <= 0) return 0;
    int is_http = (len > 7 && strncmp(utf8, "http://", 7) == 0);
    int is_https = (len > 8 && strncmp(utf8, "https://", 8) == 0);
    if (!is_http && !is_https) return 0;
    return 0;
}

int32_t cdj_clipboard_set(const char *utf8, int32_t len) {
    (void)utf8; (void)len;
    return 0;
}
#endif

// =========================================================================
// Dynamic Opus decoder (opus.dll on Windows, libopus.so.0 on Linux)
// =========================================================================

typedef void *(*fn_opus_decoder_create)(int32_t fs, int channels, int *error);
typedef int (*fn_opus_decode_float)(void *st, const unsigned char *data, int32_t len, float *pcm, int frame_size, int decode_fec);
typedef int (*fn_opus_decode_s16)(void *st, const unsigned char *data, int32_t len, int16_t *pcm, int frame_size, int decode_fec);
typedef void (*fn_opus_decoder_destroy)(void *st);

static void *g_opus_lib = NULL;
static int g_opus_tried = 0;
static fn_opus_decoder_create g_opus_create = NULL;
static fn_opus_decode_float g_opus_decode_float = NULL;
static fn_opus_decode_s16 g_opus_decode_s16 = NULL;
static fn_opus_decoder_destroy g_opus_destroy = NULL;
static void *g_opus_dec = NULL;
static int32_t g_opus_channels = 2;

static int cdj_opus_load(void) {
    if (g_opus_create && (g_opus_decode_float || g_opus_decode_s16) && g_opus_destroy) {
        return 1;
    }
    if (g_opus_tried) return 0;
    g_opus_tried = 1;

#ifdef _WIN32
    HMODULE mod = LoadLibraryA("opus.dll");
    if (!mod) return 0;
    g_opus_lib = (void *)mod;
    g_opus_create = (fn_opus_decoder_create)GetProcAddress(mod, "opus_decoder_create");
    g_opus_decode_float = (fn_opus_decode_float)GetProcAddress(mod, "opus_decode_float");
    g_opus_decode_s16 = (fn_opus_decode_s16)GetProcAddress(mod, "opus_decode");
    g_opus_destroy = (fn_opus_decoder_destroy)GetProcAddress(mod, "opus_decoder_destroy");
#elif defined(__APPLE__)
    static const char *const mac_opus_paths[] = {
        "libopus.0.dylib",
        "/opt/homebrew/lib/libopus.0.dylib",
        "/usr/local/lib/libopus.0.dylib"
    };
    void *mod = NULL;
    for (size_t i = 0; i < sizeof(mac_opus_paths) / sizeof(mac_opus_paths[0]); i++) {
        mod = dlopen(mac_opus_paths[i], RTLD_LAZY | RTLD_LOCAL);
        if (mod) break;
    }
    if (!mod) return 0;
    g_opus_lib = mod;
    g_opus_create = (fn_opus_decoder_create)dlsym(mod, "opus_decoder_create");
    g_opus_decode_float = (fn_opus_decode_float)dlsym(mod, "opus_decode_float");
    g_opus_decode_s16 = (fn_opus_decode_s16)dlsym(mod, "opus_decode");
    g_opus_destroy = (fn_opus_decoder_destroy)dlsym(mod, "opus_decoder_destroy");
#else
    void *mod = dlopen("libopus.so.0", RTLD_LAZY | RTLD_LOCAL);
    if (!mod) return 0;
    g_opus_lib = mod;
    g_opus_create = (fn_opus_decoder_create)dlsym(mod, "opus_decoder_create");
    g_opus_decode_float = (fn_opus_decode_float)dlsym(mod, "opus_decode_float");
    g_opus_decode_s16 = (fn_opus_decode_s16)dlsym(mod, "opus_decode");
    g_opus_destroy = (fn_opus_decoder_destroy)dlsym(mod, "opus_decoder_destroy");
#endif
    return (g_opus_create && (g_opus_decode_float || g_opus_decode_s16) && g_opus_destroy) ? 1 : 0;
}

int32_t cdj_opus_available(void) {
    return cdj_opus_load();
}

void cdj_opus_close(void) {
    if (g_opus_dec && g_opus_destroy) {
        g_opus_destroy(g_opus_dec);
    }
    g_opus_dec = NULL;
}

int32_t cdj_opus_open(int32_t sample_rate, int32_t channels) {
    cdj_opus_close();
    if (!cdj_opus_load()) return 0;
    if (sample_rate <= 0) sample_rate = 48000;
    if (channels != 1 && channels != 2) channels = 2;
    int err = 0;
    void *dec = g_opus_create(sample_rate, (int)channels, &err);
    if (!dec || err != 0) {
        return 0;
    }
    g_opus_dec = dec;
    g_opus_channels = channels;
    return 1;
}

int32_t cdj_opus_decode_f32(const uint8_t *pkt, int32_t pkt_len, float *out_pcm, int32_t frame_size_per_ch) {
    if (!g_opus_dec || !pkt || pkt_len <= 0 || !out_pcm || frame_size_per_ch <= 0) {
        return -1;
    }
    if (g_opus_decode_float) {
        return (int32_t)g_opus_decode_float(g_opus_dec, pkt, pkt_len, out_pcm, (int)frame_size_per_ch, 0);
    }
    if (g_opus_decode_s16) {
        size_t total = (size_t)frame_size_per_ch * (size_t)g_opus_channels;
        int16_t *tmp = (int16_t *)malloc(total * sizeof(int16_t));
        if (!tmp) return -1;
        int n = g_opus_decode_s16(g_opus_dec, pkt, pkt_len, tmp, (int)frame_size_per_ch, 0);
        if (n > 0) {
            size_t samples = (size_t)n * (size_t)g_opus_channels;
            for (size_t i = 0; i < samples; i++) {
                out_pcm[i] = (float)tmp[i] / 32768.0f;
            }
        }
        free(tmp);
        return (int32_t)n;
    }
    return -1;
}
