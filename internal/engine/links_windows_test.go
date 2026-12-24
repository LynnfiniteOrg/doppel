package engine

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/testutil/symlink"
)

func TestJunctionToTheOriginal(t *testing.T) {
	lp := newLinkProject(t, []string{makeDatabase, "junction|$PROJECT/uploads|$DOPPEL_FILES_DIR/uploads"}, []string{"write|$DOPPEL_FILES_DIR/uploads/photo.txt|changed"}, nil)
	_, err := lp.Snapshot(t.Context(), "base", SnapshotOptions{})
	wantLinkError(t, err, "files/uploads links to", lp.uploads)
	lp.wantUntouched(t)

	lp = newLinkProject(t, []string{makeDatabase}, nil, []string{"junction|$PROJECT/uploads|$DOPPEL_FILES_DIR/uploads"})
	if _, err := lp.Snapshot(t.Context(), "base", SnapshotOptions{}); err != nil {
		t.Fatal(err)
	}
	f, err := lp.Fork(t.Context(), "base", "f")
	if err != nil {
		t.Fatal(err)
	}
	r, err := lp.Run(t.Context(), "f", "", "")
	if err != nil || len(r.OutsideLinks) != 1 {
		t.Fatalf("run: %+v, %v", r, err)
	}
	_, err = lp.Run(t.Context(), "f", "", "")
	wantLinkError(t, err, "files/uploads links to")
	if err := lp.RemoveFork("f"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(f.Path); err == nil {
		t.Error("the fork is still there")
	}
	lp.wantUntouched(t)

	dir := t.TempDir()
	if err := symlink.Junction(lp.uploads, filepath.Join(dir, "j")); err != nil {
		t.Fatal(err)
	}
	if err := removeAll(dir); err != nil {
		t.Fatal(err)
	}
	lp.wantUntouched(t)
}

func makeJunction(target, link string) error {
	return symlink.Junction(filepath.FromSlash(target), link)
}
