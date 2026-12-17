package lock

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/testutil/symlink"
)

func TestSharedAndExclusive(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	r1, err := Try(path, false)
	if err != nil {
		t.Fatal(err)
	}
	r2, err := Try(path, false)
	if err != nil {
		t.Fatalf("two readers should share: %v", err)
	}
	if _, err := Try(path, true); !errors.Is(err, ErrBusy) {
		t.Fatalf("a writer must wait for readers: %v", err)
	}
	r1.Unlock()
	r2.Unlock()
	w, err := Try(path, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Try(path, false); !errors.Is(err, ErrBusy) {
		t.Fatalf("a reader must wait for the writer: %v", err)
	}
	if _, err := Try(path, true); !errors.Is(err, ErrBusy) {
		t.Fatalf("two writers: %v", err)
	}
	w.Unlock()
	if w, err = Try(path, true); err != nil {
		t.Fatalf("unlock didn't release: %v", err)
	}
	w.Unlock()
}

func TestRemove(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	w, err := Try(path, true)
	if err != nil {
		t.Fatal(err)
	}
	w.Remove()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("the lock's file is still there: %v", err)
	}
	if w, err = Try(path, true); err != nil {
		t.Fatalf("lock again after a removal: %v", err)
	}
	if _, err := Try(path, false); !errors.Is(err, ErrBusy) {
		t.Fatalf("the new file's lock excludes nobody: %v", err)
	}
	w.Unlock()
}

func TestRemoveKeepsOneHolder(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	var inside, turns atomic.Int32
	var wg sync.WaitGroup
	fail := make(chan string, 1)
	for g := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 300; i++ {
				l, err := Try(path, true)
				if errors.Is(err, ErrBusy) {
					runtime.Gosched()
					continue
				}
				if err != nil {
					select {
					case fail <- "lock: " + err.Error():
					default:
					}
					return
				}
				if n := inside.Add(1); n != 1 {
					select {
					case fail <- "two holders at once":
					default:
					}
				}
				turns.Add(1)
				runtime.Gosched()
				inside.Add(-1)
				if (g+i)%2 == 0 {
					l.Remove()
				} else {
					l.Unlock()
				}
			}
		}()
	}
	wg.Wait()
	select {
	case msg := <-fail:
		t.Fatal(msg)
	default:
	}
	if turns.Load() == 0 {
		t.Fatal("nobody ever held the lock")
	}
}

func TestLinkAtTheLockPathIsRefused(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "elsewhere")
	if err := os.WriteFile(target, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "lock")
	symlink.Make(t, target, path)
	for _, exclusive := range []bool{true, false} {
		if l, err := Try(path, exclusive); err == nil {
			l.Unlock()
			t.Fatalf("a symbolic link was taken for a lock file (exclusive %v)", exclusive)
		} else if errors.Is(err, ErrBusy) {
			t.Fatalf("a symbolic link at the lock's path: %v, want a refusal", err)
		}
	}
	l, err := Try(target, true)
	if err != nil {
		t.Fatalf("the refused lock left the link's file locked: %v", err)
	}
	l.Unlock()
	if _, err := os.Lstat(path); err != nil {
		t.Fatalf("the link was removed: %v", err)
	}
}

func TestLinkAtTheLockPathIsNotFollowed(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "elsewhere")
	path := filepath.Join(dir, "lock")
	symlink.Make(t, target, path)
	refused := func(when string) {
		t.Helper()
		for _, exclusive := range []bool{true, false} {
			if l, err := Try(path, exclusive); err == nil {
				l.Unlock()
				t.Fatalf("%s: a symbolic link was taken for a lock file (exclusive %v)", when, exclusive)
			} else if errors.Is(err, ErrBusy) {
				t.Fatalf("%s: %v, want a refusal", when, err)
			}
		}
	}
	refused("a link that leads nowhere")
	if _, err := os.Lstat(target); !os.IsNotExist(err) {
		t.Fatalf("a file was made where the link leads: %v", err)
	}
	held, err := Try(target, true)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Unlock()
	refused("a link to a lock that is held")
}

func TestLockPathMustBeAFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, exclusive := range []bool{true, false} {
		if l, err := Try(path, exclusive); err == nil {
			l.Unlock()
			t.Fatalf("a directory was taken for a lock file (exclusive %v)", exclusive)
		} else if errors.Is(err, ErrBusy) || !strings.Contains(err.Error(), "not a regular file") {
			t.Fatalf("a directory at the lock's path: %v, want a refusal that says what is wrong", err)
		}
	}
	if info, err := os.Lstat(path); err != nil || !info.IsDir() {
		t.Fatalf("the directory: %v %v", info, err)
	}
}

func TestTryExisting(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	if l, err := TryExisting(path); !errors.Is(err, os.ErrNotExist) {
		if err == nil {
			l.Unlock()
		}
		t.Fatalf("no file at the path: %v, want os.ErrNotExist", err)
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("a file was made: %v", err)
	}
	held, err := Try(path, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := TryExisting(path); !errors.Is(err, ErrBusy) {
		t.Fatalf("a file a reader has locked: %v, want ErrBusy", err)
	}
	held.Unlock()
	l, err := TryExisting(path)
	if err != nil {
		t.Fatalf("a file that is there, and free: %v", err)
	}
	if _, err := Try(path, false); !errors.Is(err, ErrBusy) {
		t.Fatalf("the lock it took is not exclusive: %v", err)
	}
	l.Remove()
	if l, err := TryExisting(path); !errors.Is(err, os.ErrNotExist) {
		if err == nil {
			l.Unlock()
		}
		t.Fatalf("after Remove: %v, want os.ErrNotExist", err)
	}
}
