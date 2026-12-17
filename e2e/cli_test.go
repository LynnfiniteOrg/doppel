package e2e

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/engine"
	"github.com/LynnfiniteOrg/doppel/internal/lock"
	"github.com/LynnfiniteOrg/doppel/internal/proc"
	"github.com/LynnfiniteOrg/doppel/internal/testutil/symlink"
)

type errorOut struct {
	Error   struct{ Code, Message string } `json:"error"`
	Run     *runOut                        `json:"run"`
	Removed map[string][]string            `json:"removed"`
}

func (e *env) expectError(code string, args ...string) errorOut {
	e.t.Helper()
	out, exit := e.doppel(args...)
	var v errorOut
	if err := json.Unmarshal(out, &v); err != nil || exit != 2 || v.Error.Code != code || v.Error.Message == "" {
		e.t.Fatalf("doppel %s: exit %d, output %s; want exit 2 and code %s", strings.Join(args, " "), exit, out, code)
	}
	return v
}

func TestErrorsAreJSON(t *testing.T) {
	t.Parallel()
	forSQLite(t, func(t *testing.T, b backend) {
		e := sharedSnapshot(t, b)
		for _, c := range []struct {
			args []string
			code string
		}{
			{[]string{"fork", "nope", "x"}, "snapshot_not_found"},
			{[]string{"run", "nope"}, "fork_not_found"},
			{[]string{"diff", "nope", "nope2"}, "fork_not_found"},
			{[]string{"rm", "nope"}, "fork_not_found"},
			{[]string{"fork", "only-one-arg"}, "usage"},
			{[]string{"bogus"}, "usage"},
			{[]string{"fork", "base", "bad/name"}, "invalid_name"},
			{[]string{"run", "nope", "--code", t.TempDir()}, "fork_not_found"},
		} {
			e.expectError(c.code, c.args...)
		}

		cmd := exec.Command(bin, "--json", "--store", e.store, "--config", filepath.Join(e.app, b.config), "fork", "nope", "x")
		out, _ := cmd.Output()
		var v errorOut
		if json.Unmarshal(out, &v) != nil || v.Error.Code != "snapshot_not_found" {
			t.Fatalf("--json before the command: %s", out)
		}

		f := e.fork("base", forkName(t, "unrun"))
		e.expectError("fork_not_run", "diff", f.Name, f.Name)

		e.expectError("config_not_found", "run", f.Name, "--code", t.TempDir())

		broken := appCopy(t, "src/server.ts", "const db = await open();", "throw new Error(\"boom\");")
		v = e.expectError("app_exited", "run", f.Name, "--code", broken)
		if v.Run == nil || v.Run.Dir == "" || !strings.Contains(v.Error.Message, "boom") {
			t.Fatalf("a failed run should report its directory and the app's error: %+v", v)
		}

		e.expectError("fork_not_run", "diff", f.Name, f.Name)
		g := e.fork("base", forkName(t, "rm"))
		v = e.expectError("fork_not_found", "rm", g.Name, "nope")
		if len(v.Removed["forks"]) != 1 {
			t.Fatalf("rm should report the fork it removed: %+v", v)
		}
	})
}

func TestRebuiltSnapshotPreservesForks(t *testing.T) {
	t.Parallel()
	forBackends(t, func(t *testing.T, b backend) {
		e := newEnv(t, b)
		e.snapshot("base")
		a := e.fork("base", "a").Name
		e.run(a, "")

		editSeed(t, e, "await db.close();", `await db.run("CREATE TABLE snapshot_marker (id INTEGER PRIMARY KEY)");
await db.run("INSERT INTO snapshot_marker (id) VALUES (1)");
await db.close();`)
		e.ok(nil, "snapshot", "base", "--replace")
		newer := e.fork("base", "b").Name
		e.run(newer, "")
		if d := e.diff(a, newer); !d.Equal {
			t.Fatalf("each fork must use its own baseline: %+v", d)
		}
	})
}

