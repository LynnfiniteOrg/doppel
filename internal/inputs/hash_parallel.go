package inputs

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
)

const (
	parallelHashThreshold = 16
	maxHashWorkers        = 8
)

type hashedInput struct {
	rel     string
	sum     string
	warning string
	err     error
	relErr  bool
}

func (cache *DigestCache) hashPathsParallel(root string, paths []string, out map[string]string, warnings []string) ([]string, error) {
	results := make([]hashedInput, len(paths))
	workers := min(runtime.GOMAXPROCS(0), maxHashWorkers, len(paths))
	if workers < 1 {
		workers = 1
	}

	var next atomic.Int64
	var firstErr atomic.Int64
	firstErr.Store(math.MaxInt64)

	recordErr := func(idx int64) {
		for {
			cur := firstErr.Load()
			if idx >= cur || firstErr.CompareAndSwap(cur, idx) {
				return
			}
		}
	}

	var wg sync.WaitGroup
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			buf := make([]byte, 32<<10)
			h := sha256.New()
			var sumBuf [sha256.Size]byte
			for {
				idx := next.Add(1) - 1
				if idx >= int64(len(paths)) || idx > firstErr.Load() {
					return
				}
				p := paths[idx]
				rel, err := filepath.Rel(root, p)
				if err != nil {
					results[idx] = hashedInput{err: err, relErr: true}
					recordErr(idx)
					return
				}
				slashRel := filepath.ToSlash(rel)
				sum, warning, err := cache.hashFileUnbounded(p, slashRel, h, buf, &sumBuf)
				if err != nil {
					results[idx] = hashedInput{err: err}
					recordErr(idx)
					return
				}
				results[idx] = hashedInput{rel: slashRel, sum: sum, warning: warning}
			}
		}()
	}
	wg.Wait()

	for _, r := range results {
		if r.relErr {
			return nil, r.err
		}
		if r.warning != "" {
			warnings = append(warnings, r.warning)
		}
		if r.err != nil {
			return warnings, r.err
		}
		out[r.rel] = r.sum
	}
	return warnings, nil
}

func (cache *DigestCache) hashFileUnbounded(p, slashRel string, h hash.Hash, buf []byte, sumBuf *[sha256.Size]byte) (string, string, error) {
	sum, err := cache.hashFileWithBuf(p, h, buf, sumBuf)
	if errors.Is(err, fs.ErrPermission) {
		info, serr := os.Stat(p)
		if serr != nil {
			return "", "", fmt.Errorf("fingerprint input %s: %w", slashRel, serr)
		}
		meta := sha256.Sum256(fmt.Appendf(nil, "unreadable %d %s %d", info.Size(), info.Mode(), info.ModTime().UnixNano()))
		warning := fmt.Sprintf("input %s can't be read, so changes to it are detected by its size, mode and modification time", slashRel)
		return hex.EncodeToString(meta[:]), warning, nil
	}
	if err != nil {
		return "", "", fmt.Errorf("fingerprint input %s: %w", slashRel, err)
	}
	return sum, "", nil
}

func (cache *DigestCache) hashFileWithBuf(p string, h hash.Hash, buf []byte, sumBuf *[sha256.Size]byte) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if cache != nil {
		if sum := cache.sum(f); sum != "" {
			return sum, nil
		}
	}
	h.Reset()
	for {
		n, rerr := f.Read(buf)
		if n > 0 {
			h.Write(buf[:n])
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return "", rerr
		}
	}
	return hex.EncodeToString(h.Sum(sumBuf[:0])), nil
}
