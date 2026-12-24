package engine

import (
	"database/sql"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/clone"
	"github.com/LynnfiniteOrg/doppel/internal/envvars"
	"github.com/LynnfiniteOrg/doppel/internal/state/postgres"
	"github.com/LynnfiniteOrg/doppel/internal/testutil/pgslot"
	"github.com/LynnfiniteOrg/doppel/internal/testutil/symlink"
)

func TestLinkHelper(t *testing.T) {
	if os.Getenv("LINK_TEST_HELPER") == "" {
		return
	}
	at := 0
	for i, arg := range os.Args {
		if arg == "--" {
			at = i + 1
		}
	}
	for _, step := range os.Args[at:] {
		part := strings.Split(os.ExpandEnv(step), "|")
		var err error
		switch part[0] {
		case "sql":
			var db *sql.DB
			if db, err = sql.Open("sqlite", part[1]); err == nil {
				_, err = db.Exec(part[2])
				if cerr := db.Close(); err == nil {
					err = cerr
				}
			}
		case "postgres":
			var bin string
			if bin, err = postgres.BinDir(); err == nil {
				err = exec.Command(filepath.Join(bin, "psql"), os.Getenv(envvars.DatabaseURL), "-X", "-v", "ON_ERROR_STOP=1", "-c", part[1]).Run()
			}
		case "write":
			err = os.WriteFile(part[1], []byte(part[2]), 0o644)
		case "mkdir":
			err = os.MkdirAll(part[1], 0o755)
		case "remove":
			err = os.Remove(part[1])
		case "symlink":
			symlink.Make(t, filepath.FromSlash(part[1]), part[2])
		case "junction":
			err = makeJunction(part[1], part[2])
		case "rename":
			err = os.Rename(part[1], part[2])
		case "chmod":
			var mode uint64
			if mode, err = strconv.ParseUint(part[1], 8, 32); err == nil {
				err = os.Chmod(part[2], os.FileMode(mode))
			}
		case "hardlink-once":
			if err = os.Link(part[1], part[2]); os.IsExist(err) {
				err = nil
			}
		case "write-if":
			if _, serr := os.Stat(part[1]); serr == nil {
				err = os.WriteFile(part[2], []byte(part[3]), 0o644)
			}
		case "hardlink":
			err = os.Link(part[1], part[2])
		case "serve":
			var l net.Listener
			if l, err = listenTestAppSocket(os.Getenv(envvars.AppSocket)); err == nil {
				err = http.Serve(l, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
			}
		default:
			t.Fatalf("unknown step %q", step)
		}
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
	}
}

type linkProject struct {
	*Project
	dir, uploads, photo, db string
}

const makeDatabase = "sql|$DOPPEL_SQLITE_PATH|CREATE TABLE t(v)"

func newLinkProject(t *testing.T, setup, app, scenario []string, runSetup ...string) *linkProject {
	t.Helper()
	for _, step := range slices.Concat(setup, app, scenario, runSetup) {
		if strings.HasPrefix(step, "symlink|") {
			symlink.Make(t, "target", filepath.Join(t.TempDir(), "link"))
			break
		}
	}
	dir := t.TempDir()
	lp := &linkProject{dir: dir, uploads: filepath.Join(dir, "uploads"), photo: filepath.Join(dir, "uploads", "photo.txt"), db: filepath.Join(dir, "dev.db")}
	if err := os.Mkdir(lp.uploads, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lp.photo, []byte("original"), 0o644); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", lp.db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE TABLE t(v); INSERT INTO t VALUES('original')"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	command := func(steps []string) []string {
		return append([]string{os.Args[0], "-test.run=^TestLinkHelper$", "--"}, steps...)
	}
	config := map[string]any{
		"name":      "links",
		"env":       map[string]string{"LINK_TEST_HELPER": "1", "PROJECT": dir},
		"state":     map[string]any{"type": "sqlite", "databases": []string{"app.db"}},
		"snapshot":  map[string]any{"setup": [][]string{command(setup)}},
		"app":       map[string]any{"command": command(append(app, "serve")), "ready": map[string]any{"path": "/", "timeout": "20s"}},
		"scenarios": map[string]any{"default": map[string]any{"command": command(scenario)}},
	}
	if len(runSetup) > 0 {
		config["run"] = map[string]any{"setup": [][]string{command(runSetup)}}
	}
	raw, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "doppel.json")
	if err := os.WriteFile(file, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	if lp.Project, err = Open(file, filepath.Join(dir, "store")); err != nil {
		t.Fatal(err)
	}
	return lp
}

func (lp *linkProject) configure(t *testing.T, key string, value any) {
	t.Helper()
	file := filepath.Join(lp.dir, "doppel.json")
	config := map[string]any{}
	if err := readJSON(file, &config); err != nil {
		t.Fatal(err)
	}
	config[key] = value
	if err := writeJSON(file, config); err != nil {
		t.Fatal(err)
	}
	p, err := Open(file, lp.Store)
	if err != nil {
		t.Fatal(err)
	}
	lp.Project = p
}

func (lp *linkProject) wantUntouched(t *testing.T) {
	t.Helper()
	if got, err := os.ReadFile(lp.photo); err != nil || string(got) != "original" {
		t.Errorf("the user's own file is now %q (%v)", got, err)
	}
	db, err := sql.Open("sqlite", lp.db)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var rows int
	if err := db.QueryRow("SELECT count(*) FROM t").Scan(&rows); err != nil || rows != 1 {
		t.Errorf("the user's own database now has %d rows (%v)", rows, err)
	}
}

func wantLinkError(t *testing.T, err error, parts ...string) {
	t.Helper()
	if !hasCode(err, ErrOutsideLink) {
		t.Fatalf("got %v, want an %s error", err, ErrOutsideLink)
	}
	for _, part := range parts {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("%q isn't in the message: %v", part, err)
		}
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestSnapshotRefusesLinksToTheOriginal(t *testing.T) {
	for _, tc := range []struct {
		name            string
		setup           []string
		app             string
		link, leadsInto string
	}{
		{"files", []string{makeDatabase, "symlink|$PROJECT/uploads|$DOPPEL_FILES_DIR/uploads"}, "write|$DOPPEL_FILES_DIR/uploads/photo.txt|changed", "files/uploads", "uploads"},
		{"database", []string{"symlink|$PROJECT/dev.db|$DOPPEL_SQLITE_PATH"}, "sql|$DOPPEL_SQLITE_PATH|INSERT INTO t VALUES(1)", "state/app.db", "dev.db"},
		{"write-ahead log", []string{makeDatabase, "symlink|$PROJECT/dev.db-wal|$DOPPEL_SQLITE_PATH-wal"}, "write|$DOPPEL_STATE_DIR/app.db-wal|", "state/app.db-wal", "dev.db-wal"},
		{"chain", []string{makeDatabase, "symlink|$PROJECT/uploads|$DOPPEL_FILES_DIR/b", "symlink|b|$DOPPEL_FILES_DIR/a"}, "write|$DOPPEL_FILES_DIR/a/photo.txt|changed", "files/a", "uploads"},
		{"the whole files folder", []string{makeDatabase, "remove|$DOPPEL_FILES_DIR", "symlink|$PROJECT/uploads|$DOPPEL_FILES_DIR"}, "write|$DOPPEL_FILES_DIR/photo.txt|changed", "files", "uploads"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lp := newLinkProject(t, tc.setup, []string{"write|$PROJECT/app-ran|yes", tc.app}, nil)
			_, err := lp.Snapshot(t.Context(), "base", SnapshotOptions{})
			wantLinkError(t, err, tc.link+" links to", filepath.Join(lp.dir, tc.leadsInto), "Copy the data in snapshot.setup")
			if _, err := os.Stat(filepath.Join(lp.dir, "app-ran")); err == nil {
				t.Error("the app ran with the link in place")
			}
			if _, err := os.Stat(lp.snapshotDir("base")); err == nil {
				t.Error("the snapshot was saved")
			}
			lp.wantUntouched(t)
		})
	}
}

func TestSnapshotRefusesALinkMadeWhileSeeding(t *testing.T) {
	lp := newLinkProject(t, []string{makeDatabase}, []string{"symlink|$PROJECT/uploads|$DOPPEL_FILES_DIR/uploads"}, nil)
	_, err := lp.Snapshot(t.Context(), "base", SnapshotOptions{})
	wantLinkError(t, err, "after the seed", "files/uploads links to")
	lp.wantUntouched(t)
}

func TestSnapshotRefusesASideFileLinkedOutOfTheStateFolder(t *testing.T) {
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		t.Run(suffix, func(t *testing.T) {
			lp := newLinkProject(t, []string{makeDatabase, "symlink|../files/side|$DOPPEL_SQLITE_PATH" + suffix}, nil, nil)
			_, err := lp.Snapshot(t.Context(), "base", SnapshotOptions{})
			wantLinkError(t, err, "state/app.db"+suffix+" leads to files/side")
		})
	}
}

