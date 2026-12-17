//go:build !darwin && !linux

package space

import (
	"fmt"
	"os"
	"testing"
)

func ExpectedMethod(t testing.TB, path string) string { return "copy" }

func fileExtents(f *os.File, size int64) (Allocation, error) {
	return Allocation{}, fmt.Errorf("physical data extent checks require macOS or Linux")
}
