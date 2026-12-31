// OS-native credential storage bridge for CrowdDJ (Blood):
// - Windows: advapi32 CredWriteW / CredReadW / CredDeleteW (Windows Credential Manager)
//            with target prefix "CrowdDJ/" and transparent chunked storage up to 64 KiB
//            (key#__meta__ + key#0, key#1, ... at 2000 bytes per chunk) to stay safely
//            below Windows CredMan's 2560-byte CRED_MAX_CREDENTIAL_BLOB_SIZE limit.
// - macOS: Security.framework Keychain Services (service "CrowdDJ", account = key),
//          with clean in-process memory fallback when running headless without a keychain.
// - Linux: dlopen("libsecret-1.so.0") Secret Service API, with clean in-process memory
//          fallback (64 KiB per slot) when running headless without a D-Bus keyring daemon.

#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#define CDJ_MAX_SECRET_LEN 65536
#define CDJ_MAX_KEY_LEN 256
#define CDJ_CHUNK_SIZE 2000
#define CDJ_MAX_CHUNKS ((CDJ_MAX_SECRET_LEN + CDJ_CHUNK_SIZE - 1) / CDJ_CHUNK_SIZE)

static void copy_cstr(const uint8_t *src, int32_t len, char *dst, size_t dst_cap) {
    if (!dst || dst_cap == 0) return;
    if (!src || len <= 0) {
        dst[0] = '\0';
        return;
    }
    size_t n = (size_t)len;
    if (n >= dst_cap) n = dst_cap - 1;
    memcpy(dst, src, n);
    dst[n] = '\0';
}

#ifdef _WIN32
#define WIN32_LEAN_AND_MEAN
#include <windows.h>
#include <wincred.h>

static int build_target_w(const char *key, const char *suffix, wchar_t *out, int out_cap) {
    if (!key || !out || out_cap <= 0) return 0;
    const char prefix[] = "CrowdDJ/";
    char full[512];
    size_t plen = strlen(prefix);
    size_t klen = strlen(key);
    size_t slen = suffix ? strlen(suffix) : 0;
    if (plen + klen + slen + 1 > sizeof(full)) return 0;
    memcpy(full, prefix, plen);
    memcpy(full + plen, key, klen);
    if (slen > 0) {
        memcpy(full + plen + klen, suffix, slen);
    }
    full[plen + klen + slen] = '\0';
    return MultiByteToWideChar(CP_UTF8, 0, full, -1, out, out_cap) > 0;
}

static int cred_write_raw(const wchar_t *target, const uint8_t *data, size_t len) {
    CREDENTIALW cred;
    memset(&cred, 0, sizeof(cred));
    cred.Type = CRED_TYPE_GENERIC;
    cred.TargetName = (LPWSTR)target;
    cred.CredentialBlobSize = (DWORD)len;
    cred.CredentialBlob = (LPBYTE)data;
    cred.Persist = CRED_PERSIST_LOCAL_MACHINE;
    cred.UserName = L"CrowdDJ";
    return CredWriteW(&cred, 0) ? 1 : 0;
}

static int cred_delete_raw(const wchar_t *target) {
    if (CredDeleteW(target, CRED_TYPE_GENERIC, 0)) return 1;
    return GetLastError() == ERROR_NOT_FOUND ? 1 : 0;
}

