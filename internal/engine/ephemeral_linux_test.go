package engine

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/lock"
)

func ephemeralProject(t *testing.T) (*Project, *SnapshotMeta, string) {
	t.Helper()
	p, snap := makePoolProject(t, false)
	snap.State.Type = "sqlite"
	root := t.TempDir()
	t.Setenv(EphemeralDirEnv, root)
	return p, snap, root
}

func openTestEphemeral(t *testing.T, p *Project, snap *SnapshotMeta) *ephemeralForks {
	t.Helper()
	e, warning := p.openEphemeral(snap, false)
	if e == nil || warning != "" {
		t.Fatalf("open: %v, %q", e, warning)
	}
	p.ephemeral = e
	t.Cleanup(e.close)
	return e
}

func TestEphemeralForkLivesOutsideTheStore(t *testing.T) {
	p, snap, root := ephemeralProject(t)
	e := openTestEphemeral(t, p, snap)
	home := ephemeralHome(root)
	if info, err := os.Lstat(home); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("home %v, %v", info, err)
	}
	if info, err := os.Lstat(e.dir); err != nil || info.Mode().Perm() != 0o700 || filepath.Dir(e.dir) != home {
		t.Fatalf("check dir %s: %v, %v", e.dir, info, err)
	}
	m, err := p.forkSnapshot(snap, "eph")
	if err != nil {
		t.Fatal(err)
	}
	if m.Path != filepath.Join(e.dir, "eph") || p.forkDir("eph") != m.Path {
		t.Fatalf("fork at %s, forkDir %s", m.Path, p.forkDir("eph"))
	}
	if _, err := os.Lstat(filepath.Join(p.forksRoot(), "eph")); !os.IsNotExist(err) {
		t.Fatalf("store copy: %v", err)
	}
	loaded, err := p.LoadFork("eph")
	if err != nil || loaded.Path != m.Path {
		t.Fatalf("load: %+v, %v", loaded, err)
	}
	if _, err := os.Stat(filepath.Join(m.Path, "state", "app.db")); err != nil {
		t.Fatal(err)
	}
	if err := p.RemoveFork("eph"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(m.Path); !os.IsNotExist(err) {
		t.Fatalf("fork left: %v", err)
	}
	if _, err := p.LoadFork("eph"); !hasCode(err, ErrForkNotFound) {
		t.Fatalf("removed fork loads: %v", err)
	}
	if left, _ := os.ReadDir(filepath.Join(e.dir, ".trash")); len(left) != 0 {
		t.Fatalf("trash: %v", left)
	}
	e.close()
	if left, _ := os.ReadDir(home); len(left) != 0 {
		t.Fatalf("left in %s: %v", home, left)
	}
}

func TestEphemeralForkFallsBackWhenItDoesNotFit(t *testing.T) {
	p, snap, _ := ephemeralProject(t)
	snap.DiskBytes = 100 << 20
	e := openTestEphemeral(t, p, snap)
	const total = int64(1) << 30
	avail := int64(0)
	e.free = func(string) (int64, int64, error) { return avail, total, nil }
	need := snap.DiskBytes + 64<<20 + total/10
	for _, tc := range []struct {
		name  string
		avail int64
		eph   bool
	}{
		{"short", need - 1, false},
		{"fits", need, true},
		{"second", need + snap.DiskBytes - 1, false},
	} {
		avail = tc.avail
		if tc.name == "second" {
			path, placed := e.reserve("held", snap.DiskBytes)
			if placed == nil || path == "" {
				t.Fatal("first reservation failed")
			}
			defer placed(false)
		}
		m, err := p.forkSnapshot(snap, tc.name)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.HasPrefix(m.Path, e.dir); got != tc.eph {
			t.Fatalf("%s: fork at %s, want ephemeral %v", tc.name, m.Path, tc.eph)
		}
		if !tc.eph && m.Path != filepath.Join(p.forksRoot(), tc.name) {
			t.Fatalf("%s: fallback at %s", tc.name, m.Path)
		}
	}
	if e.inflight != snap.DiskBytes {
		t.Fatalf("in flight %d", e.inflight)
	}
}