func TestSnapshotRefusesADatabaseLinkedOutOfTheStateFolder(t *testing.T) {
	lp := newLinkProject(t, []string{"sql|$DOPPEL_FILES_DIR/real.db|CREATE TABLE t(v)", "symlink|../files/real.db|$DOPPEL_SQLITE_PATH"}, nil, nil)
	_, err := lp.Snapshot(t.Context(), "base", SnapshotOptions{})
	wantLinkError(t, err, "state/app.db leads to files/real.db")
}

func TestOldSnapshotWithALinkIsRefused(t *testing.T) {
	write := "write|$DOPPEL_FILES_DIR/uploads/photo.txt|changed"
	lp := newLinkProject(t, []string{makeDatabase, "mkdir|$DOPPEL_FILES_DIR/uploads"}, nil, []string{write})
	snap, err := lp.Snapshot(t.Context(), "base", SnapshotOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lp.Fork(t.Context(), "base", "old"); err != nil {
		t.Fatal(err)
	}
	if _, err := lp.PoolWarm(t.Context(), PoolWarmOptions{Snapshot: "base", Size: intPtr(1)}); err != nil {
		t.Fatal(err)
	}
	pool, err := filepath.Glob(filepath.Join(lp.snapshotPoolDir("base"), "*", poolEntryMetaFile))
	if err != nil || len(pool) != 1 {
		t.Fatalf("ready forks: %v, %v", pool, err)
	}
	var meta map[string]any
	if err := readJSON(pool[0], &meta); err != nil {
		t.Fatal(err)
	}
	delete(meta, "links_checked")
	if err := writeJSON(pool[0], meta); err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{snap.Path, lp.forkDir("old"), filepath.Dir(pool[0])} {
		uploads := filepath.Join(root, "files", "uploads")
		if err := os.Remove(uploads); err != nil {
			t.Fatal(err)
		}
		symlink.Make(t, lp.uploads, uploads)
	}

	_, err = lp.Fork(t.Context(), "base", "new")
	wantLinkError(t, err, "files/uploads links to "+lp.uploads, "doppel snapshot base --replace")
	if _, err := os.Lstat(lp.forkDir("new")); err == nil {
		t.Error("the refused fork was left behind")
	}
	_, err = lp.PoolWarm(t.Context(), PoolWarmOptions{Snapshot: "base", Size: intPtr(1)})
	wantLinkError(t, err, "files/uploads links to")
	_, err = lp.Run(t.Context(), "old", "", "")
	wantLinkError(t, err, `fork "old" can't run`, "files/uploads links to")
	_, err = lp.Check(t.Context(), CheckOptions{Code: lp.dir, AllowStale: true, Control: ControlOff})
	if err == nil || !strings.Contains(err.Error(), "files/uploads links to") {
		t.Errorf("check: %v", err)
	}

	if err := lp.RemoveFork("old"); err != nil {
		t.Fatal(err)
	}
	lp.wantUntouched(t)
}

func TestLinksInsideLeadIntoTheForksOwnCopy(t *testing.T) {
	setup := []string{
		"sql|$DOPPEL_STATE_DIR/real.db|CREATE TABLE t(v)",
		"symlink|real.db|$DOPPEL_SQLITE_PATH",
		"mkdir|$DOPPEL_FILES_DIR/2026",
		"write|$DOPPEL_FILES_DIR/2026/a.txt|snapshot",
		"write|$DOPPEL_FILES_DIR/2026/b.txt|snapshot",
		"symlink|2026/a.txt|$DOPPEL_FILES_DIR/relative",
		"symlink|$DOPPEL_FILES_DIR/2026/b.txt|$DOPPEL_FILES_DIR/absolute",
		"symlink|missing|$DOPPEL_FILES_DIR/dangling",
		"symlink|loop|$DOPPEL_FILES_DIR/loop",
	}
	scenario := []string{
		"write|$DOPPEL_FILES_DIR/relative|fork",
		"write|$DOPPEL_FILES_DIR/absolute|fork",
		"write|$DOPPEL_FILES_DIR/dangling|fork",
		"sql|$DOPPEL_SQLITE_PATH|INSERT INTO t VALUES(1)",
	}
	lp := newLinkProject(t, setup, nil, scenario)
	snap, err := lp.Snapshot(t.Context(), "base", SnapshotOptions{})
	if err != nil {
		t.Fatal(err)
	}
	f, err := lp.Fork(t.Context(), "base", "f")
	if err != nil {
		t.Fatal(err)
	}
	r, err := lp.Run(t.Context(), "f", "", "")
	if err != nil || !r.OK || len(r.OutsideLinks) != 0 {
		t.Fatalf("run: %+v, %v", r, err)
	}
	for _, name := range []string{"a.txt", "b.txt"} {
		if got := readFile(t, filepath.Join(f.Path, "files", "2026", name)); got != "fork" {
			t.Errorf("fork's %s = %q, so the write went elsewhere", name, got)
		}
		if got := readFile(t, filepath.Join(snap.Path, "files", "2026", name)); got != "snapshot" {
			t.Errorf("snapshot's %s = %q", name, got)
		}
	}
	if _, err := os.Stat(filepath.Join(snap.Path, "files", "missing")); err == nil {
		t.Error("a fork wrote into the snapshot through a dangling link")
	}
	if len(r.Coverage.Tables) == 0 && !r.Coverage.TablesObserved {
		t.Errorf("the row behind the linked database wasn't seen: %+v", r.Coverage)
	}
}

func TestSnapshotOwnsItsHardLinkedFiles(t *testing.T) {
	photo := "$DOPPEL_FILES_DIR/photo.txt"
	lp := newLinkProject(t,
		[]string{"hardlink|$PROJECT/dev.db|$DOPPEL_SQLITE_PATH", "hardlink|$PROJECT/uploads/photo.txt|" + photo},
		[]string{"write|" + photo + "|snapshot", "sql|$DOPPEL_SQLITE_PATH|INSERT INTO t VALUES(1)", "write|$DOPPEL_FILES_DIR/late.txt|snapshot"},
		nil)
	snap, err := lp.Snapshot(t.Context(), "base", SnapshotOptions{})
	if err != nil {
		t.Fatal(err)
	}
	lp.wantUntouched(t)
	if err := os.WriteFile(lp.photo, []byte("edited later"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, filepath.Join(snap.Path, "files", "photo.txt")); got != "snapshot" {
		t.Errorf("the user's later edit reached the snapshot: %q", got)
	}
}

func TestSnapshotRefusesATablespace(t *testing.T) {
	if _, err := postgres.BinDir(); err != nil {
		if os.Getenv("DOPPEL_REQUIRE_POSTGRES") != "" {
			t.Fatal(err)
		}
		t.Skip(err)
	}
	pgslot.Acquire(t)
	lp := newLinkProject(t, []string{"mkdir|$PROJECT/space", "postgres|CREATE TABLESPACE fast LOCATION '$PROJECT/space'"}, nil, nil)
	lp.configure(t, "state", map[string]any{"type": "postgres"})
	_, err := lp.Snapshot(t.Context(), "base", SnapshotOptions{})
	wantLinkError(t, err, "tablespace", "state/pg_tblspc/", "space", "CREATE TABLESPACE")
}

func TestRunReportsALinkItMade(t *testing.T) {
	lp := newLinkProject(t, []string{makeDatabase}, nil, []string{"symlink|$PROJECT/uploads|$DOPPEL_FILES_DIR/uploads"})
	if _, err := lp.Snapshot(t.Context(), "base", SnapshotOptions{}); err != nil {
		t.Fatal(err)
	}
	f, err := lp.Fork(t.Context(), "base", "f")
	if err != nil {
		t.Fatal(err)
	}
	r, err := lp.Run(t.Context(), "f", "", "")
	if err != nil || !r.OK {
		t.Fatalf("run: %+v, %v", r, err)
	}
	if len(r.OutsideLinks) != 1 || !strings.Contains(strings.Join(r.Warnings, "\n"), "files/uploads links to "+lp.uploads) {
		t.Errorf("the link wasn't reported: %q, %q", r.OutsideLinks, r.Warnings)
	}
	if got, err := os.Readlink(filepath.Join(f.Path, "files", "uploads")); err != nil || got != lp.uploads {
		t.Errorf("the link was changed: %q, %v", got, err)
	}
	_, err = lp.Run(t.Context(), "f", "", "")
	wantLinkError(t, err, "files/uploads links to")

	res, err := lp.Check(t.Context(), CheckOptions{Code: lp.dir, Control: ControlOff})
	if err != nil {
		t.Fatal(err)
	}
	warnings := strings.Join(res.Warnings, "\n")
	for _, side := range []string{"base: run 1 left a link", "branch: run 1 left a link"} {
		if !strings.Contains(warnings, side) {
			t.Errorf("check doesn't say %q: %q", side, res.Warnings)
		}
	}

	old := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(filepath.Join(f.Path, usedFile), old, old); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := lp.RemoveFork("f"); err != nil {
		t.Fatal(err)
	}
	lp.wantUntouched(t)
}

func TestForkOwnsWhatRunSetupHardLinked(t *testing.T) {
	photo := "$DOPPEL_FILES_DIR/photo.txt"
	for name, tc := range map[string]struct{ setup, scenario []string }{
		"file": {
			[]string{"hardlink-once|$PROJECT/uploads/photo.txt|" + photo},
			[]string{"write|" + photo + "|changed"},
		},
		"database": {
			[]string{"remove|$DOPPEL_SQLITE_PATH", "hardlink|$PROJECT/dev.db|$DOPPEL_SQLITE_PATH"},
			[]string{"sql|$DOPPEL_SQLITE_PATH|INSERT INTO t VALUES(1)"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			lp := newLinkProject(t, []string{makeDatabase}, nil, tc.scenario, tc.setup...)
			if _, err := lp.Snapshot(t.Context(), "base", SnapshotOptions{}); err != nil {
				t.Fatal(err)
			}
			if _, err := lp.Fork(t.Context(), "base", "f"); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if r, err := lp.Run(t.Context(), "f", "", ""); err != nil || !r.OK {
					t.Fatalf("run: %+v, %v", r, err)
				}
				lp.wantUntouched(t)
			}
			res, err := lp.Check(t.Context(), CheckOptions{Code: lp.dir, Control: ControlOff})
			if err != nil || res.Changed {
				t.Errorf("check of the same code: %+v, %v", res, err)
			}
			lp.wantUntouched(t)
		})
	}
}

func TestNextRunOwnsWhatTheLastRunHardLinked(t *testing.T) {
	photo := "$DOPPEL_FILES_DIR/photo.txt"
	lp, f, _ := startedFork(t, "write-if|"+photo+"|"+photo+"|changed", "hardlink-once|$PROJECT/uploads/photo.txt|"+photo)
	if r, err := lp.Run(t.Context(), "f", "", ""); err != nil || !r.OK {
		t.Fatalf("run: %+v, %v", r, err)
	}
	if got := readFile(t, filepath.Join(f.Path, "files", "photo.txt")); got != "changed" {
		t.Errorf("the fork's file = %q", got)
	}
	lp.wantUntouched(t)
}

func startedFork(t *testing.T, scenario ...string) (*linkProject, *ForkMeta, *RunResult) {
	t.Helper()
	lp := newLinkProject(t, []string{makeDatabase}, nil, scenario)
	if _, err := lp.Snapshot(t.Context(), "base", SnapshotOptions{}); err != nil {
		t.Fatal(err)
	}
	f, err := lp.Fork(t.Context(), "base", "f")
	if err != nil {
		t.Fatal(err)
	}
	r, err := lp.Run(t.Context(), "f", "", "")
	if err != nil || !r.OK {
		t.Fatalf("run: %+v, %v", r, err)
	}
	return lp, f, r
}

func TestFolderThatCantBeListedStopsTheNextRun(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a folder that this user can enter but not list")
	}
	drop := "$DOPPEL_FILES_DIR/drop"
	lp, f, r := startedFork(t, "write-if|"+drop+"/u|"+drop+"/u/photo.txt|changed", "mkdir|"+drop, "symlink|$PROJECT/uploads|"+drop+"/u", "chmod|311|"+drop)
	t.Cleanup(func() { os.Chmod(filepath.Join(f.Path, "files", "drop"), 0o755) })
	if len(r.UnlistedFolders) != 1 || !strings.Contains(strings.Join(r.Warnings, "\n"), "can't list: files/drop") {
		t.Errorf("the folder wasn't reported: %q, %q", r.UnlistedFolders, r.Warnings)
	}
	_, err := lp.Run(t.Context(), "f", "", "")
	wantLinkError(t, err, "can't list the folder files/drop")
	lp.wantUntouched(t)
}