static int read_meta_chunks(const char *key, int32_t *out_gen, int32_t *out_total, int32_t *out_count) {
    wchar_t meta_target[512];
    if (!build_target_w(key, "#__meta__", meta_target, 512)) return 0;
    PCREDENTIALW pcred = NULL;
    if (!CredReadW(meta_target, CRED_TYPE_GENERIC, 0, &pcred) || !pcred) {
        return 0;
    }
    char meta[64];
    size_t mlen = (size_t)pcred->CredentialBlobSize;
    if (mlen >= sizeof(meta)) mlen = sizeof(meta) - 1;
    if (mlen > 0 && pcred->CredentialBlob) {
        memcpy(meta, pcred->CredentialBlob, mlen);
    }
    meta[mlen] = '\0';
    CredFree(pcred);

    int gen = 0;
    int total = 0;
    int count = 0;
    if (sscanf(meta, "%d:%d:%d", &gen, &total, &count) == 3) {
        if (gen < 1) return 0;
    } else if (sscanf(meta, "%d:%d", &total, &count) == 2) {
        gen = 0; // legacy unversioned chunk format
    } else {
        return 0;
    }
    if (total < 0 || total > CDJ_MAX_SECRET_LEN) return 0;
    if (count < 1 || count > CDJ_MAX_CHUNKS) return 0;
    if (out_gen) *out_gen = (int32_t)gen;
    if (out_total) *out_total = (int32_t)total;
    if (out_count) *out_count = (int32_t)count;
    return 1;
}

static void format_chunk_suffix(int32_t gen, int32_t idx, char *buf, size_t cap) {
    if (gen > 0) {
        snprintf(buf, cap, "#g%d#%d", (int)gen, (int)idx);
    } else {
        snprintf(buf, cap, "#%d", (int)idx);
    }
}

static void delete_chunk_set(const char *key, int32_t gen, int32_t from_idx, int32_t count) {
    char suffix[48];
    wchar_t target[512];
    for (int32_t i = from_idx; i < count; i++) {
        format_chunk_suffix(gen, i, suffix, sizeof(suffix));
        if (build_target_w(key, suffix, target, 512)) {
            (void)cred_delete_raw(target);
        }
    }
}

static void delete_all_chunks_and_meta(const char *key) {
    int32_t old_gen = 0;
    int32_t old_total = 0;
    int32_t old_count = 0;
    if (read_meta_chunks(key, &old_gen, &old_total, &old_count)) {
        delete_chunk_set(key, old_gen, 0, old_count);
    }
    wchar_t meta_target[512];
    if (build_target_w(key, "#__meta__", meta_target, 512)) {
        (void)cred_delete_raw(meta_target);
    }
}

int32_t cdj_secret_set(const uint8_t *key_p, int32_t key_len, const uint8_t *val_p, int32_t val_len) {
    char key[CDJ_MAX_KEY_LEN];
    copy_cstr(key_p, key_len, key, sizeof(key));
    if (!key[0]) return 0;
    if (val_len < 0 || val_len > CDJ_MAX_SECRET_LEN) return 0;

    int32_t old_gen = 0;
    int32_t old_total = 0;
    int32_t old_count = 0;
    int had_meta = read_meta_chunks(key, &old_gen, &old_total, &old_count);

    // Small secret: fits in a single CredMan entry; write before removing old chunks.
    if (val_len <= CDJ_CHUNK_SIZE) {
        wchar_t target[512];
        if (!build_target_w(key, NULL, target, 512)) return 0;
        const uint8_t empty = 0;
        const uint8_t *ptr = (val_p && val_len > 0) ? val_p : &empty;
        if (!cred_write_raw(target, ptr, (size_t)val_len)) return 0;
        if (had_meta) {
            delete_chunk_set(key, old_gen, 0, old_count);
            wchar_t meta_target[512];
            if (build_target_w(key, "#__meta__", meta_target, 512)) {
                (void)cred_delete_raw(meta_target);
            }
        }
        return 1;
    }

    // Large secret: write new generation chunks first, swap #__meta__ atomically,
    // and only then delete the previous generation so mid-loop failures never corrupt
    // an existing credential.
    int32_t count = (val_len + CDJ_CHUNK_SIZE - 1) / CDJ_CHUNK_SIZE;
    if (count > CDJ_MAX_CHUNKS) return 0;
    int32_t new_gen = (had_meta && old_gen > 0 && old_gen < 1000000000) ? (old_gen + 1) : 1;

    char suffix[48];
    wchar_t target[512];
    for (int32_t i = 0; i < count; i++) {
        int32_t offset = i * CDJ_CHUNK_SIZE;
        int32_t chunk_len = val_len - offset;
        if (chunk_len > CDJ_CHUNK_SIZE) chunk_len = CDJ_CHUNK_SIZE;
        format_chunk_suffix(new_gen, i, suffix, sizeof(suffix));
        if (!build_target_w(key, suffix, target, 512)) {
            delete_chunk_set(key, new_gen, 0, i);
            return 0;
        }
        if (!cred_write_raw(target, val_p + offset, (size_t)chunk_len)) {
            delete_chunk_set(key, new_gen, 0, i);
            return 0;
        }
    }

    char meta[64];
    int mlen = snprintf(meta, sizeof(meta), "%d:%d:%d", (int)new_gen, (int)val_len, (int)count);
    if (mlen <= 0) {
        delete_chunk_set(key, new_gen, 0, count);
        return 0;
    }
    wchar_t meta_target[512];
    if (!build_target_w(key, "#__meta__", meta_target, 512)) {
        delete_chunk_set(key, new_gen, 0, count);
        return 0;
    }
    if (!cred_write_raw(meta_target, (const uint8_t *)meta, (size_t)mlen)) {
        delete_chunk_set(key, new_gen, 0, count);
        return 0;
    }

    // Swap succeeded: clean up previous generation chunks and any direct single-blob entry.
    if (had_meta) {
        delete_chunk_set(key, old_gen, 0, old_count);
    }
    if (build_target_w(key, NULL, target, 512)) {
        (void)cred_delete_raw(target);
    }
    return 1;
}