func TestListAndRemove(t *testing.T) {
	t.Parallel()
	forSQLite(t, func(t *testing.T, b backend) {
		e := sharedSnapshot(t, b)
		name := e.fork("base", forkName(t, "a")).Name
		var l struct {
			Snapshots []struct{ Name string } `json:"snapshots"`
			Forks     []struct{ Name string } `json:"forks"`
		}
		e.ok(&l, "list")
		found := false
		for _, f := range l.Forks {
			found = found || f.Name == name
		}
		if len(l.Snapshots) == 0 || !found {
			t.Fatalf("list misses the fork: %+v", l)
		}
		var rm struct {
			Removed map[string][]string `json:"removed"`
		}
		e.ok(&rm, "rm", name)
		if len(rm.Removed["forks"]) != 1 {
			t.Fatalf("rm: %+v", rm)
		}
		if _, err := os.Stat(filepath.Join(e.store, "forks", name)); !os.IsNotExist(err) {
			t.Fatal("fork still on disk")
		}
	})
}

func TestForkNameReuse(t *testing.T) {
	t.Parallel()
	forBackends(t, func(t *testing.T, b backend) {
		e := sharedSnapshot(t, b)
		name := forkName(t, "again")
		dir := filepath.Join(e.store, "forks", name)
		lockFile := filepath.Join(e.store, "forks", ".locks", engine.ForkLockName(name))
		pidFile := strings.TrimSuffix(lockFile, ".lock") + ".pid"
		type listing struct {
			Forks []struct {
				Name      string    `json:"name"`
				CreatedAt time.Time `json:"created_at"`
			} `json:"forks"`
		}
		listed := func() (at time.Time, found bool) {
			t.Helper()
			var l listing
			e.ok(&l, "list")
			for _, f := range l.Forks {
				if strings.HasPrefix(f.Name, ".") {
					t.Fatalf("list reports %q as a fork", f.Name)
				}
				if f.Name == name {
					if found {
						t.Fatalf("list reports %q twice", name)
					}
					at, found = f.CreatedAt, true
				}
			}
			return at, found
		}
		absent := func(when string, paths ...string) {
			t.Helper()
			for _, path := range paths {
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Fatalf("%s: %s is there (%v)", when, path, err)
				}
			}
		}

		e.fork("base", name)
		first, found := listed()
		if !found {
			t.Fatal("list misses the fork")
		}
		if _, err := os.Stat(lockFile); err != nil {
			t.Fatalf("the fork's lock file: %v", err)
		}
		absent("after fork", filepath.Join(dir, "run.lock"), filepath.Join(dir, "run.pid"), pidFile)

		held, err := lock.Try(lockFile, true)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(pidFile, []byte(strconv.Itoa(os.Getpid())), 0o644); err != nil {
			t.Fatal(err)
		}
		if v := e.expectError("fork_busy", "rm", name); !strings.Contains(v.Error.Message, strconv.Itoa(os.Getpid())) {
			t.Fatalf("rm of a fork in use should name the process using it: %s", v.Error.Message)
		}
		e.expectError("fork_exists", "fork", "base", name)
		os.Remove(pidFile)
		held.Unlock()

		e.ok(nil, "rm", name)
		absent("after rm", dir, lockFile, pidFile)
		if _, found := listed(); found {
			t.Fatal("list still reports the removed fork")
		}
		e.expectError("fork_not_found", "rm", name)
		e.expectError("fork_not_found", "run", name)
		absent("after commands on a name without a fork", lockFile, pidFile)

		if held, err = lock.Try(lockFile, true); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(pidFile, []byte(strconv.Itoa(os.Getpid())), 0o644); err != nil {
			t.Fatal(err)
		}
		if v := e.expectError("fork_busy", "fork", "base", name); !strings.Contains(v.Error.Message, strconv.Itoa(os.Getpid())) {
			t.Fatalf("fork of a name in use should name the process using it: %s", v.Error.Message)
		}
		absent("after the refused fork", dir)
		os.Remove(pidFile)
		held.Remove()

		e.fork("base", name)
		second, found := listed()
		if !found || !second.After(first) {
			t.Fatalf("the fork made under the reused name: found %v, created %s, the first %s", found, second, first)
		}

		if runtime.GOOS == "windows" {
			reader, err := os.Open(filepath.Join(dir, "fork.json"))
			if err != nil {
				t.Fatal(err)
			}
			type result struct {
				out  []byte
				exit int
			}
			rm := exec.Command(bin, "rm", name, "--json", "--config", filepath.Join(e.app, e.b.config), "--store", e.store)
			done := make(chan result, 1)
			go func() {
				out, err := rm.Output()
				exit := 0
				var exited *exec.ExitError
				if errors.As(err, &exited) {
					exit = exited.ExitCode()
				} else if err != nil {
					out, exit = []byte(err.Error()), -1
				}
				done <- result{out, exit}
			}()
			out, exit := e.doppel("fork", "base", name)
			var v errorOut
			if json.Unmarshal(out, &v) != nil || exit != 2 || v.Error.Code != "fork_exists" && v.Error.Code != "fork_busy" {
				t.Errorf("fork of a name whose fork a reader keeps from being removed: exit %d, %s", exit, out)
			}
			reader.Close()
			if rm := <-done; rm.exit == 0 {
				absent("after the rm that waited", dir)
			} else {
				if at, found := listed(); !found || !at.Equal(second) {
					t.Fatalf("rm failed (%s) and the fork is not what it was: found %v, created %s, want %s", rm.out, found, at, second)
				}
				e.ok(nil, "rm", name)
			}
			e.fork("base", name)
			if third, found := listed(); !found || !third.After(second) {
				t.Fatalf("the fork made after the rm that waited: found %v, created %s, the one before %s", found, third, second)
			}
		}
		e.ok(nil, "rm", name)
		absent("at the end", dir, lockFile, pidFile)
	})
}

