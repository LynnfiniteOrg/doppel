//go:build unix

package projectinit

import (
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/testutil/symlink"
)

func linkDir(t testing.TB, target, link string) error {
	t.Helper()
	symlink.Make(t, target, link)
	return nil
}