int32_t cdj_secret_get(const uint8_t *key_p, int32_t key_len, uint8_t *dst, int32_t cap) {
    char key[CDJ_MAX_KEY_LEN];
    copy_cstr(key_p, key_len, key, sizeof(key));
    if (!key[0] || !dst || cap <= 0) return -1;

    int32_t gen = 0;
    int32_t total = 0;
    int32_t count = 0;
    if (read_meta_chunks(key, &gen, &total, &count)) {
        int32_t written = 0;
        char suffix[48];
        wchar_t target[512];
        for (int32_t i = 0; i < count; i++) {
            format_chunk_suffix(gen, i, suffix, sizeof(suffix));
            if (!build_target_w(key, suffix, target, 512)) return -1;
            PCREDENTIALW pcred = NULL;
            if (!CredReadW(target, CRED_TYPE_GENERIC, 0, &pcred) || !pcred) {
                return -1;
            }
            int32_t clen = (int32_t)pcred->CredentialBlobSize;
            if (clen > 0 && pcred->CredentialBlob && written < cap) {
                int32_t copy_len = clen;
                if (written + copy_len > cap) copy_len = cap - written;
                memcpy(dst + written, pcred->CredentialBlob, (size_t)copy_len);
            }
            written += clen;
            CredFree(pcred);
        }
        if (written != total) return -1;
        return written <= cap ? written : cap;
    }

    wchar_t target[512];
    if (!build_target_w(key, NULL, target, 512)) return -1;
    PCREDENTIALW pcred = NULL;
    if (!CredReadW(target, CRED_TYPE_GENERIC, 0, &pcred) || !pcred) {
        return -1;
    }
    int32_t len = (int32_t)pcred->CredentialBlobSize;
    if (len > cap) len = cap;
    if (len > 0 && pcred->CredentialBlob) {
        memcpy(dst, pcred->CredentialBlob, (size_t)len);
    }
    CredFree(pcred);
    return len;
}

int32_t cdj_secret_delete(const uint8_t *key_p, int32_t key_len) {
    char key[CDJ_MAX_KEY_LEN];
    copy_cstr(key_p, key_len, key, sizeof(key));
    if (!key[0]) return 0;

    delete_all_chunks_and_meta(key);
    wchar_t target[512];
    if (!build_target_w(key, NULL, target, 512)) return 0;
    return cred_delete_raw(target);
}

