package projectinit

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/config"
	"github.com/LynnfiniteOrg/doppel/internal/envvars"
)

func TestGeneratedPythonProbes(t *testing.T) {
	if _, err := exec.LookPath(pythonCommand()); err != nil && os.Getenv("CI") == "" {
		t.Skip(err)
	}
	for _, tc := range []struct {
		name      string
		files     map[string]string
		status    int
		wantError string
	}{
		{"Flask unauthorized", map[string]string{"requirements.txt": "Flask", "app.py": ""}, 401, ""},
		{"FastAPI missing root", map[string]string{"requirements.txt": "FastAPI", "main.py": ""}, 404, ""},
		{"Python server error", map[string]string{"app.py": ""}, 503, "request failed: 503"},
		{"Django bad host", map[string]string{"manage.py": `os.environ.setdefault("DJANGO_SETTINGS_MODULE", "demo.settings")`}, 400, "ALLOWED_HOSTS"},
		{"Django library missing route", map[string]string{"requirements.txt": "Django"}, 404, "scenario path"},
		{"Django server error", map[string]string{"requirements.txt": "Django", "manage.py": ""}, 500, "request failed: 500"},
		{"Django healthy", map[string]string{"requirements.txt": "Django", "manage.py": ""}, 200, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeTree(t, dir, tc.files)
			res, err := Run(Options{Dir: dir})
			if err != nil {
				t.Fatal(err)
			}
			cfg, err := config.Load(res.ConfigPath)
			if err != nil {
				t.Fatal(err)
			}
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				w.WriteHeader(tc.status)
			}))
			defer server.Close()
			run := func(args config.Command, wantError string) {
				t.Helper()
				cmd := exec.CommandContext(t.Context(), args[0], args[1:]...)
				cmd.Dir = dir
				cmd.Env = append(os.Environ(), envvars.AppURL+"="+server.URL, "no_proxy=*")
				out, err := cmd.CombinedOutput()
				if n := requests.Swap(0); n != 1 {
					t.Errorf("%v made %d requests, want 1", args, n)
				}
				if wantError == "" {
					if err != nil {
						t.Errorf("%v on HTTP %d: %v\n%s", args, tc.status, err, out)
					}
				} else if err == nil || !strings.Contains(string(out), wantError) || !strings.Contains(string(out), fmt.Sprint(tc.status)) {
					t.Errorf("%v on HTTP %d: expected failure mentioning %q, got %v\n%s", args, tc.status, wantError, err, out)
				}
			}
			seedError := ""
			if tc.status >= 500 {
				seedError = "seed probe failed"
			}
			run(cfg.Snapshot.Seed[0], seedError)
			run(cfg.Scenarios["default"].Command, tc.wantError)
		})
	}
}
