package engine

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/config"
)

func testProject(t *testing.T) *Project {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "forks", "f"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(filepath.Join(dir, "forks", "f", "fork.json"), ForkMeta{Name: "f"}); err != nil {
		t.Fatal(err)
	}
	return &Project{Config: &config.Config{Clock: "2026-01-05T09:00:00Z", Seed: "s"}, Store: dir}
}

func newStore(t *testing.T) *Project {
	t.Helper()
	return &Project{Store: t.TempDir(), Config: &config.Config{Dir: t.TempDir()}}
}

const twoScenarios = `{"state":{"type":"sqlite"},"app":{"command":["unused"]},"scenarios":{"a":{"command":["unused"]},"b":{"command":["unused"]}}}`

func openProject(t *testing.T, cfg string) (*Project, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "doppel.json")
	if err := os.WriteFile(path, []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := Open(path, filepath.Join(dir, "store"))
	if err != nil {
		t.Fatal(err)
	}
	return p, dir
}

func envMap(env []string) map[string]string {
	m := map[string]string{}
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		m[k] = v
	}
	return m
}

func TestEnvExpansionIsDeterministic(t *testing.T) {
	p := testProject(t)
	p.Config.Env = map[string]string{"BASE": "http://example", "A1": "${BASE}/a", "A2": "${BASE}/b", "A3": "${DOPPEL_PORT}"}
	app := map[string]string{"URL": "${BASE}/x"}
	var first map[string]string
	for i := 0; i < 50; i++ {
		env, _, err := p.env(p.Config, "app", map[string]string{"DOPPEL_PORT": "1234"}, app)
		if err != nil {
			t.Fatal(err)
		}
		m := envMap(env)
		if first == nil {
			first = m
			if m["A1"] != "/a" || m["A3"] != "1234" || m["URL"] != "http://example/x" {
				t.Fatalf("unexpected expansion: A1=%q A3=%q URL=%q", m["A1"], m["A3"], m["URL"])
			}
			continue
		}
		for _, k := range []string{"A1", "A2", "A3", "URL"} {
			if m[k] != first[k] {
				t.Fatalf("%s expanded to %q, then %q", k, first[k], m[k])
			}
		}
	}
}

func TestForkLock(t *testing.T) {
	p := testProject(t)
	held, err := p.lockFork("f", true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.lockFork("f", true); err == nil || err.(*Error).Code != "fork_busy" || !strings.Contains(err.Error(), strconv.Itoa(os.Getpid())) {
		t.Fatalf("a second run must be refused, naming the holder: %v", err)
	}
	if _, err := p.lockFork("f", false); err == nil {
		t.Fatal("a diff must not read a fork while it runs")
	}
	held.unlock()
	r1, err := p.lockFork("f", false)
	if err != nil {
		t.Fatal(err)
	}
	r2, err := p.lockFork("f", false)
	if err != nil {
		t.Fatalf("two diffs of one fork must not collide: %v", err)
	}
	if _, err := p.lockFork("f", true); err == nil {
		t.Fatal("a run must wait for diffs")
	}
	r1.unlock()
	r2.unlock()
	if _, err := os.Stat(filepath.Join(p.forkLocksDir(), "f.pid")); !os.IsNotExist(err) {
		t.Fatal("unlock left the pid file")
	}
	if entries, err := os.ReadDir(p.forkDir("f")); err != nil || len(entries) != 1 {
		t.Fatalf("the fork's directory holds more than fork.json: %v %v", entries, err)
	}
}

func TestExposedTCPFailsClosed(t *testing.T) {
	t.Setenv("DOPPEL_INTERNAL_CONTAINER", "")
	a := &app{network: "tcp"}
	if err := a.checkIsolation(); err == nil {
		t.Fatal("exposed host TCP app accepted")
	}
	a.network = "unix"
	if err := a.checkIsolation(); err != nil {
		t.Fatalf("private socket rejected: %v", err)
	}
}
