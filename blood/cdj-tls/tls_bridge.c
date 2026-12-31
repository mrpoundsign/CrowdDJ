/*
 * OS-native TLS 1.2 + TLS 1.3 TCP client bridge for CrowdDJ Blood.
 * - Linux: dlopen("libssl.so.3") (zero -dev header dependency) with full CA + hostname verification.
 * - Windows: native Schannel (secur32 + crypt32 + ws2_32, zero external DLLs) with automatic
 *   Windows CertStore validation + SNI/hostname verification.
 */

#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#define MAX_TLS_CONNS 32
#define ERR_BUF_LEN 256

#if defined(_MSC_VER) && !defined(__clang__)
#define CDJ_TLS_LOCAL __declspec(thread)
#elif defined(__STDC_VERSION__) && __STDC_VERSION__ >= 201112L
#define CDJ_TLS_LOCAL _Thread_local
#else
#define CDJ_TLS_LOCAL __thread
#endif

static CDJ_TLS_LOCAL char g_last_err[ERR_BUF_LEN];

static void set_err(const char *msg) {
    if (!msg) {
        g_last_err[0] = '\0';
        return;
    }
    size_t n = strlen(msg);
    if (n >= ERR_BUF_LEN) n = ERR_BUF_LEN - 1;
    memcpy(g_last_err, msg, n);
    g_last_err[n] = '\0';
}

int32_t cdj_tls_last_error(uint8_t *out, int32_t cap) {
    if (!out || cap <= 0) return 0;
    size_t n = strlen(g_last_err);
    if ((int32_t)n >= cap) n = (size_t)(cap - 1);
    if (n > 0) memcpy(out, g_last_err, n);
    out[n] = '\0';
    return (int32_t)n;
}

static void copy_host(const uint8_t *ptr, int32_t len, char *out, size_t out_cap) {
    size_t n = len > 0 ? (size_t)len : 0;
    if (n >= out_cap) n = out_cap - 1;
    if (n > 0 && ptr) memcpy(out, ptr, n);
    out[n] = '\0';
}

#ifdef _WIN32
/* =========================================================================
 * Windows Schannel (TLS 1.2 + 1.3, native Windows CertStore)
 * ========================================================================= */
#ifndef SECURITY_WIN32
#define SECURITY_WIN32
#endif
#define WIN32_LEAN_AND_MEAN
#include <winsock2.h>
#include <ws2tcpip.h>
#include <windows.h>
#include <security.h>
#include <schannel.h>

#ifndef SCH_USE_STRONG_CRYPTO
#define SCH_USE_STRONG_CRYPTO 0x00400000
#endif

#ifndef SEC_I_RENEGOTIATE
#define SEC_I_RENEGOTIATE ((SECURITY_STATUS)0x00090321L)
#endif

#define MAX_TLS_RENEGOTIATIONS 4
#define WIN_TLS_REQ_FLAGS (ISC_REQ_SEQUENCE_DETECT | ISC_REQ_REPLAY_DETECT | \
                           ISC_REQ_CONFIDENTIALITY | ISC_REQ_ALLOCATE_MEMORY | \
                           ISC_REQ_STREAM)

typedef struct {
    int in_use;
    SOCKET sock;
    char host[256];
    CredHandle hcred;
    int has_cred;
    CtxtHandle hctx;
    int has_ctx;
    SecPkgContext_StreamSizes sizes;
    uint8_t *enc_buf;
    size_t enc_len;
    size_t enc_cap;
    uint8_t *plain_buf;
    size_t plain_off;
    size_t plain_len;
    size_t plain_cap;
} WinTlsConn;

static WinTlsConn g_conns[MAX_TLS_CONNS];
static SRWLOCK g_lock = SRWLOCK_INIT;
static int g_wsa_ready = 0;

static void win_ensure_wsa(void) {
    if (!g_wsa_ready) {
        WSADATA wsa;
        if (WSAStartup(MAKEWORD(2, 2), &wsa) == 0) {
            g_wsa_ready = 1;
        }
    }
}

static int win_append_bytes(uint8_t **buf, size_t *len, size_t *cap, const uint8_t *data, size_t n) {
    if (n == 0) return 1;
    if (*len + n > *cap) {
        size_t next = *cap ? *cap : 4096;
        while (next < *len + n) next *= 2;
        uint8_t *p = (uint8_t *)realloc(*buf, next);
        if (!p) return 0;
        *buf = p;
        *cap = next;
    }
    memcpy(*buf + *len, data, n);
    *len += n;
    return 1;
}

static int win_send_all(SOCKET sock, const uint8_t *data, size_t len) {
    size_t sent = 0;
    while (sent < len) {
        int chunk = (len - sent) > 65536 ? 65536 : (int)(len - sent);
        int n = send(sock, (const char *)(data + sent), chunk, 0);
        if (n <= 0) return 0;
        sent += (size_t)n;
    }
    return 1;
}

