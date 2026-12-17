package e2e

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/fakes"
	"github.com/LynnfiniteOrg/doppel/internal/state"
	"github.com/LynnfiniteOrg/doppel/internal/testutil/probefake"
)

var (
	probeOnce sync.Once
	probeBin  string
	probeErr  error
)

func probeDoppel(t *testing.T) string {
	t.Helper()
	probeOnce.Do(func() {
		probeBin = filepath.Join(filepath.Dir(bin), "doppel-probe")
		if runtime.GOOS == "windows" {
			probeBin += ".exe"
		}
		build := exec.Command("go", "build", "-tags", "doppel_probe", "-o", probeBin, "./cmd/doppel")
		build.Dir = repoRoot
		if out, err := build.CombinedOutput(); err != nil {
			probeErr = fmt.Errorf("build doppel with the probe fake: %v\n%s", err, out)
		}
	})
	if probeErr != nil {
		t.Fatal(probeErr)
	}
	return probeBin
}

const goProbeClient = `package main

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
)

func main() {
	req, err := http.NewRequest("POST", os.Args[1], strings.NewReader(os.Args[2]))
	if err != nil {
		panic(err)
	}
	req.Header.Set("Authorization", "Bearer probe")
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	fmt.Printf("%d\n%s", resp.StatusCode, b)
}
`

func buildGoProbeClient(t *testing.T) string {
	t.Helper()
	goBin, err := exec.LookPath("go")
	if err != nil {
		return ""
	}
	src := t.TempDir()
	for name, data := range map[string]string{"main.go": goProbeClient, "go.mod": "module client\n\ngo 1.24\n"} {
		if err := os.WriteFile(filepath.Join(src, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	out := filepath.Join(t.TempDir(), "client")
	if runtime.GOOS == "windows" {
		out += ".exe"
	}
	cmd := exec.Command(goBin, "build", "-o", out, ".")
	cmd.Dir = src
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOFLAGS=-mod=mod")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build the Go client: %v: %s", err, b)
	}
	return out
}

func TestStableFakeAddress(t *testing.T) {
	t.Parallel()
	doppel := probeDoppel(t)
	remove, err := fakes.Register(probefake.Kind)
	if err != nil {
		t.Fatal(err)
	}
	defer remove()
	goClient := buildGoProbeClient(t)
	ways := []string{"fetch", "http", "net"}
	extras := []string{}
	if goClient != "" {
		ways = append(ways, "go")
		extras = append(extras, "GO_CLIENT="+goClient)
	}
	t.Logf("delivering by %s", strings.Join(ways, ", "))
	b := backend{"sqlite", "doppel.stable.json"}
	e := &env{t: t, b: b, app: fixtureApp(t, "stable", "", "", ""), store: filepath.Join(t.TempDir(), "store"), bin: doppel, extras: extras}
	snap := e.snapshot("base")

	seeded := map[string][]state.Row{}
	for _, table := range e.dump(filepath.Join(snap.Path, "state")) {
		seeded[table.Name] = table.Rows
	}
	if len(seeded["targets"]) != 1 || seeded["targets"][0]["url"] != "http://doppel-fake-probe/hooks" {
		t.Fatalf("seeded targets: %v", seeded["targets"])
	}
	if len(seeded["deliveries"]) != len(ways) {
		t.Fatalf("seeded deliveries: %v", seeded["deliveries"])
	}
	for _, d := range seeded["deliveries"] {
		if fmt.Sprint(d["status"]) != "200" || d["host"] != "doppel-fake-probe" {
			t.Fatalf("seeded delivery: %v", d)
		}
	}
	if calls := serviceCalls(t, filepath.Join(snap.Path, "logs", "calls.jsonl"), "probe"); len(calls) != len(ways) {
		t.Fatalf("snapshot probe calls: %+v", calls)
	}

	forks := []string{e.fork("base", "a").Name, e.fork("base", "b").Name}
	barrier := t.TempDir()
	runs := make([]runOut, len(forks))
	outs := make([][]byte, len(forks))
	var wg sync.WaitGroup
	for i, fork := range forks {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cmd := exec.Command(doppel, "run", fork, "--json", "--config", filepath.Join(e.app, b.config), "--store", e.store)
			cmd.Env = append(os.Environ(), append(extras, "BARRIER_DIR="+barrier, fmt.Sprintf("BARRIER_COUNT=%d", len(forks)))...)
			outs[i], _ = cmd.Output()
			json.Unmarshal(outs[i], &runs[i])
		}()
	}
	wg.Wait()
	for i, r := range runs {
		if !r.OK || len(r.Blocked) != 0 {
			t.Fatalf("run on %s: %s", forks[i], outs[i])
		}
		if calls := serviceCalls(t, filepath.Join(r.Dir, "calls.jsonl"), "probe"); len(calls) != len(ways) || r.Calls["probe"] != len(ways) {
			t.Fatalf("run on %s: probe calls %+v (counts %v)", forks[i], calls, r.Calls)
		}
		var stray struct {
			Stray int `json:"stray_requests"`
		}
		json.Unmarshal(outs[i], &stray)
		if stray.Stray != 1 || !strings.Contains(r.Output, `"stray":401`) {
			t.Fatalf("run on %s: want one stray by the stable name: %s", forks[i], outs[i])
		}
		for _, way := range ways {
			want := fmt.Sprintf(`{"via":"%s","status":200,"host":"doppel-fake-probe"`, way)
			if !strings.Contains(r.Output, want) {
				t.Fatalf("run on %s: output lacks %s:\n%s", forks[i], want, r.Output)
			}
		}
	}
	tables := map[string][]state.Row{}
	for _, table := range e.dump(filepath.Join(e.store, "forks", forks[0], "state")) {
		tables[table.Name] = table.Rows
	}
	if len(tables["targets"]) != 2 || tables["targets"][1]["url"] != "http://doppel-fake-probe/self" {
		t.Fatalf("targets after the run: %v", tables["targets"])
	}
	d := e.diff(forks[0], forks[1])
	if !d.Equal || len(d.Database) != 0 || len(d.Calls) != 0 {
		t.Fatalf("the same code must give an empty diff: %+v", d)
	}

	changed := fixtureApp(t, "stable", "stable/server.mjs", `const EVENT = "booking.created";`, `const EVENT = "booking.confirmed";`)
	c := e.run(e.fork("base", "c").Name, changed)
	d = e.diff(forks[0], c.Fork)
	if d.Equal || len(d.Database) == 0 || len(d.Calls) == 0 {
		t.Fatalf("a different event must show in the diff: %+v", d)
	}
	report, _ := e.doppel("diff", forks[0], c.Fork)
	if !strings.Contains(string(report), "booking.confirmed") {
		t.Fatalf("the diff lacks the new event:\n%s", report)
	}
}
