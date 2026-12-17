// Force-include in MSVC test builds only. Calls in other modules and the
// original Windows entry points are untouched. The bytes are NOT secure.
#pragma once
#include <winsock2.h>
#include <windows.h>
#include <bcrypt.h>
#include <objbase.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

// selectany shares one stream across translation units in this executable.
typedef struct {
    INIT_ONCE once;
    SRWLOCK lock;
    BOOL active;
    ULONGLONG base, seed;
    HANDLE clock;
} doppel_state;

#ifdef __cplusplus
extern "C" {
#endif
__declspec(selectany) doppel_state doppel_win32 = {0};
#ifdef __cplusplus
}
#endif

static BOOL CALLBACK doppel_init(PINIT_ONCE once, PVOID param, PVOID *context) {
    (void)once;
    (void)param;
    (void)context;
    doppel_state *s = &doppel_win32;
    char settings[64];
    int stepped;
    DWORD n = GetEnvironmentVariableA("DOPPEL_INTERNAL_WIN32", settings, sizeof(settings));
    if (!n || n >= sizeof(settings) ||
        sscanf_s(settings, "%llu %llx %d", &s->base, &s->seed, &stepped) != 3)
        return TRUE;
    s->active = TRUE;
    if (!stepped) return TRUE;
    WCHAR *path = NULL;
    size_t len;
    if (!_wdupenv_s(&path, &len, L"DOPPEL_CLOCK_FILE") && path) {
        // Keep a shared, non-inheritable handle for the lifetime of the app.
        s->clock = CreateFileW(path, GENERIC_READ, FILE_SHARE_READ | FILE_SHARE_WRITE |
                               FILE_SHARE_DELETE, NULL, OPEN_EXISTING, 0, NULL);
        free(path);
    }
    return TRUE;
}

static BOOL doppel_active(void) {
    DWORD saved = GetLastError();
    InitOnceExecuteOnce(&doppel_win32.once, doppel_init, NULL, NULL);
    SetLastError(saved);
    return doppel_win32.active;
}

static BOOL doppel_read_ns(LONGLONG *ns) {
    OVERLAPPED at = {0};
    DWORD n;
    return ReadFile(doppel_win32.clock, ns, sizeof(*ns), &n, &at) && n == sizeof(*ns);
}

static void doppel_now(FILETIME *out) {
    DWORD saved = GetLastError();
    ULONGLONG ticks = doppel_win32.base;
    if (doppel_win32.clock && doppel_win32.clock != INVALID_HANDLE_VALUE) {
        // As in internal/clock, require two matching reads of the 8-byte file.
        LONGLONG a, b;
        while (doppel_read_ns(&a) && doppel_read_ns(&b)) {
            if (a != b) continue;
            ULONGLONG current = 116444736000000000ULL + a / 100;
            if (current > ticks) ticks = current;
            break;
        }
    }
    out->dwLowDateTime = (DWORD)ticks;
    out->dwHighDateTime = (DWORD)(ticks >> 32);
    SetLastError(saved);
}

static __inline void WINAPI doppel_filetime(LPFILETIME out) {
    if (doppel_active()) doppel_now(out);
    else GetSystemTimeAsFileTime(out);
}

#if _WIN32_WINNT >= 0x0602
static __inline void WINAPI doppel_precise(LPFILETIME out) {
    if (doppel_active()) doppel_now(out);
    else GetSystemTimePreciseAsFileTime(out);
}
#define GetSystemTimePreciseAsFileTime doppel_precise
#endif

static __inline void WINAPI doppel_systemtime(LPSYSTEMTIME out) {
    if (!doppel_active()) {
        GetSystemTime(out);
        return;
    }
    FILETIME ft;
    doppel_now(&ft);
    FileTimeToSystemTime(&ft, out);
}

static __inline void WINAPI doppel_localtime(LPSYSTEMTIME out) {
    SYSTEMTIME utc;
    if (doppel_active()) {
        doppel_systemtime(&utc);
        if (SystemTimeToTzSpecificLocalTime(NULL, &utc, out)) return;
    }
    GetLocalTime(out);
}

// SplitMix64, serialized per call. Parallel callers still depend on draw order.
static void doppel_fill(PUCHAR buf, ULONG len) {
    AcquireSRWLockExclusive(&doppel_win32.lock);
    while (len) {
        ULONGLONG v = (doppel_win32.seed += 0x9e3779b97f4a7c15ULL);
        v = (v ^ (v >> 30)) * 0xbf58476d1ce4e5b9ULL;
        v = (v ^ (v >> 27)) * 0x94d049bb133111ebULL;
        v ^= v >> 31;
        ULONG n = len < 8 ? len : 8;
        memcpy(buf, &v, n);
        buf += n;
        len -= n;
    }
    ReleaseSRWLockExclusive(&doppel_win32.lock);
}

static __inline NTSTATUS WINAPI doppel_random(BCRYPT_ALG_HANDLE alg, PUCHAR buf, ULONG len, ULONG flags) {
    if (alg || flags != BCRYPT_USE_SYSTEM_PREFERRED_RNG || !buf || !len || !doppel_active())
        return BCryptGenRandom(alg, buf, len, flags);
    doppel_fill(buf, len);
    return 0;
}

static __inline HRESULT WINAPI doppel_guid(GUID *id) {
    if (!id || !doppel_active()) return CoCreateGuid(id);
    doppel_fill((PUCHAR)id, sizeof(*id));
    id->Data3 = (id->Data3 & 0x0fff) | 0x4000;
    id->Data4[0] = (id->Data4[0] & 0x3f) | 0x80;
    return S_OK;
}

#define GetSystemTimeAsFileTime doppel_filetime
#define GetSystemTime doppel_systemtime
#define GetLocalTime doppel_localtime
#define BCryptGenRandom doppel_random
#define CoCreateGuid doppel_guid
