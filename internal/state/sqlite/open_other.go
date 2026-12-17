//go:build !unix && !windows

package sqlite

import "os"

func openRegularReadOnly(path string) (*os.File, error) {
	return os.Open(path)
}

func isTransientJournalOpenErr(error) bool {
	return false
}

func hasSQLiteExclusiveLock(string) (bool, error) {
	return false, nil
}
