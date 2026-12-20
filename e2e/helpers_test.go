package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/clone"
	"github.com/LynnfiniteOrg/doppel/internal/config"
	"github.com/LynnfiniteOrg/doppel/internal/diff"
	"github.com/LynnfiniteOrg/doppel/internal/inputs"
	"github.com/LynnfiniteOrg/doppel/internal/record"
	"github.com/LynnfiniteOrg/doppel/internal/state"
	"github.com/LynnfiniteOrg/doppel/internal/state/adapters"
	"github.com/LynnfiniteOrg/doppel/internal/state/postgres"
	"github.com/LynnfiniteOrg/doppel/internal/testutil/pgslot"
)

var (
	bin                     string
	template                string
	repoRoot                string
	projectDeps, branchDeps deps
	e2eTmp                  string
	templateOnce            sync.Once
	templateSkip            bool
	templateErr             error
	pgWarmOnce              sync.Once
)

type deps struct{ packages, providers string }

var projects sync.Map

func depsFor(t *testing.T) *deps {
	t.Helper()
	for name := t.Name(); ; {
		if _, ok := projects.Load(name); ok {
			return &branchDeps
		}
		i := strings.LastIndex(name, "/")
		if i < 0 {
			break
		}
		name = name[:i]
	}
	if _, had := projects.LoadOrStore(t.Name(), true); had {
		return &branchDeps
	}
	return &projectDeps
}

type backend struct {
	name   string
	config string
}

var backends = []backend{
	{"sqlite", "doppel.json"},
	{"postgres", "doppel.postgres.json"},
}

func TestMain(m *testing.M) {
	os.Exit(run(m))
}

func run(m *testing.M) int {
	flag.Parse()
	if list := flag.Lookup("test.list"); list != nil && list.Value.String() != "" {
		return m.Run()
	}

	_, file, _, _ := runtime.Caller(0)
	repoRoot = filepath.Dir(filepath.Dir(file))
	if err := checkParallel(); err != nil {
		fmt.Fprintln(os.Stderr, "e2e:", err)
		return 1
	}
	tmp, err := os.MkdirTemp("", "doppel-e2e-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	e2eTmp = tmp
	v8Cache := filepath.Join(tmp, "v8-cache")
	if os.Getenv("NODE_COMPILE_CACHE") == "" {
		os.Setenv("NODE_COMPILE_CACHE", v8Cache)
	}
	os.Setenv("DOPPEL_PG_TEMPLATE_CACHE", filepath.Join(tmp, "pg-cache"))
	bin = filepath.Join(tmp, "doppel")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	build := exec.Command("go", "build", "-o", bin, "./cmd/doppel")
	build.Dir = repoRoot
	if out, err := build.CombinedOutput(); err != nil {
		removeAllParallel(tmp)
		fmt.Fprintf(os.Stderr, "build doppel: %v\n%s", err, out)
		return 1
	}
	code := m.Run()
	var cleanupDirs []string
	cleanupDirs = append(cleanupDirs, tmp)
	shared.Range(func(_, v any) bool {
		if s := v.(*sharedEnv); s.dir != "" {
			cleanupDirs = append(cleanupDirs, s.dir)
		}
		return true
	})
	removeAllParallel(cleanupDirs...)
	return code
}

func removeAllParallel(dirs ...string) {
	var targets []string
	var expand func(path string, depth int)
	expand = func(path string, depth int) {
		entries, err := os.ReadDir(path)
		if err != nil {
			targets = append(targets, path)
			return
		}
		for _, e := range entries {
			p := filepath.Join(path, e.Name())
			name := e.Name()
			if e.IsDir() && depth > 0 && (name == "packages" || name == "branch" || name == "node_modules" || strings.HasPrefix(name, "@") || name == "stripe" || name == "store" || name == "forks" || name == "snapshots" || name == "cjs" || name == "esm" || name == "dist-cjs" || name == "dist-es") {
				expand(p, depth-1)
				continue
			}
			targets = append(targets, p)
		}
	}
	for _, d := range dirs {
		expand(d, 5)
	}
	ch := make(chan string, len(targets))
	for _, t := range targets {
		ch <- t
	}
	close(ch)
	var wg sync.WaitGroup
	for range min(32, max(1, len(targets))) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for t := range ch {
				_ = os.RemoveAll(t)
			}
		}()
	}
	wg.Wait()
	for _, d := range dirs {
		_ = os.RemoveAll(d)
	}
}

