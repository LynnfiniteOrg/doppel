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
	if unix.ByteSliceToString(st.Fstypename[:]) == "apfs" {
		return "clonefile"
	}
	return "copy"
}
