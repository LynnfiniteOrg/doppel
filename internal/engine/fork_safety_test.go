package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/testutil/symlink"
)

func TestForkLockOutsideAndTrashRenamePreventReusedNameDeletion(t *testing.T) {
	ctx := context.Background()
	p := newStore(t)
	buildFixture(t, p, "base", time.Now().UTC(), keepExisting)
	if _, err := p.Fork(ctx, "base", "reuse"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(p.forkDir("reuse"), "run.lock")); !os.IsNotExist(err) {
		t.Fatalf("fork lock must live outside the fork directory, found %v", err)
	}
	if _, err := os.Stat(filepath.Join(p.Store, ForkLockRelPath("reuse"))); err != nil {
		t.Fatalf("expected outside fork lock file: %v", err)
	}
	for i := range 20 {
		errs := make([]error, 3)
		var wg sync.WaitGroup
		wg.Add(3)
		go func() { defer wg.Done(); errs[0] = p.RemoveFork("reuse") }()
		go func() { defer wg.Done(); errs[1] = p.RemoveFork("reuse") }()
		go func() { defer wg.Done(); _, errs[2] = p.Fork(ctx, "base", "reuse") }()
		wg.Wait()
		for j, err := range errs {
			if err != nil && !hasCode(err, ErrForkExists) && !hasCode(err, ErrForkBusy) && !hasCode(err, ErrForkNotFound) {
				t.Fatalf("iteration %d worker %d unexpected error: %v", i, j, err)
			}
		}
		if _, err := p.LoadFork("reuse"); err != nil {
			if _, ferr := p.Fork(ctx, "base", "reuse"); ferr != nil {
				t.Fatalf("iteration %d: fork after rm/rm/fork race: %v", i, ferr)
			}
		}
	}
}

func TestRunRacingRemoveDoesNotRecreateFork(t *testing.T) {
	ctx := context.Background()
	p, codeDir := openProject(t, `{"name":"test","state":{"type":"sqlite","databases":["app.db"]},"app":{"command":["echo","ok"],"ready":{"path":"/health"}},"scenarios":{"smoke":{"command":["echo","ok"]}}}`)
	if err := os.MkdirAll(p.Store, 0o755); err != nil {
		t.Fatal(err)
	}
	m := buildFixture(t, p, "base", time.Now().UTC(), keepExisting)
	m.State = p.Config.State
	if err := writeJSON(filepath.Join(p.snapshotDir("base"), "snapshot.json"), m); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 15; i++ {
		if _, err := p.Fork(ctx, "base", "raced"); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		wg.Add(2)
		var rmErr, runErr error
		go func() {
			defer wg.Done()
			rmErr = p.RemoveFork("raced")
		}()
		go func() {
			defer wg.Done()
			rctx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
			defer cancel()
			_, runErr = p.runCoordinated(rctx, "raced", RunOptions{Scenario: "smoke", Code: codeDir}, nil, nil, nil)
		}()
		wg.Wait()
		if runErr != nil && !hasCode(runErr, ErrForkBusy) && !hasCode(runErr, ErrForkNotFound) && !hasCode(runErr, ErrAppExited) && !hasCode(runErr, ErrAppNotReady) && !errors.Is(runErr, context.DeadlineExceeded) {
			t.Fatalf("iteration %d: unexpected runCoordinated error: %v", i, runErr)
		}
		if rmErr == nil {
			if _, statErr := os.Lstat(p.forkDir("raced")); !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("iteration %d: removed fork directory was recreated without fork.json: %v", i, statErr)
			}
		} else {
			if err := p.RemoveFork("raced"); err != nil && !hasCode(err, ErrForkNotFound) {
				t.Fatalf("iteration %d cleanup: %v", i, err)
			}
		}
	}
}

func TestForkOnBusyExistingForkReturnsForkExists(t *testing.T) {
	ctx := context.Background()
	p := newStore(t)
	buildFixture(t, p, "base", time.Now().UTC(), keepExisting)
	if _, err := p.Fork(ctx, "base", "busy"); err != nil {
		t.Fatal(err)
	}
	l, err := p.lockFork("busy", false)
	if err != nil {
		t.Fatal(err)
	}
	defer l.unlock()
	if _, err := p.Fork(ctx, "base", "busy"); !hasCode(err, ErrForkExists) {
		t.Fatalf("fork on existing busy name = %v, want %s", err, ErrForkExists)
	}
}

