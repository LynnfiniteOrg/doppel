//go:build !windows

package symlink

func privilegeNotHeld(error) bool { return false }
