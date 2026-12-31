/*
 * macOS Network.framework TLS 1.2 + TLS 1.3 TCP client bridge for CrowdDJ Blood.
 * Compiled as Objective-C (.m) so Apple Clang enables blocks (^) without needing
 * `-fblocks` in package.blood c_flags, and wraps calls in @autoreleasepool so
 * background Blood worker threads do not leak autoreleased objects.
 */

#include <Network/Network.h>
#include <dispatch/dispatch.h>
#include <errno.h>
#include <pthread.h>
#include <stdbool.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <time.h>

#define MAX_TLS_CONNS 32
#define ERR_BUF_LEN 256

#if defined(__has_feature) && __has_feature(objc_arc)
#define CDJ_NW_RELEASE(x) ((void)((x) = nil))
#define CDJ_DISPATCH_RELEASE(x) ((void)((x) = nil))
#else
#define CDJ_NW_RELEASE(x) do { if (x) { nw_release(x); (x) = NULL; } } while (0)
#define CDJ_DISPATCH_RELEASE(x) do { if (x) { dispatch_release(x); (x) = NULL; } } while (0)
#endif

static _Thread_local char g_last_err[ERR_BUF_LEN];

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

typedef struct {
    pthread_mutex_t mu;
    pthread_cond_t cv;
    int refcount;
    nw_connection_t conn;
    dispatch_queue_t queue;
    int ready;
    int failed;
    int cancelled;
    int state_done;
    char err_msg[ERR_BUF_LEN];
    uint8_t *rx_buf;
    size_t rx_off;
    size_t rx_len;
    size_t rx_cap;
    int rx_pending;
    int rx_eof;
    int rx_err;
} MacTlsState;

typedef struct {
    int in_use;
    MacTlsState *st;
} MacTlsConn;

typedef struct {
    pthread_mutex_t mu;
    pthread_cond_t cv;
    int refcount;
    int done;
    int failed;
    char err_msg[ERR_BUF_LEN];
} MacSendWait;

static MacTlsConn g_conns[MAX_TLS_CONNS];
static pthread_mutex_t g_lock = PTHREAD_MUTEX_INITIALIZER;

static void mac_deadline_from_ms(int32_t timeout_ms, struct timespec *ts) {
    clock_gettime(CLOCK_REALTIME, ts);
    if (timeout_ms < 0) timeout_ms = 0;
    ts->tv_sec += timeout_ms / 1000;
    long add_ns = (long)(timeout_ms % 1000) * 1000000L;
    ts->tv_nsec += add_ns;
    if (ts->tv_nsec >= 1000000000L) {
        ts->tv_sec += 1;
        ts->tv_nsec -= 1000000000L;
    }
}

static void mac_format_nw_error(nw_error_t error, const char *prefix, char *out, size_t out_cap) {
    if (!error) {
        snprintf(out, out_cap, "%s", prefix);
        return;
    }
    nw_error_domain_t dom = nw_error_get_error_domain(error);
    int code = nw_error_get_error_code(error);
    snprintf(out, out_cap, "%s (domain=%d code=%d)", prefix, (int)dom, code);
}