func TestRemoveReportsFilesLeft(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("can't be staged on Windows: a read-only directory doesn't keep its files from being deleted there, and an open file keeps the fork from being moved at all (TestForkNameReuse)")
	}
	probe := filepath.Join(t.TempDir(), "ro")
	if err := os.Mkdir(probe, 0o755); err != nil {
		t.Fatal(err)
	}
	probeFile := filepath.Join(probe, "f")
	if err := os.WriteFile(probeFile, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(probe, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(probe, 0o755) })
	if err := os.Remove(probeFile); err == nil {
		t.Skip("this process can delete from a read-only directory")
	}
	e := sharedSnapshot(t, backends[0])
	stuck := e.fork("base", forkName(t, "stuck"))
	plain := e.fork("base", forkName(t, "plain"))
	kept := filepath.Join(stuck.Path, "files", "kept-"+forkName(t, "dir"))
	if err := os.MkdirAll(kept, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(kept, "receipt.txt"), []byte("paid"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(kept, 0o555); err != nil {
		t.Fatal(err)
	}
	left := func(writable bool) (found bool) {
		for _, root := range []string{stuck.Path, filepath.Join(e.store, "forks", ".trash")} {
			filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
				if err == nil && d.IsDir() && d.Name() == filepath.Base(kept) {
					found = true
					if writable {
						os.Chmod(path, 0o755)
					}
				}
				return nil
			})
		}
		return found
	}
	t.Cleanup(func() { left(true) })

	out, exit := e.doppel("rm", stuck.Name, plain.Name)
	var v errorOut
	if err := json.Unmarshal(out, &v); err != nil || exit != 2 || v.Error.Code != "fork_files_left" {
		t.Fatalf("rm of a fork with a file it can't delete: exit %d, %s; want exit 2 and fork_files_left", exit, out)
	}
	if got := v.Removed["forks"]; len(got) != 2 || got[0] != stuck.Name || got[1] != plain.Name {
		t.Fatalf("rm should go on and list both forks as removed: %v", got)
	}
	for _, f := range []forkOut{stuck, plain} {
		if _, err := os.Stat(f.Path); !os.IsNotExist(err) {
			t.Fatalf("fork %s still has its name: %v", f.Name, err)
		}
		e.expectError("fork_not_found", "rm", f.Name)
	}
	if !left(false) {
		t.Fatal("the files rm couldn't delete should wait in the trash")
	}
	again := e.fork("base", stuck.Name)
	left(true)
	e.ok(nil, "rm", again.Name)
	if left(false) {
		t.Fatal("the next rm left the files in the trash")
	}
}

