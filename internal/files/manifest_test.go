package files

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/testutil/symlink"
)

func buildTree(t *testing.T) (root, manifest string, built *Tree) {
	t.Helper()
	dir := t.TempDir()
	root, manifest = filepath.Join(dir, Dir), filepath.Join(dir, ManifestName)
	write(t, filepath.Join(root, "receipts", "b1.txt"), "paid\n")
	write(t, filepath.Join(root, "empty"), "")
	write(t, filepath.Join(root, "photo.bin"), "a\x00b")
	write(t, filepath.Join(root, "large.txt"), strings.Repeat("a", NoiseLimit+1))
	write(t, filepath.Join(root, "uploads", "nested", "x.txt"), "x")
	symlink.TryMake("receipts/b1.txt", filepath.Join(root, "link"))
	built, err := WriteManifest(root, manifest)
	if err != nil {
		t.Fatal(err)
	}
	return root, manifest, built
}

func TestManifestEqualsScan(t *testing.T) {
	root, manifest, built := buildTree(t)
	scanned, err := Scan(root)
	if err != nil {
		t.Fatal(err)
	}
	read, ok := ReadManifest(root, manifest)
	if !ok {
		t.Fatal("a fresh manifest must be used")
	}
	if !reflect.DeepEqual(read, scanned) || !reflect.DeepEqual(built, scanned) || len(scanned.Files) < 5 {
		t.Fatalf("manifest %+v, written %+v, scanned %+v", read, built, scanned)
	}
	if text, err := read.ReadText("receipts/b1.txt", TextLimit); err != nil || text != "paid\n" {
		t.Fatalf("text must still be read from the files: %q %v", text, err)
	}
}

func TestManifestOfMissingRoot(t *testing.T) {
	dir := t.TempDir()
	root, manifest := filepath.Join(dir, Dir), filepath.Join(dir, ManifestName)
	if tr, err := WriteManifest(root, manifest); err != nil || len(tr.Files) != 0 {
		t.Fatalf("%v %v", tr, err)
	}
	if tr, ok := ReadManifest(root, manifest); !ok || len(tr.Files) != 0 {
		t.Fatalf("an empty build is an empty tree: %v %v", tr, ok)
	}
	write(t, filepath.Join(root, "late"), "x")
	if _, ok := ReadManifest(root, manifest); ok {
		t.Fatal("a file that appeared since must reject the manifest")
	}
}

func TestManifestNeverTrustedWhenStale(t *testing.T) {
	later := time.Now().Add(time.Hour)
	for name, change := range map[string]func(t *testing.T, root string){
		"added": func(t *testing.T, root string) { write(t, filepath.Join(root, "new.txt"), "x") },
		"removed": func(t *testing.T, root string) {
			if err := os.Remove(filepath.Join(root, "empty")); err != nil {
				t.Fatal(err)
			}
		},
		"grown": func(t *testing.T, root string) { write(t, filepath.Join(root, "receipts", "b1.txt"), "paid twice\n") },
		"same size, newer": func(t *testing.T, root string) {
			p := filepath.Join(root, "receipts", "b1.txt")
			write(t, p, "PAID\n")
			if err := os.Chtimes(p, later, later); err != nil {
				t.Fatal(err)
			}
		},
		"link retargeted": func(t *testing.T, root string) {
			p := filepath.Join(root, "link")
			if os.Remove(p) != nil {
				t.Skip("no symbolic links")
			}
			symlink.Make(t, "empty", p)
		},
		"file became link": func(t *testing.T, root string) {
			p := filepath.Join(root, "empty")
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
			symlink.Make(t, "x", p)
		},
	} {
		t.Run(name, func(t *testing.T) {
			root, manifest, _ := buildTree(t)
			change(t, root)
			if _, ok := ReadManifest(root, manifest); ok {
				t.Fatal("manifest used although the files changed")
			}
			if tr, err := Scan(root); err != nil || tr == nil {
				t.Fatalf("scan is the fallback: %v", err)
			}
		})
	}
}

func TestManifestUnusable(t *testing.T) {
	root, manifest, _ := buildTree(t)
	for name, content := range map[string]string{
		"corrupt":         "{",
		"unknown version": `{"version":99,"files":{}}`,
		"no version":      `{"files":{}}`,
		"empty":           "",
		"missing":         "",
	} {
		write(t, manifest, content)
		if name == "missing" {
			os.Remove(manifest)
		}
		if _, ok := ReadManifest(root, manifest); ok {
			t.Fatalf("%s manifest must not be used", name)
		}
	}
}

func TestManifestDoesNotReadFiles(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("file permissions do not stop this reader")
	}
	root, manifest, _ := buildTree(t)
	p := filepath.Join(root, "photo.bin")
	if err := os.Chmod(p, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(p, 0o644) })
	if _, err := Scan(root); err == nil {
		t.Fatal("setup: a scan must need to read the file")
	}
	if tr, ok := ReadManifest(root, manifest); !ok || tr.Files["photo.bin"].Size != 3 {
		t.Fatalf("the manifest must stand in for a scan: %v %v", tr, ok)
	}
}

func TestManifestParallelValidation(t *testing.T) {
	buildLarge := func(t *testing.T) (string, string) {
		t.Helper()
		dir := t.TempDir()
		root, manifestPath := filepath.Join(dir, Dir), filepath.Join(dir, ManifestName)
		for i := range 260 {
			write(t, filepath.Join(root, fmt.Sprintf("sub-%02d", i%8), fmt.Sprintf("f-%03d.txt", i)), fmt.Sprintf("body-%d\n", i))
		}
		symlink.TryMake("sub-00/f-000.txt", filepath.Join(root, "sym"))
		if _, err := WriteManifest(root, manifestPath); err != nil {
			t.Fatal(err)
		}
		return root, manifestPath
	}

	root, manifestPath := buildLarge(t)
	scanned, err := Scan(root)
	if err != nil {
		t.Fatal(err)
	}
	read, ok := ReadManifest(root, manifestPath)
	if !ok {
		t.Fatal("fresh large manifest must validate")
	}
	if !reflect.DeepEqual(read, scanned) {
		t.Fatal("large manifest mismatch vs Scan")
	}

	later := time.Now().Add(time.Hour)
	for name, mutate := range map[string]func(t *testing.T, root string){
		"added": func(t *testing.T, root string) {
			write(t, filepath.Join(root, "extra.txt"), "x")
		},
		"removed": func(t *testing.T, root string) {
			if err := os.Remove(filepath.Join(root, "sub-03", "f-099.txt")); err != nil {
				t.Fatal(err)
			}
		},
		"grown": func(t *testing.T, root string) {
			write(t, filepath.Join(root, "sub-02", "f-090.txt"), "grown-body\n")
		},
		"same size newer": func(t *testing.T, root string) {
			p := filepath.Join(root, "sub-01", "f-081.txt")
			write(t, p, "BODY-81\n")
			if err := os.Chtimes(p, later, later); err != nil {
				t.Fatal(err)
			}
		},
		"file became link": func(t *testing.T, root string) {
			p := filepath.Join(root, "sub-04", "f-100.txt")
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
			symlink.Make(t, "x", p)
		},
	} {
		t.Run(name, func(t *testing.T) {
			r, mp := buildLarge(t)
			mutate(t, r)
			if _, ok := ReadManifest(r, mp); ok {
				t.Fatalf("stale large manifest accepted after %s", name)
			}
		})
	}
}