int32_t cdj_secret_backend(uint8_t *dst, int32_t cap) {
    const char *name = "windows-credman";
    int32_t len = (int32_t)strlen(name);
    if (len > cap) len = cap;
    if (dst && len > 0) memcpy(dst, name, (size_t)len);
    return len;
}

#else

#include <pthread.h>

// Shared in-process memory fallback (64 KiB per slot) for macOS and Linux
// when running headless without an accessible Keychain / Secret Service daemon.
typedef struct {
    char key[CDJ_MAX_KEY_LEN];
    uint8_t val[CDJ_MAX_SECRET_LEN + 1];
    int32_t val_len;
    int used;
} cdj_mem_slot_t;

#define CDJ_MEM_SLOTS 32
static pthread_mutex_t g_mu = PTHREAD_MUTEX_INITIALIZER;
static cdj_mem_slot_t g_mem[CDJ_MEM_SLOTS];

static int32_t mem_set_locked(const char *key, const uint8_t *val, int32_t val_len) {
    int free_idx = -1;
    for (int i = 0; i < CDJ_MEM_SLOTS; i++) {
        if (g_mem[i].used && strcmp(g_mem[i].key, key) == 0) {
            if (val_len > 0 && val) memcpy(g_mem[i].val, val, (size_t)val_len);
            g_mem[i].val[val_len] = '\0';
            g_mem[i].val_len = val_len;
            return 1;
        }
        if (!g_mem[i].used && free_idx < 0) free_idx = i;
    }
    if (free_idx < 0) return 0;
    g_mem[free_idx].used = 1;
    size_t klen = strlen(key);
    if (klen >= sizeof(g_mem[free_idx].key)) klen = sizeof(g_mem[free_idx].key) - 1;
    memcpy(g_mem[free_idx].key, key, klen);
    g_mem[free_idx].key[klen] = '\0';
    if (val_len > 0 && val) memcpy(g_mem[free_idx].val, val, (size_t)val_len);
    g_mem[free_idx].val[val_len] = '\0';
    g_mem[free_idx].val_len = val_len;
    return 1;
}

static int32_t mem_get_locked(const char *key, uint8_t *dst, int32_t cap) {
    for (int i = 0; i < CDJ_MEM_SLOTS; i++) {
        if (g_mem[i].used && strcmp(g_mem[i].key, key) == 0) {
            int32_t len = g_mem[i].val_len;
            if (len > cap) len = cap;
            if (len > 0) memcpy(dst, g_mem[i].val, (size_t)len);
            return len;
        }
    }
    return -1;
}

static int32_t mem_del_locked(const char *key) {
    for (int i = 0; i < CDJ_MEM_SLOTS; i++) {
        if (g_mem[i].used && strcmp(g_mem[i].key, key) == 0) {
            if (g_mem[i].val_len > 0) {
                memset(g_mem[i].val, 0, (size_t)g_mem[i].val_len);
            }
            g_mem[i].val_len = 0;
            g_mem[i].used = 0;
            g_mem[i].key[0] = '\0';
            return 1;
        }
    }
    return 1;
}

#if defined(__APPLE__)

#include <CoreFoundation/CoreFoundation.h>
#include <Security/Security.h>

static int g_kc_inited = 0;
static int g_has_keychain = 0;

static int is_headless_kc_status(OSStatus st) {
    return st == errSecInteractionNotAllowed ||
           st == errSecNoSuchKeychain ||
           st == errSecNotAvailable ||
           st == errSecUserCanceled ||
           st == errSecAuthFailed;
}

static CFMutableDictionaryRef create_kc_query(const char *key) {
    CFStringRef account = CFStringCreateWithCString(NULL, key, kCFStringEncodingUTF8);
    if (!account) return NULL;
    CFMutableDictionaryRef query = CFDictionaryCreateMutable(
        NULL, 0, &kCFTypeDictionaryKeyCallBacks, &kCFTypeDictionaryValueCallBacks);
    if (!query) {
        CFRelease(account);
        return NULL;
    }
    CFDictionarySetValue(query, kSecClass, kSecClassGenericPassword);
    CFDictionarySetValue(query, kSecAttrService, CFSTR("CrowdDJ"));
    CFDictionarySetValue(query, kSecAttrAccount, account);
    CFRelease(account);
    return query;
}

