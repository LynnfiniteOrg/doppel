package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/envvars"
)

func TestWindowsShimScope(t *testing.T) {
	t.Setenv("doppel_internal_win32", "inherited")
	t.Setenv("doppel_windows_shim", "inherited")
	p := testProject(t)
	get := func(role string, vars map[string]string) string {
		t.Helper()
		args, env, err := p.command(p.Config, []string{"cl", "/FI${DOPPEL_WINDOWS_SHIM}"}, role, vars)
		if err != nil {
			t.Fatal(err)
		}
		header := filepath.Join(p.Store, "shims", "doppel.h")
		if args[1] != "/FI"+header {
			t.Fatalf("unexpected header argument: %v", args)
		}
		if _, err := os.Stat(header); err != nil {
			t.Fatal(err)
		}
		for _, kv := range env {
			key, value, _ := strings.Cut(kv, "=")
			if strings.EqualFold(key, "DOPPEL_INTERNAL_WIN32") {
				return value
			}
		}
		return ""
	}
	if get("setup/0", map[string]string{}) != "" || get("run/1/scenario", map[string]string{}) != "" {
		t.Fatal("native wrappers activated outside the app")
	}
	app := map[string]string{envvars.AppSocket: "private-pipe"}
	first := get("run/1/app", app)
	if first == "" || first == "inherited" || first != get("run/1/app", app) || first == get("run/2/app", app) {
		t.Fatalf("unexpected app settings %q", first)
	}
}
