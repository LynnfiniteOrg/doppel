//go:build windows

package clone

import (
	"errors"
	"io/fs"
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

var procCopyFileW = windows.NewLazySystemDLL("kernel32.dll").NewProc("CopyFileW")

func newWorkerBuf() []byte { return nil }

func copyFileFast(src, dst string, mode fs.FileMode, buf *[]byte) error {
	if len(src) < 248 && len(dst) < 248 {
		sPtr, err1 := windows.UTF16PtrFromString(src)
		dPtr, err2 := windows.UTF16PtrFromString(dst)
		if err1 == nil && err2 == nil {
			r1, _, callErr := procCopyFileW.Call(uintptr(unsafe.Pointer(sPtr)), uintptr(unsafe.Pointer(dPtr)), 1)
			if r1 != 0 {
				return nil
			}
			if errors.Is(callErr, windows.ERROR_FILE_EXISTS) || errors.Is(callErr, windows.ERROR_ALREADY_EXISTS) {
				return &os.PathError{Op: "open", Path: dst, Err: os.ErrExist}
			}
		}
	}
	if len(*buf) == 0 {
		*buf = make([]byte, copyBufBytes)
	}
	return copyFileBuf(src, dst, mode, *buf)
}