func TestDoppelDoesntWriteItsOwnFilesThroughALink(t *testing.T) {
	outside := t.TempDir()
	report := filepath.Join(outside, "run.json")
	if err := os.WriteFile(report, []byte("original"), 0o644); err != nil {
		t.Fatal(err)
	}
	check := func(t *testing.T) {
		t.Helper()
		entries, err := os.ReadDir(outside)
		if err != nil || len(entries) != 1 || readFile(t, report) != "original" {
			t.Errorf("doppel wrote to the original: %v, %v", entries, err)
		}
	}
	link := func(target, path string) string { return "symlink|" + target + "|$DOPPEL_FILES_DIR/../" + path }
	t.Run("folder of the next run", func(t *testing.T) {
		lp, _, _ := startedFork(t, link(outside, "runs/0002"))
		_, err := lp.Run(t.Context(), "f", "", "")
		wantLinkError(t, err, "runs/0002")
		check(t)
	})
	t.Run("folder of the next run, inside the fork", func(t *testing.T) {
		lp, f, _ := startedFork(t, link("../files", "runs/0002"))
		_, err := lp.Run(t.Context(), "f", "", "")
		wantLinkError(t, err, "is a link")
		if entries, _ := os.ReadDir(filepath.Join(f.Path, "files")); len(entries) != 0 {
			t.Errorf("doppel wrote its logs into the app's files: %v", entries)
		}
	})
	t.Run("report of this run", func(t *testing.T) {
		lp := newLinkProject(t, []string{makeDatabase}, nil, []string{link(report, "runs/0001/run.json")})
		if _, err := lp.Snapshot(t.Context(), "base", SnapshotOptions{}); err != nil {
			t.Fatal(err)
		}
		if _, err := lp.Fork(t.Context(), "base", "f"); err != nil {
			t.Fatal(err)
		}
		if _, err := lp.Run(t.Context(), "f", "", ""); err == nil || !strings.Contains(err.Error(), "run.json is a link") {
			t.Errorf("run: %v", err)
		}
		check(t)
	})
}