func TestPruneSweepsOrphanedForkLocks(t *testing.T) {
	ctx := context.Background()
	p := newStore(t)
	buildFixture(t, p, "base", time.Now().UTC(), keepExisting)
	if _, err := p.Fork(ctx, "base", "ephemeral"); err != nil {
		t.Fatal(err)
	}
	if err := p.RemoveFork("ephemeral"); err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(p.Store, ForkLockRelPath("orphan"))
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lockPath, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * reclaimAfter)
	if err := os.Chtimes(lockPath, old, old); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Prune(time.Hour, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(lockPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("prune left orphaned fork lock file: %v", err)
	}
}

func TestForkNameRejectsTrailingDotAndReservedDevices(t *testing.T) {
	for _, bad := range []string{"foo.", "nul", "NUL", "con.txt", "prn", "aux", "com0", "com1", "lpt0", "lpt9.db"} {
		if err := checkName("fork", bad); !hasCode(err, ErrInvalidName) {
			t.Errorf("checkName(%q) = %v, want %s", bad, err, ErrInvalidName)
		}
	}
	for _, ok := range []string{"base", "my.fork", "console", "nullify", "com10"} {
		if err := checkName("fork", ok); err != nil {
			t.Errorf("checkName(%q) unexpected error: %v", ok, err)
		}
	}
}

func TestRemoveDatabaseDirsStaysInsideDiscardedFork(t *testing.T) {
	makeTree := func(t *testing.T) string {
		t.Helper()
		root := t.TempDir()
		for _, name := range []string{"1", "4", "5", "16384", "16385"} {
			db := filepath.Join(root, "state", "base", name)
			if err := os.MkdirAll(db, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(db, "table"), []byte("test"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return root
	}
	t.Run("databases", func(t *testing.T) {
		root := makeTree(t)
		removeDatabaseDirs(root)
		if entries, err := os.ReadDir(filepath.Join(root, "state", "base")); err != nil || len(entries) != 0 {
			t.Fatalf("remaining databases: %v, err %v", entries, err)
		}
	})
	t.Run("links", func(t *testing.T) {
		outside := makeTree(t)
		root := t.TempDir()
		symlink.Make(t, filepath.Join(outside, "state"), filepath.Join(root, "state"))
		removeDatabaseDirs(root)
		link := filepath.Join(t.TempDir(), "link")
		symlink.Make(t, outside, link)
		removeDatabaseDirs(link)
		if entries, err := os.ReadDir(filepath.Join(outside, "state", "base")); err != nil || len(entries) != 5 {
			t.Fatalf("changed unrelated database directories: %v, err %v", entries, err)
		}
	})
}

func TestForkLocksAndTrashRejectSymlinks(t *testing.T) {
	ctx := context.Background()
	t.Run("locks", func(t *testing.T) {
		p := newStore(t)
		buildFixture(t, p, "base", time.Now().UTC(), keepExisting)
		outside := t.TempDir()
		if err := os.MkdirAll(p.forksRoot(), 0o755); err != nil {
			t.Fatal(err)
		}
		symlink.Make(t, outside, p.forkLocksDir())
		if _, err := p.Fork(ctx, "base", "victim"); err == nil {
			t.Fatal("fork succeeded through a symlinked forks/.locks directory")
		}
	})
	t.Run("trash", func(t *testing.T) {
		p := newStore(t)
		buildFixture(t, p, "base", time.Now().UTC(), keepExisting)
		if _, err := p.Fork(ctx, "base", "victim"); err != nil {
			t.Fatal(err)
		}
		outside := t.TempDir()
		sentinel := filepath.Join(outside, "keep.txt")
		if err := os.WriteFile(sentinel, []byte("keep"), 0o644); err != nil {
			t.Fatal(err)
		}
		symlink.Make(t, outside, p.forkTrashDir())
		if err := p.RemoveFork("victim"); err == nil {
			t.Fatal("remove succeeded through a symlinked forks/.trash directory")
		}
		if _, err := os.Stat(sentinel); err != nil {
			t.Fatalf("sentinel in symlink target was deleted: %v", err)
		}
	})
	t.Run("forks_root", func(t *testing.T) {
		p := newStore(t)
		buildFixture(t, p, "base", time.Now().UTC(), keepExisting)
		outside := t.TempDir()
		symlink.Make(t, outside, p.forksRoot())
		if _, err := p.Fork(ctx, "base", "victim"); err == nil {
			t.Fatal("fork succeeded through a symlinked forks directory")
		}
	})
}
