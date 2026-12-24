package clone

import (
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

func openPath(path string, access uint32) (windows.Handle, error) {
	long, err := windows.UTF16PtrFromString(longPath(path))
	if err != nil {
		return 0, err
	}
	h, err := windows.CreateFile(long, access, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return 0, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return h, nil
}

func longPath(path string) string {
	if len(path) < 248 || path[1] != ':' {
		return path
	}
	return `\\?\` + path
}

type fileStatBasicInfo struct {
	fileID                                                                                  uint64
	creationTime, lastAccessTime, lastWriteTime, changeTime, allocationSize, endOfFile      int64
	attributes, reparseTag, numberOfLinks, deviceType, deviceCharacteristics, reservedField uint32
	volumeSerialNumber                                                                      uint64
	fileID128                                                                               [2]uint64
}

const fileStatBasicByNameInfo = 3

var getFileInformationByName = windows.NewLazySystemDLL("kernelbase.dll").NewProc("GetFileInformationByName")

func hardLinks(path string) (uint64, fileID, error) {
	if getFileInformationByName.Find() == nil {
		if name, err := windows.UTF16PtrFromString(longPath(path)); err == nil {
			var info fileStatBasicInfo
			ok, _, _ := getFileInformationByName.Call(uintptr(unsafe.Pointer(name)), fileStatBasicByNameInfo, uintptr(unsafe.Pointer(&info)), unsafe.Sizeof(info))
			if ok != 0 && info.numberOfLinks > 0 {
				return uint64(info.numberOfLinks), fileID{info.volumeSerialNumber, info.fileID}, nil
			}
		}
	}
	return openedHardLinks(path)
}

func openedHardLinks(path string) (uint64, fileID, error) {
	h, err := openPath(path, 0)
	if err != nil {
		return 0, fileID{}, err
	}
	defer windows.CloseHandle(h)
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return 0, fileID{}, &os.PathError{Op: "stat", Path: path, Err: err}
	}
	return uint64(info.NumberOfLinks), fileID{uint64(info.VolumeSerialNumber), uint64(info.FileIndexHigh)<<32 | uint64(info.FileIndexLow)}, nil
}

func replaceFile(from, to string) error {
	h, err := openPath(to, windows.DELETE)
	if err != nil {
		return err
	}
	flags := uint32(windows.FILE_DISPOSITION_DELETE | windows.FILE_DISPOSITION_POSIX_SEMANTICS | windows.FILE_DISPOSITION_IGNORE_READONLY_ATTRIBUTE)
	err = windows.SetFileInformationByHandle(h, windows.FileDispositionInfoEx, (*byte)(unsafe.Pointer(&flags)), uint32(unsafe.Sizeof(flags)))
	if cerr := windows.CloseHandle(h); err == nil {
		err = cerr
	}
	if err != nil {
		return &os.PathError{Op: "remove", Path: to, Err: err}
	}
	return os.Rename(from, to)
}
