#include <windows.h>
#include <bcrypt.h>
#include <objbase.h>
#include <stdio.h>

// The replay sends one bodyless POST per connection.
static int receipt(HANDLE pipe) {
    char request[4096] = {0};
    DWORD used = 0, n;
    while (!strstr(request, "\r\n\r\n")) {
        if (!ReadFile(pipe, request + used, sizeof(request) - used - 1, &n, NULL) || !n)
            return 0;
        used += n;
    }
    if (strncmp(request, "POST /receipts ", 15)) return 0;

    SYSTEMTIME now;
    GUID id;
    WCHAR guid[40];
    unsigned char token[8];
    GetSystemTime(&now);
    if (FAILED(CoCreateGuid(&id)) || !StringFromGUID2(&id, guid, 40) ||
        BCryptGenRandom(NULL, token, sizeof(token), BCRYPT_USE_SYSTEM_PREFERRED_RNG))
        return 0;
    int total = 3 * 250;
    char response[512];
    int len = snprintf(response, sizeof(response),
        "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nConnection: close\r\n\r\n"
        "{\"total\":%d,\"id\":\"%ls\",\"token\":\"%02x%02x%02x%02x%02x%02x%02x%02x\","
        "\"created\":\"%04d-%02d-%02dT%02d:%02d:%02d.%03dZ\"}",
        total, guid, token[0], token[1], token[2], token[3], token[4], token[5], token[6], token[7],
        now.wYear, now.wMonth, now.wDay, now.wHour, now.wMinute, now.wSecond, now.wMilliseconds);
    return WriteFile(pipe, response, len, &n, NULL) && FlushFileBuffers(pipe);
}

int main(void) {
    WCHAR name[256], db[1024];
    if (!GetEnvironmentVariableW(L"DOPPEL_APP_SOCKET", name, 256) ||
        !GetEnvironmentVariableW(L"DOPPEL_SQLITE_PATH", db, 1024)) return 1;
    HANDLE file = CreateFileW(db, GENERIC_WRITE, FILE_SHARE_READ | FILE_SHARE_WRITE,
                              NULL, OPEN_ALWAYS, 0, NULL);
    if (file == INVALID_HANDLE_VALUE) return 2;
    CloseHandle(file);
    HANDLE pipe = CreateNamedPipeW(name, PIPE_ACCESS_DUPLEX | FILE_FLAG_FIRST_PIPE_INSTANCE,
        PIPE_TYPE_BYTE | PIPE_REJECT_REMOTE_CLIENTS, 1, 4096, 4096, 0, NULL);
    if (pipe == INVALID_HANDLE_VALUE) return 3;
    puts("APP_READY");
    fflush(stdout);
    for (;;) {
        if (!ConnectNamedPipe(pipe, NULL) && GetLastError() != ERROR_PIPE_CONNECTED) return 4;
        if (!receipt(pipe)) return 5;
        DisconnectNamedPipe(pipe);
    }
}
