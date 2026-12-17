package symlink

import (
	"errors"

	"golang.org/x/sys/windows"
)

func privilegeNotHeld(err error) bool {
	return errors.Is(err, windows.ERROR_PRIVILEGE_NOT_HELD)
}
