package engine

import (
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/LynnfiniteOrg/doppel/internal/clone"
	"github.com/LynnfiniteOrg/doppel/internal/files"
	"github.com/LynnfiniteOrg/doppel/internal/state"
)

func walkDirBytes(root string) int64 {
	var total int64
	_ = filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if info, ierr := d.Info(); ierr == nil {
				total += info.Size()
			}
		}
		return nil
	})
	return total
}

type sampleEntry struct {
	done chan struct{}
	size int64
}

func newDiskSample() func(string) int64 {
	return newDiskSampleWith(dirBytes)
}

func newDiskSampleWith(measure func(string) int64) func(string) int64 {
	var mu sync.Mutex
	entries := make(map[string]*sampleEntry)
	return func(path string) int64 {
		mu.Lock()
		if e, ok := entries[path]; ok {
			mu.Unlock()
			<-e.done
			return e.size
		}
		e := &sampleEntry{done: make(chan struct{})}
		entries[path] = e
		mu.Unlock()
		e.size = measure(path)
		close(e.done)
		return e.size
	}
}

type pathCoalescer struct {
	mu       sync.Mutex
	inFlight map[string]*sampleEntry
}

func (c *pathCoalescer) measure(path string) int64 {
	if c == nil {
		return dirBytes(path)
	}
	c.mu.Lock()
	if e, ok := c.inFlight[path]; ok {
		c.mu.Unlock()
		<-e.done
		return e.size
	}
	if c.inFlight == nil {
		c.inFlight = make(map[string]*sampleEntry)
	}
	e := &sampleEntry{done: make(chan struct{})}
	c.inFlight[path] = e
	c.mu.Unlock()

	size := dirBytes(path)
	e.size = size
	c.mu.Lock()
	delete(c.inFlight, path)
	c.mu.Unlock()
	close(e.done)
	return size
}

const (
	parallelDiskMinPaths  = 4
	maxDiskMeasureWorkers = 4
)

func measureDiskPaths(paths []string, measure func(string) int64) int64 {
	if len(paths) == 0 {
		return 0
	}
	workers := min(runtime.GOMAXPROCS(0), maxDiskMeasureWorkers, len(paths))
	if len(paths) < parallelDiskMinPaths || workers <= 1 {
		var total int64
		for _, p := range paths {
			total += measure(p)
		}
		return total
	}
	var next atomic.Int64
	var total atomic.Int64
	runWorker := func() {
		var local int64
		for {
			i := int(next.Add(1) - 1)
			if i >= len(paths) {
				break
			}
			local += measure(paths[i])
		}
		total.Add(local)
	}
	var wg sync.WaitGroup
	for range workers - 1 {
		wg.Go(runWorker)
	}
	runWorker()
	wg.Wait()
	return total.Load()
}

const (
	writebackAuto = iota
	writebackEager
	writebackOff
)

func sqliteWritebackMode() int {
	switch os.Getenv("DOPPEL_SQLITE_WRITEBACK") {
	case "1":
		return writebackEager
	case "0":
		return writebackOff
	}
	return writebackAuto
}

func forkCloneOptions(stateType string) clone.Options {
	var parallelDir string
	writeback := sqliteWritebackMode()
	if stateType == "sqlite" && writeback != writebackOff {
		parallelDir = "state"
	}
	return clone.Options{
		ParallelCopyDir:     parallelDir,
		ParallelCopyReserve: writeback == writebackEager,
		PerDirectory:        stateType == "postgres",
		Skip: func(rel string, d fs.DirEntry) bool {
			slash := filepath.ToSlash(rel)
			if slash == "logs" && d.IsDir() {
				return true
			}
			if !d.IsDir() && (slash == files.ManifestName || slash == stateDumpName) {
				return true
			}
			if stateType == "postgres" && strings.HasPrefix(slash, "state/") {
				return state.SkipPostgresTransient(strings.TrimPrefix(slash, "state/"), d)
			}
			return false
		},
	}
}