func prepareTemplate(tmp string) (skip bool, err error) {
	if _, err := exec.LookPath("node"); err != nil {
		return true, nil
	}
	app := filepath.Join(repoRoot, "examples", "booking")
	if err := installPackages(app); err != nil {
		return false, err
	}
	installed, err := filepath.EvalSymlinks(filepath.Join(app, "node_modules"))
	if err != nil {
		return false, err
	}
	projectDeps.packages = filepath.Join(tmp, "packages", "node_modules")
	branchDeps.packages = filepath.Join(tmp, "branch", "node_modules")
	cloned := make(chan error, 2)
	for _, dst := range []string{projectDeps.packages, branchDeps.packages} {
		go func() {
			if err := os.Mkdir(filepath.Dir(dst), 0o755); err != nil {
				cloned <- err
				return
			}
			_, err := clone.Dir(installed, dst)
			cloned <- err
		}()
	}
	for range 2 {
		if e := <-cloned; e != nil && err == nil {
			err = e
		}
	}
	if err != nil {
		return false, err
	}
	tpl := filepath.Join(tmp, "booking")
	if err := copyApp(app, tpl, &deps{packages: projectDeps.packages}); err != nil {
		return false, err
	}
	prepare := exec.Command("node", "build-providers.mjs")
	prepare.Dir = tpl
	if out, err := prepare.CombinedOutput(); err != nil {
		return false, fmt.Errorf("prepare provider dependencies (run npm ci after dependency changes): %v\n%s", err, out)
	}
	providers := filepath.Join(tpl, ".providers")
	if info, err := os.Stat(providers); err == nil && info.IsDir() {
		projectDeps.providers = providers
		branchDeps.providers = filepath.Join(tmp, "branch", ".providers")
		if _, err := clone.Dir(providers, branchDeps.providers); err != nil {
			return false, err
		}
	}
	template = tpl
	return false, nil
}

func initTemplate() (bool, error) {
	templateOnce.Do(func() {
		templateSkip, templateErr = prepareTemplate(e2eTmp)
	})
	return templateSkip, templateErr
}

func ensureTemplate(t *testing.T) {
	t.Helper()
	skip, err := initTemplate()
	if err != nil {
		t.Fatal(err)
	}
	if skip {
		t.Skip("e2e: node is not installed; skipping")
	}
}

func warmPostgres() {
	pgWarmOnce.Do(func() {
		if _, err := postgres.BinDir(); err != nil {
			return
		}
		warmDir := filepath.Join(e2eTmp, "pg-warm")
		_ = postgres.State{Database: "booking"}.Init(context.Background(), warmDir, io.Discard)
		_ = os.RemoveAll(warmDir)
	})
}

func copyApp(src, dst string, d *deps) error {
	if d == nil {
		if err := copyTree(src, dst, "node_modules"); err != nil {
			return err
		}
		return copyTree(projectDeps.packages, filepath.Join(dst, "node_modules"))
	}
	skip := []string{"node_modules"}
	if d.providers != "" {
		skip = append(skip, ".providers")
	}
	if err := copyTree(src, dst, skip...); err != nil {
		return err
	}
	if d.providers != "" {
		if err := linkDir(d.providers, filepath.Join(dst, ".providers")); err != nil {
			return err
		}
	}
	return linkDir(d.packages, filepath.Join(dst, "node_modules"))
}

func wholeApp(t *testing.T) string {
	t.Helper()
	ensureTemplate(t)
	dir := filepath.Join(t.TempDir(), "booking")
	if err := copyApp(template, dir, nil); err != nil {
		t.Fatal(err)
	}
	return dir
}

