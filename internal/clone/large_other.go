//go:build !linux

package clone

import "io/fs"

func copyLargeFile(src, dst string, mode fs.FileMode, _ int64, buf *[]byte, _ bool) error {
	return copyFileFast(src, dst, mode, buf)
}
