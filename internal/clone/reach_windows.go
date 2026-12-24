package clone

import "os"

func reachable(folder string) bool {
	_, err := os.Lstat(folder)
	return !os.IsNotExist(err)
}
