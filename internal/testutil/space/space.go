package space

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"testing"
)

type extent struct{ start, end uint64 }

type Allocation struct {
	extents []extent
	private uint64
}

func Tree(t testing.TB, root string) Allocation {
	t.Helper()
	var all Allocation
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.Type().IsRegular() {
			return nil
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil {
			return err
		}
		if info.Size() == 0 {
			return nil
		}
		if err := f.Sync(); err != nil {
			return err
		}
		ex, err := fileExtents(f, info.Size())
		if err != nil {
			return fmt.Errorf("map %s: %w", path, err)
		}
		all.extents = append(all.extents, ex.extents...)
		all.private += ex.private
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	all.extents = merge(all.extents)
	return all
}

func Additional(source, fork Allocation) int64 {
	total := fork.private
	for _, f := range fork.extents {
		total += f.end - f.start
		for _, s := range source.extents {
			if s.start >= f.end {
				break
			}
			if lo, hi := max(s.start, f.start), min(s.end, f.end); hi > lo {
				total -= hi - lo
			}
		}
	}
	return int64(total)
}

func merge(in []extent) []extent {
	sort.Slice(in, func(i, j int) bool { return in[i].start < in[j].start })
	var out []extent
	for _, e := range in {
		if len(out) > 0 && e.start <= out[len(out)-1].end {
			out[len(out)-1].end = max(out[len(out)-1].end, e.end)
		} else {
			out = append(out, e)
		}
	}
	return out
}