func TestFakesLeaveLinkedFoldersAlone(t *testing.T) {
	fakesDir := "$DOPPEL_FILES_DIR/../fakes"
	hash := strings.Repeat("ab", 32)
	for _, tc := range []struct{ name, folder string }{{"blobs", "/s3/blobs"}, {"whole folder", ""}} {
		link := []string{"rename|" + fakesDir + tc.folder + "|$DOPPEL_FILES_DIR/../old", "symlink|$PROJECT/mine|" + fakesDir + tc.folder}
		for _, where := range []string{"snapshot.setup", "seed", "run.setup", "scenario"} {
			t.Run(tc.name+" in "+where, func(t *testing.T) {
				var setup, app, scenario, runSetup []string
				switch where {
				case "snapshot.setup":
					setup = link
				case "seed":
					app = link
				case "run.setup":
					runSetup = link
				case "scenario":
					scenario = link
				}
				lp := newLinkProject(t, append([]string{makeDatabase}, setup...), app, scenario, runSetup...)
				lp.configure(t, "fakes", map[string]any{"s3": map[string]any{"buckets": []string{"bucket-one"}}, "mail": map[string]any{"provider": "resend"}})
				mine := filepath.Join(lp.dir, "mine")
				if err := os.MkdirAll(filepath.Join(mine, "s3", "blobs"), 0o755); err != nil {
					t.Fatal(err)
				}
				names := []string{"photo.txt", hash, "mail.json", "s3/index.json", "s3/blobs/" + hash}
				for _, name := range names {
					if err := os.WriteFile(filepath.Join(mine, name), []byte("{}"), 0o644); err != nil {
						t.Fatal(err)
					}
				}
				_, err := lp.Snapshot(t.Context(), "base", SnapshotOptions{})
				if where == "run.setup" || where == "scenario" {
					if err != nil {
						t.Fatal(err)
					}
					if _, err := lp.Fork(t.Context(), "base", "f"); err != nil {
						t.Fatal(err)
					}
					_, err = lp.Run(t.Context(), "f", "", "")
				}
				for _, name := range names {
					if b, err := os.ReadFile(filepath.Join(mine, name)); err != nil || string(b) != "{}" {
						t.Errorf("the user's %s: %q, %v", name, b, err)
					}
				}
				wantLinkError(t, err, "fakes"+tc.folder+" links to "+mine)
				if where == "scenario" && !strings.Contains(err.Error(), "changed and removed nothing") {
					t.Errorf("the message doesn't say that nothing was touched: %v", err)
				}
			})
		}
	}
}