static int mac_append_bytes(uint8_t **buf, size_t *len, size_t *cap, const uint8_t *data, size_t n) {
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

static void mac_state_unref(MacTlsState *st) {
    if (!st) return;
    pthread_mutex_lock(&st->mu);
    st->refcount -= 1;
    int destroy = (st->refcount == 0);
    pthread_mutex_unlock(&st->mu);
    if (destroy) {
        pthread_cond_destroy(&st->cv);
        pthread_mutex_destroy(&st->mu);
        free(st->rx_buf);
        st->rx_buf = NULL;
        CDJ_NW_RELEASE(st->conn);
        CDJ_DISPATCH_RELEASE(st->queue);
        free(st);
    }
}

static MacTlsState *mac_acquire_conn(int64_t handle) {
    if (handle <= 0 || handle > MAX_TLS_CONNS) return NULL;
    pthread_mutex_lock(&g_lock);
    MacTlsConn *c = &g_conns[handle - 1];
    MacTlsState *st = (c->in_use && c->st) ? c->st : NULL;
    if (st) {
        pthread_mutex_lock(&st->mu);
        st->refcount += 1;
        pthread_mutex_unlock(&st->mu);
    }
    pthread_mutex_unlock(&g_lock);
    return st;
}

static void mac_send_wait_unref(MacSendWait *w) {
    if (!w) return;
    pthread_mutex_lock(&w->mu);
    w->refcount -= 1;
    int destroy = (w->refcount == 0);
    pthread_mutex_unlock(&w->mu);
    if (destroy) {
        pthread_cond_destroy(&w->cv);
        pthread_mutex_destroy(&w->mu);
        free(w);
    }
}

static int mac_drain_rx(MacTlsState *st, uint8_t *out, int32_t cap) {
    size_t avail = st->rx_len - st->rx_off;
    if (avail == 0) return 0;
    size_t take = avail > (size_t)cap ? (size_t)cap : avail;
    memcpy(out, st->rx_buf + st->rx_off, take);
    st->rx_off += take;
    if (st->rx_off == st->rx_len) {
        st->rx_off = 0;
        st->rx_len = 0;
    }
    return (int)take;
}

static void mac_cancel_and_wait(MacTlsState *st) {
    if (!st) return;
    nw_connection_cancel(st->conn);
    struct timespec deadline;
    mac_deadline_from_ms(2000, &deadline);
    pthread_mutex_lock(&st->mu);
    while (!st->cancelled) {
        int wr = pthread_cond_timedwait(&st->cv, &st->mu, &deadline);
        if (wr == ETIMEDOUT || wr != 0) break;
    }
    pthread_mutex_unlock(&st->mu);
}

int64_t cdj_tls_connect(const uint8_t *host_ptr, int32_t host_len, uint16_t port, int32_t timeout_ms) {
    @autoreleasepool {
        char host[256];
        copy_host(host_ptr, host_len, host, sizeof(host));
        if (host[0] == '\0') {
            set_err("empty host");
            return 0;
        }

        char port_str[16];
        snprintf(port_str, sizeof(port_str), "%u", (unsigned)port);

        pthread_mutex_lock(&g_lock);
        int slot = -1;
        for (int i = 0; i < MAX_TLS_CONNS; i++) {
            if (!g_conns[i].in_use) {
                slot = i;
                g_conns[i].in_use = 1;
                g_conns[i].st = NULL;
                break;
            }
        }
        pthread_mutex_unlock(&g_lock);

        if (slot < 0) {
            set_err("max TLS connections reached");
            return 0;
        }

        nw_endpoint_t ep = nw_endpoint_create_host(host, port_str);
        nw_parameters_t params = nw_parameters_create_secure_tcp(
            NW_PARAMETERS_DEFAULT_CONFIGURATION,
            NW_PARAMETERS_DEFAULT_CONFIGURATION
        );
        if (!ep || !params) {
            CDJ_NW_RELEASE(ep);
            CDJ_NW_RELEASE(params);
            pthread_mutex_lock(&g_lock);
            g_conns[slot].in_use = 0;
            pthread_mutex_unlock(&g_lock);
            set_err("nw_parameters/endpoint creation failed");
            return 0;
        }

        nw_connection_t conn = nw_connection_create(ep, params);
        CDJ_NW_RELEASE(ep);
        CDJ_NW_RELEASE(params);
        if (!conn) {
            pthread_mutex_lock(&g_lock);
            g_conns[slot].in_use = 0;
            pthread_mutex_unlock(&g_lock);
            set_err("nw_connection_create failed");
            return 0;
        }

        dispatch_queue_t queue = dispatch_queue_create("com.mrpoundsign.crowddj.tls", DISPATCH_QUEUE_SERIAL);
        MacTlsState *st = (MacTlsState *)calloc(1, sizeof(MacTlsState));
        if (!queue || !st) {
            CDJ_NW_RELEASE(conn);
            CDJ_DISPATCH_RELEASE(queue);
            free(st);
            pthread_mutex_lock(&g_lock);
            g_conns[slot].in_use = 0;
            pthread_mutex_unlock(&g_lock);
            set_err("out of memory");
            return 0;
        }

        pthread_mutex_init(&st->mu, NULL);
        pthread_cond_init(&st->cv, NULL);
        st->refcount = 2; /* 1 for g_conns[slot], 1 for state handler block */
        st->conn = conn;
        st->queue = queue;

        nw_connection_set_queue(conn, queue);
        nw_connection_set_state_changed_handler(conn, ^(nw_connection_state_t state, nw_error_t error) {
            int drop_state_ref = 0;
            pthread_mutex_lock(&st->mu);
            switch (state) {
                case nw_connection_state_ready:
                    st->ready = 1;
                    pthread_cond_broadcast(&st->cv);
                    break;
                case nw_connection_state_waiting:
                    if (error) {
                        mac_format_nw_error(error, "TLS connect failed", st->err_msg, sizeof(st->err_msg));
                        st->failed = 1;
                        pthread_cond_broadcast(&st->cv);
                    }
                    break;
                case nw_connection_state_failed:
                    mac_format_nw_error(error, "TLS connect failed", st->err_msg, sizeof(st->err_msg));
                    st->failed = 1;
                    st->rx_err = 1;
                    pthread_cond_broadcast(&st->cv);
                    break;
                case nw_connection_state_cancelled:
                    st->cancelled = 1;
                    st->rx_eof = 1;
                    if (!st->state_done) {
                        st->state_done = 1;
                        drop_state_ref = 1;
                    }
                    pthread_cond_broadcast(&st->cv);
                    break;
                default:
                    break;
            }
            pthread_mutex_unlock(&st->mu);
            if (drop_state_ref) {
                mac_state_unref(st);
            }
        });

        nw_connection_start(conn);

        int32_t wait_ms = timeout_ms > 0 ? timeout_ms : 8000;
        struct timespec deadline;
        mac_deadline_from_ms(wait_ms, &deadline);

        int ok = 0;
        char err_copy[ERR_BUF_LEN];
        err_copy[0] = '\0';

        pthread_mutex_lock(&st->mu);
        while (!st->ready && !st->failed && !st->cancelled) {
            int wr = pthread_cond_timedwait(&st->cv, &st->mu, &deadline);
            if (wr == ETIMEDOUT) {
                snprintf(err_copy, sizeof(err_copy), "TLS connect timed out");
                break;
            }
            if (wr != 0) {
                snprintf(err_copy, sizeof(err_copy), "TLS connect wait failed");
                break;
            }
        }
        if (st->ready && !st->failed && !st->cancelled) {
            ok = 1;
        } else if (err_copy[0] == '\0') {
            if (st->err_msg[0] != '\0') {
                snprintf(err_copy, sizeof(err_copy), "%s", st->err_msg);
            } else {
                snprintf(err_copy, sizeof(err_copy), "TLS connect failed");
            }
        }
        pthread_mutex_unlock(&st->mu);

        if (!ok) {
            set_err(err_copy);
            mac_cancel_and_wait(st);
            pthread_mutex_lock(&g_lock);
            g_conns[slot].st = NULL;
            g_conns[slot].in_use = 0;
            pthread_mutex_unlock(&g_lock);
            mac_state_unref(st);
            return 0;
        }

        pthread_mutex_lock(&g_lock);
        g_conns[slot].st = st;
        pthread_mutex_unlock(&g_lock);

        set_err("");
        return (int64_t)(slot + 1);
    }
}

int32_t cdj_tls_write(int64_t handle, const uint8_t *buf, int32_t len) {
    @autoreleasepool {
        if (!buf || len < 0) return -1;
        if (len == 0) return 0;
        MacTlsState *st = mac_acquire_conn(handle);
        if (!st) return -1;

        MacSendWait *w = (MacSendWait *)calloc(1, sizeof(MacSendWait));
        if (!w) {
            mac_state_unref(st);
            set_err("out of memory");
            return -1;
        }
        pthread_mutex_init(&w->mu, NULL);
        pthread_cond_init(&w->cv, NULL);
        w->refcount = 2; /* 1 for caller, 1 for send completion block */

        dispatch_data_t dd = dispatch_data_create(buf, (size_t)len, NULL, DISPATCH_DATA_DESTRUCTOR_DEFAULT);
        if (!dd) {
            pthread_cond_destroy(&w->cv);
            pthread_mutex_destroy(&w->mu);
            free(w);
            mac_state_unref(st);
            set_err("dispatch_data_create failed");
            return -1;
        }

        nw_connection_send(st->conn, dd, NW_CONNECTION_DEFAULT_MESSAGE_CONTEXT, true, ^(nw_error_t error) {
            pthread_mutex_lock(&w->mu);
            if (error) {
                mac_format_nw_error(error, "TLS write failed", w->err_msg, sizeof(w->err_msg));
                w->failed = 1;
            }
            w->done = 1;
            pthread_cond_broadcast(&w->cv);
            pthread_mutex_unlock(&w->mu);
            mac_send_wait_unref(w);
        });
        CDJ_DISPATCH_RELEASE(dd);

        struct timespec deadline;
        mac_deadline_from_ms(30000, &deadline);
        int failed = 0;
        char err_copy[ERR_BUF_LEN];
        err_copy[0] = '\0';

        pthread_mutex_lock(&w->mu);
        while (!w->done) {
            int wr = pthread_cond_timedwait(&w->cv, &w->mu, &deadline);
            if (wr == ETIMEDOUT) {
                failed = 1;
                snprintf(err_copy, sizeof(err_copy), "TLS write timed out");
                break;
            }
            if (wr != 0) {
                failed = 1;
                snprintf(err_copy, sizeof(err_copy), "TLS write wait failed");
                break;
            }
        }
        if (!failed && w->failed) {
            failed = 1;
            snprintf(err_copy, sizeof(err_copy), "%s", w->err_msg[0] ? w->err_msg : "TLS write failed");
        }
        pthread_mutex_unlock(&w->mu);

        mac_send_wait_unref(w);
        mac_state_unref(st);

        if (failed) {
            set_err(err_copy);
            return -1;
        }
        return len;
    }
}

int32_t cdj_tls_read(int64_t handle, uint8_t *buf, int32_t cap, int32_t timeout_ms) {
    @autoreleasepool {
        if (!buf || cap <= 0) return -1;
        MacTlsState *st = mac_acquire_conn(handle);
        if (!st) return -1;

        struct timespec deadline;
        mac_deadline_from_ms(timeout_ms, &deadline);

        pthread_mutex_lock(&st->mu);
        int got = mac_drain_rx(st, buf, cap);
        if (got > 0) {
            pthread_mutex_unlock(&st->mu);
            mac_state_unref(st);
            return got;
        }
        if (st->rx_eof) {
            pthread_mutex_unlock(&st->mu);
            mac_state_unref(st);
            set_err("EOF");
            return -1;
        }
        if (st->rx_err) {
            char err_copy[ERR_BUF_LEN];
            snprintf(err_copy, sizeof(err_copy), "%s", st->err_msg[0] ? st->err_msg : "TLS read failed");
            pthread_mutex_unlock(&st->mu);
            mac_state_unref(st);
            set_err(err_copy);
            return -1;
        }

        if (!st->rx_pending) {
            st->rx_pending = 1;
            st->refcount += 1;
            nw_connection_receive(
                st->conn, 1, 65536,
                ^(dispatch_data_t content, nw_content_context_t context, bool is_complete, nw_error_t error) {
                    (void)context;
                    pthread_mutex_lock(&st->mu);
                    if (content != NULL) {
                        dispatch_data_apply(content, ^bool(dispatch_data_t region, size_t offset, const void *buffer, size_t size) {
                            (void)region;
                            (void)offset;
                            if (size > 0 && buffer != NULL) {
                                if (!mac_append_bytes(&st->rx_buf, &st->rx_len, &st->rx_cap, (const uint8_t *)buffer, size)) {
                                    snprintf(st->err_msg, sizeof(st->err_msg), "out of memory");
                                    st->rx_err = 1;
                                    return false;
                                }
                            }
                            return true;
                        });
                    }
                    if (error != NULL) {
                        mac_format_nw_error(error, "TLS read failed", st->err_msg, sizeof(st->err_msg));
                        st->rx_err = 1;
                    } else if (is_complete) {
                        st->rx_eof = 1;
                    }
                    st->rx_pending = 0;
                    pthread_cond_broadcast(&st->cv);
                    pthread_mutex_unlock(&st->mu);
                    mac_state_unref(st);
                }
            );
        }

        while (st->rx_len == st->rx_off && !st->rx_eof && !st->rx_err) {
            int wr = pthread_cond_timedwait(&st->cv, &st->mu, &deadline);
            if (wr == ETIMEDOUT) {
                /* Keep the single outstanding receive alive across read timeouts. */
                pthread_mutex_unlock(&st->mu);
                mac_state_unref(st);
                return 0;
            }
            if (wr != 0) {
                pthread_mutex_unlock(&st->mu);
                mac_state_unref(st);
                set_err("TLS read wait failed");
                return -1;
            }
        }

        got = mac_drain_rx(st, buf, cap);
        if (got > 0) {
            pthread_mutex_unlock(&st->mu);
            mac_state_unref(st);
            return got;
        }
        if (st->rx_eof) {
            pthread_mutex_unlock(&st->mu);
            mac_state_unref(st);
            set_err("EOF");
            return -1;
        }
        if (st->rx_err) {
            char err_copy[ERR_BUF_LEN];
            snprintf(err_copy, sizeof(err_copy), "%s", st->err_msg[0] ? st->err_msg : "TLS read failed");
            pthread_mutex_unlock(&st->mu);
            mac_state_unref(st);
            set_err(err_copy);
            return -1;
        }

        pthread_mutex_unlock(&st->mu);
        mac_state_unref(st);
        return 0;
    }
}

void cdj_tls_close(int64_t handle) {
    @autoreleasepool {
        if (handle <= 0 || handle > MAX_TLS_CONNS) return;
        pthread_mutex_lock(&g_lock);
        MacTlsState *st = g_conns[handle - 1].st;
        g_conns[handle - 1].st = NULL;
        g_conns[handle - 1].in_use = 0;
        pthread_mutex_unlock(&g_lock);
        if (!st) return;
        mac_cancel_and_wait(st);
        mac_state_unref(st);
    }
}
