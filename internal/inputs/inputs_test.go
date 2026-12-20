package inputs

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/config"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/httpfake"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/stripe"
	"github.com/LynnfiniteOrg/doppel/internal/testutil/symlink"
)

func put(t *testing.T, root, name, content string) {
	t.Helper()
	file := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(file), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}
func compute(t *testing.T, c *config.Config, skip ...string) *Fingerprint {
	t.Helper()
	f, _, err := Compute(c, skip...)
	if err != nil {
		t.Fatal(err)
	}
	return f
}
func TestInputSelectionAndChanges(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"seed.py", "setup.sql", "app.rb", "go.sum", "data/a.json", "data/nested/b.json", "data/.hidden", ".env", "store/db", "other.txt"} {
		put(t, dir, name, "initial")
	}
	c := &config.Config{Dir: dir, App: config.App{Command: []string{"ruby", "app.rb"}}, Snapshot: config.Snapshot{
		Setup: []config.Command{{"tool", "--file=setup.sql"}}, Seed: []config.Command{{"python", "seed.py"}}, Inputs: []string{"data/**/*.json", ".env", "store"},
	}}
	old := compute(t, c, filepath.Join(dir, "store"))
	want := map[string]bool{"seed.py": true, "setup.sql": true, "app.rb": true, "go.sum": true, "data/a.json": true, "data/nested/b.json": true, ".env": true}
	if len(old.Files) != len(want) {
		t.Fatalf("files: %v", old.Files)
	}
	for name := range want {
		if len(old.Files[name]) != 64 {
			t.Fatalf("missing hash for %s", name)
		}
	}
	put(t, dir, "seed.py", "changed")
	put(t, dir, "data/new.json", "new")
	if err := os.Remove(filepath.Join(dir, "setup.sql")); err != nil {
		t.Fatal(err)
	}
	changes := Compare(old, compute(t, c, filepath.Join(dir, "store")))
	expected := []Change{{"file", "data/new.json", "added"}, {"file", "seed.py", "changed"}, {"file", "setup.sql", "removed"}}
	if !reflect.DeepEqual(changes, expected) {
		t.Fatalf("changes: %#v", changes)
	}
}
func TestResolvedConfig(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, "seed.py", "seed")
	t.Setenv("SNAPSHOT_TEST_INPUT", "one")
	t.Setenv("DOPPEL_PORT", "1234")
	c := &config.Config{Dir: dir, Env: map[string]string{"VALUE": "${SNAPSHOT_TEST_INPUT}", "SCRIPT": "seed.py"}, App: config.App{Command: []string{"app"}, Env: map[string]string{"VALUE": "${VALUE}/app", "PORT": "${DOPPEL_PORT}"}}, Snapshot: config.Snapshot{Seed: []config.Command{{"python", "${SCRIPT}"}}}}
	old := compute(t, c)
	if old.Files["seed.py"] == "" {
		t.Fatal("expanded command file missing")
	}
	t.Setenv("DOPPEL_PORT", "9999")
	c.Name = "renamed"
	c.Run.Setup = []config.Command{{"different-run-setup"}}
	c.Scenarios = map[string]config.Scenario{"different": {Command: []string{"scenario"}}}
	c.Limits.MaxConcurrentRuns = 2
	c.Pool.Size = 3
	if changes := Compare(old, compute(t, c)); len(changes) != 0 {
		t.Fatalf("non-inputs changed: %v", changes)
	}
	t.Setenv("SNAPSHOT_TEST_INPUT", "two")
	changes := Compare(old, compute(t, c))
	if len(changes) != 2 || changes[0].Name != "app.env" || changes[1].Name != "env" {
		t.Fatalf("resolved env changes: %v", changes)
	}
}
func TestGlobsDoNotFollowDirectorySymlinks(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, "data/input.txt", "hello")
	symlink.Make(t, dir, filepath.Join(dir, "data", "loop"))
	c := &config.Config{Dir: dir, Snapshot: config.Snapshot{Inputs: []string{"**/*", "data/loop/**"}}}
	f := compute(t, c)
	if len(f.Files) != 1 || f.Files["data/input.txt"] == "" {
		t.Fatalf("files: %v", f.Files)
	}
}
func TestUnknownAndJSON(t *testing.T) {
	fresh := &Fingerprint{Version: Version, Config: map[string]string{}, Files: map[string]string{}}
	for _, old := range []*Fingerprint{nil, {Version: 999}, {Version: Version}} {
		if status, _ := Check(old, fresh); status != Unknown {
			t.Fatalf("legacy should be unknown: %s", status)
		}
	}
	if status, _ := Check(fresh, fresh); status != Fresh {
		t.Fatal(status)
	}
	for status, want := range map[Staleness]string{Fresh: "false", Stale: "true", Unknown: `"unknown"`} {
		b, err := json.Marshal(status)
		if err != nil || string(b) != want {
			t.Fatalf("%s: %s %v", status, b, err)
		}
		var round Staleness
		if err := json.Unmarshal(b, &round); err != nil || round != status {
			t.Fatalf("round trip %s: %s %v", status, round, err)
		}
	}
}

