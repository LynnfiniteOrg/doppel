package symlink

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
)

// Junction makes a junction, which needs no privilege.
func Junction(target, link string) error {
	if err := os.Mkdir(link, 0o755); err != nil {
		return err
	}
	long, err := filepath.Abs(link)
	if err != nil {
		return err
	}
	if !strings.HasPrefix(long, `\\`) {
		long = `\\?\` + long
	}
	name, err := windows.UTF16PtrFromString(long)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(name, windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return &os.PathError{Op: "open", Path: link, Err: err}
	}
	defer windows.CloseHandle(h)
	data := winio.EncodeReparsePoint(&winio.ReparsePoint{Target: target, IsMountPoint: true})
	var n uint32
	if err := windows.DeviceIoControl(h, windows.FSCTL_SET_REPARSE_POINT, &data[0], uint32(len(data)), nil, 0, &n, nil); err != nil {
		return &os.LinkError{Op: "junction", Old: target, New: link, Err: err}
	}
	return nil
}