static void ensure_kc_init_locked(void) {
    if (g_kc_inited) return;
    g_kc_inited = 1;
    CFMutableDictionaryRef query = create_kc_query("__crowddj_probe__");
    if (!query) return;
    CFDictionarySetValue(query, kSecReturnData, kCFBooleanFalse);
    CFDictionarySetValue(query, kSecMatchLimit, kSecMatchLimitOne);
    OSStatus st = SecItemCopyMatching(query, NULL);
    CFRelease(query);
    if (st == errSecSuccess || st == errSecItemNotFound) {
        g_has_keychain = 1;
    }
}

int32_t cdj_secret_set(const uint8_t *key_p, int32_t key_len, const uint8_t *val_p, int32_t val_len) {
    char key[CDJ_MAX_KEY_LEN];
    copy_cstr(key_p, key_len, key, sizeof(key));
    if (!key[0]) return 0;
    if (val_len < 0 || val_len > CDJ_MAX_SECRET_LEN) return 0;

    pthread_mutex_lock(&g_mu);
    ensure_kc_init_locked();
    if (g_has_keychain) {
        CFMutableDictionaryRef query = create_kc_query(key);
        const uint8_t empty = 0;
        const uint8_t *bytes = (val_p && val_len > 0) ? val_p : &empty;
        CFDataRef data = CFDataCreate(NULL, bytes, (CFIndex)val_len);
        CFMutableDictionaryRef attrs = CFDictionaryCreateMutable(
            NULL, 0, &kCFTypeDictionaryKeyCallBacks, &kCFTypeDictionaryValueCallBacks);
        OSStatus st = errSecAllocate;
        if (query && data && attrs) {
            CFDictionarySetValue(attrs, kSecValueData, data);
            st = SecItemUpdate(query, attrs);
            if (st == errSecItemNotFound) {
                CFDictionarySetValue(query, kSecValueData, data);
                CFDictionarySetValue(query, kSecAttrAccessible, kSecAttrAccessibleAfterFirstUnlock);
                st = SecItemAdd(query, NULL);
                if (st == errSecParam) {
                    CFDictionaryRemoveValue(query, kSecAttrAccessible);
                    st = SecItemAdd(query, NULL);
                }
            }
        }
        if (attrs) CFRelease(attrs);
        if (data) CFRelease(data);
        if (query) CFRelease(query);

        if (st == errSecSuccess) {
            (void)mem_del_locked(key);
            pthread_mutex_unlock(&g_mu);
            return 1;
        }
        if (is_headless_kc_status(st)) {
            g_has_keychain = 0;
            int32_t rc = mem_set_locked(key, val_p, val_len);
            pthread_mutex_unlock(&g_mu);
            return rc;
        }
        pthread_mutex_unlock(&g_mu);
        return 0;
    }
    int32_t rc = mem_set_locked(key, val_p, val_len);
    pthread_mutex_unlock(&g_mu);
    return rc;
}

