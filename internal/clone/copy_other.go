//go:build !windows

package clone

import (
	"io/fs"
	"runtime"
)

func newWorkerBuf() []byte {
	if runtime.GOOS == "linux" {
		return nil
	}
	return make([]byte, copyBufBytes)
}

func copyFileFast(src, dst string, mode fs.FileMode, buf *[]byte) error {
	return copyFileBuf(src, dst, mode, *buf)
}