func copyTree(src, dst string, skip ...string) error {
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && strings.HasPrefix(d.Name(), ".doppel") {
			return filepath.SkipDir
		}
		rel, _ := filepath.Rel(src, path)
		if slices.Contains(skip, rel) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		target := filepath.Join(dst, rel)
		switch {
		case d.IsDir():
			return os.MkdirAll(target, 0o755)
		case d.Type()&fs.ModeSymlink != 0:
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			return os.Symlink(link, target)
		default:
			in, err := os.Open(path)
			if err != nil {
				return err
			}
			defer in.Close()
			info, _ := d.Info()
			out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY, info.Mode().Perm())
			if err != nil {
				return err
			}
			_, err = io.Copy(out, in)
			out.Close()
			return err
		}
	})
}

func forBackends(t *testing.T, test func(t *testing.T, b backend)) {
	for _, b := range backends {
		t.Run(b.name, func(t *testing.T) {
			if b.name == "postgres" {
				requirePostgres(t)
			}
			test(t, b)
		})
	}
}

func forSQLite(t *testing.T, test func(t *testing.T, b backend)) {
	t.Helper()
	if os.Getenv("DOPPEL_ALL_BACKENDS") != "" {
		forBackends(t, test)
		return
	}
	b := backends[0]
	t.Run(b.name, func(t *testing.T) {
		test(t, b)
	})
}

func requirePostgres(t *testing.T) {
	t.Helper()
	if _, err := postgres.BinDir(); err != nil {
		if os.Getenv("DOPPEL_REQUIRE_POSTGRES") != "" {
			t.Fatal(err)
		}
		t.Skip(err)
	}
	usePostgres(t)
}

type turns struct {
	mu     sync.Mutex
	places chan struct{}
	groups map[string]*turn
}

type turn struct {
	members  int
	admitted chan struct{}
}

func newTurns(atOnce int) *turns {
	return &turns{places: make(chan struct{}, atOnce), groups: map[string]*turn{}}
}

func (ts *turns) take(group string) (release func()) {
	ts.mu.Lock()
	g := ts.groups[group]
	first := g == nil
	if first {
		g = &turn{admitted: make(chan struct{})}
		ts.groups[group] = g
	}
	g.members++
	ts.mu.Unlock()
	if first {
		ts.places <- struct{}{}
		close(g.admitted)
	} else {
		<-g.admitted
	}
	return func() {
		ts.mu.Lock()
		defer ts.mu.Unlock()
		if g.members--; g.members == 0 {
			delete(ts.groups, group)
			<-ts.places
		}
	}
}

var postgresTurns = newTurns(postgresAtOnce())