int32_t cdj_secret_get(const uint8_t *key_p, int32_t key_len, uint8_t *dst, int32_t cap) {
    char key[CDJ_MAX_KEY_LEN];
    copy_cstr(key_p, key_len, key, sizeof(key));
    if (!key[0] || !dst || cap <= 0) return -1;

    pthread_mutex_lock(&g_mu);
    ensure_kc_init_locked();
    if (g_has_keychain) {
        CFMutableDictionaryRef query = create_kc_query(key);
        if (query) {
            CFDictionarySetValue(query, kSecReturnData, kCFBooleanTrue);
            CFDictionarySetValue(query, kSecMatchLimit, kSecMatchLimitOne);
            CFTypeRef result = NULL;
            OSStatus st = SecItemCopyMatching(query, &result);
            CFRelease(query);
            if (st == errSecSuccess && result) {
                if (CFGetTypeID(result) == CFDataGetTypeID()) {
                    CFDataRef data = (CFDataRef)result;
                    CFIndex dlen = CFDataGetLength(data);
                    if (dlen < 0) dlen = 0;
                    int32_t len = dlen > (CFIndex)cap ? cap : (int32_t)dlen;
                    const UInt8 *ptr = CFDataGetBytePtr(data);
                    if (len > 0 && ptr) memcpy(dst, ptr, (size_t)len);
                    CFRelease(result);
                    pthread_mutex_unlock(&g_mu);
                    return len;
                }
                CFRelease(result);
                pthread_mutex_unlock(&g_mu);
                return -1;
            }
            if (result) CFRelease(result);
            if (is_headless_kc_status(st)) {
                g_has_keychain = 0;
            }
        }
    }
    int32_t rc = mem_get_locked(key, dst, cap);
    pthread_mutex_unlock(&g_mu);
    return rc;
}

int32_t cdj_secret_delete(const uint8_t *key_p, int32_t key_len) {
    char key[CDJ_MAX_KEY_LEN];
    copy_cstr(key_p, key_len, key, sizeof(key));
    if (!key[0]) return 0;

    pthread_mutex_lock(&g_mu);
    ensure_kc_init_locked();
    int32_t kc_ok = 1;
    if (g_has_keychain) {
        CFMutableDictionaryRef query = create_kc_query(key);
        if (query) {
            OSStatus st = SecItemDelete(query);
            CFRelease(query);
            if (st != errSecSuccess && st != errSecItemNotFound) {
                if (is_headless_kc_status(st)) {
                    g_has_keychain = 0;
                } else {
                    kc_ok = 0;
                }
            }
        }
    }
    int32_t mem_ok = mem_del_locked(key);
    pthread_mutex_unlock(&g_mu);
    return (kc_ok && mem_ok) ? 1 : 0;
}

int32_t cdj_secret_backend(uint8_t *dst, int32_t cap) {
    pthread_mutex_lock(&g_mu);
    ensure_kc_init_locked();
    const char *name = g_has_keychain ? "macos-keychain" : "memory-fallback";
    pthread_mutex_unlock(&g_mu);
    int32_t len = (int32_t)strlen(name);
    if (len > cap) len = cap;
    if (dst && len > 0) memcpy(dst, name, (size_t)len);
    return len;
}

#else

#include <dlfcn.h>

typedef struct {
    const char *name;
    int flags;
    const struct {
        const char *name;
        int type;
    } attributes[32];
} cdj_secret_schema_t;

typedef int (*fn_store_sync_t)(const cdj_secret_schema_t *, const char *, const char *, const char *, void *, void **, ...);
typedef char *(*fn_lookup_sync_t)(const cdj_secret_schema_t *, void *, void **, ...);
typedef int (*fn_clear_sync_t)(const cdj_secret_schema_t *, void *, void **, ...);
typedef void (*fn_free_t)(char *);

static int g_inited = 0;
static int g_has_libsecret = 0;
static fn_store_sync_t g_store = NULL;
static fn_lookup_sync_t g_lookup = NULL;
static fn_clear_sync_t g_clear = NULL;
static fn_free_t g_free = NULL;

static const cdj_secret_schema_t g_schema = {
    "com.github.mrpoundsign.crowddj.blood",
    0,
    {
        { "service", 0 },
        { "key", 0 },
        { NULL, 0 }
    }
};

