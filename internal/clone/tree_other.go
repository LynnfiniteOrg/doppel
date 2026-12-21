//go:build !linux

package clone

const perDirectoryCopy = false

func copyTree(src, dst string, opts Options) error { return copyDir(src, dst, opts) }
