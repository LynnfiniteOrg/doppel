//go:build !linux

package engine

import (
	"errors"
	"os"
)

const ephemeralSupported = false

func freeSpace(string) (int64, int64, error) {
	return 0, 0, errors.ErrUnsupported
}

func ownedPrivately(os.FileInfo) bool { return false }

func copiesOnWrite(string, string) bool { return false }