static void win_free_conn(WinTlsConn *c) {
    if (c->has_ctx) {
        DeleteSecurityContext(&c->hctx);
        c->has_ctx = 0;
    }
    if (c->has_cred) {
        FreeCredentialsHandle(&c->hcred);
        c->has_cred = 0;
    }
    if (c->sock != INVALID_SOCKET && c->sock != 0) {
        closesocket(c->sock);
        c->sock = INVALID_SOCKET;
    }
    free(c->enc_buf);
    c->enc_buf = NULL;
    c->enc_len = 0;
    c->enc_cap = 0;
    free(c->plain_buf);
    c->plain_buf = NULL;
    c->plain_off = 0;
    c->plain_len = 0;
    c->plain_cap = 0;
    c->in_use = 0;
}

static void win_release_slot(WinTlsConn *c) {
    AcquireSRWLockExclusive(&g_lock);
    win_free_conn(c);
    ReleaseSRWLockExclusive(&g_lock);
}

static SOCKET win_tcp_connect(const char *host, uint16_t port, int32_t timeout_ms) {
    char port_str[16];
    snprintf(port_str, sizeof(port_str), "%u", (unsigned)port);
    struct addrinfo hints;
    memset(&hints, 0, sizeof(hints));
    hints.ai_family = AF_UNSPEC;
    hints.ai_socktype = SOCK_STREAM;
    struct addrinfo *res = NULL;
    if (getaddrinfo(host, port_str, &hints, &res) != 0 || !res) {
        set_err("DNS resolution failed");
        return INVALID_SOCKET;
    }
    SOCKET s = INVALID_SOCKET;
    for (struct addrinfo *ai = res; ai; ai = ai->ai_next) {
        s = socket(ai->ai_family, ai->ai_socktype, ai->ai_protocol);
        if (s == INVALID_SOCKET) continue;
        DWORD tv = timeout_ms > 0 ? (DWORD)timeout_ms : 8000;
        setsockopt(s, SOL_SOCKET, SO_RCVTIMEO, (const char *)&tv, sizeof(tv));
        setsockopt(s, SOL_SOCKET, SO_SNDTIMEO, (const char *)&tv, sizeof(tv));
        if (connect(s, ai->ai_addr, (int)ai->ai_addrlen) == 0) {
            break;
        }
        closesocket(s);
        s = INVALID_SOCKET;
    }
    freeaddrinfo(res);
    if (s == INVALID_SOCKET) {
        set_err("TCP connect failed");
    }
    return s;
}