func postgresAtOnce() int {
	if v := os.Getenv("DOPPEL_POSTGRES_AT_ONCE"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	if runtime.GOOS == "darwin" {
		if os.Getenv("CI") != "" {
			return min(3, max(2, runtime.GOMAXPROCS(0)/2))
		}
		return 1
	}
	return 4
}

func usePostgres(t *testing.T) {
	t.Helper()
	group, _, _ := strings.Cut(t.Name(), "/")
	t.Cleanup(postgresTurns.take(group))
	pgslot.Acquire(t)
	warmPostgres()
}

func appCopy(t *testing.T, file, old, new string) string {
	t.Helper()
	ensureTemplate(t)
	dir := filepath.Join(t.TempDir(), "booking")
	if err := copyApp(template, dir, depsFor(t)); err != nil {
		t.Fatal(err)
	}
	if file != "" {
		path := filepath.Join(dir, file)
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(b, []byte(old)) {
			t.Fatalf("%s no longer contains %q; update the test", file, old)
		}
		if err := os.WriteFile(path, bytes.Replace(b, []byte(old), []byte(new), 1), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

type env struct {
	t        *testing.T
	b        backend
	app      string
	store    string
	extras   []string
	noLocale bool
	bin      string
}

func newEnv(t *testing.T, b backend) *env {
	if b.name == "postgres" {
		usePostgres(t)
	}
	return &env{t: t, b: b, app: appCopy(t, "", "", ""), store: filepath.Join(t.TempDir(), "store")}
}

func (e *env) doppel(args ...string) ([]byte, int) {
	e.t.Helper()
	args = append(args, "--json", "--config", filepath.Join(e.app, e.b.config), "--store", e.store)
	binary := bin
	if e.bin != "" {
		binary = e.bin
	}
	cmd := exec.CommandContext(context.Background(), binary, args...)
	cmd.Env = append(os.Environ(), e.extras...)
	if e.noLocale {
		cmd.Env = slices.DeleteFunc(cmd.Env, func(kv string) bool {
			return strings.HasPrefix(kv, "LANG=") || strings.HasPrefix(kv, "LC_")
		})
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	code := 0
	if exit, ok := err.(*exec.ExitError); ok {
		code = exit.ExitCode()
	} else if err != nil {
		e.t.Fatal(err)
	}
	return stdout.Bytes(), code
}

func (e *env) ok(v any, args ...string) {
	e.t.Helper()
	out, code := e.doppel(args...)
	if code != 0 {
		e.t.Fatalf("doppel %s: exit %d\n%s", strings.Join(args, " "), code, out)
	}
	if v != nil {
		if err := json.Unmarshal(out, v); err != nil {
			e.t.Fatalf("doppel %s: bad JSON: %v\n%s", strings.Join(args, " "), err, out)
		}
	}
}

type snapshotOut struct {
	Name       string         `json:"name"`
	Rows       map[string]int `json:"rows"`
	Files      int            `json:"files"`
	DurationMS int64          `json:"duration_ms"`
	Path       string         `json:"path"`
}

type forkOut struct {
	Name       string  `json:"name"`
	Method     string  `json:"method"`
	DurationMS float64 `json:"duration_ms"`
	Path       string  `json:"path"`
}

type runOut struct {
	Fork       string           `json:"fork"`
	Run        int              `json:"run"`
	CodeDir    string           `json:"code_dir"`
	StartedAt  time.Time        `json:"started_at"`
	DurationMS int64            `json:"duration_ms"`
	Stale      inputs.Staleness `json:"stale"`
	OK         bool             `json:"ok"`
	ExitCode   int              `json:"exit_code"`
	Calls      map[string]int   `json:"calls"`
	Blocked    []string         `json:"blocked_hosts"`
	Output     string           `json:"output"`
	AppPID     int              `json:"app_pid"`
	Dir        string           `json:"dir"`
	Warnings   []string         `json:"warnings"`
}

type diffOut struct {
	Expectations *diff.ExpectationResult `json:"expectations"`
	Control      string                  `json:"control"`
	Equal        bool                    `json:"equal"`
	Setup        []map[string]any        `json:"setup"`
	Database     []map[string]any        `json:"database"`
	Files        []diff.FileDiff         `json:"files"`
	Calls        []map[string]any        `json:"calls"`
	Emails       []map[string]any        `json:"emails"`
	SMS          []map[string]any        `json:"sms"`
	Responses    []map[string]any        `json:"responses"`
	Blocked      []map[string]any        `json:"blocked"`
	Noise        []string                `json:"noise"`
	Warnings     []string                `json:"warnings"`
}

func (e *env) snapshot(name string) snapshotOut {
	var s snapshotOut
	e.ok(&s, "snapshot", name)
	return s
}

func (e *env) fork(snapshot, name string) forkOut {
	var f forkOut
	e.ok(&f, "fork", snapshot, name)
	return f
}

func (e *env) run(fork, code string) runOut {
	e.t.Helper()
	args := []string{"run", fork}
	if code != "" {
		args = append(args, "--code", code)
	}
	var r runOut
	out, exit := e.doppel(args...)
	if err := json.Unmarshal(out, &r); err != nil {
		e.t.Fatalf("run %s: bad JSON (exit %d): %s", fork, exit, out)
	}
	if exit != 0 || !r.OK {
		if r.Dir != "" {
			if log, err := os.ReadFile(filepath.Join(r.Dir, "app.log")); err == nil && len(bytes.TrimSpace(log)) > 0 {
				e.t.Fatalf("run %s failed (exit %d): %s\napp.log:\n%s", fork, exit, out, log)
			}
		}
		e.t.Fatalf("run %s failed (exit %d): %s", fork, exit, out)
	}
	return r
}

func (e *env) diff(a, b string, extra ...string) diffOut {
	e.t.Helper()
	out, code := e.doppel(append([]string{"diff", a, b}, extra...)...)
	var d diffOut
	if err := json.Unmarshal(out, &d); err != nil || code > 1 {
		e.t.Fatalf("diff %s %s: exit %d: %s", a, b, code, out)
	}
	if d.Equal != (code == 0) {
		e.t.Fatalf("diff exit code %d disagrees with equal=%v", code, d.Equal)
	}
	return d
}

func (e *env) dump(dir string) []state.Table {
	e.t.Helper()
	c, err := config.Load(filepath.Join(e.app, e.b.config))
	if err != nil {
		e.t.Fatal(err)
	}
	s, err := adapters.New(c.State, nil)
	if err != nil {
		e.t.Fatal(err)
	}
	tables, err := state.DumpCopy(context.Background(), s, dir, io.Discard)
	if err != nil {
		e.t.Fatal(err)
	}
	return tables
}

var shared sync.Map

type sharedEnv struct {
	once  sync.Once
	dir   string
	store string
	app   string
	err   string
}

func ensureSharedSnapshot(b backend) (*sharedEnv, error) {
	v, _ := shared.LoadOrStore(b.name, &sharedEnv{})
	s := v.(*sharedEnv)
	s.once.Do(func() {
		skip, err := initTemplate()
		if err != nil {
			s.err = err.Error()
			return
		}
		if skip {
			s.err = "node is not installed"
			return
		}
		if b.name == "postgres" {
			warmPostgres()
		}
		dir, err := os.MkdirTemp("", "doppel-e2e-shared-")
		if err != nil {
			s.err = err.Error()
			return
		}
		s.dir = dir
		s.app = filepath.Join(dir, "booking")
		if err := copyApp(template, s.app, &projectDeps); err != nil {
			s.err = err.Error()
			return
		}
		s.store = filepath.Join(dir, "store")
		cmd := exec.Command(bin, "snapshot", "base", "--json", "--config", filepath.Join(s.app, b.config), "--store", s.store)
		if out, err := cmd.CombinedOutput(); err != nil {
			s.err = fmt.Sprintf("%v\n%s", err, out)
		}
	})
	if s.err != "" {
		return nil, fmt.Errorf("shared snapshot: %s", s.err)
	}
	return s, nil
}

func sharedSnapshot(t *testing.T, b backend) *env {
	t.Helper()
	ensureTemplate(t)
	s, err := ensureSharedSnapshot(b)
	if err != nil {
		t.Fatal(err)
	}
	projects.Store(t.Name(), true)
	return &env{t: t, b: b, app: s.app, store: s.store}
}

var forkSequence atomic.Uint64

func forkName(t *testing.T, suffix string) string {
	test := strings.NewReplacer("/", "-", "_", "-").Replace(t.Name())
	name := fmt.Sprintf("%s-%s-%d", test, suffix, forkSequence.Add(1))
	if len(name) > 64 {
		name = name[len(name)-64:]
	}
	return strings.TrimLeft(name, "-.")
}

func fixtureApp(t *testing.T, name, file, old, new string) string {
	t.Helper()
	ensureTemplate(t)
	dir := filepath.Join(t.TempDir(), "app")
	if err := copyTree(template, dir, "node_modules", ".providers"); err != nil {
		t.Fatal(err)
	}
	if err := linkDir(depsFor(t).packages, filepath.Join(dir, "node_modules")); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(repoRoot, "e2e", "testdata", name)
	edited := file == ""
	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(src, path)
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if filepath.ToSlash(rel) == file {
			if !bytes.Contains(b, []byte(old)) {
				t.Fatalf("%s no longer contains %q; update the test", file, old)
			}
			b, edited = bytes.Replace(b, []byte(old), []byte(new), 1), true
		}
		if err := os.MkdirAll(filepath.Join(dir, filepath.Dir(rel)), 0o755); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dir, rel), b, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	if !edited {
		t.Fatalf("%s is not in e2e/testdata/%s", file, name)
	}
	return dir
}

func serviceCalls(t *testing.T, path, service string) []record.Call {
	t.Helper()
	calls, err := record.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []record.Call
	for _, c := range calls {
		if c.Service == service {
			out = append(out, c)
		}
	}
	return out
}

func serviceTrace(t *testing.T, r runOut, service string) []string {
	t.Helper()
	var out []string
	for _, c := range serviceCalls(t, filepath.Join(r.Dir, "calls.jsonl"), service) {
		out = append(out, c.Method+" "+c.Path+" "+strconv.Itoa(c.Status))
	}
	return out
}
