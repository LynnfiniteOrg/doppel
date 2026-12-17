package cli

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/testutil/symlink"
)

func TestContainerArgs(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "real")
	if err := os.MkdirAll(real, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(real, "expect.json")
	if err := os.WriteFile(file, []byte(`{"expect":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	symlink.Make(t, real, filepath.Join(dir, "link"))
	t.Chdir(dir)
	code, err := filepath.Abs("code")
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(file)
	if err != nil {
		t.Fatal(err)
	}
	abs, dirs, readOnly, err := containerPaths(map[string]string{"code": "code", "base": ""}, filepath.Join("link", "expect.json"))
	if err != nil {
		t.Fatal(err)
	}
	if abs["expect"] != resolved || !slices.Equal(readOnly, []string{resolved}) || !slices.Equal(dirs, []string{code}) || abs["base"] != "" {
		t.Fatalf("paths: abs %v dirs %v read-only %v", abs, dirs, readOnly)
	}
	for _, original := range [][]string{
		{"check", "--code", "code", "--expect=link/expect.json", "--json", "-base", "", "--keep", "--config", "x.json", "--store=s"},
		{"check", "-expect", "link/expect.json", "--code=code", "--json", "--keep", "-config=x.json", "-store", "s"},
	} {
		got := containerArgs(original, "/cfg/doppel.json", "/store", abs)
		want := []string{"check", "--json", "--keep", "--config", "/cfg/doppel.json", "--store", "/store", "--code", code, "--expect", resolved}
		if !slices.Equal(got, want) {
			t.Errorf("%q:\n got %q\nwant %q", original, got, want)
		}
	}
	if _, _, _, err := containerPaths(nil, filepath.Join(dir, "missing.json")); err == nil {
		t.Error("a missing expect file resolved")
	}
}