func TestSnapshotConfigSections(t *testing.T) {
	c := &config.Config{Dir: t.TempDir(), App: config.App{Command: []string{"server"}}}
	baseline := compute(t, c)
	for _, tc := range []struct {
		name string
		edit func(*config.Config)
	}{
		{"state", func(c *config.Config) { c.State.Database = "changed" }},
		{"snapshot.setup", func(c *config.Config) { c.Snapshot.Setup = []config.Command{{"migrate"}} }},
		{"snapshot.seed", func(c *config.Config) { c.Snapshot.Seed = []config.Command{{"seed"}} }},
		{"snapshot.inputs", func(c *config.Config) { c.Snapshot.Inputs = []string{"fixtures/*.json"} }},
		{"app.command", func(c *config.Config) { c.App.Command = []string{"another-server"} }},
		{"app.ready", func(c *config.Config) { c.App.Ready.Path = "/health" }},
		{"clock", func(c *config.Config) { c.Clock = "2026-01-05T09:00:00Z" }},
		{"seed", func(c *config.Config) { c.Seed = "changed" }},
		{"fakes", func(c *config.Config) { c.Fakes = config.Fakes{"stripe": &stripe.Config{WebhookPath: "/stripe"}} }},
		{"runtime", func(c *config.Config) { c.Runtime = &config.Runtime{Image: "local:changed"} }},
		{"files.dirs", func(c *config.Config) { c.Files.Dirs = []string{"uploads"} }},
		{"app.host", func(c *config.Config) { c.App.Host = "app.doppel.test" }},
		{"streams", func(c *config.Config) { c.Streams = "process" }},
		{"clock_step", func(c *config.Config) { c.ClockStep.Duration = time.Second }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed := *c
			tc.edit(&changed)
			diffs := Compare(baseline, compute(t, &changed))
			if len(diffs) != 1 || diffs[0].Name != tc.name || diffs[0].Kind != "config" {
				t.Fatalf("changes: %v", diffs)
			}
		})
	}
}

func TestCheckSchedulingPreservesSnapshot(t *testing.T) {
	c := &config.Config{
		Dir:       t.TempDir(),
		App:       config.App{Command: []string{"app"}},
		Scenarios: map[string]config.Scenario{"default": {Command: config.Command{"client"}}},
	}
	c.State.Type = "postgres"
	baseline := compute(t, c)
	c.App.StartWithState = true
	c.Run.SetupIsolated = true
	scenario := c.Scenarios["default"]
	scenario.StartEarly = true
	c.Scenarios["default"] = scenario
	if changes := Compare(baseline, compute(t, c)); len(changes) != 0 {
		t.Fatalf("run scheduling changed the snapshot fingerprint: %v", changes)
	}
}

func TestAppHostVariablesStaySymbolicOnlyWhenEnabled(t *testing.T) {
	c := &config.Config{Dir: t.TempDir(), App: config.App{Command: []string{"app"}},
		Env: map[string]string{"PUBLIC_URL": "${DOPPEL_APP_PUBLIC_URL}"}}
	t.Setenv("DOPPEL_APP_PUBLIC_URL", "http://first.test")
	old := compute(t, c)
	if _, ok := old.Config["app.host"]; ok {
		t.Fatal("absent app.host added a fingerprint section")
	}
	t.Setenv("DOPPEL_APP_PUBLIC_URL", "http://second.test")
	if len(Compare(old, compute(t, c))) != 1 {
		t.Fatal("without app.host, the variable must still be resolved as a user variable")
	}
	c.App.Host = "app.doppel.test"
	old = compute(t, c)
	t.Setenv("DOPPEL_APP_PUBLIC_URL", "http://third.test")
	if changes := Compare(old, compute(t, c)); len(changes) != 0 {
		t.Fatalf("generated URL changed the fingerprint: %v", changes)
	}
}