int64_t cdj_tls_connect(const uint8_t *host_ptr, int32_t host_len, uint16_t port, int32_t timeout_ms) {
    char host[256];
    copy_host(host_ptr, host_len, host, sizeof(host));
    if (host[0] == '\0') {
        set_err("empty host");
        return 0;
    }

    AcquireSRWLockExclusive(&g_lock);
    win_ensure_wsa();
    int slot = -1;
    for (int i = 0; i < MAX_TLS_CONNS; i++) {
        if (!g_conns[i].in_use) {
            slot = i;
            memset(&g_conns[i], 0, sizeof(WinTlsConn));
            g_conns[i].in_use = 1;
            g_conns[i].sock = INVALID_SOCKET;
            break;
        }
    }
    ReleaseSRWLockExclusive(&g_lock);

    if (slot < 0) {
        set_err("max TLS connections reached");
        return 0;
    }

    WinTlsConn *c = &g_conns[slot];
    copy_host((const uint8_t *)host, (int32_t)strlen(host), c->host, sizeof(c->host));
    c->sock = win_tcp_connect(host, port, timeout_ms);
    if (c->sock == INVALID_SOCKET) {
        win_release_slot(c);
        return 0;
    }

    SCHANNEL_CRED cred;
    memset(&cred, 0, sizeof(cred));
    cred.dwVersion = SCHANNEL_CRED_VERSION;
    cred.dwFlags = SCH_CRED_AUTO_CRED_VALIDATION | SCH_CRED_NO_DEFAULT_CREDS | SCH_USE_STRONG_CRYPTO;
    TimeStamp expiry;
    SECURITY_STATUS st = AcquireCredentialsHandleA(
        NULL, (SEC_CHAR *)UNISP_NAME_A, SECPKG_CRED_OUTBOUND,
        NULL, &cred, NULL, NULL, &c->hcred, &expiry
    );
    if (st != SEC_E_OK) {
        char msg[96];
        snprintf(msg, sizeof(msg), "AcquireCredentialsHandle failed: 0x%08lx", (unsigned long)st);
        set_err(msg);
        win_release_slot(c);
        return 0;
    }
    c->has_cred = 1;

    DWORD req_flags = WIN_TLS_REQ_FLAGS;
    DWORD out_flags = 0;
    SecBuffer out_bufs[1];
    SecBufferDesc out_desc;
    out_bufs[0].pvBuffer = NULL;
    out_bufs[0].BufferType = SECBUFFER_TOKEN;
    out_bufs[0].cbBuffer = 0;
    out_desc.cBuffers = 1;
    out_desc.pBuffers = out_bufs;
    out_desc.ulVersion = SECBUFFER_VERSION;

    st = InitializeSecurityContextA(
        &c->hcred, NULL, (SEC_CHAR *)host, req_flags, 0, 0,
        NULL, 0, &c->hctx, &out_desc, &out_flags, &expiry
    );
    if (st != SEC_I_CONTINUE_NEEDED) {
        char msg[96];
        snprintf(msg, sizeof(msg), "InitializeSecurityContext(init) failed: 0x%08lx", (unsigned long)st);
        set_err(msg);
        if (out_bufs[0].pvBuffer) FreeContextBuffer(out_bufs[0].pvBuffer);
        win_release_slot(c);
        return 0;
    }
    c->has_ctx = 1;

    if (out_bufs[0].cbBuffer > 0 && out_bufs[0].pvBuffer) {
        int ok = win_send_all(c->sock, (const uint8_t *)out_bufs[0].pvBuffer, out_bufs[0].cbBuffer);
        FreeContextBuffer(out_bufs[0].pvBuffer);
        if (!ok) {
            set_err("TLS ClientHello send failed");
            win_release_slot(c);
            return 0;
        }
    }

    uint8_t io_tmp[16384];
    while (st == SEC_I_CONTINUE_NEEDED || st == SEC_E_INCOMPLETE_MESSAGE) {
        if (c->enc_len == 0 || st == SEC_E_INCOMPLETE_MESSAGE) {
            int n = recv(c->sock, (char *)io_tmp, (int)sizeof(io_tmp), 0);
            if (n <= 0) {
                set_err("TLS handshake recv closed");
                win_release_slot(c);
                return 0;
            }
            if (!win_append_bytes(&c->enc_buf, &c->enc_len, &c->enc_cap, io_tmp, (size_t)n)) {
                set_err("out of memory");
                win_release_slot(c);
                return 0;
            }
        }

        SecBuffer in_bufs[2];
        in_bufs[0].pvBuffer = c->enc_buf;
        in_bufs[0].cbBuffer = (unsigned long)c->enc_len;
        in_bufs[0].BufferType = SECBUFFER_TOKEN;
        in_bufs[1].pvBuffer = NULL;
        in_bufs[1].cbBuffer = 0;
        in_bufs[1].BufferType = SECBUFFER_EMPTY;
        SecBufferDesc in_desc = { SECBUFFER_VERSION, 2, in_bufs };

        out_bufs[0].pvBuffer = NULL;
        out_bufs[0].cbBuffer = 0;
        out_bufs[0].BufferType = SECBUFFER_TOKEN;
        out_desc.cBuffers = 1;
        out_desc.pBuffers = out_bufs;
        out_desc.ulVersion = SECBUFFER_VERSION;

        st = InitializeSecurityContextA(
            &c->hcred, &c->hctx, (SEC_CHAR *)host, req_flags, 0, 0,
            &in_desc, 0, NULL, &out_desc, &out_flags, &expiry
        );

        if (st == SEC_E_OK || st == SEC_I_CONTINUE_NEEDED ||
            (FAILED(st) && (out_flags & ISC_RET_EXTENDED_ERROR))) {
            if (out_bufs[0].cbBuffer > 0 && out_bufs[0].pvBuffer) {
                int ok = win_send_all(c->sock, (const uint8_t *)out_bufs[0].pvBuffer, out_bufs[0].cbBuffer);
                FreeContextBuffer(out_bufs[0].pvBuffer);
                if (!ok) {
                    set_err("TLS handshake send failed");
                    win_release_slot(c);
                    return 0;
                }
            }
        } else if (out_bufs[0].pvBuffer) {
            FreeContextBuffer(out_bufs[0].pvBuffer);
        }

        if (st == SEC_E_INCOMPLETE_MESSAGE) {
            continue;
        }
        if (st == SEC_E_OK || st == SEC_I_CONTINUE_NEEDED) {
            if (in_bufs[1].BufferType == SECBUFFER_EXTRA && in_bufs[1].cbBuffer > 0) {
                size_t extra = in_bufs[1].cbBuffer;
                memmove(c->enc_buf, c->enc_buf + (c->enc_len - extra), extra);
                c->enc_len = extra;
            } else {
                c->enc_len = 0;
            }
            if (st == SEC_E_OK) break;
        } else {
            char msg[96];
            snprintf(msg, sizeof(msg), "TLS handshake failed: 0x%08lx", (unsigned long)st);
            set_err(msg);
            win_release_slot(c);
            return 0;
        }
    }

    st = QueryContextAttributesA(&c->hctx, SECPKG_ATTR_STREAM_SIZES, &c->sizes);
    if (st != SEC_E_OK) {
        char msg[96];
        snprintf(msg, sizeof(msg), "QueryContextAttributes failed: 0x%08lx", (unsigned long)st);
        set_err(msg);
        win_release_slot(c);
        return 0;
    }

    set_err("");
    return (int64_t)(slot + 1);
}

