//go:build !darwin && !linux

package e2e

import (
	"github.com/LynnfiniteOrg/doppel/internal/proc"
	"testing"
)

func expectedMethod(t *testing.T, path string) string { return "copy" }

func groupAlive(pid int) bool { return proc.GroupAlive(pid) }