func TestUnreadableInputUsesMetadata(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, "tool", "#!/bin/sh\n")
	c := &config.Config{Dir: dir, Snapshot: config.Snapshot{Setup: []config.Command{{"./tool"}}}}
	file := filepath.Join(dir, "tool")
	if err := os.Chmod(file, 0o111); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(file, 0o755)
	if f, err := os.Open(file); err == nil {
		f.Close()
		t.Skip("this process can read files regardless of permissions")
	}
	old, warnings, err := Compute(c)
	if err != nil || old.Files["tool"] == "" || len(warnings) != 1 || !strings.Contains(warnings[0], "tool") {
		t.Fatalf("unreadable input: %v %v %v", old, warnings, err)
	}
	if status, _ := Check(old, compute(t, c)); status != Fresh {
		t.Fatalf("an unchanged unreadable input changed: %s", status)
	}
	if err := os.Chmod(file, 0o755); err != nil {
		t.Fatal(err)
	}
	put(t, dir, "tool", "#!/bin/sh\necho changed\n")
	if err := os.Chmod(file, 0o111); err != nil {
		t.Fatal(err)
	}
	if status, changes := Check(old, compute(t, c)); status != Stale || len(changes) != 1 || changes[0].Name != "tool" {
		t.Fatalf("a changed unreadable input: %s %v", status, changes)
	}
}

func TestFilesDirsSection(t *testing.T) {
	c := &config.Config{Dir: t.TempDir(), App: config.App{Command: []string{"server"}}}
	none := compute(t, c)
	if _, ok := none.Config["files.dirs"]; ok {
		t.Fatalf("no files.dirs, no section: %v", none.Config)
	}
	c.Files.Dirs = []string{"uploads"}
	uploads := compute(t, c)
	c.Files.Dirs = []string{"uploads", "exports/csv"}
	if changes := Compare(uploads, compute(t, c)); !reflect.DeepEqual(changes, []Change{{"config", "files.dirs", "changed"}}) {
		t.Fatalf("changes: %v", changes)
	}
	c.Env = map[string]string{"UPLOADS": "${DOPPEL_FILES_DIR}/uploads"}
	t.Setenv("DOPPEL_FILES_DIR", "/one")
	old := compute(t, c)
	t.Setenv("DOPPEL_FILES_DIR", "/two")
	if changes := Compare(old, compute(t, c)); len(changes) != 0 || !Generated(c, "DOPPEL_FILES_DIR") {
		t.Fatalf("DOPPEL_FILES_DIR must stay symbolic: %v", changes)
	}
}

func TestOnlyGeneratedVariablesStaySymbolic(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, "a.sql", "a")
	put(t, dir, "b.sql", "b")
	c := &config.Config{Dir: dir, App: config.App{Command: []string{"app"}}, Fakes: config.Fakes{"http": &httpfake.Config{"quotes": {URL: "https://quotes.example.test"}}},
		Snapshot: config.Snapshot{Setup: []config.Command{{"migrate", "${DOPPEL_FIXTURE}", "${DOPPEL_STATE_DIR}", "${DOPPEL_FAKE_QUOTES_URL}", "${HTTP_PROXY}"}}}}
	t.Setenv("DOPPEL_FIXTURE", "a.sql")
	t.Setenv("DOPPEL_STATE_DIR", "/one")
	t.Setenv("DOPPEL_FAKE_QUOTES_URL", "http://127.0.0.1:1")
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:2")
	old := compute(t, c)
	if old.Files["a.sql"] == "" || old.Files["b.sql"] != "" {
		t.Fatalf("the file a user variable names: %v", old.Files)
	}
	t.Setenv("DOPPEL_STATE_DIR", "/two")
	t.Setenv("DOPPEL_FAKE_QUOTES_URL", "http://127.0.0.1:3")
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:4")
	if changes := Compare(old, compute(t, c)); len(changes) != 0 {
		t.Fatalf("variables doppel generates changed the fingerprint: %v", changes)
	}
	t.Setenv("DOPPEL_FIXTURE", "b.sql")
	want := []Change{{"config", "snapshot.setup", "changed"}, {"file", "a.sql", "removed"}, {"file", "b.sql", "added"}}
	if changes := Compare(old, compute(t, c)); !reflect.DeepEqual(changes, want) {
		t.Fatalf("a user variable changed: %v", changes)
	}
	for _, k := range []string{"DOPPEL_PG_BIN", "DOPPEL_CLONE", "DOPPEL_FIXTURE", "DOPPEL_FAKE_OTHER_URL"} {
		if Generated(c, k) {
			t.Errorf("%s is the user's, not doppel's", k)
		}
	}
}

