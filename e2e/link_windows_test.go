package e2e

import "github.com/LynnfiniteOrg/doppel/internal/testutil/symlink"

func linkDir(target, link string) error { return symlink.Junction(target, link) }
