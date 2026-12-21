package files

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/testutil/symlink"
)

func sha(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestScan(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "receipts", "b1.txt"), "paid\n")
	write(t, filepath.Join(root, "empty"), "")
	if err := os.MkdirAll(filepath.Join(root, "uploads", "none"), 0o755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "secret")
	write(t, outside, "not yours\n")
	symlink.Make(t, outside, filepath.Join(root, "link"))
	if runtime.GOOS != "windows" {
		l, err := net.Listen("unix", filepath.Join(root, "s"))
		if err == nil {
			defer l.Close()
		}
	}
	tr, err := Scan(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(tr.Files) != 3 {
		t.Fatalf("want two files and a link, no directories or sockets: %v", tr.Files)
	}
	if f := tr.Files["receipts/b1.txt"]; f.Size != 5 || f.SHA256 != sha("paid\n") || f.Symlink != "" {
		t.Fatalf("%+v", f)
	}
	if f := tr.Files["empty"]; f.Size != 0 || f.SHA256 != sha("") {
		t.Fatalf("%+v", f)
	}

	if f := tr.Files["link"]; f.Symlink != outside || f.SHA256 != sha(outside) || f.Size != int64(len(outside)) {
		t.Fatalf("%+v", f)
	}
	if _, err := tr.ReadText("link", TextLimit); !errors.Is(err, ErrNotText) {
		t.Fatalf("a link must not be read through: %v", err)
	}
	if text, err := tr.ReadText("receipts/b1.txt", TextLimit); err != nil || text != "paid\n" {
		t.Fatalf("%q %v", text, err)
	}
}

func TestScanMissingAndInvalidRoot(t *testing.T) {
	tr, err := Scan(filepath.Join(t.TempDir(), "none"))
	if err != nil || len(tr.Files) != 0 {
		t.Fatalf("a missing directory is an empty tree: %v %v", tr, err)
	}
	file := filepath.Join(t.TempDir(), "file")
	write(t, file, "x")
	if _, err := Scan(file); err == nil {
		t.Fatal("a file is not a files directory")
	}
}

func TestText(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "limit.txt"), strings.Repeat("a", TextLimit))
	write(t, filepath.Join(root, "over.txt"), strings.Repeat("a", TextLimit+1))
	write(t, filepath.Join(root, "noise-limit.txt"), strings.Repeat("a", NoiseLimit))
	write(t, filepath.Join(root, "large.txt"), strings.Repeat("a", NoiseLimit+1))
	write(t, filepath.Join(root, "nul.bin"), "a\x00b")
	write(t, filepath.Join(root, "late-nul.bin"), strings.Repeat("a", TextLimit)+"\x00")
	write(t, filepath.Join(root, "latin1.txt"), "caf\xe9")
	write(t, filepath.Join(root, "moved.txt"), "before")
	tr, err := Scan(root)
	if err != nil {
		t.Fatal(err)
	}

	for name, text := range map[string]bool{"limit.txt": true, "over.txt": true, "noise-limit.txt": true, "large.txt": false,
		"nul.bin": false, "late-nul.bin": false, "latin1.txt": false, "moved.txt": true} {
		if tr.Files[name].Text != text {
			t.Errorf("%s: text %v, want %v", name, tr.Files[name].Text, text)
		}
	}
	if got, err := tr.ReadText("limit.txt", TextLimit); err != nil || len(got) != TextLimit {
		t.Fatalf("a file of exactly TextLimit bytes is shown as text: %v", err)
	}
	if _, err := tr.ReadText("over.txt", TextLimit); !errors.Is(err, ErrNotText) {
		t.Fatalf("over the limit asked for: %v", err)
	}
	if got, err := tr.ReadText("noise-limit.txt", NoiseLimit); err != nil || len(got) != NoiseLimit {
		t.Fatalf("a file of exactly NoiseLimit bytes is text: %v", err)
	}
	for _, name := range []string{"large.txt", "nul.bin", "late-nul.bin", "latin1.txt"} {
		if _, err := tr.ReadText(name, NoiseLimit); !errors.Is(err, ErrNotText) {
			t.Errorf("%s must not be text: %v", name, err)
		}
	}
	if _, err := tr.ReadText("missing.txt", TextLimit); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing: %v", err)
	}

	write(t, filepath.Join(root, "moved.txt"), "after!")
	if _, err := tr.ReadText("moved.txt", TextLimit); err == nil || errors.Is(err, ErrNotText) {
		t.Fatalf("a file that changed since the scan: %v", err)
	}
}

func TestPrepare(t *testing.T) {
	root := filepath.Join(t.TempDir(), "files")
	if err := Prepare(root, []string{"uploads", "exports/csv"}); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"uploads", "exports/csv"} {
		if info, err := os.Stat(filepath.Join(root, filepath.FromSlash(d))); err != nil || !info.IsDir() {
			t.Fatalf("%s: %v", d, err)
		}
	}

	if err := Prepare(root, []string{"../escape"}); err == nil {
		t.Fatal("a directory outside the root was created")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(root), "escape")); err == nil {
		t.Fatal("escaped the files directory")
	}
}

func TestPrepareRejectsExternalLinks(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	symlink.Make(t, outside, filepath.Join(root, "external"))
	if err := Prepare(root, []string{"external/new"}); err == nil {
		t.Fatal("followed an external link")
	}
	if _, err := os.Stat(filepath.Join(outside, "new")); !os.IsNotExist(err) {
		t.Fatal("wrote outside root", err)
	}
	if err := Prepare(filepath.Join(root, "external"), nil); err == nil {
		t.Fatal("accepted a symlink as root")
	}
	if _, err := Scan(filepath.Join(root, "external")); err == nil {
		t.Fatal("scanned an external root")
	}
}

func TestScanParallelDeterministic(t *testing.T) {
	root := t.TempDir()
	want := make(map[string]File, 130)
	for i := range 160 {
		rel := fmt.Sprintf("dir-%02d/file-%03d.dat", i%10, i)
		var content string
		var text bool
		switch i % 4 {
		case 0:
			content = fmt.Sprintf("text payload %d\n", i)
			text = true
		case 1:
			content = fmt.Sprintf("bin\x00payload %d", i)
		case 2:
			content = fmt.Sprintf("latin1 caf\xe9 %d", i)
		case 3:
			content = ""
			text = true
		}
		write(t, filepath.Join(root, filepath.FromSlash(rel)), content)
		want[rel] = File{Size: int64(len(content)), SHA256: sha(content), Text: text}
	}
	large := strings.Repeat("z", NoiseLimit+2048)
	write(t, filepath.Join(root, "big.txt"), large)
	want["big.txt"] = File{Size: int64(len(large)), SHA256: sha(large), Text: false}

	symlink.Make(t, "dir-00/file-000.dat", filepath.Join(root, "alias"))
	want["alias"] = File{Size: int64(len("dir-00/file-000.dat")), SHA256: sha("dir-00/file-000.dat"), Symlink: "dir-00/file-000.dat"}

	first, err := Scan(root)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(first.Files, want) {
		t.Fatalf("scanned %d files, mismatch vs expected %d", len(first.Files), len(want))
	}
	second, err := Scan(root)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(first, second) {
		t.Fatal("parallel scan was not deterministic")
	}

	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		unreadable := filepath.Join(root, "dir-05", "file-055.dat")
		if err := os.Chmod(unreadable, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(unreadable, 0o644) })
		if _, err := Scan(root); err == nil {
			t.Fatal("parallel scan must report unreadable file error")
		}
	}
}