int32_t cdj_tls_write(int64_t handle, const uint8_t *buf, int32_t len) {
    if (handle <= 0 || handle > MAX_TLS_CONNS || !buf || len < 0) return -1;
    WinTlsConn *c = &g_conns[handle - 1];
    if (!c->in_use || !c->has_ctx) return -1;
    if (len == 0) return 0;

    size_t max_msg = c->sizes.cbMaximumMessage > 0 ? c->sizes.cbMaximumMessage : 16384;
    size_t rec_cap = c->sizes.cbHeader + max_msg + c->sizes.cbTrailer;
    uint8_t *rec = (uint8_t *)malloc(rec_cap);
    if (!rec) return -1;

    size_t total = 0;
    while (total < (size_t)len) {
        size_t chunk = (size_t)len - total;
        if (chunk > max_msg) chunk = max_msg;
        memcpy(rec + c->sizes.cbHeader, buf + total, chunk);

        SecBuffer bufs[4];
        bufs[0].pvBuffer = rec;
        bufs[0].cbBuffer = c->sizes.cbHeader;
        bufs[0].BufferType = SECBUFFER_STREAM_HEADER;
        bufs[1].pvBuffer = rec + c->sizes.cbHeader;
        bufs[1].cbBuffer = (unsigned long)chunk;
        bufs[1].BufferType = SECBUFFER_DATA;
        bufs[2].pvBuffer = rec + c->sizes.cbHeader + chunk;
        bufs[2].cbBuffer = c->sizes.cbTrailer;
        bufs[2].BufferType = SECBUFFER_STREAM_TRAILER;
        bufs[3].pvBuffer = NULL;
        bufs[3].cbBuffer = 0;
        bufs[3].BufferType = SECBUFFER_EMPTY;
        SecBufferDesc desc = { SECBUFFER_VERSION, 4, bufs };

        SECURITY_STATUS st = EncryptMessage(&c->hctx, 0, &desc, 0);
        if (st != SEC_E_OK) {
            free(rec);
            set_err("EncryptMessage failed");
            return -1;
        }
        size_t wire_len = (size_t)bufs[0].cbBuffer + (size_t)bufs[1].cbBuffer + (size_t)bufs[2].cbBuffer;
        if (!win_send_all(c->sock, rec, wire_len)) {
            free(rec);
            set_err("TLS socket send failed");
            return -1;
        }
        total += chunk;
    }
    free(rec);
    return (int32_t)total;
}

static int win_drain_plain(WinTlsConn *c, uint8_t *out, int32_t cap) {
    size_t avail = c->plain_len - c->plain_off;
    if (avail == 0) return 0;
    size_t take = avail > (size_t)cap ? (size_t)cap : avail;
    memcpy(out, c->plain_buf + c->plain_off, take);
    c->plain_off += take;
    if (c->plain_off == c->plain_len) {
        c->plain_off = 0;
        c->plain_len = 0;
    }
    return (int)take;
}

