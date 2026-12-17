//go:build darwin || linux

package e2e

import (
	"github.com/LynnfiniteOrg/doppel/internal/proc"
)

func groupAlive(pid int) bool { return proc.GroupAlive(pid) }
