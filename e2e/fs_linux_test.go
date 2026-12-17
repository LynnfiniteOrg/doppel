package e2e

import (
	"testing"

	"golang.org/x/sys/unix"
)

func expectedMethod(t *testing.T, path string) string {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		t.Fatal(err)
	}
	switch st.Type {
	case unix.BTRFS_SUPER_MAGIC, unix.XFS_SUPER_MAGIC:
		return "reflink"
	}
	return "copy"
}