static int win_renegotiate(WinTlsConn *c, int32_t timeout_ms) {
    DWORD req_flags = WIN_TLS_REQ_FLAGS;
    int wait_ms = timeout_ms > 0 ? timeout_ms : 8000;
    uint8_t io_tmp[16384];
    SECURITY_STATUS st = SEC_I_CONTINUE_NEEDED;

    for (int step = 0; step < 64; step++) {
        SecBuffer in_bufs[2];
        SecBufferDesc in_desc;
        SecBufferDesc *in_desc_ptr = NULL;
        if (c->enc_len > 0) {
            in_bufs[0].pvBuffer = c->enc_buf;
            in_bufs[0].cbBuffer = (unsigned long)c->enc_len;
            in_bufs[0].BufferType = SECBUFFER_TOKEN;
            in_bufs[1].pvBuffer = NULL;
            in_bufs[1].cbBuffer = 0;
            in_bufs[1].BufferType = SECBUFFER_EMPTY;
            in_desc.ulVersion = SECBUFFER_VERSION;
            in_desc.cBuffers = 2;
            in_desc.pBuffers = in_bufs;
            in_desc_ptr = &in_desc;
        } else {
            in_bufs[1].BufferType = SECBUFFER_EMPTY;
            in_bufs[1].cbBuffer = 0;
        }

        SecBuffer out_bufs[1];
        out_bufs[0].pvBuffer = NULL;
        out_bufs[0].cbBuffer = 0;
        out_bufs[0].BufferType = SECBUFFER_TOKEN;
        SecBufferDesc out_desc = { SECBUFFER_VERSION, 1, out_bufs };
        DWORD out_flags = 0;
        TimeStamp expiry;

        st = InitializeSecurityContextA(
            &c->hcred, &c->hctx, (SEC_CHAR *)c->host, req_flags, 0, 0,
            in_desc_ptr, 0, NULL, &out_desc, &out_flags, &expiry
        );

        if (st == SEC_E_OK || st == SEC_I_CONTINUE_NEEDED ||
            (FAILED(st) && (out_flags & ISC_RET_EXTENDED_ERROR))) {
            if (out_bufs[0].cbBuffer > 0 && out_bufs[0].pvBuffer) {
                int ok = win_send_all(c->sock, (const uint8_t *)out_bufs[0].pvBuffer, out_bufs[0].cbBuffer);
                FreeContextBuffer(out_bufs[0].pvBuffer);
                if (!ok) {
                    set_err("TLS renegotiate send failed");
                    return 0;
                }
            } else if (out_bufs[0].pvBuffer) {
                FreeContextBuffer(out_bufs[0].pvBuffer);
            }
        } else if (out_bufs[0].pvBuffer) {
            FreeContextBuffer(out_bufs[0].pvBuffer);
        }

        if (st == SEC_E_OK || st == SEC_I_CONTINUE_NEEDED) {
            if (in_desc_ptr && in_bufs[1].BufferType == SECBUFFER_EXTRA && in_bufs[1].cbBuffer > 0) {
                size_t extra = in_bufs[1].cbBuffer;
                if (extra <= c->enc_len) {
                    memmove(c->enc_buf, c->enc_buf + (c->enc_len - extra), extra);
                    c->enc_len = extra;
                } else {
                    c->enc_len = 0;
                }
            } else {
                c->enc_len = 0;
            }
            if (st == SEC_E_OK) {
                SECURITY_STATUS qs = QueryContextAttributesA(&c->hctx, SECPKG_ATTR_STREAM_SIZES, &c->sizes);
                if (qs != SEC_E_OK) {
                    char msg[96];
                    snprintf(msg, sizeof(msg), "QueryContextAttributes(reneg) failed: 0x%08lx", (unsigned long)qs);
                    set_err(msg);
                    return 0;
                }
                return 1;
            }
            if (c->enc_len > 0) {
                continue;
            }
        } else if (st != SEC_E_INCOMPLETE_MESSAGE) {
            char msg[96];
            snprintf(msg, sizeof(msg), "TLS renegotiate failed: 0x%08lx", (unsigned long)st);
            set_err(msg);
            return 0;
        }

        /* Need more wire bytes to complete renegotiation / post-handshake ticket. */
        fd_set rfds;
        FD_ZERO(&rfds);
        FD_SET(c->sock, &rfds);
        struct timeval tv;
        tv.tv_sec = wait_ms / 1000;
        tv.tv_usec = (wait_ms % 1000) * 1000;
        int ready = select(0, &rfds, NULL, NULL, &tv);
        if (ready <= 0) {
            set_err(ready == 0 ? "TLS renegotiate timed out" : "select failed during renegotiate");
            return 0;
        }
        int n = recv(c->sock, (char *)io_tmp, (int)sizeof(io_tmp), 0);
        if (n <= 0) {
            set_err("TLS renegotiate recv closed");
            return 0;
        }
        if (!win_append_bytes(&c->enc_buf, &c->enc_len, &c->enc_cap, io_tmp, (size_t)n)) {
            set_err("out of memory");
            return 0;
        }
    }
    set_err("TLS renegotiate exceeded max steps");
    return 0;
}

