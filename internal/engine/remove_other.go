//go:build !windows

package engine

import "os"

func moveAway(from, to string) error { return os.Rename(from, to) }

func heldOpen(error) bool { return false }

func removeAll(path string) error { return os.RemoveAll(path) }
