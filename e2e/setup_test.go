package e2e

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"testing/synctest"
)

type lockfile struct {
	Packages map[string]struct {
		Version     string `json:"version"`
		Optional    bool   `json:"optional"`
		DevOptional bool   `json:"devOptional"`
	} `json:"packages"`
}

func readLockfile(path string) (lockfile, error) {
	var l lockfile
	b, err := os.ReadFile(path)
	if err != nil {
		return l, err
	}
	if err := json.Unmarshal(b, &l); err != nil {
		return l, fmt.Errorf("%s: %w", path, err)
	}
	return l, nil
}

func packagesStale(app string) (string, error) {
	want, err := readLockfile(filepath.Join(app, "package-lock.json"))
	if err != nil {
		return "", err
	}
	have, err := readLockfile(filepath.Join(app, "node_modules", ".package-lock.json"))
	if os.IsNotExist(err) {
		return "nothing is installed", nil
	} else if err != nil {
		return "", err
	}
	var diffs []string
	for path, p := range want.Packages {
		if path == "" {
			continue
		}
		got, ok := have.Packages[path]
		switch {
		case !ok && !p.Optional && !p.DevOptional:
			diffs = append(diffs, path+" is not installed")
		case ok && got.Version != p.Version:
			diffs = append(diffs, fmt.Sprintf("%s is %s, the lockfile wants %s", path, got.Version, p.Version))
		}
	}
	for path := range have.Packages {
		if _, ok := want.Packages[path]; !ok {
			diffs = append(diffs, path+" is installed but not in the lockfile")
		}
	}
	sort.Strings(diffs)
	if len(diffs) > 3 {
		diffs = append(diffs[:3], fmt.Sprintf("and %d more", len(diffs)-3))
	}
	return strings.Join(diffs, "; "), nil
}

func installPackages(app string) error {
	why, err := packagesStale(app)
	if err != nil || why == "" {
		return err
	}
	var outs []string
	for _, args := range [][]string{{"ci", "--offline", "--no-audit", "--no-fund"}, {"ci", "--no-audit", "--no-fund"}} {
		install := exec.Command("npm", args...)
		install.Dir = app
		out, err := install.CombinedOutput()
		if err == nil {
			if why, err := packagesStale(app); err != nil || why == "" {
				return err
			}
		}
		outs = append(outs, fmt.Sprintf("npm %s: %v\n%s", strings.Join(args, " "), err, tail(string(out), 20)))
	}
	return fmt.Errorf("examples/booking's node_modules doesn't match its package-lock.json (%s), and npm ci could not install it.\n"+
		"Run `cd examples/booking && npm ci` with the network on (or copy node_modules from a checkout that has it).\n%s",
		why, strings.Join(outs, "\n"))
}

