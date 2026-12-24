package clone

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/testutil/symlink"
)

func TestJunctionsInACopyAreRefused(t *testing.T) {
	for name, inside := range map[string]bool{"outside": false, "src/real": true} {
		root := t.TempDir()
		src, target := filepath.Join(root, "src"), filepath.Join(root, filepath.FromSlash(name))
		for _, dir := range []string{filepath.Join(src, "real"), filepath.Join(root, "outside")} {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if err := symlink.Junction(target, filepath.Join(src, "j")); err != nil {
			t.Fatal(err)
		}
		_, err := Dir(src, filepath.Join(root, "dst"))
		var out *LinkError
		if !errors.As(err, &out) || out.Link != "j" || out.Inside != inside {
			t.Errorf("junction to %s: %v", name, err)
		}
	}
}

func TestHardLinksAreCountedAlikeBothWays(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for want := uint64(1); want <= 3; want++ {
		fast, fastID, err := hardLinks(path)
		if err != nil || fast != want {
			t.Fatalf("by name: %d, %v, want %d", fast, err, want)
		}
		opened, id, err := openedHardLinks(path)
		if err != nil || opened != want || id.index != fastID.index {
			t.Fatalf("opened: %d %v, %v, want %d %v", opened, id, err, want, fastID)
		}
		if err := os.Link(path, path+string(rune('0'+want))); err != nil {
			t.Fatal(err)
		}
	}
}
