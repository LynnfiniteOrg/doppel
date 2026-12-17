package projectinit

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/config"
)

func TestDjangoSettingsBeforeSourceLimit(t *testing.T) {
	for _, tc := range []struct {
		name, module, settings, key, value string
		testProject                        bool
	}{
		{"test project with asset tooling", "widgets.tests.settings", `
DATABASES = {
    "default": dj_database_url.config(default="sqlite://localhost/local.sqlite")
}
ALLOWED_HOSTS = ["localhost"]
`, "DATABASE_URL", "sqlite:///${DOPPEL_SQLITE_PATH}", true},
		{"optional postgres", "service.settings", `
DATABASES: Mapping[str, Any] = {
    "default": {
        # "ENGINE": "django.db.backends.postgresql",
        "ENGINE": "django.db.backends.sqlite3",
        "NAME": os.getenv("DB_NAME", BASE_DIR / "local.sqlite"),
    }
}
if os.getenv("DB") == "postgres":
    DATABASES = {"default": {"ENGINE": "django.db.backends.postgresql", "NAME": os.getenv("OTHER_NAME")}}
`, "DB_NAME", "${DOPPEL_SQLITE_PATH}", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			rel := strings.ReplaceAll(tc.module, ".", "/") + ".py"
			files := map[string]string{
				"manage.py":         fmt.Sprintf(`os.environ.setdefault("DJANGO_SETTINGS_MODULE", %q)`, tc.module),
				"requirements.txt":  "Django\npsycopg\n",
				"package.json":      `{"scripts":{"start":"node assets.js","migrate":"node migrate.js","seed":"node seed.js","scenario":"node scenario.js"}}`,
				"app.py":            "raise RuntimeError()",
				"other/settings.py": `DATABASES = {"default": {"ENGINE":"django.db.backends.postgresql"}}`,
				rel:                 tc.settings,
			}
			for i := range maxWalkFiles {
				files[fmt.Sprintf("assets/%03d.js", i)] = ""
			}
			writeTree(t, dir, files)
			res, err := Run(Options{Dir: dir, DryRun: true})
			if err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"doppel.json", "doppel-seed.py", "doppel-scenario.py", ".doppel"} {
				if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
					t.Fatalf("dry run touched %s", name)
				}
			}
			raw, err := json.Marshal(res.Config)
			if err != nil {
				t.Fatal(err)
			}
			cfg, err := config.Parse(raw, dir, "draft")
			if err != nil {
				t.Fatal(err)
			}
			if res.Detected.Runtime != "python" || res.Detected.PackageManager != "pip" || cfg.State.Type != "sqlite" || cfg.Env[tc.key] != tc.value || cfg.Env["DATABASE_PATH"] != "" || cfg.Env["OTHER_NAME"] != "" {
				t.Fatalf("wrong detection: %+v\n%s", res.Detected, raw)
			}
			if !slices.ContainsFunc(res.Detected.EnvVars, func(v DetectedEnvVar) bool {
				return v.Name == tc.key && v.WiredTo == "env."+tc.key && v.Source == rel
			}) {
				t.Fatalf("missing evidence: %+v", res.Detected.EnvVars)
			}
			py := pythonCommand()
			migration := []string{py, "manage.py", "migrate", "--noinput"}
			if tc.testProject {
				migration = []string{py, "-m", "django", "migrate", "--noinput", "--run-syncdb"}
				if cfg.Env["DJANGO_SETTINGS_MODULE"] != tc.module || !strings.Contains(strings.Join(res.ManualSteps, " "), "ALLOWED_HOSTS") {
					t.Fatalf("missing test project guidance: %+v", res)
				}
			}
			if !slices.Equal(cfg.App.Command, []string{py, "manage.py", "runserver", "127.0.0.1:${DOPPEL_PORT}", "--noreload"}) ||
				!slices.Equal(cfg.Snapshot.Setup[0], migration) || !slices.Equal(cfg.Run.Setup[0], migration) ||
				!slices.Equal(cfg.Snapshot.Seed[0], []string{py, "doppel-seed.py"}) ||
				!slices.Equal(cfg.Scenarios["default"].Command, []string{py, "doppel-scenario.py"}) {
				t.Fatalf("wrong commands: %s", raw)
			}
			warnings := strings.Join(res.Warnings, " ")
			if !strings.Contains(warnings, "package.json") || !strings.Contains(warnings, "stopped scanning") {
				t.Fatalf("missing ambiguity or scan limit: %s", warnings)
			}
		})
	}
}

func TestDjangoDefaultDB(t *testing.T) {
	for _, tc := range []struct {
		expr string
		want djangoDB
	}{
		{`{"ENGINE":"django.db.backends.sqlite3","NAME":os.environ["DATA_FILE"]}`, djangoDB{"sqlite", "DATA_FILE", false}},
		{`{"ENGINE":"django.db.backends.postgresql","NAME":os.getenv("DB_NAME")}`, djangoDB{backend: "postgres"}},
		{`dj_database_url.config(env="APP_DSN", default="postgresql://localhost/test")`, djangoDB{"postgres", "APP_DSN", true}},
		{`{"ENGINE":"django.db.backends.sqlite3","NAME":BASE_DIR / "app.db"}`, djangoDB{backend: "sqlite"}},
		{`get_database()`, djangoDB{}},
	} {
		got := djangoDefaultDB(`DATABASES = {"default": ` + tc.expr + `, "extra": {"NAME":os.getenv("IGNORE")}}`)
		if got != tc.want {
			t.Errorf("%s: got %+v, want %+v", tc.expr, got, tc.want)
		}
	}
}

func TestDjangoLibraryWithoutLauncher(t *testing.T) {
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{
		"pyproject.toml": `dependencies = ["Django>=5"]`,
		"package.json":   `{"scripts":{"build":"webpack"}}`,
		"seed.js":        "", "seed.py": "",
	})
	res, err := Run(Options{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(res.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(res.Warnings, " "), "DJANGO_SETTINGS_MODULE") ||
		!slices.Equal(cfg.Snapshot.Setup[0], []string{pythonCommand(), "seed.py"}) ||
		!strings.Contains(strings.Join(cfg.App.Command, " "), "-m django runserver") {
		t.Fatalf("expected a Django library with setup instructions: %+v", res)
	}
}

func TestDjangoFixedPathNeedsLocalSettings(t *testing.T) {
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{
		"manage.py":        `os.environ["DJANGO_SETTINGS_MODULE"] = "demo.settings"`,
		"demo/settings.py": `DATABASES = {"default":{"ENGINE":"django.db.backends.sqlite3","NAME":"local.db"}}`,
		"unrelated.py":     `other = os.getenv("DATABASE_URL")`,
		"requirements.txt": "Django\ndj-database-url\n",
	})
	res, err := Run(Options{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(res.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Env["DJANGO_SETTINGS_MODULE"] != "doppel_settings" || cfg.Env["DATABASE_URL"] != "" ||
		!strings.Contains(strings.Join(res.ManualSteps, " "), "DOPPEL_SQLITE_PATH") ||
		slices.Contains(cfg.App.Command, "manage.py") || slices.Contains(cfg.Snapshot.Setup[0], "manage.py") {
		t.Fatalf("fixed path must be overridden before migrations: %+v", res)
	}
}
