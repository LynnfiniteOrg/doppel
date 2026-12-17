package storeview

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/LynnfiniteOrg/doppel/internal/engine"
	"github.com/LynnfiniteOrg/doppel/internal/proc"
)

const LogLimit = 64 << 10

func OpaqueID(n int, parts ...string) string {
	h := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(h[:n])
}

func SafeOpen(root *os.Root, rel string) (*os.File, error) {
	clean := filepath.Clean(rel)
	if !filepath.IsLocal(clean) {
		return nil, fmt.Errorf("path must stay inside root")
	}
	current := ""
	for _, part := range strings.Split(clean, string(filepath.Separator)) {
		if part == "." || part == "" {
			continue
		}
		current = filepath.Join(current, part)
		info, err := root.Lstat(current)
		if err != nil {
			return nil, err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("symlink skipped")
		}
		if !info.IsDir() && !info.Mode().IsRegular() {
			return nil, fmt.Errorf("special file skipped")
		}
	}
	return root.Open(clean)
}

func LogTail(root *os.Root, rel, missingMsg, invalidMsg string) string {
	f, err := SafeOpen(root, rel)
	if err != nil {
		return missingMsg
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return invalidMsg
	}
	truncated := info.Size() > LogLimit
	if truncated {
		if _, err = f.Seek(-LogLimit, io.SeekEnd); err != nil {
			return invalidMsg
		}
	}
	b, err := io.ReadAll(io.LimitReader(f, LogLimit))
	if err != nil {
		return invalidMsg
	}
	if truncated {
		return "[last 64 KiB]\n" + string(b)
	}
	return string(b)
}

func RunStatus(errStr string, ok bool) string {
	if errStr != "" || !ok {
		return "failed"
	}
	return "success"
}

func ActiveOwnerPID(a engine.ActiveRun) (int, bool) {
	pid := a.PID
	if a.Container {
		pid = a.HostPID
	}
	return pid, pid > 0 && proc.Alive(pid)
}
