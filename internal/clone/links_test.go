package clone

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/testutil/symlink"
)

type linkCase struct {
	name, link, target string
	want               string
}

func newLinkTree(t *testing.T) (root, src string) {
	t.Helper()
	root = t.TempDir()
	src = filepath.Join(root, "src")
	for _, dir := range []string{"src/real", "src/sub/deep", "outside"} {
		if err := os.MkdirAll(filepath.Join(root, filepath.FromSlash(dir)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, file := range []string{"src/real/file", "outside/file"} {
		if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(file)), []byte("original"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	symlink.Make(t, src, filepath.Join(root, "alias"))
	symlink.Make(t, filepath.Join(root, "outside"), filepath.Join(root, "outside", "again"))
	symlink.Make(t, filepath.Join(src, "real"), filepath.Join(root, "outside", "back"))
	return root, src
}

func linkCases(root, src string) []linkCase {
	at := func(parts ...string) string { return filepath.Join(append([]string{root}, parts...)...) }
	return []linkCase{
		{"relative inside", "sub/l", "../real/file", "../real/file"},
		{"relative up and down inside", "sub/deep/l", "../../sub/../real/file", "../../sub/../real/file"},
		{"dangling inside", "l", "real/none", "real/none"},
		{"loop", "l", "l", "l"},
		{"absolute inside", "sub/l", at("src", "real", "file"), "../real/file"},
		{"absolute inside, dangling", "sub/l", at("src", "real", "none"), "../real/none"},
		{"absolute, to the folder itself", "sub/l", src, ".."},
		{"absolute inside under another name", "l", at("alias", "real", "file"), "real/file"},
		{"relative that leaves and comes back", "sub/l", "../../src/real/file", "../real/file"},
		{"through an outside link that comes back", "l", at("outside", "back", "file"), "real/file"},
		{"absolute outside", "l", at("outside", "file"), ""},
		{"relative outside", "sub/l", "../../outside/file", ""},
		{"outside, dangling", "l", at("outside", "none"), ""},
		{"outside through a link in a parent folder", "l", at("outside", "again", "again", "file"), ""},
		{"a folder whose name starts the same", "l", at("src-2", "file"), ""},
	}
}

func eachCopy(t *testing.T, test func(t *testing.T, opts Options)) {
	for _, mode := range []string{"", "copy"} {
		for _, perDirectory := range []bool{false, true} {
			name := "native"
			if mode != "" {
				name = mode
			}
			if perDirectory {
				name += " per directory"
			}
			t.Run(name, func(t *testing.T) {
				t.Setenv("DOPPEL_CLONE", mode)
				test(t, Options{PerDirectory: perDirectory})
			})
		}
	}
}

func TestLinksInACopy(t *testing.T) {
	root, src := newLinkTree(t)
	for _, tc := range linkCases(root, src) {
		t.Run(tc.name, func(t *testing.T) {
			root, src := newLinkTree(t)
			for _, now := range linkCases(root, src) {
				if now.name == tc.name {
					tc = now
				}
			}
			symlink.Make(t, filepath.FromSlash(tc.target), filepath.Join(src, filepath.FromSlash(tc.link)))
			eachCopy(t, func(t *testing.T, opts Options) {
				dst := filepath.Join(t.TempDir(), "dst")
				_, err := DirWithOptions(src, dst, opts)
				if tc.want == "" {
					var out *LinkError
					if !errors.As(err, &out) || out.Link != tc.link || out.Inside {
						t.Fatalf("err = %v, want a link error for %s", err, tc.link)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				got, err := os.Readlink(filepath.Join(dst, filepath.FromSlash(tc.link)))
				if err != nil || filepath.ToSlash(got) != tc.want {
					t.Fatalf("link in the copy = %q (%v), want %q", got, err, tc.want)
				}
			})
			if tc.want != "" {
				if err := SettleLinks(src, []string{filepath.FromSlash(tc.link)}); err != nil {
					t.Fatal(err)
				}
				if got, _ := os.Readlink(filepath.Join(src, filepath.FromSlash(tc.link))); filepath.ToSlash(got) != tc.want {
					t.Fatalf("settled link = %q, want %q", got, tc.want)
				}
			}
		})
	}
}

func TestLinkChainLeadsOut(t *testing.T) {
	root, src := newLinkTree(t)
	symlink.Make(t, filepath.Join(root, "outside"), filepath.Join(src, "sub", "z"))
	symlink.Make(t, filepath.Join("sub", "z", "file"), filepath.Join(src, "a"))
	eachCopy(t, func(t *testing.T, opts Options) {
		_, err := DirWithOptions(src, filepath.Join(t.TempDir(), "dst"), opts)
		var out *LinkError
		if !errors.As(err, &out) {
			t.Fatalf("err = %v", err)
		}
	})
	_, err := NewLinks(src).Text("a")
	var out *LinkError
	if !errors.As(err, &out) || filepath.Base(filepath.Dir(out.Final)) != "outside" {
		t.Fatalf("err = %v, want where the chain ends", err)
	}
}

func TestRelativeLinkThroughAFolderLink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows drops .. before it follows links")
	}
	root, src := newLinkTree(t)
	symlink.Make(t, filepath.Join("sub", "deep"), filepath.Join(src, "hop"))
	symlink.Make(t, "hop/../../real/file", filepath.Join(src, "fine"))
	links := NewLinks(src)
	if got, err := links.Text("fine"); err != nil || got != "hop/../../real/file" {
		t.Fatalf("inside: %q, %v", got, err)
	}
	symlink.Make(t, "hop/../../../outside/file", filepath.Join(src, "out"))
	var out *LinkError
	if _, err := links.Text("out"); !errors.As(err, &out) {
		t.Fatalf("err = %v, want %s refused", err, filepath.Join(root, "outside"))
	}
}

func TestFolderIsRecognisedUnderAnotherSpelling(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "src")
	if err := os.MkdirAll(filepath.Join(src, "real"), 0o755); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(root, "SRC")
	if runtime.GOOS == "linux" {
		symlink.Make(t, src, other)
	}
	info, err := os.Stat(src)
	if err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"real", filepath.Join("real", "missing")} {
		if got, ok := within(src, info, filepath.Join(other, rel)); !ok || got != rel {
			t.Errorf("%s: %q, %v, want %q inside", filepath.Join(other, rel), got, ok, rel)
		}
	}
	if got, ok := within(src, info, filepath.Join(root, "src-2")); ok {
		t.Errorf("src-2 counts as inside: %q", got)
	}
}

func TestAllowOutsideLinksCopiesTheLinkAlone(t *testing.T) {
	root, src := newLinkTree(t)
	outside := filepath.Join(root, "outside")
	symlink.Make(t, outside, filepath.Join(src, "out"))
	eachCopy(t, func(t *testing.T, opts Options) {
		opts.AllowOutsideLinks = true
		dst := filepath.Join(t.TempDir(), "dst")
		if _, err := DirWithOptions(src, dst, opts); err != nil {
			t.Fatal(err)
		}
		if got, err := os.Readlink(filepath.Join(dst, "out")); err != nil || got != outside {
			t.Fatalf("link = %q, %v", got, err)
		}
	})
}
