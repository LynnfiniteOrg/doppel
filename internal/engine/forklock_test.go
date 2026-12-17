package engine

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/config"
	"github.com/LynnfiniteOrg/doppel/internal/lock"
	"github.com/LynnfiniteOrg/doppel/internal/testutil/symlink"
)

func forkStore(t *testing.T) (*Project, *SnapshotMeta) {
	t.Helper()
	p := &Project{Store: t.TempDir(), Config: &config.Config{Dir: t.TempDir()}}
	buildFixture(t, p, "base", time.Now().UTC(), keepExisting)
	snap, err := p.LoadSnapshot("base")
	if err != nil {
		t.Fatal(err)
	}
	return p, snap
}

func storeFiles(t *testing.T, p *Project, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(p.Store, "forks", dir))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	names := []string{}
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func TestForkNameIsLockedUntilTheForkIsGone(t *testing.T) {
	ctx := context.Background()
	p, snap := forkStore(t)
	if _, err := p.Fork(ctx, "base", "x"); err != nil {
		t.Fatal(err)
	}
	removed, left, err := p.removeForkIf("x", func(ForkMeta) (bool, error) {
		if err := p.RemoveFork("x"); !hasCode(err, "fork_busy") || !strings.Contains(err.Error(), strconv.Itoa(os.Getpid())) {
			t.Errorf("a second rm during the first: %v, want fork_busy naming the first", err)
		}
		if _, err := p.forkSnapshot(snap, "x"); !hasCode(err, "fork_exists") {
			t.Errorf("a fork of the name during its rm: %v, want fork_exists", err)
		}
		if l, err := p.lockForkName("x", true); err == nil {
			l.unlock()
			t.Error("the name could be locked for a new fork during its rm")
		}
		return false, nil
	})
	if err != nil || !removed || left != nil {
		t.Fatalf("rm: removed %v, left %+v, %v", removed, left, err)
	}
	if _, err := os.Stat(p.forkDir("x")); !os.IsNotExist(err) {
		t.Fatalf("the fork is still there: %v", err)
	}
	if left := storeFiles(t, p, ".trash"); len(left) != 0 {
		t.Fatalf("rm left the fork's files in the trash: %v", left)
	}
	if left := storeFiles(t, p, ".locks"); len(left) != 0 {
		t.Fatalf("rm left lock files: %v", left)
	}

	if _, err := p.Fork(ctx, "base", "x"); err != nil {
		t.Fatalf("fork under the removed fork's name: %v", err)
	}
	l, err := p.List()
	if err != nil || len(l.Forks) != 1 || l.Forks[0].Name != "x" {
		t.Fatalf("list after the new fork: %+v %v", l, err)
	}
}

