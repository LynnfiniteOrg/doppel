package inputs

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/config"
)

func TestHashPathsParallelMatchesSequential(t *testing.T) {
	dir := t.TempDir()
	for i := range 80 {
		sub := fmt.Sprintf("pkg-%02d/file-%03d.txt", i%10, i)
		put(t, dir, sub, fmt.Sprintf("payload-%d-%s", i, strings.Repeat("x", (i%17)*128)))
	}
	for i := range 3 {
		big := bytes.Repeat([]byte{byte('a' + i)}, (1<<20)+4096*(i+1))
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("large-%d.bin", i)), big, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	c := &config.Config{Dir: dir, Snapshot: config.Snapshot{Inputs: []string{"**/*"}}}
	bounded := &Budget{Entries: 10000, PerDir: 10000, TotalBytes: 100 << 20, MaxFileSize: 50 << 20}
	seqFP, seqWarn, err := ComputeBounded(c, bounded)
	if err != nil {
		t.Fatalf("sequential ComputeBounded: %v", err)
	}

	parFP, parWarn, err := Compute(c)
	if err != nil {
		t.Fatalf("parallel Compute: %v", err)
	}
	if !reflect.DeepEqual(seqFP, parFP) {
		t.Fatalf("parallel fingerprint differs from sequential")
	}
	if !reflect.DeepEqual(seqWarn, parWarn) {
		t.Fatalf("warnings differ: seq=%v par=%v", seqWarn, parWarn)
	}

	var cache DigestCache
	cachedFP1, _, err := cache.Compute(c)
	if err != nil {
		t.Fatalf("cached Compute 1: %v", err)
	}
	cachedFP2, _, err := cache.Compute(c)
	if err != nil {
		t.Fatalf("cached Compute 2: %v", err)
	}
	if !reflect.DeepEqual(seqFP, cachedFP1) || !reflect.DeepEqual(seqFP, cachedFP2) {
		t.Fatalf("cached parallel fingerprint differs from sequential")
	}
}

func TestHashPathsParallelUnreadableWarningsOrder(t *testing.T) {
	dir := t.TempDir()
	for i := range 40 {
		put(t, dir, fmt.Sprintf("f-%03d.txt", i), fmt.Sprintf("data-%d", i))
	}
	unreadable := []string{"f-003.txt", "f-017.txt", "f-029.txt", "f-038.txt"}
	for _, name := range unreadable {
		p := filepath.Join(dir, name)
		if err := os.Chmod(p, 0o111); err != nil {
			t.Fatal(err)
		}
		defer os.Chmod(p, 0o644)
	}
	if f, err := os.Open(filepath.Join(dir, unreadable[0])); err == nil {
		f.Close()
		t.Skip("this process can read files regardless of permissions")
	}

	c := &config.Config{Dir: dir, Snapshot: config.Snapshot{Inputs: []string{"*.txt"}}}
	seqFP, seqWarn, err := ComputeBounded(c, &Budget{Entries: 1000, PerDir: 1000, TotalBytes: 10 << 20, MaxFileSize: 10 << 20})
	if err != nil {
		t.Fatalf("sequential: %v", err)
	}
	parFP, parWarn, err := Compute(c)
	if err != nil {
		t.Fatalf("parallel: %v", err)
	}
	if !reflect.DeepEqual(seqFP, parFP) {
		t.Fatalf("fingerprints differ on unreadable inputs")
	}
	if !reflect.DeepEqual(seqWarn, parWarn) {
		t.Fatalf("warnings differ or out of order:\nseq: %v\npar: %v", seqWarn, parWarn)
	}
	if len(parWarn) != len(unreadable) {
		t.Fatalf("want %d warnings, got %d: %v", len(unreadable), len(parWarn), parWarn)
	}
}

func TestHashPathsParallelDeterministicFirstError(t *testing.T) {
	dir := t.TempDir()
	var paths []string
	for i := range 40 {
		name := fmt.Sprintf("f-%03d.txt", i)
		put(t, dir, name, fmt.Sprintf("data-%d", i))
		paths = append(paths, filepath.Join(dir, name))
	}
	warnFile := filepath.Join(dir, "f-005.txt")
	if err := os.Chmod(warnFile, 0o111); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(warnFile, 0o644)
	canReadUnreadable := false
	if f, err := os.Open(warnFile); err == nil {
		f.Close()
		canReadUnreadable = true
	}

	if err := os.Remove(filepath.Join(dir, "f-012.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "f-025.txt")); err != nil {
		t.Fatal(err)
	}
	sort.Strings(paths)

	out := map[string]string{}
	warnings, err := (*DigestCache)(nil).hashPathsParallel(dir, paths, out, []string{"existing"})
	if err == nil || !strings.Contains(err.Error(), "f-012.txt") {
		t.Fatalf("want deterministic error on f-012.txt, got %v", err)
	}
	if !canReadUnreadable {
		if len(warnings) != 2 || warnings[0] != "existing" || !strings.Contains(warnings[1], "f-005.txt") {
			t.Fatalf("want preserved warnings up to first error, got %v", warnings)
		}
	}
}

func TestHashPathsParallelDigestCacheRace(t *testing.T) {
	dir := t.TempDir()
	for i := range 24 {
		put(t, dir, fmt.Sprintf("small-%02d.txt", i), fmt.Sprintf("small-%d", i))
	}
	for i := range 4 {
		big := bytes.Repeat([]byte{byte('A' + i)}, (1<<20)+1024*(i+1))
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("big-%02d.bin", i)), big, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	c := &config.Config{Dir: dir, Snapshot: config.Snapshot{Inputs: []string{"*"}}}
	want, _, err := Compute(c)
	if err != nil {
		t.Fatal(err)
	}

	var cache DigestCache
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			got, _, err := cache.Compute(c)
			if err != nil {
				t.Errorf("cache.Compute: %v", err)
				return
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("concurrent cache.Compute mismatch")
			}
		})
	}
	wg.Wait()
}

func BenchmarkHashPathsLargeTree(b *testing.B) {
	dir := b.TempDir()
	var paths []string
	payload := bytes.Repeat([]byte("0123456789abcdef"), 256)
	for i := range 2000 {
		sub := fmt.Sprintf("dir-%02d/file-%04d.txt", i%40, i)
		p := filepath.Join(dir, sub)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			b.Fatal(err)
		}
		if err := os.WriteFile(p, payload, 0o644); err != nil {
			b.Fatal(err)
		}
		paths = append(paths, p)
	}
	lockPath := filepath.Join(dir, "package-lock.json")
	if err := os.WriteFile(lockPath, bytes.Repeat([]byte("lockfile-entry\n"), 400_000), 0o644); err != nil {
		b.Fatal(err)
	}
	paths = append(paths, lockPath)
	sort.Strings(paths)

	b.Run("sequential", func(b *testing.B) {
		for b.Loop() {
			out := make(map[string]string, len(paths))
			for _, p := range paths {
				rel, err := filepath.Rel(dir, p)
				if err != nil {
					b.Fatal(err)
				}
				sum, err := (*DigestCache)(nil).hashFileBounded(p, nil)
				if err != nil {
					b.Fatal(err)
				}
				out[filepath.ToSlash(rel)] = sum
			}
		}
	})

	b.Run("parallel", func(b *testing.B) {
		for b.Loop() {
			out := make(map[string]string, len(paths))
			if _, err := (*DigestCache)(nil).hashPathsParallel(dir, paths, out, nil); err != nil {
				b.Fatal(err)
			}
		}
	})
}
