//go:build !unix

package postgres

import "os"

func openRegularReadOnly(path string) (*os.File, error) {
	return os.Open(path)
}
