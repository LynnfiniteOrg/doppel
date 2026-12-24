package ownfile

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/LynnfiniteOrg/doppel/internal/clone"
)

func Create(path string) (*os.File, error) {
	if err := Check(path); err != nil {
		return nil, err
	}
	return os.Create(path)
}

func Write(path string, b []byte, mode fs.FileMode) error {
	if err := Check(path); err != nil {
		return err
	}
	return os.WriteFile(path, b, mode)
}

func Check(path string) error {
	for _, p := range []string{filepath.Dir(path), path} {
		info, err := os.Lstat(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if clone.IsLink(info.Mode()) {
			return fmt.Errorf("%s is a link, so doppel won't write through it", p)
		}
	}
	return nil
}
