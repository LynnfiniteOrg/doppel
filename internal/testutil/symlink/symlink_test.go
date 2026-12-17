package symlink

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMakeCreatesLinkOrSkips(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(dir, "link")
	Make(t, "target", link)
	got, err := os.Readlink(link)
	if err != nil || got != "target" {
		t.Fatalf("Readlink = %q, %v", got, err)
	}
}
