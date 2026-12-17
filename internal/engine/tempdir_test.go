package engine

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

func TestPrivateTemp(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	t.Setenv("TEMP", os.Getenv("TMPDIR"))
	t.Setenv("TMP", os.Getenv("TMPDIR"))
	callsPath := filepath.Join(t.TempDir(), "calls.jsonl")
	rec, err := record.Create(callsPath)
	if err != nil {
		t.Fatal(err)
	}
	vars := map[string]string{}
	remove, err := privateTemp(vars, rec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(remove)
	dir := vars["TMPDIR"]
	if dir == "" || vars["TEMP"] != dir || vars["TMP"] != dir || dir == os.Getenv("TMPDIR") {
		t.Fatalf("vars %v, inherited TMPDIR %q", vars, os.Getenv("TMPDIR"))
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		t.Fatalf("temp dir: %v", err)
	}

	other := map[string]string{}
	removeOther, err := privateTemp(other)
	if err != nil {
		t.Fatal(err)
	}
	if other["TMPDIR"] == dir || len(other["TMPDIR"]) != len(dir) {
		t.Fatalf("two runs got %q and %q: want different directories with paths of the same length", dir, other["TMPDIR"])
	}
	removeOther()

	p := testProject(t)
	env, _, err := p.env(p.Config, "app", vars)
	if err != nil {
		t.Fatal(err)
	}
	if m := envMap(env); m["TMPDIR"] != dir || m["TEMP"] != dir || m["TMP"] != dir {
		t.Fatalf("command env TMPDIR=%q TEMP=%q TMP=%q, want %q", m["TMPDIR"], m["TEMP"], m["TMP"], dir)
	}
	p.Config.Env = map[string]string{"TMP": "/configured"}
	env, _, err = p.env(p.Config, "app", vars)
	if err != nil {
		t.Fatal(err)
	}
	if m := envMap(env); m["TMP"] != "/configured" || m["TMPDIR"] != dir {
		t.Fatalf("a config's TMP should win: TMP=%q TMPDIR=%q", m["TMP"], m["TMPDIR"])
	}

	rec.Add(record.Call{Service: "app", Kind: record.Response, Path: "/x", Response: map[string]any{"file": filepath.Join(dir, "upload-1")}})
	rec.Close()
	calls, err := record.Load(callsPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := calls[0].Response.(map[string]any)["file"]; got != TempName+string(filepath.Separator)+"upload-1" {
		t.Fatalf("recorded path %q, want it named %s", got, TempName)
	}

	remove()
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("temp dir not removed: %v", err)
	}
}