func TestTrashIsNotALink(t *testing.T) {
	t.Parallel()
	e := newEnv(t, backends[0])
	e.snapshot("base")
	keep := e.fork("base", "keep")
	outside := t.TempDir()
	precious := filepath.Join(outside, "0123456789abcdef", "precious.txt")
	if err := os.MkdirAll(filepath.Dir(precious), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(precious, []byte("not doppel's"), 0o644); err != nil {
		t.Fatal(err)
	}
	trash := filepath.Join(e.store, "forks", ".trash")
	if err := linkDir(outside, trash); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(trash) })
	intact := func(when string) {
		t.Helper()
		if b, err := os.ReadFile(precious); err != nil || string(b) != "not doppel's" {
			t.Fatalf("%s: the file outside the store: %q %v", when, b, err)
		}
		if _, err := os.Stat(filepath.Join(keep.Path, "fork.json")); err != nil {
			t.Fatalf("%s: the fork: %v", when, err)
		}
	}

	var pruned pruneOut
	e.ok(&pruned, "prune", "--older-than", "1d")
	intact("after a prune")
	age(t, keep.Path, 48*time.Hour)
	if out, exit := e.doppel("prune", "--older-than", "1d"); exit != 2 {
		t.Fatalf("prune of an old fork with a link for the trash: exit %d, %s; want a failure", exit, out)
	}
	intact("after a prune of the fork")
	v := e.expectError("error", "rm", keep.Name)
	if len(v.Removed["forks"]) != 0 {
		t.Fatalf("rm reports a fork it didn't remove: %+v", v)
	}
	intact("after an rm")

	if err := os.Remove(trash); err != nil {
		t.Fatal(err)
	}
	e.ok(nil, "rm", keep.Name)
	if b, err := os.ReadFile(precious); err != nil || string(b) != "not doppel's" {
		t.Fatalf("at the end, the file outside the store: %q %v", b, err)
	}

	old := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(filepath.Dir(precious), old, old); err != nil {
		t.Fatal(err)
	}
	forks := filepath.Join(e.store, "forks")
	if err := os.Rename(forks, forks+".aside"); err != nil {
		t.Fatal(err)
	}
	if err := linkDir(outside, forks); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(forks) })
	theirs := func(when string) {
		t.Helper()
		if b, err := os.ReadFile(precious); err != nil || string(b) != "not doppel's" {
			t.Fatalf("%s: the file outside the store: %q %v", when, b, err)
		}
		entries, err := os.ReadDir(outside)
		if err != nil || len(entries) != 1 {
			t.Fatalf("%s: where the link leads: %v %v, want what was there and no more", when, entries, err)
		}
	}
	e.ok(&pruned, "prune", "--older-than", "1d")
	theirs("after a prune with a link for forks/")
	e.expectError("error", "fork", "base", "elsewhere")
	theirs("after a fork with a link for forks/")
}