func TestEphemeralDirMustBeUsable(t *testing.T) {
	p, snap := makePoolProject(t, false)
	snap.State.Type = "sqlite"
	shared := t.TempDir()
	if err := os.Mkdir(ephemeralHome(shared), 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(ephemeralHome(shared), 0o777); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{"relative", filepath.Join(t.TempDir(), "missing"), file, shared} {
		t.Setenv(EphemeralDirEnv, root)
		e, warning := p.openEphemeral(snap, false)
		if e != nil || !strings.Contains(warning, EphemeralDirEnv) {
			t.Fatalf("%s: %v, %q", root, e, warning)
		}
	}
	t.Setenv(EphemeralDirEnv, t.TempDir())
	if e, warning := p.openEphemeral(snap, true); e != nil || warning != "" {
		t.Fatalf("kept forks: %v, %q", e, warning)
	}
	pg := *snap
	pg.State.Type = "postgres"
	if e, warning := p.openEphemeral(&pg, false); e != nil || warning != "" {
		t.Fatalf("postgres: %v, %q", e, warning)
	}
	t.Setenv(EphemeralDirEnv, "")
	if e, warning := p.openEphemeral(snap, false); e != nil || warning != "" {
		t.Fatalf("unset: %v, %q", e, warning)
	}
}

func TestEphemeralSweepLeavesLiveForks(t *testing.T) {
	p, snap, root := ephemeralProject(t)
	other, _ := makePoolProject(t, false)
	live := openTestEphemeral(t, other, snap)
	if storeTag(other.Store) == storeTag(p.Store) {
		t.Fatal("two stores share a tag")
	}
	home := ephemeralHome(root)
	orphan := filepath.Join(home, "orphan")
	stray := filepath.Join(home, "stray")
	fresh := filepath.Join(home, "fresh")
	for _, dir := range []string{orphan, stray, fresh} {
		if err := os.MkdirAll(filepath.Join(dir, "x", "state"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(orphan+".lock", nil, 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * ephemeralOrphanAge)
	if err := os.Chtimes(stray, old, old); err != nil {
		t.Fatal(err)
	}
	busy, err := lock.Try(filepath.Join(home, "busy.lock"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Remove()
	if err := os.Mkdir(filepath.Join(home, "busy"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(home, "busy"), old, old); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Prune(time.Hour, false); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]bool{orphan: false, orphan + ".lock": false, stray: false, fresh: true, filepath.Join(home, "busy"): true, live.dir: true, live.dir + ".lock": true} {
		if _, err := os.Lstat(path); (err == nil) != want {
			t.Errorf("%s: exists = %v, want %v", path, err == nil, want)
		}
	}
	mine := openTestEphemeral(t, p, snap)
	if mine.dir == live.dir || !strings.HasPrefix(filepath.Base(mine.dir), storeTag(p.Store)+"-") {
		t.Fatalf("dirs %s and %s", mine.dir, live.dir)
	}
	if _, err := os.Lstat(fresh); err != nil {
		t.Fatalf("a check removed a new directory: %v", err)
	}
}

func TestEphemeralForkKeptInTheStore(t *testing.T) {
	p, snap, _ := ephemeralProject(t)
	e := openTestEphemeral(t, p, snap)
	m, err := p.forkSnapshot(snap, "kept")
	if err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(m.Path, "state", "app.db")
	if err := os.WriteFile(db, []byte("changed"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(m.Path, "runs", "0001"), 0o755); err != nil {
		t.Fatal(err)
	}
	when := time.Date(2020, 1, 2, 3, 4, 5, 6, time.UTC)
	if err := os.Chtimes(db, when, when); err != nil {
		t.Fatal(err)
	}
	if err := p.keepEphemeral("kept"); err != nil {
		t.Fatal(err)
	}
	if p.isEphemeral("kept") {
		t.Fatal("still ephemeral")
	}
	if _, err := os.Lstat(m.Path); !os.IsNotExist(err) {
		t.Fatalf("ephemeral copy left: %v", err)
	}
	plain, err := Open(filepath.Join(p.Config.Dir, p.ConfigFile), p.Store)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := plain.LoadFork("kept")
	if err != nil || loaded.Path != filepath.Join(p.forksRoot(), "kept") || loaded.CreatedAt != m.CreatedAt {
		t.Fatalf("kept: %+v, %v", loaded, err)
	}
	info, err := os.Stat(filepath.Join(loaded.Path, "state", "app.db"))
	if err != nil || !info.ModTime().Equal(when) {
		t.Fatalf("state: %v, %v", info, err)
	}
	if b, _ := os.ReadFile(filepath.Join(loaded.Path, "state", "app.db")); string(b) != "changed" {
		t.Fatalf("state holds %q", b)
	}
	if _, err := os.Stat(filepath.Join(loaded.Path, "runs", "0001")); err != nil {
		t.Fatal(err)
	}
	if err := plain.RemoveFork("kept"); err != nil {
		t.Fatal(err)
	}
	if err := p.keepEphemeral("never"); err != nil {
		t.Fatal(err)
	}
	if _, err := p.forkSnapshot(snap, "clash"); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(p.forksRoot(), "clash"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := p.keepEphemeral("clash"); err == nil || p.isEphemeral("clash") {
		t.Fatalf("clash: %v", err)
	}
	if left, _ := os.ReadDir(e.dir); len(left) > 1 {
		t.Fatalf("left %v", left)
	}
}

func TestEphemeralCheckMatchesStoreCheck(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	sqlCmd := func(q string) []string { return []string{exe, "-test.run=^TestCheckSQLHelper$", "--", q} }
	config := func(scenario []string, app ...string) string {
		t.Helper()
		if app == nil {
			app = []string{exe, "-test.run=^TestSQLiteCoverageHelper$"}
		}
		b, err := json.Marshal(map[string]any{
			"name":  "ephemeral-check",
			"state": map[string]any{"type": "sqlite", "databases": []string{"items.db"}},
			"snapshot": map[string]any{"setup": [][]string{sqlCmd(`CREATE TABLE items(id INTEGER PRIMARY KEY, price INT);
				INSERT INTO items VALUES (1,100),(2,100);`)}},
			"app":       map[string]any{"command": app, "env": map[string]any{"COVERAGE_TEST_HELPER_ROLE": "app"}, "ready": map[string]any{"path": "/health", "timeout": "20s"}},
			"scenarios": map[string]any{"default": map[string]any{"command": scenario}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	p, _ := openProject(t, config(sqlCmd("UPDATE items SET price=110 WHERE id=1")))
	if _, err := p.Snapshot(t.Context(), "base", SnapshotOptions{}); err != nil {
		t.Fatal(err)
	}
	branch := func(scenario []string, app ...string) string {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "doppel.json"), []byte(config(scenario, app...)), 0o600); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	changed := branch(sqlCmd("UPDATE items SET price=111 WHERE id=1"))
	root := t.TempDir()
	home := ephemeralHome(root)
	var reports []*CheckResult
	for _, dir := range []string{"", root} {
		t.Setenv(EphemeralDirEnv, dir)
		r, err := p.Check(t.Context(), CheckOptions{Code: changed, Control: ControlOff})
		if err != nil || !r.Changed || r.Kept || len(r.Warnings) != 0 {
			t.Fatalf("check with %q: %+v, %v", dir, r, err)
		}
		for _, f := range []*RunResult{r.Base, r.Branch} {
			if want := filepath.Join(p.forksRoot(), f.Fork, "runs", "0001"); f.Dir != want {
				t.Fatalf("run dir %s, want %s", f.Dir, want)
			}
			if _, err := os.Lstat(filepath.Join(p.forksRoot(), f.Fork)); !os.IsNotExist(err) {
				t.Fatalf("fork %s left: %v", f.Fork, err)
			}
		}
		reports = append(reports, r)
	}
	if !reflect.DeepEqual(reports[0].Diff.Database, reports[1].Diff.Database) || !reflect.DeepEqual(reports[0].Branch.Coverage, reports[1].Branch.Coverage) ||
		!reflect.DeepEqual(reports[0].Branch.Calls, reports[1].Branch.Calls) || !reflect.DeepEqual(reports[0].Summary, reports[1].Summary) || len(reports[1].Diff.Database) == 0 {
		t.Fatalf("store and ephemeral checks differ:\n%+v\n%+v", reports[0].Diff, reports[1].Diff)
	}
	if left, err := os.ReadDir(home); err != nil || len(left) != 0 {
		t.Fatalf("left in %s: %v, %v", home, left, err)
	}

	where := branch([]string{"/bin/sh", "-c", `printf '%s\n' "$DOPPEL_SQLITE_PATH"`})
	broken := branch(sqlCmd("SELECT 1"), "/bin/sh", "-c", "exit 3")
	r, err := p.Check(t.Context(), CheckOptions{Base: where, Code: broken, Control: ControlOff})
	if err == nil || r == nil || !r.Kept || len(r.Forks) != 2 || r.Base == nil {
		t.Fatalf("failed check: %+v, %v", r, err)
	}
	if !strings.HasPrefix(r.Base.Output, home+string(filepath.Separator)) {
		t.Fatalf("base ran against %q, want a database under %s", r.Base.Output, home)
	}
	if left, err := os.ReadDir(home); err != nil || len(left) != 0 {
		t.Fatalf("left in %s: %v, %v", home, left, err)
	}
	for _, name := range r.Forks {
		f, err := p.LoadFork(name)
		if err != nil || f.Path != filepath.Join(p.forksRoot(), name) || f.Runs+f.FailedRuns != 1 {
			t.Fatalf("kept %s: %+v, %v", name, f, err)
		}
		db, err := sql.Open("sqlite", filepath.Join(f.Path, "state", "items.db"))
		if err != nil {
			t.Fatal(err)
		}
		var n int
		err = db.QueryRow("SELECT count(*) FROM items").Scan(&n)
		db.Close()
		if err != nil || n != 2 {
			t.Fatalf("kept %s: %d rows, %v", name, n, err)
		}
	}
	again, err := p.Run(t.Context(), r.Forks[1], "", changed)
	if err != nil || !again.OK || again.Run != 2 || again.Dir != filepath.Join(p.forksRoot(), r.Forks[1], "runs", "0002") {
		t.Fatalf("rerun kept fork: %+v, %v", again, err)
	}
	if d, err := p.Diff(t.Context(), r.Forks[0], r.Forks[1], ""); err != nil || d.Equal {
		t.Fatalf("diff kept forks: %+v, %v", d, err)
	}
}

func TestInterruptedEphemeralCheckLeavesNothingInTheDirectory(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	sqlCmd := func(q string) []string { return []string{exe, "-test.run=^TestCheckSQLHelper$", "--", q} }
	b, err := json.Marshal(map[string]any{
		"name":      "ephemeral-interrupt",
		"state":     map[string]any{"type": "sqlite", "databases": []string{"items.db"}},
		"snapshot":  map[string]any{"setup": [][]string{sqlCmd(`CREATE TABLE items(id INTEGER PRIMARY KEY, price INT);`)}},
		"app":       map[string]any{"command": []string{exe, "-test.run=^TestSQLiteCoverageHelper$"}, "env": map[string]any{"COVERAGE_TEST_HELPER_ROLE": "app"}, "ready": map[string]any{"path": "/health", "timeout": "20s"}},
		"scenarios": map[string]any{"default": map[string]any{"command": []string{"/bin/sh", "-c", "sleep 30"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	p, _ := openProject(t, string(b))
	if _, err := p.Snapshot(t.Context(), "base", SnapshotOptions{}); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	t.Setenv(EphemeralDirEnv, root)
	home := ephemeralHome(root)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		for ctx.Err() == nil {
			if runs, _ := filepath.Glob(filepath.Join(home, "*", "*", "runs", "0001", "scenario.log")); len(runs) == 2 {
				cancel()
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	start := time.Now()
	r, err := p.Check(ctx, CheckOptions{Code: p.Config.Dir, Control: ControlOff})
	if err == nil || time.Since(start) > 20*time.Second {
		t.Fatalf("check was not interrupted: %+v, %v", r, err)
	}
	if left, err := os.ReadDir(home); err != nil || len(left) != 0 {
		t.Fatalf("left in %s: %v, %v", home, left, err)
	}
	for _, name := range r.Forks {
		if _, err := p.LoadFork(name); err != nil {
			t.Fatalf("kept fork %s: %v", name, err)
		}
	}
	if !r.Kept || len(r.Forks) != 2 {
		t.Fatalf("interrupted forks: %+v", r)
	}
}