func TestForkTakesTheNameLock(t *testing.T) {
	ctx := context.Background()
	p, _ := forkStore(t)
	held, err := p.lockForkName("y", true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Fork(ctx, "base", "y"); !hasCode(err, "fork_busy") || !strings.Contains(err.Error(), strconv.Itoa(os.Getpid())) {
		t.Fatalf("fork of a locked name: %v, want fork_busy naming the holder", err)
	}
	if _, err := os.Stat(p.forkDir("y")); !os.IsNotExist(err) {
		t.Fatalf("the refused fork left a directory: %v", err)
	}
	held.forget()
	if _, err := p.Fork(ctx, "base", "y"); err != nil {
		t.Fatalf("fork once the name is free: %v", err)
	}
	if left := storeFiles(t, p, ".locks"); len(left) != 1 || left[0] != "y.lock" {
		t.Fatalf("a finished fork leaves its lock file and no pid: %v", left)
	}

	reader, err := p.lockFork("y", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Fork(ctx, "base", "y"); !hasCode(err, "fork_exists") {
		t.Fatalf("fork of an existing name: %v, want fork_exists", err)
	}
	if err := p.RemoveFork("y"); !hasCode(err, "fork_busy") {
		t.Fatalf("rm of a fork being read: %v, want fork_busy", err)
	}
	reader.unlock()

	debris := filepath.Join(p.forkDir("half"), "state", "app.db")
	if err := os.MkdirAll(filepath.Dir(debris), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(debris, []byte("half a copy"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p.forkDir("half"), "fork.json.tmp"), []byte("{\"name\":"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := p.RemoveFork("half"); !hasCode(err, "fork_not_found") {
		t.Fatalf("rm of a directory that is no fork: %v, want fork_not_found", err)
	}
	if _, err := p.Fork(ctx, "base", "half"); !hasCode(err, "fork_exists") {
		t.Fatalf("fork over a directory that is no fork: %v, want fork_exists", err)
	}
	if b, err := os.ReadFile(debris); err != nil || string(b) != "half a copy" {
		t.Fatalf("the directory that is no fork: %q %v", b, err)
	}
	if err := os.RemoveAll(p.forkDir("half")); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Fork(ctx, "base", "half"); err != nil {
		t.Fatalf("fork once the directory is gone: %v", err)
	}
	if files, _ := filepath.Glob(filepath.Join(p.forkDir("half"), "fork.json*")); len(files) != 1 {
		t.Fatalf("the fork's metadata files: %v, want fork.json alone", files)
	}
	if err := p.RemoveFork("half"); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(p.forkDir("file"), []byte("not a fork"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Fork(ctx, "base", "file"); !hasCode(err, "fork_exists") {
		t.Fatalf("fork over a file: %v, want fork_exists", err)
	}
	if _, err := p.LoadFork("file"); !hasCode(err, "fork_not_found") {
		t.Fatalf("a file under a fork's name, as a fork: %v, want fork_not_found", err)
	}
	if err := p.RemoveFork("file"); !hasCode(err, "fork_not_found") {
		t.Fatalf("rm of a file under a fork's name: %v, want fork_not_found", err)
	}
	if b, err := os.ReadFile(p.forkDir("file")); err != nil || string(b) != "not a fork" {
		t.Fatalf("the file under the name: %q %v", b, err)
	}
	if err := os.Remove(p.forkDir("file")); err != nil {
		t.Fatal(err)
	}

	if _, err := p.forkSnapshot(&SnapshotMeta{Name: "gone", Path: filepath.Join(p.Store, "no-such-build")}, "z"); err == nil {
		t.Fatal("a fork of a build that isn't there succeeded")
	}
	if _, err := os.Stat(p.forkDir("z")); !os.IsNotExist(err) {
		t.Fatalf("the failed fork left a directory: %v", err)
	}
	if left := storeFiles(t, p, ".locks"); len(left) != 1 {
		t.Fatalf("the failed fork left a lock file: %v", left)
	}
}

func TestLockForkOfNoFork(t *testing.T) {
	p, _ := forkStore(t)
	for _, exclusive := range []bool{true, false} {
		if _, err := p.lockFork("nope", exclusive); !hasCode(err, "fork_not_found") {
			t.Fatalf("lock of no fork: %v, want fork_not_found", err)
		}
	}
	if err := p.RemoveFork("nope"); !hasCode(err, "fork_not_found") {
		t.Fatalf("rm of no fork: %v, want fork_not_found", err)
	}
	if _, err := os.Stat(filepath.Join(p.Store, "forks")); !os.IsNotExist(err) {
		t.Fatalf("looking for a fork that isn't there wrote to the store: %v", err)
	}
	if err := os.MkdirAll(p.forkDir("half"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := p.lockFork("half", true); !hasCode(err, "fork_not_found") {
		t.Fatalf("lock of a directory without fork.json: %v, want fork_not_found", err)
	}
	if left := storeFiles(t, p, ".locks"); len(left) != 0 {
		t.Fatalf("lock files for names without a fork: %v", left)
	}
}

func TestLockAndTrashDirectoriesAreNotForks(t *testing.T) {
	ctx := context.Background()
	p, _ := forkStore(t)
	if _, err := p.Fork(ctx, "base", "x"); err != nil {
		t.Fatal(err)
	}
	dead := filepath.Join(p.Store, "forks", ".trash", "0123456789abcdef")
	plant := func() {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(dead, "state"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := writeJSON(filepath.Join(dead, "fork.json"), ForkMeta{Name: "dead", Snapshot: "base"}); err != nil {
			t.Fatal(err)
		}
	}
	plant()
	l, err := p.List()
	if err != nil || len(l.Forks) != 1 || l.Forks[0].Name != "x" {
		t.Fatalf("list: %+v %v", l, err)
	}
	for _, name := range []string{".locks", ".trash", ".", "..", "x.", ".x"} {
		if _, err := p.Fork(ctx, "base", name); !hasCode(err, "invalid_name") {
			t.Errorf("fork named %q: %v, want invalid_name", name, err)
		}
		if err := p.RemoveFork(name); !hasCode(err, "invalid_name") {
			t.Errorf("rm of %q: %v, want invalid_name", name, err)
		}
	}
	if _, err := p.Fork(ctx, "base", "x.lock"); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Fork(ctx, "base", "x.pid"); err != nil {
		t.Fatal(err)
	}
	held, err := p.lockFork("x", true)
	if err != nil {
		t.Fatal(err)
	}
	for _, other := range []string{"x.lock", "x.pid"} {
		if err := p.RemoveFork(other); err != nil {
			t.Errorf("rm of %s while x is locked: %v", other, err)
		}
	}
	held.unlock()
	if left := storeFiles(t, p, ".trash"); len(left) != 0 {
		t.Fatalf("rm left the trash: %v", left)
	}
	plant()
	if _, err := p.Prune(time.Hour, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dead); err != nil {
		t.Fatalf("a dry run touched the trash: %v", err)
	}
	if r, err := p.Prune(time.Hour, false); err != nil || len(r.Removed) != 0 {
		t.Fatalf("prune: %+v %v", r, err)
	}
	if left := storeFiles(t, p, ".trash"); len(left) != 0 {
		t.Fatalf("prune left the trash: %v", left)
	}
}

func TestForkLockIgnoresCase(t *testing.T) {
	ctx := context.Background()
	p, _ := forkStore(t)
	if _, err := p.Fork(ctx, "base", "Agent"); err != nil {
		t.Fatal(err)
	}
	if left := storeFiles(t, p, ".locks"); len(left) != 1 || left[0] != "agent.lock" {
		t.Fatalf("the lock file of fork Agent: %v, want agent.lock", left)
	}
	held, err := p.lockFork("Agent", true)
	if err != nil {
		t.Fatal(err)
	}
	for _, spelling := range []string{"agent", "AGENT", "Agent"} {
		if l, err := p.lockForkName(spelling, false); !hasCode(err, "fork_busy") || !strings.Contains(err.Error(), strconv.Itoa(os.Getpid())) {
			if err == nil {
				l.unlock()
			}
			t.Errorf("lock of %s while Agent is held: %v, want fork_busy naming the holder", spelling, err)
		}
		if err := p.RemoveFork(spelling); !hasCode(err, "fork_busy") && !hasCode(err, "fork_not_found") {
			t.Errorf("rm %s while Agent is held: %v", spelling, err)
		}
	}
	if _, err := p.LoadFork("Agent"); err != nil {
		t.Fatalf("the held fork: %v", err)
	}
	held.unlock()
	if err := p.RemoveFork("Agent"); err != nil {
		t.Fatal(err)
	}
	if left := storeFiles(t, p, ".locks"); len(left) != 0 {
		t.Fatalf("rm left lock files: %v", left)
	}
}

func TestLockFilesWithoutAForkAreReclaimed(t *testing.T) {
	ctx := context.Background()
	p, _ := forkStore(t)
	for _, name := range []string{"live", "other"} {
		if _, err := p.Fork(ctx, "base", name); err != nil {
			t.Fatal(err)
		}
	}
	locks := filepath.Join(p.Store, "forks", ".locks")
	old := time.Now().Add(-2 * reclaimAfter)
	age := func(file string, at time.Time) {
		t.Helper()
		if err := os.Chtimes(filepath.Join(locks, file), at, at); err != nil {
			t.Fatal(err)
		}
	}
	plant := func(file string, at time.Time) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(locks, file), []byte("1"), 0o644); err != nil {
			t.Fatal(err)
		}
		age(file, at)
	}
	plant("gone.lock", old)
	plant("gone.pid", old)
	plant("ran.pid", old)
	plant("fresh.lock", time.Now())
	plant("notes.txt", old)
	plant("live.pid", old)
	age("live.lock", old)
	plant("removing.lock", old)
	plant("removing.pid", time.Now())
	held, err := p.lockForkName("held", true)
	if err != nil {
		t.Fatal(err)
	}
	age("held.lock", old)
	age("held.pid", old)

	if err := p.RemoveFork("other"); err != nil {
		t.Fatal(err)
	}
	want := []string{"fresh.lock", "held.lock", "held.pid", "live.lock", "live.pid", "notes.txt", "removing.lock", "removing.pid"}
	if left := storeFiles(t, p, ".locks"); !slices.Equal(left, want) {
		t.Fatalf("after rm: %v, want %v", left, want)
	}
	held.unlock()
	if _, err := p.Prune(time.Hour, false); err != nil {
		t.Fatal(err)
	}
	want = []string{"fresh.lock", "live.lock", "live.pid", "notes.txt", "removing.lock", "removing.pid"}
	if left := storeFiles(t, p, ".locks"); !slices.Equal(left, want) {
		t.Fatalf("after prune: %v, want %v", left, want)
	}
	l, err := p.lockFork("live", true)
	if err != nil {
		t.Fatalf("the live fork's lock: %v", err)
	}
	l.unlock()
	age("removing.pid", old)
	p.tidyForks()
	want = []string{"fresh.lock", "live.lock", "notes.txt"}
	if left := storeFiles(t, p, ".locks"); !slices.Equal(left, want) {
		t.Fatalf("at the end: %v, want %v", left, want)
	}
}

func TestReaderClearsAStalePid(t *testing.T) {
	p, _ := forkStore(t)
	if _, err := p.Fork(context.Background(), "base", "x"); err != nil {
		t.Fatal(err)
	}
	pidFile := filepath.Join(p.Store, "forks", ".locks", "x.pid")
	if err := os.WriteFile(pidFile, []byte(strconv.Itoa(os.Getpid())), 0o644); err != nil {
		t.Fatal(err)
	}
	reader, err := p.lockFork("x", false)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.unlock()
	if l, err := p.lockFork("x", true); err == nil {
		l.unlock()
		t.Fatal("the fork was locked exclusively under a reader")
	} else if !hasCode(err, "fork_busy") || strings.Contains(err.Error(), "process") {
		t.Fatalf("busy with a reader: %v, want fork_busy that names no process", err)
	}
	if _, err := os.Lstat(pidFile); !os.IsNotExist(err) {
		t.Fatalf("the stale pid file is still there: %v", err)
	}
}

func TestFilesLeftOnlyWhileTheyAreThere(t *testing.T) {
	dir := t.TempDir()
	left := &leftFiles{name: "x", path: filepath.Join(dir, "trash"), cause: os.ErrPermission}
	if err := os.Mkdir(left.path, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := left.err(); !FilesLeft(err) || !strings.Contains(err.Error(), left.path) {
		t.Fatalf("files in the trash: %v, want fork_files_left naming the path", err)
	}
	if err := os.Remove(left.path); err != nil {
		t.Fatal(err)
	}
	if err := left.err(); err != nil {
		t.Fatalf("an emptied trash: %v", err)
	}
	if err := (*leftFiles)(nil).err(); err != nil {
		t.Fatalf("nothing left: %v", err)
	}

	var all []*leftFiles
	for _, name := range []string{"a", "b", "c"} {
		l := &leftFiles{name: name, path: filepath.Join(dir, "trash-"+name), cause: os.ErrPermission}
		if name != "b" {
			if err := os.Mkdir(l.path, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		all = append(all, l)
	}
	for _, hard := range []error{nil, errorf(ErrForkBusy, "fork %q is in use", "d")} {
		err := withFilesLeft(hard, all)
		code := ErrForkFilesLeft
		if hard != nil {
			code = ErrForkBusy
		}
		if !hasCode(err, code) {
			t.Fatalf("files left beside %v: %v, want %s", hard, err, code)
		}
		for _, l := range all {
			if named := strings.Contains(err.Error(), l.path); named != (l.name != "b") {
				t.Fatalf("files left beside %v: %v; %s named: %v", hard, err, l.path, named)
			}
		}
	}
}

func TestLinkToAForkIsNotAFork(t *testing.T) {
	ctx := context.Background()
	p, _ := forkStore(t)
	made, err := p.Fork(ctx, "base", "real")
	if err != nil {
		t.Fatal(err)
	}
	alias := p.forkDir("alias")
	linkDirectory(t, made.Path, alias)
	if _, err := os.Stat(filepath.Join(alias, "fork.json")); err != nil {
		t.Fatalf("the link doesn't lead to the fork: %v", err)
	}

	if _, err := p.LoadFork("alias"); !hasCode(err, "fork_not_found") {
		t.Fatalf("load of the link: %v, want fork_not_found", err)
	}
	for _, exclusive := range []bool{true, false} {
		if l, err := p.lockFork("alias", exclusive); !hasCode(err, "fork_not_found") {
			if err == nil {
				l.unlock()
			}
			t.Fatalf("lock of the link: %v, want fork_not_found", err)
		}
	}
	if _, err := p.Fork(ctx, "base", "alias"); !hasCode(err, "fork_exists") {
		t.Fatalf("fork under the link's name: %v, want fork_exists", err)
	}
	held, err := p.lockFork("real", true)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.RemoveFork("alias"); !hasCode(err, "fork_not_found") {
		t.Fatalf("rm of the link: %v, want fork_not_found", err)
	}
	if _, err := p.Prune(time.Nanosecond, false); err != nil {
		t.Fatal(err)
	}
	held.unlock()
	if now, err := p.LoadFork("real"); err != nil || !now.CreatedAt.Equal(made.CreatedAt) {
		t.Fatalf("the fork behind the link: %+v %v", now, err)
	}
	if _, err := os.Lstat(alias); err != nil {
		t.Fatalf("the link was removed: %v", err)
	}
	l, err := p.List()
	if err != nil || len(l.Forks) != 1 || l.Forks[0].Name != "real" {
		t.Fatalf("list: %+v %v", l, err)
	}
}

func TestRemoveForks(t *testing.T) {
	ctx := context.Background()
	p, _ := forkStore(t)
	for _, name := range []string{"a", "b", "c"} {
		if _, err := p.Fork(ctx, "base", name); err != nil {
			t.Fatal(err)
		}
	}
	held, err := p.lockFork("b", false)
	if err != nil {
		t.Fatal(err)
	}
	removed, err := p.RemoveForks("a", "b", "c")
	if !hasCode(err, "fork_busy") || !slices.Equal(removed, []string{"a"}) {
		t.Fatalf("rm a b c with b in use: removed %v, %v; want a removed and fork_busy", removed, err)
	}
	held.unlock()
	if _, err := p.LoadFork("c"); err != nil {
		t.Fatalf("rm went on past the fork it couldn't remove: %v", err)
	}
	removed, err = p.RemoveForks("b", "c")
	if err != nil || !slices.Equal(removed, []string{"b", "c"}) {
		t.Fatalf("rm b c: removed %v, %v", removed, err)
	}
	if removed, err := p.RemoveForks("nope"); !hasCode(err, "fork_not_found") || removed == nil || len(removed) != 0 {
		t.Fatalf("rm of no fork: removed %#v, %v", removed, err)
	}
	if left := append(storeFiles(t, p, ".locks"), storeFiles(t, p, ".trash")...); len(left) != 0 {
		t.Fatalf("left beside the forks: %v", left)
	}
}

func TestPruneLeavesWhatIsNoFork(t *testing.T) {
	ctx := context.Background()
	p, _ := forkStore(t)
	for _, name := range []string{"whole", "old"} {
		if _, err := p.Fork(ctx, "base", name); err != nil {
			t.Fatal(err)
		}
	}
	long := time.Now().Add(-48 * time.Hour)
	kept := filepath.Join(p.forkDir("check-1234-base"), "state", "app.db")
	if err := os.MkdirAll(filepath.Dir(kept), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(kept, []byte("half a copy"), 0o644); err != nil {
		t.Fatal(err)
	}
	l, err := p.lockForkName("check-1234-base", true)
	if err != nil {
		t.Fatal(err)
	}
	l.l.Unlock()
	locks := filepath.Join(p.Store, "forks", ".locks")
	for _, path := range []string{p.forkDir("check-1234-base"), filepath.Join(locks, "check-1234-base.lock"), filepath.Join(locks, "check-1234-base.pid")} {
		if err := os.Chtimes(path, long, long); err != nil {
			t.Fatal(err)
		}
	}
	var meta ForkMeta
	if err := readJSON(filepath.Join(p.forkDir("old"), "fork.json"), &meta); err != nil {
		t.Fatal(err)
	}
	meta.CreatedAt = long.UTC()
	if err := writeJSON(filepath.Join(p.forkDir("old"), "fork.json"), &meta); err != nil {
		t.Fatal(err)
	}

	r, err := p.Prune(time.Hour, false)
	if err != nil || len(r.Removed) != 1 || r.Removed[0].Name != "old" {
		t.Fatalf("prune: %+v %v, want the old fork removed", r, err)
	}
	if b, err := os.ReadFile(kept); err != nil || string(b) != "half a copy" {
		t.Fatalf("the directory that is no fork, after a prune: %q %v", b, err)
	}
	if left := storeFiles(t, p, ""); !slices.Equal(left, []string{".locks", ".trash", "check-1234-base", "whole"}) {
		t.Fatalf("forks/ after the prune: %v, want the whole fork, the directory that is no fork and the store's own", left)
	}
	want := []string{"check-1234-base.lock", "check-1234-base.pid", "whole.lock"}
	if left := append(storeFiles(t, p, ".locks"), storeFiles(t, p, ".trash")...); !slices.Equal(left, want) {
		t.Fatalf("beside the forks after the prune: %v, want %v", left, want)
	}
}

func TestDeviceNames(t *testing.T) {
	for name, device := range map[string]bool{
		"nul": true, "NUL": true, "con": true, "aux.1": true, "prn.lock": true, "com1": true, "LPT9.txt": true,
		"null": false, "console": false, "com": false, "com10": false, "x.nul": false, "lpt": false, "a": false,
	} {
		if isWindowsReservedName(name) != device {
			t.Errorf("isWindowsReservedName(%q) = %v, want %v", name, !device, device)
		}
	}
	if err := checkName("fork", "nul"); !hasCode(err, ErrInvalidName) {
		t.Fatalf("a fork named nul: %v, want invalid_name", err)
	}
}

func linkDirectory(t *testing.T, target, link string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
			t.Fatalf("make a junction: %v\n%s", err, out)
		}
	} else {
		symlink.Make(t, target, link)
	}
	t.Cleanup(func() { os.Remove(link) })
}

func TestStoreDirectoriesMustBeItsOwn(t *testing.T) {
	ctx := context.Background()
	p, _ := forkStore(t)
	if _, err := p.Fork(ctx, "base", "x"); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	precious := filepath.Join(outside, "0123456789abcdef", "precious.txt")
	if err := os.MkdirAll(filepath.Dir(precious), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(precious, []byte("not doppel's"), 0o644); err != nil {
		t.Fatal(err)
	}
	intact := func(when string) {
		t.Helper()
		if b, err := os.ReadFile(precious); err != nil || string(b) != "not doppel's" {
			t.Fatalf("%s: the file outside the store: %q %v", when, b, err)
		}
		if _, err := p.LoadFork("x"); err != nil {
			t.Fatalf("%s: the fork: %v", when, err)
		}
	}

	trash := filepath.Join(p.Store, "forks", ".trash")
	linkDirectory(t, outside, trash)
	p.tidyForks()
	intact("after a sweep with a link for the trash")
	if _, err := p.Prune(time.Nanosecond, false); err == nil || hasCode(err, "fork_files_left") {
		t.Fatalf("prune with a link for the trash: %v, want a failure that leaves the fork", err)
	}
	intact("after a prune with a link for the trash")
	if err := p.RemoveFork("x"); err == nil || FilesLeft(err) {
		t.Fatalf("rm with a link for the trash: %v, want a failure that leaves the fork", err)
	}
	intact("after an rm with a link for the trash")
	if left, _ := os.ReadDir(outside); len(left) != 1 {
		t.Fatalf("rm put something where the link leads: %v", left)
	}
	if err := os.Remove(trash); err != nil {
		t.Fatal(err)
	}

	locks := filepath.Join(p.Store, "forks", ".locks")
	if err := os.RemoveAll(locks); err != nil {
		t.Fatal(err)
	}
	linkDirectory(t, outside, locks)
	if l, err := p.lockFork("x", true); err == nil {
		l.unlock()
		t.Fatal("a fork was locked through a link for the lock directory")
	}
	if _, err := p.Fork(ctx, "base", "y"); err == nil {
		t.Fatal("a fork was made with a link for the lock directory")
	}
	p.tidyForks()
	intact("after commands with a link for the lock directory")
	if left, _ := os.ReadDir(outside); len(left) != 1 {
		t.Fatalf("a lock file was made where the link leads: %v", left)
	}
	if err := os.Remove(locks); err != nil {
		t.Fatal(err)
	}
	if err := p.RemoveFork("x"); err != nil {
		t.Fatalf("rm once the directories are doppel's own again: %v", err)
	}
	if b, err := os.ReadFile(precious); err != nil || string(b) != "not doppel's" {
		t.Fatalf("the file outside the store at the end: %q %v", b, err)
	}

	old := time.Now().Add(-2 * reclaimAfter)
	if err := os.Mkdir(filepath.Join(outside, ".locks"), 0o755); err != nil {
		t.Fatal(err)
	}
	theirLock := filepath.Join(outside, ".locks", "0123456789abcdef.lock")
	if err := os.WriteFile(theirLock, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{theirLock, filepath.Dir(precious)} {
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	forks := filepath.Join(p.Store, "forks")
	if err := os.Rename(forks, forks+".aside"); err != nil {
		t.Fatal(err)
	}
	linkDirectory(t, outside, forks)
	theirs := func(when string) {
		t.Helper()
		if b, err := os.ReadFile(precious); err != nil || string(b) != "not doppel's" {
			t.Fatalf("%s: the file outside the store: %q %v", when, b, err)
		}
		if left := dirNames(t, outside); !slices.Equal(left, []string{".locks", "0123456789abcdef"}) {
			t.Fatalf("%s: where the link leads: %v", when, left)
		}
		if left := dirNames(t, filepath.Join(outside, ".locks")); !slices.Equal(left, []string{"0123456789abcdef.lock"}) {
			t.Fatalf("%s: lock files where the link leads: %v", when, left)
		}
	}
	if _, err := p.Prune(time.Nanosecond, false); err != nil {
		t.Fatalf("prune with a link for forks/: %v", err)
	}
	theirs("after a prune with a link for forks/")
	p.tidyForks()
	theirs("after a sweep with a link for forks/")
	if _, err := p.Fork(ctx, "base", "z"); err == nil {
		t.Fatal("a fork was made through a link for forks/")
	}
	if l, err := p.lockForkName("0123456789abcdef", true); err == nil {
		l.unlock()
		t.Fatal("a name was locked through a link for forks/")
	}
	theirs("after commands with a link for forks/")
}

func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func TestSweepsMakeNoLockFiles(t *testing.T) {
	p, _ := forkStore(t)
	locks, err := p.ownDir(".locks", true)
	if err != nil {
		t.Fatal(err)
	}
	if l, err := lockLeftName(locks, "gone"); !errors.Is(err, os.ErrNotExist) {
		if err == nil {
			l.unlock()
		}
		t.Fatalf("a name without a lock file: %v, want os.ErrNotExist", err)
	}
	if left := storeFiles(t, p, ".locks"); len(left) != 0 {
		t.Fatalf("the sweep's lock made files: %v", left)
	}
	held, err := p.lockForkName("left", true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lockLeftName(locks, "left"); !errors.Is(err, lock.ErrBusy) {
		t.Fatalf("a name that is held: %v, want busy", err)
	}
	held.unlock()
	l, err := lockLeftName(locks, "left")
	if err != nil {
		t.Fatal(err)
	}
	if left := storeFiles(t, p, ".locks"); !slices.Equal(left, []string{"left.lock", "left.pid"}) {
		t.Fatalf("while the sweep holds the name: %v", left)
	}
	if _, err := p.lockForkName("left", true); !hasCode(err, "fork_busy") {
		t.Fatalf("a command on a name the sweep holds: %v, want fork_busy", err)
	}
	p.letGo(l, "left")
	if left := storeFiles(t, p, ".locks"); len(left) != 0 {
		t.Fatalf("after the sweep: %v", left)
	}
}

func TestTrashThatCannotBeMadeIsNotABusyFork(t *testing.T) {
	p, _ := forkStore(t)
	made, err := p.Fork(context.Background(), "base", "x")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(made.Path, "fork.json"), time.Now(), time.Now()); err != nil {
		t.Fatal(err)
	}
	trash := filepath.Join(p.Store, "forks", ".trash")
	if err := os.RemoveAll(trash); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(trash, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := p.RemoveFork("x"); err == nil || hasCode(err, "fork_busy") || FilesLeft(err) {
		t.Fatalf("rm without a trash: %v, want a failure that is neither busy nor files left", err)
	}
	if r, err := p.Prune(time.Nanosecond, false); err == nil || hasCode(err, "fork_busy") {
		t.Fatalf("prune without a trash: %+v %v, want a failure", r, err)
	}
	if _, err := p.LoadFork("x"); err != nil {
		t.Fatalf("the fork that could not be removed: %v", err)
	}
	if err := os.Remove(trash); err != nil {
		t.Fatal(err)
	}
	if err := p.RemoveFork("x"); err != nil {
		t.Fatalf("rm once the trash can be made: %v", err)
	}
}

func TestLetGo(t *testing.T) {
	ctx := context.Background()
	p, _ := forkStore(t)
	l, err := p.lockForkName("gone", true)
	if err != nil {
		t.Fatal(err)
	}
	p.letGo(l, "gone")
	if left := storeFiles(t, p, ".locks"); len(left) != 0 {
		t.Fatalf("lock files of a name with nothing: %v", left)
	}
	if _, err := p.Fork(ctx, "base", "Made"); err != nil {
		t.Fatal(err)
	}
	if l, err = p.lockForkName("made", true); err != nil {
		t.Fatal(err)
	}
	p.letGo(l, "made")
	if left := storeFiles(t, p, ".locks"); !slices.Equal(left, []string{"made.lock"}) {
		t.Fatalf("lock files of a name with a fork, in another spelling: %v, want made.lock", left)
	}
	if _, err := p.lockFork("nope", false); !hasCode(err, "fork_not_found") {
		t.Fatal(err)
	}
	if left := storeFiles(t, p, ".locks"); !slices.Equal(left, []string{"made.lock"}) {
		t.Fatalf("after a lookup of no fork: %v", left)
	}
}

func TestPidFileIsNotWrittenThroughALink(t *testing.T) {
	p, _ := forkStore(t)
	l, err := p.lockForkName("x", true)
	if err != nil {
		t.Fatal(err)
	}
	l.unlock()
	elsewhere := filepath.Join(t.TempDir(), "precious.txt")
	if err := os.WriteFile(elsewhere, []byte("not doppel's"), 0o644); err != nil {
		t.Fatal(err)
	}
	pidFile := filepath.Join(p.Store, "forks", ".locks", "x.pid")
	symlink.Make(t, elsewhere, pidFile)
	if l, err = p.lockForkName("x", true); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(elsewhere); err != nil || string(b) != "not doppel's" {
		t.Fatalf("the pid was written through the link: %q %v", b, err)
	}
	if info, err := os.Lstat(pidFile); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("the pid file: %v %v, want a file of its own", info, err)
	}
	if b, err := os.ReadFile(pidFile); err != nil || string(b) != strconv.Itoa(os.Getpid()) {
		t.Fatalf("the pid file holds %q %v", b, err)
	}
	l.forget()
	if b, err := os.ReadFile(elsewhere); err != nil || string(b) != "not doppel's" {
		t.Fatalf("at the end: %q %v", b, err)
	}
}

func TestLetGoPreservesLockWhenCaseVariantExists(t *testing.T) {
	ctx := context.Background()
	p, _ := forkStore(t)
	if _, err := p.Fork(ctx, "base", "Agent"); err != nil {
		t.Fatal(err)
	}
	held, err := p.lockFork("Agent", true)
	if err != nil {
		t.Fatal(err)
	}
	p.letGo(held, "agent")
	if left := storeFiles(t, p, ".locks"); !slices.Equal(left, []string{"agent.lock"}) {
		t.Fatalf("letGo with old casing removed live lock: %v, want [agent.lock]", left)
	}
	if err := p.RemoveFork("Agent"); err != nil {
		t.Fatal(err)
	}
	if left := storeFiles(t, p, ".locks"); len(left) != 0 {
		t.Fatalf("RemoveFork left lock files: %v", left)
	}
}

func TestLoadForkRecoversCanonicalDirectoryName(t *testing.T) {
	ctx := context.Background()
	p, _ := forkStore(t)
	made, err := p.Fork(ctx, "base", "Agent")
	if err != nil {
		t.Fatal(err)
	}
	for _, staleName := range []string{"stale-old", "agent"} {
		corrupt := *made
		corrupt.Name = staleName
		if err := writeJSONAtomic(filepath.Join(p.forkDir("Agent"), "fork.json"), &corrupt); err != nil {
			t.Fatal(err)
		}
		got, err := p.LoadFork("Agent")
		if err != nil {
			t.Fatalf("LoadFork(Agent) after %q: %v", staleName, err)
		}
		if got.Name != "Agent" || filepath.Base(got.Path) != "Agent" {
			t.Fatalf("LoadFork(Agent) = (%q, %q), want Agent", got.Name, got.Path)
		}
		if gotLower, err := p.LoadFork("agent"); err == nil {
			if gotLower.Name != "Agent" || filepath.Base(gotLower.Path) != "Agent" {
				t.Fatalf("LoadFork(agent) = (%q, %q), want Agent", gotLower.Name, gotLower.Path)
			}
		}
		listed, err := p.List()
		if err != nil {
			t.Fatalf("List() after %q: %v", staleName, err)
		}
		if len(listed.Forks) != 1 || listed.Forks[0].Name != "Agent" || filepath.Base(listed.Forks[0].Path) != "Agent" {
			t.Fatalf("List() forks = %+v, want [Agent]", listed.Forks)
		}
	}
}
