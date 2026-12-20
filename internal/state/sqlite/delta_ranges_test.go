package sqlite

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"testing"
)

func TestDeltaPartitions(t *testing.T) {
	_, base, changed := deltaFixture(t, `
 PRAGMA page_size=512;
 CREATE TABLE payloads(id TEXT PRIMARY KEY, body BLOB);
 WITH RECURSIVE ids(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM ids WHERE i<132)
 INSERT INTO payloads SELECT printf('k%03d',i),zeroblob(400) FROM ids;
 `, `
 UPDATE payloads SET body=zeroblob(2400) WHERE rowid IN (1,44,45,66,67,88,89);
 DELETE FROM payloads WHERE rowid IN (43,87,128);
 INSERT INTO payloads VALUES('new',zeroblob(400));
 `)
	open := func(dir string) *deltaDB {
		db, ok := openDeltaDB(filepath.Join(dir, "app.db"), 0)
		if !ok {
			t.Fatal("open")
		}
		t.Cleanup(db.close)
		return db
	}
	a, b := open(base), open(changed)
	ctx := t.Context()
	x, ok := a.pages().leaves(ctx, 2)
	if !ok || len(x) != 132 {
		t.Fatalf("got %d leaves, want 132", len(x))
	}
	y, ok := b.pages().leaves(ctx, 2)
	if !ok {
		t.Fatal("missing changed leaves")
	}
	check := func(x, y []uint32, want bool) {
		t.Helper()
		left, right, ok := compareLeaves(ctx, a.pages(), b.pages(), x, y, true)
		if ok != want {
			t.Fatalf("serial result %v, wanted %v", ok, want)
		}
		for _, n := range []int{2, 3} {
			gotLeft, gotRight, gotOK := comparePartitions(ctx, a.pages(), b.pages(), x, y, true, n)
			if gotOK != ok || !reflect.DeepEqual(left, gotLeft) || !reflect.DeepEqual(right, gotRight) {
				t.Fatalf("%d partitions differ from serial read", n)
			}
		}
	}
	check(x, y, true)
	for _, n := range []int{2, 3} {
		k := len(x) / n
		dup := slices.Clone(x)
		dup[k] = dup[k-1]
		check(dup, y, false)
	}
	check(x[:129], nil, true)
	check(x[:130], nil, false)
	check(x, nil, false)
	cancel, stop := context.WithCancel(ctx)
	stop()
	if _, _, ok := comparePartitions(cancel, a.pages(), b.pages(), x, y, true, 3); ok {
		t.Fatal("accepted canceled comparison")
	}
}

func TestDeltaPartitionAfterReplacement(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "file")
	if err := os.WriteFile(path, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	f, err := openRegularReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	parent := &pageReader{file: f, info: info, pageSize: 512}
	reader, closeReader := parent.partition()
	defer closeReader()
	var data [3]byte
	if _, err := reader.file.ReadAt(data[:], 0); err != nil || string(data[:]) != "old" {
		t.Fatalf("read %s, %v", data, err)
	}
}

func TestDeltaWorkerBound(t *testing.T) {
	limit := min(16, runtime.GOMAXPROCS(0))
	var extra int
	defer func() { extraDeltaWorkers.Add(-int32(extra)) }()
	for range 24 {
		n := reserveDeltaParts(1 << 18)
		extra += n - 1
		if n < 1 || n > 3 || extra > limit || (limit < 6 && extra > 0) {
			t.Fatalf("workers=%d extra=%d, limit=%d", n, extra, limit)
		}
	}
}