func TestStreamsSection(t *testing.T) {
	c := &config.Config{Dir: t.TempDir(), App: config.App{Command: []string{"server"}}}
	none := compute(t, c)
	c.Streams = "file"
	file := compute(t, c)
	if changes := Compare(none, file); !reflect.DeepEqual(changes, []Change{{"config", "streams", "added"}}) {
		t.Fatalf("a snapshot from before streams were split by file: %v", changes)
	}
	for _, other := range []string{"request", "process"} {
		c.Streams = other
		if changes := Compare(file, compute(t, c)); !reflect.DeepEqual(changes, []Change{{"config", "streams", "changed"}}) {
			t.Fatalf("%s: %v", other, changes)
		}
	}
}

func TestClockStepSection(t *testing.T) {
	c := &config.Config{Dir: t.TempDir(), App: config.App{Command: []string{"server"}}}
	none := compute(t, c)
	if _, ok := none.Config["clock_step"]; ok {
		t.Fatalf("no clock_step, no section: %v", none.Config)
	}
	c.ClockStep.Duration = time.Second
	second := compute(t, c)
	c.ClockStep.Duration = 500 * time.Millisecond
	if changes := Compare(second, compute(t, c)); !reflect.DeepEqual(changes, []Change{{"config", "clock_step", "changed"}}) {
		t.Fatalf("changes: %v", changes)
	}
	c.Env = map[string]string{"A": "${DOPPEL_CLOCK_BASE}", "B": "${DOPPEL_CLOCK_FILE}", "C": "${DOPPEL_CLOCK_STEP_MS}"}
	t.Setenv("DOPPEL_CLOCK_FILE", "/one")
	t.Setenv("DOPPEL_CLOCK_BASE", "2026-01-05T09:00:00Z")
	old := compute(t, c)
	t.Setenv("DOPPEL_CLOCK_FILE", "/two")
	t.Setenv("DOPPEL_CLOCK_BASE", "2026-01-05T09:12:00Z")
	if changes := Compare(old, compute(t, c)); len(changes) != 0 {
		t.Fatalf("clock variables must stay symbolic: %v", changes)
	}
}