static void ensure_init_locked(void) {
    if (g_inited) return;
    g_inited = 1;
    // Only attempt libsecret if a D-Bus session bus is present (avoids headless hangs).
    const char *bus = getenv("DBUS_SESSION_BUS_ADDRESS");
    if (!bus || !bus[0]) return;
    void *h = dlopen("libsecret-1.so.0", RTLD_LAZY | RTLD_LOCAL);
    if (!h) return;
    g_store = (fn_store_sync_t)dlsym(h, "secret_password_store_sync");
    g_lookup = (fn_lookup_sync_t)dlsym(h, "secret_password_lookup_sync");
    g_clear = (fn_clear_sync_t)dlsym(h, "secret_password_clear_sync");
    g_free = (fn_free_t)dlsym(h, "secret_password_free");
    if (g_store && g_lookup && g_clear && g_free) {
        g_has_libsecret = 1;
    }
}

int32_t cdj_secret_set(const uint8_t *key_p, int32_t key_len, const uint8_t *val_p, int32_t val_len) {
    char key[CDJ_MAX_KEY_LEN];
    copy_cstr(key_p, key_len, key, sizeof(key));
    if (!key[0]) return 0;
    if (val_len < 0 || val_len > CDJ_MAX_SECRET_LEN) return 0;

    pthread_mutex_lock(&g_mu);
    ensure_init_locked();
    if (g_has_libsecret) {
        char *cval = (char *)malloc((size_t)val_len + 1);
        if (cval) {
            if (val_len > 0 && val_p) memcpy(cval, val_p, (size_t)val_len);
            cval[val_len] = '\0';
            void *err = NULL;
            int ok = g_store(&g_schema, "default", "CrowdDJ", cval, NULL, &err,
                             "service", "CrowdDJ", "key", key, NULL);
            memset(cval, 0, (size_t)val_len);
            free(cval);
            if (ok && !err) {
                pthread_mutex_unlock(&g_mu);
                return 1;
            }
        }
    }
    int32_t rc = mem_set_locked(key, val_p, val_len);
    pthread_mutex_unlock(&g_mu);
    return rc;
}

int32_t cdj_secret_get(const uint8_t *key_p, int32_t key_len, uint8_t *dst, int32_t cap) {
    char key[CDJ_MAX_KEY_LEN];
    copy_cstr(key_p, key_len, key, sizeof(key));
    if (!key[0] || !dst || cap <= 0) return -1;

    pthread_mutex_lock(&g_mu);
    ensure_init_locked();
    if (g_has_libsecret) {
        void *err = NULL;
        char *pw = g_lookup(&g_schema, NULL, &err,
                            "service", "CrowdDJ", "key", key, NULL);
        if (pw && !err) {
            int32_t len = (int32_t)strlen(pw);
            if (len > cap) len = cap;
            if (len > 0) memcpy(dst, pw, (size_t)len);
            g_free(pw);
            pthread_mutex_unlock(&g_mu);
            return len;
        }
        if (pw) g_free(pw);
    }
    int32_t rc = mem_get_locked(key, dst, cap);
    pthread_mutex_unlock(&g_mu);
    return rc;
}

int32_t cdj_secret_delete(const uint8_t *key_p, int32_t key_len) {
    char key[CDJ_MAX_KEY_LEN];
    copy_cstr(key_p, key_len, key, sizeof(key));
    if (!key[0]) return 0;

    pthread_mutex_lock(&g_mu);
    ensure_init_locked();
    if (g_has_libsecret) {
        void *err = NULL;
        (void)g_clear(&g_schema, NULL, &err,
                      "service", "CrowdDJ", "key", key, NULL);
    }
    int32_t rc = mem_del_locked(key);
    pthread_mutex_unlock(&g_mu);
    return rc;
}

int32_t cdj_secret_backend(uint8_t *dst, int32_t cap) {
    pthread_mutex_lock(&g_mu);
    ensure_init_locked();
    const char *name = g_has_libsecret ? "libsecret" : "memory-fallback";
    pthread_mutex_unlock(&g_mu);
    int32_t len = (int32_t)strlen(name);
    if (len > cap) len = cap;
    if (dst && len > 0) memcpy(dst, name, (size_t)len);
    return len;
}

#endif

#endif
