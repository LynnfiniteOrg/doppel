package e2e

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/shim"
)

func msvcEnv(t *testing.T) []string {
	t.Helper()
	if _, err := exec.LookPath("cl"); err == nil {
		return nil
	}
	where := filepath.Join(os.Getenv("ProgramFiles(x86)"), "Microsoft Visual Studio", "Installer", "vswhere.exe")
	root, err := exec.Command(where, "-latest", "-products", "*", "-requires", "Microsoft.VisualStudio.Component.VC.Tools.x86.x64", "-property", "installationPath").Output()
	if err != nil || len(root) == 0 {
		t.Skip("requires the MSVC C++ tools")
	}
	setup := filepath.Join(strings.TrimSpace(string(root)), "VC", "Auxiliary", "Build", "vcvars64.bat")
	out, err := exec.Command("cmd", "/d", "/c", "call", setup, "&&", "set").Output()
	if err != nil {
		t.Fatalf("load MSVC environment: %v", err)
	}
	var env []string
	for _, kv := range strings.Split(string(out), "\r\n") {
		key, _, _ := strings.Cut(kv, "=")
		switch strings.ToUpper(key) {
		case "INCLUDE", "LIB", "PATH":
			env = append(env, kv)
		}
	}
	return env
}

func TestNativeWindowsReceipts(t *testing.T) {
	t.Parallel()
	src := filepath.Join(repoRoot, "e2e", "testdata", "windows-receipts")
	e := &env{t: t, b: backends[0], app: src, store: filepath.Join(t.TempDir(), "store with spaces"), extras: msvcEnv(t)}
	branch := t.TempDir()
	if err := os.CopyFS(branch, os.DirFS(src)); err != nil {
		t.Fatal(err)
	}
	same := e.check(0, "--code", branch, "--keep")
	if same.Changed || same.ControlMode != "off" || same.Diff == nil || !same.Diff.Equal {
		t.Fatalf("same code without a control: %+v", same)
	}
	calls := serviceCalls(t, filepath.Join(same.Base.Dir, "calls.jsonl"), "app")
	if len(calls) != 2 {
		t.Fatalf("want two receipts: %+v", calls)
	}
	first := calls[0].Response.(map[string]any)
	second := calls[1].Response.(map[string]any)
	if first["created"] != "2025-04-01T00:00:00.375Z" || second["created"] != "2025-04-01T00:00:00.625Z" ||
		first["id"] == second["id"] || first["token"] == second["token"] {
		t.Fatalf("expected stepped timestamps and distinct IDs and tokens: %v %v", first, second)
	}
	path := filepath.Join(branch, "receipts.c")
	code, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(string(code), "3 * 250", "3 * 275", 1)), 0600); err != nil {
		t.Fatal(err)
	}
	changed := e.check(1, "--code", branch)
	if !changed.Changed || changed.Diff == nil || len(changed.Diff.Responses) != 2 {
		t.Fatalf("missing receipt price change: %+v", changed.Diff)
	}
	for _, response := range changed.Diff.Responses {
		fields, _ := json.Marshal(response["fields"])
		if string(fields) != `[{"a":750,"b":825,"path":"response.total"}]` {
			t.Fatalf("expected only the price change, got %s", fields)
		}
	}
}

func TestNativeWindowsClockAndSeed(t *testing.T) {
	t.Parallel()
	compiler := msvcEnv(t)
	dir := t.TempDir()
	header, err := shim.WindowsHeader(dir)
	if err != nil {
		t.Fatal(err)
	}
	const probe = `#include <windows.h>
#include <bcrypt.h>
#include <stdio.h>
int main() {
    FILETIME a, b;
    SYSTEMTIME utc, local, expected;
    LARGE_INTEGER start, end;
    unsigned char bytes[17];
    QueryPerformanceCounter(&start);
    GetSystemTimeAsFileTime(&a);
    Sleep(10);
    GetSystemTimePreciseAsFileTime(&b);
    QueryPerformanceCounter(&end);
    if (end.QuadPart <= start.QuadPart) return 1;
    GetSystemTime(&utc);
    GetLocalTime(&local);
    if (!SystemTimeToTzSpecificLocalTime(NULL, &utc, &expected)) return 2;
    if (!CompareFileTime(&a, &b) && memcmp(&local, &expected, sizeof(local))) return 3;
    if (BCryptGenRandom(NULL, bytes, sizeof(bytes), BCRYPT_USE_SYSTEM_PREFERRED_RNG)) return 4;
    printf("%llu %llu ", ((ULONGLONG)a.dwHighDateTime << 32) | a.dwLowDateTime,
           ((ULONGLONG)b.dwHighDateTime << 32) | b.dwLowDateTime);
    for (auto byte : bytes) printf("%02x", byte);
}
`
	if err := os.WriteFile(filepath.Join(dir, "probe.cpp"), []byte(probe), 0600); err != nil {
		t.Fatal(err)
	}
	build := exec.Command("cmd", "/d", "/c", "cl", "/nologo", "/W4", "/WX", "/FI"+header, "probe.cpp", "bcrypt.lib")
	build.Dir = dir
	build.Env = append(os.Environ(), compiler...)
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build probe: %v: %s", err, out)
	}
	const fixed = "2024-02-29T02:00:00.123456789+02:00"
	run := func(seed string) []string {
		t.Helper()
		cmd := exec.Command(filepath.Join(dir, "probe.exe"))
		cmd.Env = append(os.Environ(), "DOPPEL_CLOCK="+fixed, "DOPPEL_SEED=ambient",
			"DOPPEL_CLOCK_FILE=", "DOPPEL_INTERNAL_WIN32="+shim.WindowsSettings(fixed, seed, false))
		out, err := cmd.CombinedOutput()
		f := strings.Fields(string(out))
		if err != nil || len(f) != 3 || len(f[2]) != 34 {
			t.Fatalf("run probe: %v: %s", err, out)
		}
		return f
	}
	base := run("first")
	other := run("second")
	want := strconv.FormatInt(time.Date(2024, 2, 29, 0, 0, 0, 123456700, time.UTC).UnixNano()/100+116444736000000000, 10)
	if base[0] != want || base[1] != want || other[0] != want || base[2] == other[2] {
		t.Fatalf("fixed clock and independent seeds: %v %v", base, other)
	}
	a, b := run(""), run("")
	if a[0] == want || a[0] == a[1] || a[2] == b[2] {
		t.Fatalf("outside doppel, want live clock and random bytes: %v %v", a, b)
	}
}