func TestComputeBoundedEnforcesEntryAndFileSizeBudgets(t *testing.T) {
	dir := t.TempDir()
	for i := range 5 {
		put(t, dir, filepath.Join("data", string(rune('a'+i))+".txt"), "hello")
	}
	c := &config.Config{Dir: dir, Snapshot: config.Snapshot{Inputs: []string{"data/*.txt"}}}
	if _, _, err := ComputeBounded(c, &Budget{Entries: 3, PerDir: 100, TotalBytes: 1 << 20, MaxFileSize: 1 << 20}); !errors.Is(err, ErrBudgetExceeded) {
		t.Fatalf("entry limit err = %v, want ErrBudgetExceeded", err)
	}
	b := &Budget{Entries: 100, PerDir: 100, TotalBytes: 1 << 20, MaxFileSize: 1 << 20}
	fp, _, err := ComputeBounded(c, b)
	if err != nil {
		t.Fatalf("within budget failed: %v", err)
	}
	if len(fp.Files) != 5 || len(b.Files) != 5 || len(b.Dirs) < 2 {
		t.Fatalf("unexpected bounded result: files=%d tracked=%d dirs=%d", len(fp.Files), len(b.Files), len(b.Dirs))
	}

	literalCfg := &config.Config{Dir: dir, Snapshot: config.Snapshot{Inputs: []string{"a.txt", "b.txt", "c.txt", "d.txt", "e.txt"}}}
	for _, name := range literalCfg.Snapshot.Inputs {
		put(t, dir, name, "")
	}
	if _, _, err := ComputeBounded(literalCfg, &Budget{Entries: len(Lockfiles) + 2, PerDir: 100, TotalBytes: 1 << 20, MaxFileSize: 1 << 20}); !errors.Is(err, ErrBudgetExceeded) {
		t.Fatalf("literal inputs entry limit err = %v, want ErrBudgetExceeded", err)
	}

	cmdCfg := &config.Config{Dir: dir, Snapshot: config.Snapshot{Seed: []config.Command{{"tool", "a.txt", "b.txt", "c.txt"}}}}
	if _, _, err := ComputeBounded(cmdCfg, &Budget{Entries: 1, PerDir: 100, TotalBytes: 1 << 20, MaxFileSize: 1 << 20}); !errors.Is(err, ErrBudgetExceeded) {
		t.Fatalf("command arg probe limit err = %v, want ErrBudgetExceeded", err)
	}

	bigDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(bigDir, "big.bin"), make([]byte, 2048), 0o644); err != nil {
		t.Fatal(err)
	}
	bigCfg := &config.Config{Dir: bigDir, Snapshot: config.Snapshot{Inputs: []string{"*.bin"}}}
	if _, _, err := ComputeBounded(bigCfg, &Budget{Entries: 100, PerDir: 100, TotalBytes: 1 << 20, MaxFileSize: 1024}); !errors.Is(err, ErrBudgetExceeded) {
		t.Fatalf("max file size err = %v, want ErrBudgetExceeded", err)
	}
	if _, _, err := ComputeBounded(bigCfg, &Budget{Entries: 100, PerDir: 100, TotalBytes: 1024, MaxFileSize: 4096}); !errors.Is(err, ErrBudgetExceeded) {
		t.Fatalf("total bytes err = %v, want ErrBudgetExceeded", err)
	}

	symDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(symDir, "generated"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Run("dangling_symlink_probe", func(t *testing.T) {
		symlink.Make(t, filepath.Join(symDir, "generated", "seed.sql"), filepath.Join(symDir, "seed.sql"))
		symCfg := &config.Config{Dir: symDir, Snapshot: config.Snapshot{Inputs: []string{"seed.sql"}}}
		symBudget := &Budget{Entries: 100, PerDir: 100, TotalBytes: 1 << 20, MaxFileSize: 1 << 20}
		if _, _, err := ComputeBounded(symCfg, symBudget); err != nil {
			t.Fatalf("dangling symlink ComputeBounded = %v", err)
		}
		wantProbe := filepath.Join(symDir, "seed.sql")
		if len(symBudget.Probes) != 1 || symBudget.Probes[0] != wantProbe {
			t.Fatalf("Probes = %v, want [%s]", symBudget.Probes, wantProbe)
		}
	})
}

func TestAllConfigFieldsCoveredByFingerprintOrExcluded(t *testing.T) {
	c := &config.Config{
		Dir:       t.TempDir(),
		Runtime:   &config.Runtime{Image: "img", Env: []string{"KNOB"}},
		App:       config.App{Command: []string{"app"}, Host: "app.doppel.test"},
		Files:     config.Files{Dirs: []string{"out"}},
		Streams:   "file",
		ClockStep: config.Duration{Duration: time.Second},
	}
	secs := sections(c)
	excluded := map[string]bool{
		"name":                 true,
		"run":                  true,
		"scenarios":            true,
		"app.idle":             true,
		"app.start_with_state": true,
		"limits":               true,
		"pool":                 true,
	}
	checkStruct := func(prefix string, rt reflect.Type) {
		for i := range rt.NumField() {
			tag, _, _ := strings.Cut(rt.Field(i).Tag.Get("json"), ",")
			if tag == "" || tag == "-" {
				continue
			}
			key := tag
			if prefix != "" {
				key = prefix + "." + tag
			}
			if excluded[key] {
				continue
			}
			if prefix == "runtime" && secs["runtime"] != nil {
				continue
			}
			if _, ok := secs[key]; ok {
				continue
			}
			hasChild := false
			for secKey := range secs {
				if strings.HasPrefix(secKey, key+".") {
					hasChild = true
					break
				}
			}
			if !hasChild {
				t.Errorf("config field %q is neither included in sections() nor listed in excluded", key)
			}
		}
	}
	checkStruct("", reflect.TypeOf(config.Config{}))
	checkStruct("app", reflect.TypeOf(config.App{}))
	checkStruct("snapshot", reflect.TypeOf(config.Snapshot{}))
	checkStruct("files", reflect.TypeOf(config.Files{}))
	checkStruct("runtime", reflect.TypeOf(config.Runtime{}))
}