func TestDemoAppStartsWithNpmStart(t *testing.T) {
	t.Parallel()
	dir := appCopy(t, "", "", "")
	log, err := os.Create(filepath.Join(t.TempDir(), "npm.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	port, release, err := proc.ReservePort()
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	env := append(os.Environ(), "PORT="+strconv.Itoa(port), "DATABASE_PATH="+filepath.Join(t.TempDir(), "app.db"))
	p, err := proc.Start([]string{"npm", "start"}, dir, env, log, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Stop(5 * time.Second)
	listening := "booking listening on http://127.0.0.1:" + strconv.Itoa(port)
	client := &http.Client{
		Timeout:       5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	health := func() error {
		resp, err := client.Get("http://127.0.0.1:" + strconv.Itoa(port) + "/health")
		if err != nil {
			return err
		}
		resp.Body.Close()
		if resp.StatusCode != 200 {
			return fmt.Errorf("status %d", resp.StatusCode)
		}
		return nil
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		out, _ := os.ReadFile(log.Name())
		unhealthy := errors.New("it has not said it is listening")
		if strings.Contains(string(out), listening) {
			unhealthy = health()
		}
		select {
		case <-p.Done():
			t.Fatalf("npm start exited:\n%s", out)
		default:
		}
		if unhealthy == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("npm start did not serve /health: %v\n%s", unhealthy, out)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func runDoppelRaw(e *env, args ...string) ([]byte, int, error) {
	full := append(append([]string(nil), args...), "--json", "--config", filepath.Join(e.app, e.b.config), "--store", e.store)
	cmd := exec.Command(bin, full...)
	cmd.Env = append(os.Environ(), e.extras...)
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	err := cmd.Run()
	if exit, ok := err.(*exec.ExitError); ok {
		return stdout.Bytes(), exit.ExitCode(), nil
	}
	return stdout.Bytes(), 0, err
}

func TestForkNameReuseRace(t *testing.T) {
	t.Parallel()
	forSQLite(t, func(t *testing.T, b backend) {
		e := sharedSnapshot(t, b)
		name := forkName(t, "reuse")
		e.fork("base", name)
		type outcome struct {
			op   string
			out  []byte
			code int
			err  error
		}
		for i := 0; i < 6; i++ {
			results := make([]outcome, 3)
			var wg sync.WaitGroup
			wg.Add(3)
			go func() {
				defer wg.Done()
				out, code, err := runDoppelRaw(e, "rm", name)
				results[0] = outcome{"rm1", out, code, err}
			}()
			go func() {
				defer wg.Done()
				out, code, err := runDoppelRaw(e, "rm", name)
				results[1] = outcome{"rm2", out, code, err}
			}()
			go func() {
				defer wg.Done()
				out, code, err := runDoppelRaw(e, "fork", "base", name)
				results[2] = outcome{"fork", out, code, err}
			}()
			wg.Wait()
			for _, r := range results {
				if r.err != nil {
					t.Fatalf("iter %d %s exec error: %v", i, r.op, r.err)
				}
				if r.code == 0 {
					continue
				}
				var eo errorOut
				if err := json.Unmarshal(r.out, &eo); err != nil {
					t.Fatalf("iter %d %s exit %d bad JSON: %s", i, r.op, r.code, r.out)
				}
				switch eo.Error.Code {
				case "fork_exists", "fork_busy", "fork_not_found":
				default:
					t.Fatalf("iter %d %s unexpected error code %q: %s", i, r.op, eo.Error.Code, r.out)
				}
			}
			if _, err := os.Stat(filepath.Join(e.store, "forks", name, "fork.json")); err != nil {
				e.fork("base", name)
			}
		}
		e.ok(nil, "rm", name)
	})
}

func TestForkTrashRejectsSymlink(t *testing.T) {
	t.Parallel()
	probeDir := t.TempDir()
	symlink.Make(t, probeDir, filepath.Join(t.TempDir(), "probe"))
	forSQLite(t, func(t *testing.T, b backend) {
		e := newEnv(t, b)
		e.snapshot("base")
		e.fork("base", "victim")
		outside := t.TempDir()
		sentinel := filepath.Join(outside, "sentinel.txt")
		if err := os.WriteFile(sentinel, []byte("keep"), 0o644); err != nil {
			t.Fatal(err)
		}
		trashLink := filepath.Join(e.store, "forks", ".trash")
		symlink.Make(t, outside, trashLink)
		out, exit := e.doppel("rm", "victim")
		if exit != 2 {
			t.Fatalf("rm through symlinked .trash succeeded: exit %d: %s", exit, out)
		}
		var eo errorOut
		if err := json.Unmarshal(out, &eo); err != nil || !strings.Contains(eo.Error.Message, "link") {
			t.Fatalf("unexpected error for symlinked .trash: %s", out)
		}
		if _, err := os.Stat(filepath.Join(e.store, "forks", "victim", "fork.json")); err != nil {
			t.Fatalf("victim fork was deleted despite symlinked .trash: %v", err)
		}
		if _, err := os.Stat(sentinel); err != nil {
			t.Fatalf("sentinel inside symlink target was deleted: %v", err)
		}
		if err := os.Remove(trashLink); err != nil {
			t.Fatal(err)
		}
		e.ok(nil, "rm", "victim")
	})
}
