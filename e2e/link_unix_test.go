//go:build !windows

package e2e

import (
	"fmt"

	"github.com/LynnfiniteOrg/doppel/internal/testutil/symlink"
)

func linkDir(target, link string) error {
	if !symlink.TryMake(target, link) {
		return fmt.Errorf("symlink %s -> %s failed", link, target)
	}
	return nil
}