int32_t cdj_tls_read(int64_t handle, uint8_t *buf, int32_t cap, int32_t timeout_ms) {
    if (handle <= 0 || handle > MAX_TLS_CONNS || !buf || cap <= 0) return -1;
    WinTlsConn *c = &g_conns[handle - 1];
    if (!c->in_use || !c->has_ctx) return -1;

    int got = win_drain_plain(c, buf, cap);
    if (got > 0) return got;

    int reneg_count = 0;
    uint8_t tmp[16384];
    for (;;) {
        /* Try decrypting any encrypted bytes already buffered first. */
        if (c->enc_len > 0) {
            SecBuffer bufs[4];
            bufs[0].pvBuffer = c->enc_buf;
            bufs[0].cbBuffer = (unsigned long)c->enc_len;
            bufs[0].BufferType = SECBUFFER_DATA;
            bufs[1].pvBuffer = NULL; bufs[1].cbBuffer = 0; bufs[1].BufferType = SECBUFFER_EMPTY;
            bufs[2].pvBuffer = NULL; bufs[2].cbBuffer = 0; bufs[2].BufferType = SECBUFFER_EMPTY;
            bufs[3].pvBuffer = NULL; bufs[3].cbBuffer = 0; bufs[3].BufferType = SECBUFFER_EMPTY;
            SecBufferDesc desc = { SECBUFFER_VERSION, 4, bufs };

            SECURITY_STATUS st = DecryptMessage(&c->hctx, &desc, 0, NULL);
            if (st == SEC_E_OK || st == SEC_I_RENEGOTIATE) {
                SecBuffer *data_buf = NULL;
                SecBuffer *extra_buf = NULL;
                int start_idx = (st == SEC_I_RENEGOTIATE) ? 0 : 1;
                for (int i = start_idx; i < 4; i++) {
                    if (bufs[i].BufferType == SECBUFFER_DATA && bufs[i].cbBuffer > 0) data_buf = &bufs[i];
                    if (bufs[i].BufferType == SECBUFFER_EXTRA && bufs[i].cbBuffer > 0) extra_buf = &bufs[i];
                }
                if (data_buf) {
                    if (!win_append_bytes(&c->plain_buf, &c->plain_len, &c->plain_cap,
                                          (const uint8_t *)data_buf->pvBuffer, data_buf->cbBuffer)) {
                        set_err("out of memory");
                        return -1;
                    }
                }
                if (extra_buf) {
                    size_t ex = extra_buf->cbBuffer;
                    memmove(c->enc_buf, extra_buf->pvBuffer, ex);
                    c->enc_len = ex;
                } else {
                    c->enc_len = 0;
                }
                if (st == SEC_I_RENEGOTIATE) {
                    reneg_count++;
                    if (reneg_count > MAX_TLS_RENEGOTIATIONS) {
                        set_err("too many TLS renegotiations");
                        return -1;
                    }
                    if (!win_renegotiate(c, timeout_ms)) {
                        return -1;
                    }
                    got = win_drain_plain(c, buf, cap);
                    if (got > 0) return got;
                    continue;
                }
                got = win_drain_plain(c, buf, cap);
                if (got > 0) return got;
                continue;
            } else if (st == SEC_E_INCOMPLETE_MESSAGE) {
                /* Need more wire bytes below. */
            } else if (st == SEC_I_CONTEXT_EXPIRED) {
                set_err("EOF");
                return -1;
            } else {
                char msg[96];
                snprintf(msg, sizeof(msg), "DecryptMessage failed: 0x%08lx", (unsigned long)st);
                set_err(msg);
                return -1;
            }
        }

        fd_set rfds;
        FD_ZERO(&rfds);
        FD_SET(c->sock, &rfds);
        struct timeval tv;
        if (timeout_ms < 0) timeout_ms = 0;
        tv.tv_sec = timeout_ms / 1000;
        tv.tv_usec = (timeout_ms % 1000) * 1000;
        int ready = select(0, &rfds, NULL, NULL, &tv);
        if (ready == 0) return 0; /* timeout */
        if (ready < 0) {
            set_err("select failed");
            return -1;
        }
        int n = recv(c->sock, (char *)tmp, (int)sizeof(tmp), 0);
        if (n <= 0) {
            set_err("EOF");
            return -1;
        }
        if (!win_append_bytes(&c->enc_buf, &c->enc_len, &c->enc_cap, tmp, (size_t)n)) {
            set_err("out of memory");
            return -1;
        }
    }
}

void cdj_tls_close(int64_t handle) {
    if (handle <= 0 || handle > MAX_TLS_CONNS) return;
    win_release_slot(&g_conns[handle - 1]);
}

#else
/* =========================================================================
 * Linux OpenSSL 3 via dlopen (TLS 1.2 + 1.3, zero -dev headers needed)
 * ========================================================================= */
#include <arpa/inet.h>
#include <dlfcn.h>
#include <errno.h>
#include <fcntl.h>
#include <netdb.h>
#include <poll.h>
#include <pthread.h>
#include <sys/socket.h>
#include <sys/time.h>
#include <sys/types.h>
#include <unistd.h>

#define SSL_VERIFY_PEER 1
#define SSL_CTRL_SET_TLSEXT_HOSTNAME 55
#define TLSEXT_NAMETYPE_host_name 0

typedef void SSL_METHOD;
typedef void SSL_CTX;
typedef void SSL;

typedef const SSL_METHOD *(*fn_TLS_client_method)(void);
typedef SSL_CTX *(*fn_SSL_CTX_new)(const SSL_METHOD *);
typedef void (*fn_SSL_CTX_free)(SSL_CTX *);
typedef int (*fn_SSL_CTX_set_default_verify_paths)(SSL_CTX *);
typedef void (*fn_SSL_CTX_set_verify)(SSL_CTX *, int, void *);
typedef SSL *(*fn_SSL_new)(SSL_CTX *);
typedef void (*fn_SSL_free)(SSL *);
typedef int (*fn_SSL_set_fd)(SSL *, int);
typedef long (*fn_SSL_ctrl)(SSL *, int, long, void *);
typedef int (*fn_SSL_set1_host)(SSL *, const char *);
typedef int (*fn_SSL_connect)(SSL *);
typedef int (*fn_SSL_read)(SSL *, void *, int);
typedef int (*fn_SSL_write)(SSL *, const void *, int);
typedef int (*fn_SSL_pending)(const SSL *);
typedef int (*fn_SSL_shutdown)(SSL *);
typedef int (*fn_SSL_get_error)(const SSL *, int);

static struct {
    int loaded;
    void *lib;
    fn_TLS_client_method TLS_client_method;
    fn_SSL_CTX_new SSL_CTX_new;
    fn_SSL_CTX_free SSL_CTX_free;
    fn_SSL_CTX_set_default_verify_paths SSL_CTX_set_default_verify_paths;
    fn_SSL_CTX_set_verify SSL_CTX_set_verify;
    fn_SSL_new SSL_new;
    fn_SSL_free SSL_free;
    fn_SSL_set_fd SSL_set_fd;
    fn_SSL_ctrl SSL_ctrl;
    fn_SSL_set1_host SSL_set1_host;
    fn_SSL_connect SSL_connect;
    fn_SSL_read SSL_read;
    fn_SSL_write SSL_write;
    fn_SSL_pending SSL_pending;
    fn_SSL_shutdown SSL_shutdown;
    fn_SSL_get_error SSL_get_error;
} g_ssl;