func tail(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

func TestPackagesStale(t *testing.T) {
	t.Parallel()
	write := func(dir, path, packages string) {
		t.Helper()
		full := filepath.Join(dir, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(`{"lockfileVersion": 3, "packages": {`+packages+`}}`), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const lock = `"": {"name": "app"}, "node_modules/a": {"version": "1.0.0"}, "node_modules/@x/darwin": {"version": "2.0.0", "optional": true}`
	for _, c := range []struct{ installed, want string }{
		{`"node_modules/a": {"version": "1.0.0"}`, ""},
		{`"node_modules/a": {"version": "1.0.0"}, "node_modules/@x/darwin": {"version": "2.0.0", "optional": true}`, ""},
		{`"node_modules/a": {"version": "0.9.0"}`, "node_modules/a is 0.9.0, the lockfile wants 1.0.0"},
		{``, "node_modules/a is not installed"},
		{`"node_modules/a": {"version": "1.0.0"}, "node_modules/b": {"version": "1.0.0"}`, "node_modules/b is installed but not in the lockfile"},
		{"-", "nothing is installed"},
	} {
		dir := t.TempDir()
		write(dir, "package-lock.json", lock)
		if c.installed != "-" {
			write(dir, filepath.Join("node_modules", ".package-lock.json"), c.installed)
		}
		if got, err := packagesStale(dir); err != nil || got != c.want {
			t.Errorf("installed %s: %q, %v; want %q", c.installed, got, err, c.want)
		}
	}
	ensureTemplate(t)
	if got, err := packagesStale(filepath.Join(repoRoot, "examples", "booking")); err != nil || got != "" {
		t.Fatalf("examples/booking after TestMain: %q, %v", got, err)
	}
}

func TestAppCopySharesPackages(t *testing.T) {
	t.Parallel()
	ensureTemplate(t)
	installed := filepath.Join("node_modules", ".package-lock.json")
	want, err := os.ReadFile(filepath.Join(projectDeps.packages, ".package-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	project, branch := appCopy(t, "", "", ""), appCopy(t, "", "", "")
	resolved := map[string]string{}
	for _, dir := range []string{project, branch} {
		if got, err := os.ReadFile(filepath.Join(dir, installed)); err != nil || string(got) != string(want) {
			t.Fatalf("the copy's packages: %v", err)
		}
		for _, linked := range []string{"node_modules", ".providers"} {
			if linked == ".providers" && projectDeps.providers == "" {
				continue
			}
			if info, err := os.Lstat(filepath.Join(dir, linked)); err != nil || info.IsDir() {
				t.Fatalf("%s should be a link: %v, %v", linked, info, err)
			}
			path, err := filepath.EvalSymlinks(filepath.Join(dir, linked))
			if err != nil {
				t.Fatal(err)
			}
			if resolved[linked] == path {
				t.Fatalf("the project and the branch share %s at %s", linked, path)
			}
			resolved[linked] = path
		}
	}
	again := filepath.Join(t.TempDir(), "again")
	if err := copyApp(branch, again, depsFor(t)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(again, installed)); err != nil {
		t.Fatalf("a copy of the copy: %v", err)
	}
	for _, d := range []string{again, branch, project} {
		if err := os.RemoveAll(d); err != nil {
			t.Fatal(err)
		}
	}
	for _, packages := range []string{projectDeps.packages, branchDeps.packages} {
		if got, err := os.ReadFile(filepath.Join(packages, ".package-lock.json")); err != nil || string(got) != string(want) {
			t.Fatalf("removing a copy changed the shared packages: %v", err)
		}
	}
}

func TestLeakedDependencyPathShows(t *testing.T) {
	t.Parallel()
	project := fixtureApp(t, "deppath", "", "", "")
	branch := fixtureApp(t, "deppath", "", "", "")
	e := &env{t: t, b: backend{"sqlite", "doppel.deppath.json"}, app: project, store: filepath.Join(t.TempDir(), "store")}
	if same := e.check(0, "--code", project); same.Changed || !same.Diff.Equal {
		t.Fatalf("the same code directory must give an empty diff: %+v", same.Diff)
	}
	data, code := e.doppel("check", "--code", branch)
	var c checkOut
	if err := json.Unmarshal(data, &c); err != nil || code != 1 || !c.Changed || c.Diff == nil || c.Diff.Equal {
		t.Fatalf("a leaked dependency path must show in the diff: exit %d %s", code, data)
	}
	want, _ := json.Marshal(filepath.Join(filepath.Base(filepath.Dir(branchDeps.packages)), "node_modules", "pg"))
	if !strings.Contains(string(data), strings.Trim(string(want), `"`)) {
		t.Fatalf("the diff should name the branch's copy of the package: %s", data)
	}
}

func TestTurns(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ts := newTurns(1)
		take := func(group string) chan func() {
			taken := make(chan func(), 1)
			go func() { taken <- ts.take(group) }()
			return taken
		}
		given := func(taken chan func()) func() {
			synctest.Wait()
			select {
			case release := <-taken:
				return release
			default:
				return nil
			}
		}
		first, nested := given(take("a")), given(take("a"))
		if first == nil || nested == nil {
			t.Fatal("a group and its second member should both pass when a place is free")
		}
		b1, b2 := take("b"), take("b")
		if given(b1) != nil || given(b2) != nil {
			t.Fatal("a second group passed while the first held the only place")
		}
		nested()
		if given(b1) != nil || given(b2) != nil {
			t.Fatal("a second group passed while the first still had a member")
		}
		first()
		r1, r2 := given(b1), given(b2)
		if r1 == nil || r2 == nil {
			t.Fatal("both members of the second group should pass once the place is free")
		}
		r1()
		r2()
		last := given(take("c"))
		if last == nil {
			t.Fatal("a group should pass after every turn was given back")
		}
		last()
	})
}
