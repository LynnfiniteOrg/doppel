package diff

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/files"
	"github.com/LynnfiniteOrg/doppel/internal/testutil/symlink"
)

func tree(t *testing.T, contents map[string]string) *files.Tree {
	t.Helper()
	dir := t.TempDir()
	for p, c := range contents {
		full := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if target, ok := strings.CutPrefix(c, "->"); ok {
			symlink.Make(t, target, full)
		} else if err := os.WriteFile(full, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	tr, err := files.Scan(dir)
	if err != nil {
		t.Fatal(err)
	}
	return tr
}

func fileSide(name string, base, fork *files.Tree) *Side {
	return &Side{Name: name, Changes: Changes{}, Files: fork, BaseFiles: base}
}

func sha(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

var snapshotFiles = map[string]string{
	"rooms/1.png":  "\x89PNG\x00one",
	"rooms/2.png":  "\x89PNG\x00two",
	"terms.txt":    "Be nice.\n",
	"keep/old.txt": "unchanged\n",
}

func with(base map[string]string, changes map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range base {
		out[k] = v
	}
	for k, v := range changes {
		if v == "<removed>" {
			delete(out, k)
		} else {
			out[k] = v
		}
	}
	return out
}

func receipt(amount string) string {
	return "Booking receipt\nBooking: b1\nRoom: Loft 3\nAmount: $" + amount + "\nPaid: 2026-01-05T09:00:00.000Z\n"
}

func TestSameFilesAreEqual(t *testing.T) {
	base := tree(t, snapshotFiles)
	written := with(snapshotFiles, map[string]string{"receipts/b1.txt": receipt("80.00"), "terms.txt": "Be kind.\n", "rooms/2.png": "<removed>"})
	r := Compare(fileSide("a", base, tree(t, written)), fileSide("b", base, tree(t, written)), nil)
	if !r.Equal || len(r.Files) != 0 {
		t.Fatalf("the same files should compare equal: %+v", r.Files)
	}

	r = Compare(fileSide("a", base, tree(t, snapshotFiles)), fileSide("b", base, tree(t, with(snapshotFiles, map[string]string{"new.txt": "x"}))), nil)
	if len(r.Files) != 1 || r.Files[0].Path != "new.txt" {
		t.Fatalf("want only new.txt: %+v", r.Files)
	}
}

func TestFileDifferences(t *testing.T) {
	base := tree(t, snapshotFiles)
	a := tree(t, with(snapshotFiles, map[string]string{"receipts/b1.txt": receipt("80.00")}))
	b := tree(t, with(snapshotFiles, map[string]string{"receipts/b1.txt": receipt("800.00"), "rooms/1.png": "\x89PNG\x00ONE!", "terms.txt": "<removed>", "link": "->rooms/2.png"}))
	r := Compare(fileSide("a", base, a), fileSide("b", base, b), nil)
	if r.Equal {
		t.Fatal("different files compared equal")
	}
	byPath := map[string]FileDiff{}
	var paths []string
	for _, d := range r.Files {
		byPath[d.Path] = d
		paths = append(paths, d.Path)
	}
	if strings.Join(paths, " ") != "link receipts/b1.txt rooms/1.png terms.txt" {
		t.Fatalf("want each differing file once, by path: %v", paths)
	}

	got := byPath["receipts/b1.txt"]
	want := "--- a/receipts/b1.txt\n+++ b/receipts/b1.txt\n@@ -1,5 +1,5 @@\n Booking receipt\n Booking: b1\n Room: Loft 3\n-Amount: $80.00\n+Amount: $800.00\n Paid: 2026-01-05T09:00:00.000Z\n"
	if got.A.Change != "added" || got.B.Change != "added" || got.A.SHA256 != sha(receipt("80.00")) || got.B.Size != int64(len(receipt("800.00"))) || got.Text != want {
		t.Fatalf("receipt written differently:\n%+v %+v\n%s", got.A, got.B, got.Text)
	}

	photo := byPath["rooms/1.png"]
	if photo.A != nil || photo.B.Change != "changed" || photo.B.SHA256 != sha("\x89PNG\x00ONE!") || photo.Text != "" {
		t.Fatalf("a binary file is compared by hash only, without text: %+v %+v %q", photo.A, photo.B, photo.Text)
	}

	terms := byPath["terms.txt"]
	if terms.A != nil || terms.B.Change != "removed" || terms.B.SHA256 != sha("Be nice.\n") || terms.Text != "--- a/terms.txt\n+++ /dev/null\n@@ -1 +0,0 @@\n-Be nice.\n" {
		t.Fatalf("removed file: %+v %q", terms.B, terms.Text)
	}

	link := byPath["link"]
	if link.A != nil || link.B.Change != "added" || link.B.Symlink != "rooms/2.png" || link.B.SHA256 != sha("rooms/2.png") || link.Text != "" {
		t.Fatalf("a link shows its target and is never followed: %+v %q", link.B, link.Text)
	}
}

func TestFileTextUsesEachForksCopy(t *testing.T) {
	baseA := tree(t, map[string]string{"notes.txt": "one\n"})
	baseB := tree(t, map[string]string{"notes.txt": "two\n"})
	r := Compare(fileSide("a", baseA, tree(t, map[string]string{"notes.txt": "one\n"})), fileSide("b", baseB, tree(t, map[string]string{"notes.txt": "three\n"})), nil)
	if len(r.Files) != 1 || r.Files[0].A != nil || r.Files[0].Text != "--- a/notes.txt\n+++ b/notes.txt\n@@ -1 +1 @@\n-one\n+three\n" {
		t.Fatalf("%+v", r.Files)
	}
}

func TestLargeAndBinaryFilesHaveNoText(t *testing.T) {
	big := strings.Repeat("line\n", files.TextLimit/5+1)
	base := tree(t, nil)
	r := Compare(fileSide("a", base, tree(t, map[string]string{"big.txt": big, "nul.txt": "a\x00b"})), fileSide("b", base, tree(t, map[string]string{"big.txt": big + "more\n", "nul.txt": "a\x00c"})), nil)
	if len(r.Files) != 2 {
		t.Fatalf("%+v", r.Files)
	}
	for _, d := range r.Files {
		if d.Text != "" || d.A.SHA256 == d.B.SHA256 {
			t.Fatalf("%s: files over the text limit or with NUL bytes compare by hash only: %q", d.Path, d.Text)
		}
	}
}

func TestFileNoiseFromControl(t *testing.T) {
	base := tree(t, snapshotFiles)
	render := func(token, amount string) map[string]string {
		return with(snapshotFiles, map[string]string{
			"receipts/b1.txt": receipt(amount) + "Rendered in: " + token + " ms\n",
			"rooms/1.png":     "\x89PNG\x00" + token,
		})
	}
	a := fileSide("a", base, tree(t, render("12.5", "80.00")))
	c := fileSide("c", base, tree(t, render("13.75", "80.00")))

	r := Compare(a, fileSide("b", base, tree(t, render("9.125", "80.00"))), c)
	if !r.Equal || strings.Join(r.Noise, ",") != "files: receipts/b1.txt,files: rooms/1.png" {
		t.Fatalf("only the varying stretch is noise: equal=%v files=%+v noise=%v", r.Equal, r.Files, r.Noise)
	}

	b := render("9.125", "800.00")
	delete(b, "rooms/1.png")
	r = Compare(a, fileSide("b", base, tree(t, b)), c)
	if len(r.Files) != 2 || r.Files[0].Path != "receipts/b1.txt" || !strings.Contains(r.Files[0].Text, "+Amount: $800.00") || r.Files[1].Path != "rooms/1.png" || r.Files[1].B.Change != "removed" {
		t.Fatalf("changes beyond the noise must be reported: %+v", r.Files)
	}

	other := render("9.125", "80.00")
	other["receipts/b2.txt"] = "Rendered in: 3 ms\n"
	if r := Compare(a, fileSide("b", base, tree(t, other)), c); len(r.Files) != 1 || r.Files[0].Path != "receipts/b2.txt" {
		t.Fatalf("%+v", r.Files)
	}
}

func TestFileNoiseWarnings(t *testing.T) {
	base := tree(t, nil)
	a := fileSide("a", base, tree(t, map[string]string{"x.txt": "1\n", "y.txt": "1\n"}))
	c := fileSide("c", base, tree(t, map[string]string{"x.txt": "2\n"}))
	r := Compare(a, fileSide("b", base, tree(t, map[string]string{"x.txt": "3\n", "y.txt": "1\n"})), c)
	joined := strings.Join(r.Warnings, "\n")
	if !r.Equal || !strings.Contains(joined, "files: the control fork has 1 and a has 2") || !strings.Contains(joined, "files: 1 of a's had no counterpart in the control fork") {
		t.Fatalf("equal=%v files=%+v warnings=%v", r.Equal, r.Files, r.Warnings)
	}
}

func TestUnified(t *testing.T) {
	lines := func(from, to int, change map[int]string, drop ...int) string {
		var b strings.Builder
	next:
		for i := from; i <= to; i++ {
			for _, d := range drop {
				if d == i {
					continue next
				}
			}
			if s, ok := change[i]; ok {
				b.WriteString(s)
				continue
			}
			b.WriteString(strconv.Itoa(i) + "\n")
		}
		return b.String()
	}
	for _, tc := range []struct {
		name, a, b, want string
	}{
		{"separate hunks", lines(1, 20, nil), lines(1, 20, map[int]string{3: "three\n", 11: "ten\n11\n"}, 19),
			"@@ -1,6 +1,6 @@\n 1\n 2\n-3\n+three\n 4\n 5\n 6\n@@ -8,6 +8,7 @@\n 8\n 9\n 10\n+ten\n 11\n 12\n 13\n@@ -16,5 +17,4 @@\n 16\n 17\n 18\n-19\n 20\n"},
		{"six lines apart merge", lines(1, 9, nil), lines(1, 9, map[int]string{2: "X\n", 9: "Y\n"}),
			"@@ -1,9 +1,9 @@\n 1\n-2\n+X\n 3\n 4\n 5\n 6\n 7\n 8\n-9\n+Y\n"},
		{"seven lines apart split", lines(1, 10, nil), lines(1, 10, map[int]string{2: "X\n", 10: "Y\n"}),
			"@@ -1,5 +1,5 @@\n 1\n-2\n+X\n 3\n 4\n 5\n@@ -7,4 +7,4 @@\n 7\n 8\n 9\n-10\n+Y\n"},
		{"missing newline", "x", "x\n", "@@ -1 +1 @@\n-x\n\\ No newline at end of file\n+x\n"},
		{"from empty", "", "a\nb\n", "@@ -0,0 +1,2 @@\n+a\n+b\n"},
		{"to empty", "a\nb\n", "", "@@ -1,2 +0,0 @@\n-a\n-b\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := unified("a/f", "b/f", tc.a, tc.b)
			if want := "--- a/f\n+++ b/f\n" + tc.want; got != want {
				t.Fatalf("got:\n%s\nwant:\n%s", got, want)
			}
		})
	}
}

func TestUnifiedLargeFile(t *testing.T) {
	var a, b strings.Builder
	for i := 0; i < 5000; i++ {
		line := "row " + strings.Repeat("x", i%7) + " " + hex.EncodeToString([]byte{byte(i >> 8), byte(i)}) + "\n"
		a.WriteString(line)
		if i == 2500 {
			line = "changed\n"
		}
		b.WriteString(line)
	}
	got := unified("a/f", "b/f", a.String(), b.String())
	if strings.Count(got, "@@ -") != 1 || strings.Count(got, "\n-") != 1 || strings.Count(got, "\n+") != 2 {
		t.Fatalf("want one hunk replacing one line:\n%s", got)
	}
}

func TestFileUnicodeControlPreservesStableContent(t *testing.T) {
	base := tree(t, nil)
	side := func(name, contents string) *Side {
		return fileSide(name, base, tree(t, map[string]string{"receipt.txt": contents}))
	}
	a := side("a", "✅\n支払い完了\n時刻：一\n")
	control := side("c", "✅\n支払い完了\n時刻：二\n")
	same := side("b", "✅\n支払い完了\n時刻：三\n")
	if r := Compare(a, same, control); !r.Equal || len(r.Noise) != 1 {
		t.Fatalf("Unicode noise should match: %+v", r)
	}
	for _, contents := range []string{
		"❌\n支払い失敗\n時刻：三\n",
		"✅\n支払い失敗\n時刻：三\n",
		"✅\n支払い完了\n別の項目：三\n",
	} {
		if r := Compare(a, side("b", contents), control); r.Equal || len(r.Files) != 1 {
			t.Fatalf("stable Unicode content must stay literal: %+v", r)
		}
	}

	a, control = side("a", "支払い一"), side("c", "支払い二")
	if r := Compare(a, side("b", "支払い三"), control); !r.Equal {
		t.Fatalf("%+v", r)
	}
	if r := Compare(a, side("b", "失敗三"), control); r.Equal {
		t.Fatal("ignored stable single-token content")
	}
}

func TestUnreadableNoisyFileIsReported(t *testing.T) {
	base := tree(t, nil)
	render := func(ms, amount string) map[string]string {
		return map[string]string{"receipts/b1.txt": "Amount: " + amount + "\nRendered in: " + ms + " ms\n"}
	}
	a := fileSide("a", base, tree(t, render("12", "80")))
	c := fileSide("c", base, tree(t, render("13", "80")))
	b := fileSide("b", base, tree(t, render("14", "8000")))
	if r := Compare(a, b, c); len(r.Files) != 1 {
		t.Fatalf("setup: %+v", r.Files)
	}
	if err := os.WriteFile(filepath.Join(a.Files.Root, "receipts", "b1.txt"), []byte("rewritten after the scan\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if r := Compare(a, b, c); r.Equal || len(r.Files) != 1 {
		t.Fatalf("a file that changed since its scan must stay a difference: %+v", r.Files)
	}
}

func TestLargeTextNoiseAndWholeContentWarning(t *testing.T) {
	rows := strings.Repeat("2026-01-05,booking,80\n", files.TextLimit/20)
	export := func(token, total string) string { return "generated " + token + "\n" + rows + "total " + total + "\n" }
	base := tree(t, nil)
	a := fileSide("a", base, tree(t, map[string]string{"export.csv": export("t1", "8000"), "photo.bin": "\x00one"}))
	c := fileSide("c", base, tree(t, map[string]string{"export.csv": export("t2", "8000"), "photo.bin": "\x00two"}))
	r := Compare(a, fileSide("b", base, tree(t, map[string]string{"export.csv": export("t3", "8000"), "photo.bin": "\x00three"})), c)
	if !r.Equal || len(r.Noise) != 2 {
		t.Fatalf("both files vary only where the control did: %+v %v", r.Files, r.Noise)
	}
	warned := strings.Join(r.Warnings, "\n")
	if !strings.Contains(warned, "1 of a's vary from the control fork and aren't text of at most 1024 KiB, so their whole content is ignored: photo.bin") {
		t.Fatalf("whole-content noise must be named: %v", r.Warnings)
	}
	r = Compare(a, fileSide("b", base, tree(t, map[string]string{"export.csv": export("t3", "9000"), "photo.bin": "\x00three"})), c)
	if len(r.Files) != 1 || r.Files[0].Path != "export.csv" || r.Files[0].Text != "" {
		t.Fatalf("the changed total in a large export must be reported, by hash: %+v", r.Files)
	}
}
