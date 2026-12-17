package engine

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestRemoveAllWaitsForAReader(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "trash")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "snapshot.json")
	if err := os.WriteFile(path, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	reader, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(dir); err == nil {
		t.Skip("this system removed a file that is open, so there is nothing to wait for")
	}
	time.AfterFunc(200*time.Millisecond, func() { reader.Close() })
	if err := removeAll(dir); err != nil {
		t.Fatalf("remove while a reader had the file open for 200 ms: %v", err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("the directory is still there: %v", err)
	}

	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	held, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	start := time.Now()
	if err := removeAll(dir); err == nil {
		t.Fatal("remove of a file that stays open should fail")
	} else if waited := time.Since(start); waited < time.Second || waited > 10*time.Second {
		t.Fatalf("waited %s for a file that stays open, want about two seconds: %v", waited, err)
	}
}

func TestRemoveForkWaitsForAReaderUnderTheLock(t *testing.T) {
	ctx := context.Background()
	p, snap := forkStore(t)
	if _, err := p.Fork(ctx, "base", "x"); err != nil {
		t.Fatal(err)
	}
	reader, err := os.Open(filepath.Join(p.forkDir("x"), "fork.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer func(wait time.Duration) { busyWait = wait }(busyWait)
	busyWait = time.Minute
	done := make(chan error, 1)
	go func() { done <- p.RemoveFork("x") }()
	pidFile := filepath.Join(p.Store, "forks", ".locks", "x.pid")
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(time.Millisecond) {
		if _, err := os.Stat(pidFile); err == nil {
			break
		}
		if time.Now().After(deadline) {
			reader.Close()
			t.Fatalf("rm never locked the fork; it ended with: %v", <-done)
		}
	}
	for i := 0; i < 20; i++ {
		if _, err := p.forkSnapshot(snap, "x"); !hasCode(err, "fork_exists") {
			t.Errorf("a fork of the name while its rm waits: %v, want fork_exists", err)
		}
		if l, err := p.lockForkName("x", true); err == nil {
			l.unlock()
			t.Error("the name could be locked while its rm waits")
		}
		time.Sleep(5 * time.Millisecond)
	}
	reader.Close()
	var made *ForkMeta
	for deadline := time.Now().Add(30 * time.Second); made == nil; time.Sleep(time.Millisecond) {
		if made, err = p.forkSnapshot(snap, "x"); err != nil && !hasCode(err, "fork_exists") && !hasCode(err, "fork_busy") {
			t.Fatalf("fork under the name being freed: %v", err)
		}
		if time.Now().After(deadline) {
			t.Fatalf("the name was never freed: %v", err)
		}
	}
	if err := <-done; err != nil {
		t.Fatalf("rm once the reader had closed the file: %v", err)
	}
	if now, err := p.LoadFork("x"); err != nil || !now.CreatedAt.Equal(made.CreatedAt) {
		t.Fatalf("the fork made under the freed name did not survive the rm: %+v %v", now, err)
	}
	if left := storeFiles(t, p, ".trash"); len(left) != 0 {
		t.Fatalf("rm left the old fork's files: %v", left)
	}
}

func TestRemoveForkGivesUpOnAReaderThatStays(t *testing.T) {
	p, _ := forkStore(t)
	made, err := p.Fork(context.Background(), "base", "x")
	if err != nil {
		t.Fatal(err)
	}
	reader, err := os.Open(filepath.Join(p.forkDir("x"), "fork.json"))
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	err = p.RemoveFork("x")
	if waited := time.Since(start); !hasCode(err, "fork_busy") || waited < time.Second || waited > 30*time.Second {
		t.Fatalf("rm with a file that stays open: %v after %s, want fork_busy after about two seconds", err, waited)
	}
	reader.Close()
	if now, err := p.LoadFork("x"); err != nil || !now.CreatedAt.Equal(made.CreatedAt) {
		t.Fatalf("the fork rm could not remove is not whole: %+v %v", now, err)
	}
	if left := append(storeFiles(t, p, ".trash"), storeFiles(t, p, ".locks")...); len(left) != 1 || left[0] != "x.lock" {
		t.Fatalf("after the failed rm: %v, want only the fork's lock file", left)
	}
	if err := p.RemoveFork("x"); err != nil {
		t.Fatalf("rm once the reader had closed the file: %v", err)
	}
}

func TestTrashDeniedIsNotABusyFork(t *testing.T) {
	p, _ := forkStore(t)
	made, err := p.Fork(context.Background(), "base", "x")
	if err != nil {
		t.Fatal(err)
	}
	forks := filepath.Join(p.Store, "forks")
	if err := os.RemoveAll(filepath.Join(forks, ".trash")); err != nil {
		t.Fatal(err)
	}
	everyone := "*S-1-1-0"
	if out, err := exec.Command("icacls", forks, "/deny", everyone+":(AD)").CombinedOutput(); err != nil {
		t.Skipf("can't deny making directories in %s: %v\n%s", forks, err, out)
	}
	t.Cleanup(func() { exec.Command("icacls", forks, "/remove:d", everyone).Run() })
	if err := os.Mkdir(filepath.Join(forks, "probe"), 0o755); err == nil {
		t.Skip("the access list doesn't keep this user from making directories")
	}

	start := time.Now()
	err = p.RemoveFork("x")
	if err == nil || hasCode(err, "fork_busy") || FilesLeft(err) {
		t.Fatalf("rm with a trash that may not be made: %v, want a failure that is not fork_busy", err)
	}
	if waited := time.Since(start); waited > time.Second {
		t.Fatalf("rm waited %s for a trash that may not be made, as if for a reader", waited)
	}
	r, err := p.Prune(time.Nanosecond, false)
	if err == nil || len(r.Skipped) != 0 {
		t.Fatalf("prune with a trash that may not be made: %+v %v, want a failure, not a skipped fork", r, err)
	}
	if now, err := p.LoadFork("x"); err != nil || !now.CreatedAt.Equal(made.CreatedAt) {
		t.Fatalf("the fork that could not be removed is not whole: %+v %v", now, err)
	}
	if out, err := exec.Command("icacls", forks, "/remove:d", everyone).CombinedOutput(); err != nil {
		t.Fatalf("restore the access list: %v\n%s", err, out)
	}
	if err := p.RemoveFork("x"); err != nil {
		t.Fatalf("rm once the trash may be made: %v", err)
	}
}
