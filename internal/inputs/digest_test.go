package inputs

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func digestOf(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func TestDigestCacheRevalidatesFiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "runtime")
	data := bytes.Repeat([]byte("0123456789"), 128<<10)
	if err := os.WriteFile(path, data, 0o700); err != nil {
		t.Fatal(err)
	}
	initial, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	var cache DigestCache
	check := func(b []byte) {
		t.Helper()
		got, err := cache.hashFileBounded(path, nil)
		if err != nil || got != digestOf(b) {
			t.Fatalf("digest mismatch for %d bytes: %q, %v", len(b), got, err)
		}
	}
	check(data)
	check(data)
	if cache.used != int64(len(data)) {
		t.Fatalf("reserved %d bytes for %d-byte input", cache.used, len(data))
	}
	for _, pos := range []int{0, 128 << 10, len(data) - 1} {
		b := bytes.Clone(data)
		b[pos]++
		if err := os.WriteFile(path, b, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, initial.ModTime(), initial.ModTime()); err != nil {
			t.Fatal(err)
		}
		check(b)
	}
	for _, b := range [][]byte{data[:len(data)-1], append(bytes.Clone(data), 0), data[:4]} {
		if err := os.WriteFile(path, b, 0o700); err != nil {
			t.Fatal(err)
		}
		check(b)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := cache.hashFileBounded(path, nil); !os.IsNotExist(err) {
		t.Fatalf("missing file: %v", err)
	}
	data[1]++
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	check(data)
	if _, err := cache.hashFileBounded(path, &Budget{TotalBytes: 1024}); !errors.Is(err, ErrBudgetExceeded) {
		t.Fatalf("expected budget error, got %v", err)
	}
}

func TestDigestCacheConcurrentReaders(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "server")
	b := bytes.Repeat([]byte("abc"), 512<<10)
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	want := digestOf(b)
	var cache DigestCache
	var group sync.WaitGroup
	for range 8 {
		group.Go(func() {
			got, err := cache.hashFileBounded(path, nil)
			if err != nil || got != want {
				t.Errorf("digest mismatch: %s, %v", got, err)
			}
		})
	}
	group.Wait()
	if cache.used != int64(len(b)) {
		t.Fatalf("used %d bytes for shared input", cache.used)
	}
	cache.used = maxDigestBytes
	other := filepath.Join(dir, "other")
	if err := os.WriteFile(other, b, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := cache.hashFileBounded(other, nil)
	if err != nil || got != want || len(cache.entries) != 1 {
		t.Fatalf("digest fallback: %s, %v, %d entries", got, err, len(cache.entries))
	}
}