typedef struct {
    int in_use;
    int fd;
    SSL_CTX *ctx;
    SSL *ssl;
} LinuxTlsConn;

static LinuxTlsConn g_conns[MAX_TLS_CONNS];
static pthread_mutex_t g_lock = PTHREAD_MUTEX_INITIALIZER;

static int load_openssl(void) {
    if (g_ssl.loaded) return g_ssl.lib != NULL;
    g_ssl.loaded = 1;
    g_ssl.lib = dlopen("libssl.so.3", RTLD_NOW | RTLD_LOCAL);
    if (!g_ssl.lib) g_ssl.lib = dlopen("libssl.so.1.1", RTLD_NOW | RTLD_LOCAL);
    if (!g_ssl.lib) {
        set_err("could not dlopen libssl.so.3");
        return 0;
    }
#define LOAD_SYM(name) do { \
    g_ssl.name = (fn_##name)dlsym(g_ssl.lib, #name); \
    if (!g_ssl.name) { \
        set_err("missing OpenSSL symbol: " #name); \
        dlclose(g_ssl.lib); \
        g_ssl.lib = NULL; \
        return 0; \
    } \
} while (0)
    LOAD_SYM(TLS_client_method);
    LOAD_SYM(SSL_CTX_new);
    LOAD_SYM(SSL_CTX_free);
    LOAD_SYM(SSL_CTX_set_default_verify_paths);
    LOAD_SYM(SSL_CTX_set_verify);
    LOAD_SYM(SSL_new);
    LOAD_SYM(SSL_free);
    LOAD_SYM(SSL_set_fd);
    LOAD_SYM(SSL_ctrl);
    LOAD_SYM(SSL_set1_host);
    LOAD_SYM(SSL_connect);
    LOAD_SYM(SSL_read);
    LOAD_SYM(SSL_write);
    LOAD_SYM(SSL_pending);
    LOAD_SYM(SSL_shutdown);
    LOAD_SYM(SSL_get_error);
#undef LOAD_SYM
    return 1;
}

static void linux_free_conn(LinuxTlsConn *c) {
    if (c->ssl) {
        g_ssl.SSL_shutdown(c->ssl);
        g_ssl.SSL_free(c->ssl);
        c->ssl = NULL;
    }
    if (c->ctx) {
        g_ssl.SSL_CTX_free(c->ctx);
        c->ctx = NULL;
    }
    if (c->fd >= 0) {
        close(c->fd);
        c->fd = -1;
    }
    c->in_use = 0;
}

static void linux_release_slot(LinuxTlsConn *c) {
    pthread_mutex_lock(&g_lock);
    linux_free_conn(c);
    pthread_mutex_unlock(&g_lock);
}

static int linux_tcp_connect(const char *host, uint16_t port, int32_t timeout_ms) {
    char port_str[16];
    snprintf(port_str, sizeof(port_str), "%u", (unsigned)port);
    struct addrinfo hints;
    memset(&hints, 0, sizeof(hints));
    hints.ai_family = AF_UNSPEC;
    hints.ai_socktype = SOCK_STREAM;
    struct addrinfo *res = NULL;
    if (getaddrinfo(host, port_str, &hints, &res) != 0 || !res) {
        set_err("DNS resolution failed");
        return -1;
    }
    int fd = -1;
    int tmo = timeout_ms > 0 ? timeout_ms : 8000;
    for (struct addrinfo *ai = res; ai; ai = ai->ai_next) {
        fd = socket(ai->ai_family, ai->ai_socktype, ai->ai_protocol);
        if (fd < 0) continue;
        int flags = fcntl(fd, F_GETFL, 0);
        if (flags >= 0) fcntl(fd, F_SETFL, flags | O_NONBLOCK);
        int rc = connect(fd, ai->ai_addr, ai->ai_addrlen);
        if (rc == 0) {
            if (flags >= 0) fcntl(fd, F_SETFL, flags);
            break;
        }
        if (errno == EINPROGRESS) {
            struct pollfd pfd = { fd, POLLOUT, 0 };
            int pr = poll(&pfd, 1, tmo);
            if (pr > 0) {
                int so_err = 0;
                socklen_t sl = sizeof(so_err);
                if (getsockopt(fd, SOL_SOCKET, SO_ERROR, &so_err, &sl) == 0 && so_err == 0) {
                    if (flags >= 0) fcntl(fd, F_SETFL, flags);
                    break;
                }
            }
        }
        close(fd);
        fd = -1;
    }
    freeaddrinfo(res);
    if (fd < 0) {
        set_err("TCP connect failed");
        return -1;
    }
    struct timeval tv;
    tv.tv_sec = tmo / 1000;
    tv.tv_usec = (tmo % 1000) * 1000;
    setsockopt(fd, SOL_SOCKET, SO_RCVTIMEO, &tv, sizeof(tv));
    setsockopt(fd, SOL_SOCKET, SO_SNDTIMEO, &tv, sizeof(tv));
    return fd;
}

int64_t cdj_tls_connect(const uint8_t *host_ptr, int32_t host_len, uint16_t port, int32_t timeout_ms) {
    char host[256];
    copy_host(host_ptr, host_len, host, sizeof(host));
    if (host[0] == '\0') {
        set_err("empty host");
        return 0;
    }

    pthread_mutex_lock(&g_lock);
    if (!load_openssl()) {
        pthread_mutex_unlock(&g_lock);
        return 0;
    }
    int slot = -1;
    for (int i = 0; i < MAX_TLS_CONNS; i++) {
        if (!g_conns[i].in_use) {
            slot = i;
            g_conns[i].in_use = 1;
            g_conns[i].fd = -1;
            g_conns[i].ctx = NULL;
            g_conns[i].ssl = NULL;
            break;
        }
    }
    pthread_mutex_unlock(&g_lock);

    if (slot < 0) {
        set_err("max TLS connections reached");
        return 0;
    }

    LinuxTlsConn *c = &g_conns[slot];
    c->fd = linux_tcp_connect(host, port, timeout_ms);
    if (c->fd < 0) {
        linux_release_slot(c);
        return 0;
    }
    c->ctx = g_ssl.SSL_CTX_new(g_ssl.TLS_client_method());
    if (!c->ctx) {
        set_err("SSL_CTX_new failed");
        linux_release_slot(c);
        return 0;
    }
    if (!g_ssl.SSL_CTX_set_default_verify_paths(c->ctx)) {
        set_err("SSL_CTX_set_default_verify_paths failed");
        linux_release_slot(c);
        return 0;
    }
    g_ssl.SSL_CTX_set_verify(c->ctx, SSL_VERIFY_PEER, NULL);
    c->ssl = g_ssl.SSL_new(c->ctx);
    if (!c->ssl) {
        set_err("SSL_new failed");
        linux_release_slot(c);
        return 0;
    }
    g_ssl.SSL_set_fd(c->ssl, c->fd);
    g_ssl.SSL_ctrl(c->ssl, SSL_CTRL_SET_TLSEXT_HOSTNAME, TLSEXT_NAMETYPE_host_name, (void *)host);
    if (!g_ssl.SSL_set1_host(c->ssl, host)) {
        set_err("SSL_set1_host failed");
        linux_release_slot(c);
        return 0;
    }
    int rc = g_ssl.SSL_connect(c->ssl);
    if (rc != 1) {
        char msg[96];
        snprintf(msg, sizeof(msg), "SSL_connect failed (err=%d)", g_ssl.SSL_get_error(c->ssl, rc));
        set_err(msg);
        linux_release_slot(c);
        return 0;
    }
    set_err("");
    return (int64_t)(slot + 1);
}

int32_t cdj_tls_write(int64_t handle, const uint8_t *buf, int32_t len) {
    if (handle <= 0 || handle > MAX_TLS_CONNS || !buf || len < 0) return -1;
    LinuxTlsConn *c = &g_conns[handle - 1];
    if (!c->in_use || !c->ssl) return -1;
    if (len == 0) return 0;
    int sent = 0;
    while (sent < len) {
        int n = g_ssl.SSL_write(c->ssl, buf + sent, len - sent);
        if (n <= 0) {
            set_err("SSL_write failed");
            return -1;
        }
        sent += n;
    }
    return sent;
}

int32_t cdj_tls_read(int64_t handle, uint8_t *buf, int32_t cap, int32_t timeout_ms) {
    if (handle <= 0 || handle > MAX_TLS_CONNS || !buf || cap <= 0) return -1;
    LinuxTlsConn *c = &g_conns[handle - 1];
    if (!c->in_use || !c->ssl) return -1;
    if (g_ssl.SSL_pending(c->ssl) == 0) {
        struct pollfd pfd = { c->fd, POLLIN, 0 };
        int pr = poll(&pfd, 1, timeout_ms < 0 ? 0 : timeout_ms);
        if (pr == 0) return 0;
        if (pr < 0) {
            if (errno == EINTR) return 0;
            set_err("poll failed");
            return -1;
        }
    }
    int n = g_ssl.SSL_read(c->ssl, buf, cap);
    if (n > 0) return n;
    int err = g_ssl.SSL_get_error(c->ssl, n);
    if (err == 2 /* SSL_ERROR_WANT_READ */ || err == 3 /* SSL_ERROR_WANT_WRITE */) {
        return 0;
    }
    set_err(n == 0 ? "EOF" : "SSL_read failed");
    return -1;
}

void cdj_tls_close(int64_t handle) {
    if (handle <= 0 || handle > MAX_TLS_CONNS) return;
    linux_release_slot(&g_conns[handle - 1]);
}
#endif
