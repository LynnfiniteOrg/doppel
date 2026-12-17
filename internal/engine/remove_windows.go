package engine

import (
	"errors"
	"os"
	"time"

	"golang.org/x/sys/windows"
)

var busyWait = 2 * time.Second

func moveAway(from, to string) error {
	err := os.Rename(from, to)
	for deadline := time.Now().Add(busyWait); heldOpen(err) && time.Now().Before(deadline); err = os.Rename(from, to) {
		time.Sleep(10 * time.Millisecond)
	}
	return err
}

func heldOpen(err error) bool {
	return errors.Is(err, windows.ERROR_ACCESS_DENIED) || errors.Is(err, windows.ERROR_SHARING_VIOLATION)
}

func removeAll(path string) error {
	err := os.RemoveAll(path)
	for deadline := time.Now().Add(busyWait); err != nil && time.Now().Before(deadline); err = os.RemoveAll(path) {
		time.Sleep(10 * time.Millisecond)
	}
	return err
}