func TestRunNumbersGoOnAfterADeletedRun(t *testing.T) {
	lp, f, _ := startedFork(t)
	for want := 2; want <= 4; want++ {
		if want == 4 {
			if err := os.RemoveAll(filepath.Join(f.Path, "runs", "0001")); err != nil {
				t.Fatal(err)
			}
		}
		r, err := lp.Run(t.Context(), "f", "", "")
		if err != nil || r.Run != want {
			t.Fatalf("run %d: %+v, %v", want, r, err)
		}
	}
}

func TestRunThatLinksItsDatabaseOutFails(t *testing.T) {
	lp := newLinkProject(t, []string{makeDatabase}, nil, []string{"remove|$DOPPEL_SQLITE_PATH", "symlink|$PROJECT/dev.db|$DOPPEL_SQLITE_PATH"})
	if _, err := lp.Snapshot(t.Context(), "base", SnapshotOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := lp.Fork(t.Context(), "base", "f"); err != nil {
		t.Fatal(err)
	}
	_, err := lp.Run(t.Context(), "f", "", "")
	wantLinkError(t, err, "state/app.db links to "+lp.db)
	lp.wantUntouched(t)
}

func TestKeptEphemeralForkKeepsItsLinks(t *testing.T) {
	root := t.TempDir()
	src, dst, outside := filepath.Join(root, "src"), filepath.Join(root, "dst"), filepath.Join(root, "outside")
	for _, dir := range []string{filepath.Join(src, "files"), outside} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"fork.json", filepath.Join("files", "a")} {
		if err := os.WriteFile(filepath.Join(src, name), []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	symlink.Make(t, outside, filepath.Join(src, "files", "out"))
	symlink.Make(t, filepath.Join(src, "files", "a"), filepath.Join(src, "files", "in"))
	if err := copyEphemeralFork(src, dst); err != nil {
		t.Fatal(err)
	}
	if got, err := os.Readlink(filepath.Join(dst, "files", "out")); err != nil || got != outside {
		t.Errorf("outside link = %q, %v", got, err)
	}
	if got, err := os.Readlink(filepath.Join(dst, "files", "in")); err != nil || got != "a" {
		t.Errorf("link to the old folder = %q, %v", got, err)
	}
}

func TestDirBytesAndLinksFindsEveryLink(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "a", "b"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "a", "file"), []byte("12345"), 0o644); err != nil {
		t.Fatal(err)
	}
	symlink.Make(t, "file", filepath.Join(root, "a", "one"))
	symlink.Make(t, "nowhere", filepath.Join(root, "a", "b", "two"))
	size, sized := dirBytesAndLinks(root)
	looked := clone.Look(root)
	if size != 5 || len(sized.Links) != 2 || len(looked.Links) != 2 || len(sized.Unlisted)+len(looked.Unlisted) != 0 {
		t.Fatalf("size %d, %q, %q", size, sized, looked)
	}
}
