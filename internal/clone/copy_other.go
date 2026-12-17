//go:build !windows

package clone

import "io/fs"

func newWorkerBuf() []byte { return make([]byte, copyBufBytes) }

func copyFileFast(src, dst string, mode fs.FileMode, buf *[]byte) error {
	return copyFileBuf(src, dst, mode, *buf)
}
