//go:build !darwin && !linux

package clone

import "errors"

var errUnsupported = errors.New("clone: copy-on-write not supported")

func cowDir(src, dst string, _ Options) (Method, error) {
	return "", errUnsupported
}
