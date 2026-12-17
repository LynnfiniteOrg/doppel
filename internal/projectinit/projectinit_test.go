package projectinit

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/config"
	"github.com/LynnfiniteOrg/doppel/internal/engine"
	"github.com/LynnfiniteOrg/doppel/internal/envvars"
	"github.com/LynnfiniteOrg/doppel/internal/fakes"
	"github.com/LynnfiniteOrg/doppel/internal/testutil/symlink"
)

func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for rel, content := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestInitNodePrismaPostgresAndSecretSafety(t *testing.T) {
	dir := t.TempDir()
	const secretVal = "sk_live_SUPER_SECRET_DO_NOT_LEAK_99999"
	writeTree(t, dir, map[string]string{
		"package.json": `{
  "name": "@acme/payments-api",
  "scripts": { "start": "node dist/server.js" },
  "dependencies": {
    "express": "^4.19.0",
    "@prisma/client": "^5.0.0",
    "stripe": "^16.0.0",
    "resend": "^3.0.0",
    "@aws-sdk/client-s3": "^3.0.0",
    "@sentry/node": "^8.0.0"
  }
}`,
		"package-lock.json":                        `{}`,
		"prisma/schema.prisma":                     "datasource db {\n  provider = \"postgresql\"\n  url = env(\"DATABASE_URL\")\n}\n",
		"prisma/migrations/001_init/migration.sql": "CREATE TABLE users (id TEXT PRIMARY KEY);\n",
		".env": "DATABASE_URL=postgres://prod:supersecret@db.internal/app\nSTRIPE_SECRET_KEY=" + secretVal + "\nJWT_SECRET=" + secretVal + "\n",
		"src/server.ts": `import express from "express";
const app = express();
app.get("/healthz", (_req, res) => res.json({ ok: true }));
app.post("/webhooks/stripe", (_req, res) => res.json({ received: true }));
const uploadDir = process.env.UPLOAD_DIR;
const apiBase = process.env.STRIPE_API_BASE;
`,
	})

	res, err := Run(Options{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Files) == 0 || res.Files[0].Action != "created" {
		t.Fatalf("expected created config in Files: %+v", res.Files)
	}
	if res.Detected.Runtime != "node" || res.Detected.Language != "typescript" || res.Detected.PackageManager != "npm" {
		t.Fatalf("detected runtime/lang/pm: %+v", res.Detected)
	}
	if !slices.Contains(res.Detected.Frameworks, "express") {
		t.Fatalf("expected express framework: %+v", res.Detected.Frameworks)
	}
	if res.Detected.ReadyPath != "/healthz" {
		t.Fatalf("expected /healthz ready path, got %q", res.Detected.ReadyPath)
	}
	if len(res.Detected.Databases) != 1 || res.Detected.Databases[0].Type != "postgres" || res.Detected.Databases[0].ORM != "prisma" {
		t.Fatalf("unexpected databases: %+v", res.Detected.Databases)
	}

	rawResult, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawResult), secretVal) || strings.Contains(string(rawResult), "prod:supersecret") {
		t.Fatalf("secret leaked in init result:\n%s", rawResult)
	}
	cfgBytes, err := os.ReadFile(filepath.Join(dir, "doppel.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(cfgBytes), secretVal) || strings.Contains(string(cfgBytes), "prod:supersecret") {
		t.Fatalf("secret leaked in doppel.json:\n%s", cfgBytes)
	}
	cfg, err := config.Load(filepath.Join(dir, "doppel.json"))
	if err != nil {
		t.Fatalf("generated doppel.json failed config.Load: %v\n%s", err, cfgBytes)
	}
	if cfg.State.Type != "postgres" || cfg.App.Ready.Path != "/healthz" {
		t.Fatalf("unexpected parsed config: %+v", cfg)
	}
	if cfg.Env["DATABASE_URL"] != "${"+envvars.DatabaseURL+"}" || cfg.Env["UPLOAD_DIR"] != "${"+envvars.FilesDir+"}/uploads" {
		t.Fatalf("unexpected env wiring: %+v", cfg.Env)
	}
	if cfg.Fakes["stripe"] == nil || cfg.Fakes["mail"] == nil || cfg.Fakes["s3"] == nil {
		t.Fatalf("expected stripe, mail, s3 fakes: %+v", cfg.Fakes)
	}
	if len(cfg.Run.Setup) != 1 || len(cfg.Snapshot.Setup) != 1 {
		t.Fatalf("expected prisma migration setup in snapshot and run: snap=%+v run=%+v", cfg.Snapshot.Setup, cfg.Run.Setup)
	}
	stepsJoined := strings.Join(res.ManualSteps, "\n")
	if !strings.Contains(stepsJoined, "sentry") || !strings.Contains(stepsJoined, "JWT_SECRET") {
		t.Fatalf("expected manual steps for sentry and JWT_SECRET: %s", stepsJoined)
	}
	if _, err := os.Stat(filepath.Join(dir, "doppel-seed.mjs")); err != nil {
		t.Fatalf("expected doppel-seed.mjs stub: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "doppel-scenario.mjs")); err != nil {
		t.Fatalf("expected doppel-scenario.mjs stub: %v", err)
	}
}

func TestInitNodeSQLiteExistingScripts(t *testing.T) {
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{
		"package.json": `{
  "name": "booking-mini",
  "scripts": {
    "start": "node --experimental-strip-types src/server.ts",
    "seed": "node --experimental-strip-types src/seed.ts",
    "scenario": "node --experimental-strip-types scenario.ts"
  },
  "dependencies": {
    "pg": "^8.0.0",
    "resend": "^6.0.0",
    "nodemailer": "^10.0.0"
  }
}`,
		"src/db.ts":     `import { DatabaseSync } from "node:sqlite"; const p = process.env.DATABASE_PATH;`,
		"src/server.ts": `const url = "/health"; const res = process.env.RESEND_API_KEY; const smtp = process.env.SMTP_HOST;`,
		"src/seed.ts":   `console.log("seeding sqlite");`,
		"scenario.ts":   `console.log("running scenario");`,
	})
	res, err := Run(Options{Dir: dir, DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Files) != 1 || res.Files[0].Action != "would_create" {
		t.Fatalf("existing seed/scenario should avoid stub generation: %+v", res.Files)
	}
	if res.Config["state"].(map[string]any)["type"] != "sqlite" {
		t.Fatalf("expected sqlite default when both sqlite and pg detected: %+v", res.Config["state"])
	}
	env := res.Config["env"].(map[string]string)
	if _, hasSMTP := env["SMTP_HOST"]; hasSMTP {
		t.Fatalf("should not wire SMTP_HOST when mail provider is resend: %+v", env)
	}
	if env["RESEND_API_KEY"] != "re_doppel" {
		t.Fatalf("expected RESEND_API_KEY wired: %+v", env)
	}
	snap := res.Config["snapshot"].(map[string]any)
	if snap["setup"] == nil {
		t.Fatalf("expected src/seed.ts in snapshot.setup: %+v", snap)
	}
}

func TestInitRailsWithPackageJSON(t *testing.T) {
	for _, tc := range []struct {
		name, pkg, entry, runtime, command string
	}{
		{"assets", `{"scripts":{"seed":"tsx seed.ts"},"devDependencies":{"tsx":"*"}}`, "", "ruby", "bundle exec rails server -b 127.0.0.1 -p ${DOPPEL_PORT}"},
		{"script", `{"scripts":{"start":"node api.js"}}`, "", "node", "node api.js"},
		{"entry", `{}`, "server.js", "node", "node server.js"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			files := map[string]string{
				"Gemfile":      "gem 'rails'\ngem 'sqlite3'\n",
				"bin/rails":    "",
				"package.json": tc.pkg,
				"yarn.lock":    "",
			}
			if tc.entry != "" {
				files[tc.entry] = ""
			}
			writeTree(t, dir, files)
			res, err := Run(Options{Dir: dir})
			if err != nil {
				t.Fatal(err)
			}
			cfg, err := config.Load(res.ConfigPath)
			if err != nil {
				t.Fatal(err)
			}
			if res.Detected.Runtime != tc.runtime || strings.Join(cfg.App.Command, " ") != tc.command {
				t.Fatalf("got runtime %q and command %q", res.Detected.Runtime, cfg.App.Command)
			}
			if tc.runtime == "ruby" && (res.Detected.Language != "ruby" || res.Detected.PackageManager != "bundler" ||
				cfg.Env["DATABASE_URL"] != "sqlite3:${DOPPEL_SQLITE_PATH}" ||
				len(cfg.Snapshot.Setup) != 2 ||
				!slices.Equal(cfg.Snapshot.Setup[0], []string{"bundle", "exec", "rails", "db:migrate"}) ||
				!slices.Equal(cfg.Snapshot.Setup[1], []string{"yarn", "run", "seed"}) ||
				!slices.Equal(cfg.Scenarios["default"].Command, []string{"ruby", "doppel-scenario.rb"})) {
				t.Fatalf("inconsistent Rails draft: %+v", res)
			}
		})
	}
}

func TestInitFrameworkSQLiteURLs(t *testing.T) {
	for _, tc := range []struct {
		name  string
		files map[string]string
		url   string
	}{
		{"rails", map[string]string{
			"Gemfile":   "gem 'rails'\ngem 'sqlite3'\ngem 'puma'\n",
			"bin/rails": "",
		}, "sqlite3:${DOPPEL_SQLITE_PATH}"},
		{"django", map[string]string{
			"requirements.txt": "Django\ndj-database-url\npsycopg\n",
			"manage.py":        "",
			"library/settings.py": `DATABASES = {"default": {"ENGINE": "django.db.backends.sqlite3"}}
if 'DATABASE_URL' in os.environ:
    DATABASES["default"] = dj_database_url.config()`,
		}, "sqlite:///${DOPPEL_SQLITE_PATH}"},
		{"django-postgres", map[string]string{
			"requirements.txt":    "Django\ndj-database-url\npsycopg\n",
			"manage.py":           "",
			"library/settings.py": `# "ENGINE": "django.db.backends.sqlite3"
DATABASES = {"default": dj_database_url.config()}`,
		}, "${DOPPEL_DATABASE_URL}"},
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
			if cfg.Env["DATABASE_URL"] != tc.url || cfg.Env["DATABASE_PATH"] != "" {
				t.Fatalf("expected DATABASE_URL=%s, got %v", tc.url, cfg.Env)
			}
		})
	}
}

func TestInitPythonGoAndUnknown(t *testing.T) {
	pyDir := t.TempDir()
	writeTree(t, pyDir, map[string]string{
		"requirements.txt": "fastapi==0.115.0\nuvicorn==0.30.0\nsqlalchemy==2.0.0\nalembic==1.13.0\npsycopg2-binary==2.9.9\nopenai==1.50.0\n",
		"alembic.ini":      "[alembic]\n",
		"main.py":          "import os\nDB = os.environ['DATABASE_URL']\nKEY = os.getenv('OPENAI_API_KEY')\nHEALTH = '/health'\n",
	})
	pyRes, err := Run(Options{Dir: pyDir})
	if err != nil {
		t.Fatal(err)
	}
	if pyRes.Detected.Runtime != "python" || !slices.Contains(pyRes.Detected.Frameworks, "fastapi") {
		t.Fatalf("unexpected python detection: %+v", pyRes.Detected)
	}
	if _, err := config.Load(filepath.Join(pyDir, "doppel.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(pyDir, "doppel-scenario.py")); err != nil {
		t.Fatalf("expected doppel-scenario.py: %v", err)
	}

	goDir := t.TempDir()
	writeTree(t, goDir, map[string]string{
		"go.mod":  "module example.com/svc\n\ngo 1.25.0\n\nrequire (\n\tgithub.com/gin-gonic/gin v1.10.0\n\tgithub.com/jackc/pgx/v5 v5.7.0\n\tgithub.com/slack-go/slack v0.15.0\n)\n",
		"main.go": "package main\nimport \"os\"\nfunc main() { _ = os.Getenv(\"SLACK_BOT_TOKEN\"); _ = \"/readyz\" }\n",
	})
	goRes, err := Run(Options{Dir: goDir})
	if err != nil {
		t.Fatal(err)
	}
	if goRes.Detected.Runtime != "go" || goRes.Detected.ReadyPath != "/readyz" {
		t.Fatalf("unexpected go detection: %+v", goRes.Detected)
	}
	if _, err := os.Stat(filepath.Join(goDir, "doppel", "seed", "main.go")); err != nil {
		t.Fatalf("expected doppel/seed/main.go: %v", err)
	}
	if _, err := os.Stat(filepath.Join(goDir, "doppel", "scenario", "main.go")); err != nil {
		t.Fatalf("expected doppel/scenario/main.go: %v", err)
	}
	if !strings.Contains(strings.Join(goRes.ManualSteps, "\n"), envvars.AppSocket) {
		t.Fatalf("expected Go socket manual step: %+v", goRes.ManualSteps)
	}

	emptyDir := t.TempDir()
	emptyRes, err := Run(Options{Dir: emptyDir})
	if err != nil {
		t.Fatal(err)
	}
	if emptyRes.Detected.Runtime != "unknown" {
		t.Fatalf("expected unknown runtime, got %q", emptyRes.Detected.Runtime)
	}
	if _, err := config.Load(filepath.Join(emptyDir, "doppel.json")); err != nil {
		t.Fatalf("empty dir fallback config must parse: %v", err)
	}
}

func TestInitSafeOverwriteDryRunAndSymlinkRefusal(t *testing.T) {
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{
		"package.json":    `{"name":"safe-app","scripts":{"start":"node server.js"}}`,
		"server.js":       `console.log("ok");`,
		"doppel-seed.mjs": "// custom seed\n",
	})

	dry, err := Run(Options{Dir: dir, DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if !dry.DryRun {
		t.Fatal("expected dry_run=true")
	}
	if _, err := os.Stat(filepath.Join(dir, "doppel.json")); !os.IsNotExist(err) {
		t.Fatal("dry-run must not write doppel.json")
	}
	if _, err := os.Stat(filepath.Join(dir, "doppel-scenario.mjs")); !os.IsNotExist(err) {
		t.Fatal("dry-run must not write stubs")
	}

	res, err := Run(Options{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Files) == 0 || res.Files[0].Action != "created" {
		t.Fatalf("expected created config in Files: %+v", res.Files)
	}
	seedData, err := os.ReadFile(filepath.Join(dir, "doppel-seed.mjs"))
	if err != nil || string(seedData) != "// custom seed\n" {
		t.Fatalf("existing stub must not be overwritten: %q %v", seedData, err)
	}
	cfg1, err := config.Load(filepath.Join(dir, "doppel.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(cfg1.Snapshot.Setup[0], []string{"node", "doppel-seed.mjs"}) {
		t.Fatalf("expected existing doppel-seed.mjs wired, got %+v", cfg1.Snapshot)
	}

	var initErr *engine.Error
	if _, err := Run(Options{Dir: dir}); !errors.As(err, &initErr) || initErr.Code != engine.ErrInitExists {
		t.Fatalf("expected ErrInitExists when doppel.json already exists, got %v", err)
	}

	dryExisting, err := Run(Options{Dir: dir, DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(dryExisting.Warnings) == 0 {
		t.Fatalf("expected dry-run warning when doppel.json exists: %+v", dryExisting)
	}

	if err := os.WriteFile(filepath.Join(dir, "doppel-scenario.mjs"), []byte("// edited scenario\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	forced, err := Run(Options{Dir: dir, Force: true})
	if err != nil {
		t.Fatal(err)
	}
	seedAfter, _ := os.ReadFile(filepath.Join(dir, "doppel-seed.mjs"))
	if string(seedAfter) != "// custom seed\n" {
		t.Fatalf("--force must preserve user-edited doppel-seed.mjs, got %q", seedAfter)
	}
	scenAfter, _ := os.ReadFile(filepath.Join(dir, "doppel-scenario.mjs"))
	if string(scenAfter) != "// edited scenario\n" {
		t.Fatalf("--force must preserve user-edited doppel-scenario.mjs, got %q", scenAfter)
	}
	if forced.Files[0].Action != "overwritten" {
		t.Fatalf("expected config overwritten: %+v", forced.Files)
	}

	t.Run("symlinks", func(t *testing.T) {
		symDir := t.TempDir()
		outside := filepath.Join(t.TempDir(), "outside.json")
		writeTree(t, symDir, map[string]string{"package.json": `{"name":"sym"}`})
		if err := os.WriteFile(outside, []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
		symlink.Make(t, outside, filepath.Join(symDir, "doppel.json"))
		if _, err := Run(Options{Dir: symDir, Force: true}); err == nil || !strings.Contains(err.Error(), "symbolic link") {
			t.Fatalf("expected symlink refusal, got %v", err)
		}

		goSymDir := t.TempDir()
		outsideDir := t.TempDir()
		writeTree(t, goSymDir, map[string]string{
			"go.mod":  "module example.com/gosym\ngo 1.25.0\n",
			"main.go": "package main\nfunc main() {}\n",
		})
		symlink.Make(t, outsideDir, filepath.Join(goSymDir, "doppel"))
		var symErr *engine.Error
		if _, err := Run(Options{Dir: goSymDir}); !errors.As(err, &symErr) || symErr.Code != engine.ErrUsage || !strings.Contains(err.Error(), "symbolic link") {
			t.Fatalf("expected ErrUsage symlink refusal for symlinked parent dir, got %v", err)
		}
		if _, err := os.Stat(filepath.Join(goSymDir, "doppel.json")); !os.IsNotExist(err) {
			t.Fatalf("doppel.json must not be left behind when stub preflight fails")
		}
		if _, err := os.Stat(filepath.Join(outsideDir, "seed", "main.go")); !os.IsNotExist(err) {
			t.Fatalf("must not write stubs through symlinked directory")
		}

		pkgSymDir := t.TempDir()
		outsidePkg := filepath.Join(t.TempDir(), "outside-pkg.json")
		if err := os.WriteFile(outsidePkg, []byte(`{"name":"leaked-pkg","scripts":{"secret-script":"echo SECRET_XYZ"}}`), 0o644); err != nil {
			t.Fatal(err)
		}
		symlink.Make(t, outsidePkg, filepath.Join(pkgSymDir, "package.json"))
		pkgSymRes, err := Run(Options{Dir: pkgSymDir, DryRun: true})
		if err != nil {
			t.Fatal(err)
		}
		if pkgSymRes.Detected.Name == "leaked-pkg" || strings.Contains(pkgSymRes.Detected.Scripts["secret-script"], "SECRET_XYZ") {
			t.Fatalf("symlinked package.json leaked outside content: %+v", pkgSymRes.Detected)
		}
	})

	stubDirCollision := t.TempDir()
	writeTree(t, stubDirCollision, map[string]string{"package.json": `{"name":"dir-collision"}`})
	if err := os.Mkdir(filepath.Join(stubDirCollision, "doppel-seed.mjs"), 0o755); err != nil {
		t.Fatal(err)
	}
	var dirErr *engine.Error
	if _, err := Run(Options{Dir: stubDirCollision}); !errors.As(err, &dirErr) || dirErr.Code != engine.ErrUsage {
		t.Fatalf("expected ErrUsage on stub directory collision, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(stubDirCollision, "doppel.json")); !os.IsNotExist(err) {
		t.Fatalf("doppel.json must not be created when stub preflight fails")
	}

	if _, err := Run(Options{Dir: dir, ConfigPath: filepath.Join(t.TempDir(), "elsewhere", "doppel.json"), DryRun: true}); err == nil {
		t.Fatalf("expected error for --config outside inspected directory")
	}

	nodeColl := t.TempDir()
	writeTree(t, nodeColl, map[string]string{"package.json": `{"name":"coll"}`})
	var collErr *engine.Error
	if _, err := Run(Options{Dir: nodeColl, ConfigPath: filepath.Join(nodeColl, "doppel-seed.mjs"), DryRun: true}); !errors.As(err, &collErr) || collErr.Code != engine.ErrUsage || !strings.Contains(err.Error(), "collides") {
		t.Fatalf("expected ErrUsage stub collision on fresh node dir, got %v", err)
	}
	writeTree(t, nodeColl, map[string]string{"doppel-seed.mjs": "// keep me\n"})
	if _, err := Run(Options{Dir: nodeColl, ConfigPath: filepath.Join(nodeColl, "doppel-seed.mjs"), Force: true}); !errors.As(err, &collErr) || collErr.Code != engine.ErrUsage || !strings.Contains(err.Error(), "collides") {
		t.Fatalf("expected ErrUsage collision against existing doppel-seed.mjs under --force, got %v", err)
	}
	seedKept, _ := os.ReadFile(filepath.Join(nodeColl, "doppel-seed.mjs"))
	if string(seedKept) != "// keep me\n" {
		t.Fatalf("colliding --config overwrote existing doppel-seed.mjs: %q", seedKept)
	}

	goAnc := t.TempDir()
	writeTree(t, goAnc, map[string]string{
		"go.mod":  "module example.com/anc\ngo 1.25.0\n",
		"main.go": "package main\nfunc main() {}\n",
	})
	if _, err := Run(Options{Dir: goAnc, ConfigPath: filepath.Join(goAnc, "doppel")}); !errors.As(err, &collErr) || collErr.Code != engine.ErrUsage || !strings.Contains(err.Error(), "collides") {
		t.Fatalf("expected ErrUsage ancestor collision for --config doppel on Go repo, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(goAnc, "doppel")); !os.IsNotExist(err) {
		t.Fatalf("colliding --config created doppel directory unexpectedly")
	}
}

func TestInitMultilineDotEnvAndScriptRedaction(t *testing.T) {
	dir := t.TempDir()
	hugeLine := "HUGE_VAL=" + strings.Repeat("A", 70000)
	bomEnv := "\xef\xbb\xbf" + strings.Join([]string{
		`PRIVATE_KEY="-----BEGIN PRIVATE KEY-----`,
		`MIIEvQIBADANBgkqhkiG9w0BAQEFAASC`,
		`BomSecretTail9xYz=`,
		`-----END PRIVATE KEY-----"`,
		`SINGLE_MULTI='line1`,
		`FAKE_INNER_KEY=should_not_appear`,
		`line3'`,
		`ESCAPED="abc\"`,
		`INNER_AFTER_ESC=nope`,
		`end"`,
		hugeLine,
		`AFTER_HUGE_LINE=present`,
	}, "\n") + "\n"
	writeTree(t, dir, map[string]string{
		"package.json": `{"name":"dotenv-test","scripts":{"start":"node server.js --api-key=sec123 DATABASE_URL=postgres://u:superpw@host/db"}}`,
		".env":         bomEnv,
		"server.js":    `console.log("ok");`,
	})

	res, err := Run(Options{Dir: dir, DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	for _, forbidden := range []string{"BomSecretTail9xYz", "FAKE_INNER_KEY", "INNER_AFTER_ESC", "sec123", "superpw", strings.Repeat("A", 100)} {
		if strings.Contains(s, forbidden) {
			t.Fatalf("init leaked %q in output:\n%s", forbidden, s)
		}
	}
	var names []string
	for _, ev := range res.Detected.EnvVars {
		names = append(names, ev.Name)
	}
	for _, want := range []string{"PRIVATE_KEY", "SINGLE_MULTI", "ESCAPED", "HUGE_VAL", "AFTER_HUGE_LINE"} {
		if !slices.Contains(names, want) {
			t.Fatalf("missing expected env var %q in %v", want, names)
		}
	}
	if !strings.Contains(res.Detected.Scripts["start"], "--api-key=<redacted>") || !strings.Contains(res.Detected.Scripts["start"], "postgres://u:<redacted>@host/db") {
		t.Fatalf("expected redacted script credentials, got %q", res.Detected.Scripts["start"])
	}
	appCfg, _ := res.Config["app"].(map[string]any)
	appCmd, _ := appCfg["command"].([]string)
	if !slices.Equal(appCmd, []string{"npm", "run", "start"}) {
		t.Fatalf("script with credentials must fall back to npm run start, got %v", appCmd)
	}
}

func TestInitWalkCapRootFirstGoRerunAndRawSeed(t *testing.T) {
	assetsDir := t.TempDir()
	files := map[string]string{
		"package.json": `{
  "name": "many-assets",
  "scripts": {
    "start": "node server.js",
    "seed": "tsx scripts/seed.ts"
  }
}`,
		"server.js":       `const db = process.env.DATABASE_PATH; const route = "/healthz";`,
		"scripts/seed.ts": `const u = process.env.APP_URL; fetch(u + "/seed");`,
	}
	for i := range 315 {
		files[fmt.Sprintf("assets/item-%03d.png", i)] = "png"
	}
	writeTree(t, assetsDir, files)
	res, err := Run(Options{Dir: assetsDir, DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.Detected.ReadyPath != "/healthz" {
		t.Fatalf("ReadyPath = %q, want /healthz despite 315 non-source asset files", res.Detected.ReadyPath)
	}
	if len(res.Warnings) != 0 {
		t.Fatalf("unexpected warnings on non-source assets: %+v", res.Warnings)
	}
	snap, _ := res.Config["snapshot"].(map[string]any)
	if snap == nil || snap["seed"] == nil {
		t.Fatalf("expected raw script tsx scripts/seed.ts in snapshot.seed, got %+v", res.Config["snapshot"])
	}

	manySrcDir := t.TempDir()
	srcFiles := map[string]string{
		"package.json": `{"name":"many-src","scripts":{"start":"node server.js"}}`,
		"server.js":    `const route = "/readyz";`,
	}
	for i := range 310 {
		srcFiles[fmt.Sprintf("src/f-%03d.js", i)] = "export const x = 1;\n"
	}
	writeTree(t, manySrcDir, srcFiles)
	srcRes, err := Run(Options{Dir: manySrcDir, DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if srcRes.Detected.ReadyPath != "/readyz" {
		t.Fatalf("root server.js missed before cap: ReadyPath=%q", srcRes.Detected.ReadyPath)
	}
	if !strings.Contains(strings.Join(srcRes.Warnings, "\n"), "300") {
		t.Fatalf("expected cap warning when >300 source files, got %+v", srcRes.Warnings)
	}

	goDir := t.TempDir()
	writeTree(t, goDir, map[string]string{
		"go.mod":                "module example.com/app\ngo 1.25.0\nrequire github.com/jackc/pgx/v5 v5.7.0\n",
		"main.go":               "package main\nfunc main() {}\n",
		"examples/demo/main.go": "package main\nfunc main() {}\n",
	})
	firstGo, err := Run(Options{Dir: goDir})
	if err != nil {
		t.Fatal(err)
	}
	appCfg := firstGo.Config["app"].(map[string]any)
	if !slices.Equal(appCfg["command"].([]string), []string{"go", "run", "."}) {
		t.Fatalf("first go run app.command = %v, want [go run .]", appCfg["command"])
	}
	secondGo, err := Run(Options{Dir: goDir, Force: true})
	if err != nil {
		t.Fatal(err)
	}
	appCfg2 := secondGo.Config["app"].(map[string]any)
	if !slices.Equal(appCfg2["command"].([]string), []string{"go", "run", "."}) {
		t.Fatalf("re-run with --force hijacked app.command: %v", appCfg2["command"])
	}
	goSnap2, _ := secondGo.Config["snapshot"].(map[string]any)
	goSeed2, _ := goSnap2["seed"].([][]string)
	if goSnap2["setup"] != nil || len(goSeed2) != 1 || !slices.Equal(goSeed2[0], []string{"go", "run", "./doppel/seed"}) {
		t.Fatalf("re-run moved Go seed out of snapshot.seed: %+v", secondGo.Config["snapshot"])
	}
	if len(secondGo.Detected.Databases) == 0 || secondGo.Detected.Databases[0].Type != "postgres" {
		t.Fatalf("single-line go.mod require missed postgres: %+v", secondGo.Detected.Databases)
	}

	mixedDir := t.TempDir()
	writeTree(t, mixedDir, map[string]string{
		"package.json": `{"name":"mixed-node"}`,
		"app.py":       `print("py app")`,
		"seed.py":      `print("py seed")`,
		"scenario.py":  `print("py scen")`,
	})
	mixedRes, err := Run(Options{Dir: mixedDir, DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	rawMixed, _ := json.Marshal(mixedRes.Config)
	if strings.Contains(string(rawMixed), ".py") {
		t.Fatalf("node repo wired python scripts:\n%s", rawMixed)
	}

	shDir := t.TempDir()
	writeTree(t, shDir, map[string]string{
		"doppel-seed.sh":     "#!/bin/sh\necho $" + envvars.AppURL + "\n",
		"doppel-scenario.sh": "#!/bin/sh\necho custom-sh\n",
	})
	if _, err := Run(Options{Dir: shDir}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(shDir, "doppel-scenario.sh"), []byte("#!/bin/sh\necho edited\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	shRes2, err := Run(Options{Dir: shDir, Force: true})
	if err != nil {
		t.Fatal(err)
	}
	shBody, _ := os.ReadFile(filepath.Join(shDir, "doppel-scenario.sh"))
	if string(shBody) != "#!/bin/sh\necho edited\n" {
		t.Fatalf("existing doppel-scenario.sh was overwritten: %q", shBody)
	}
	shSnap, _ := shRes2.Config["snapshot"].(map[string]any)
	if shSnap == nil || shSnap["seed"] == nil {
		t.Fatalf("existing doppel-seed.sh missed in snapshot.seed: %+v", shRes2.Config["snapshot"])
	}
}

func TestInitFakeVarPlaceholdersMatchRegistry(t *testing.T) {
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{
		"package.json": `{
  "name": "all-fakes",
  "scripts": { "start": "node server.js" },
  "dependencies": {
    "stripe": "1.0.0",
    "resend": "1.0.0",
    "@sendgrid/mail": "1.0.0",
    "mailgun.js": "1.0.0",
    "postmark": "1.0.0",
    "@aws-sdk/client-ses": "1.0.0",
    "twilio": "1.0.0",
    "@aws-sdk/client-s3": "1.0.0",
    "openai": "1.0.0",
    "@anthropic-ai/sdk": "1.0.0",
    "@paypal/checkout-server-sdk": "1.0.0",
    "@paddle/paddle-node-sdk": "1.0.0",
    "@slack/web-api": "1.0.0",
    "@upstash/redis": "1.0.0",
    "firebase-admin": "1.0.0",
    "web-push": "1.0.0",
    "@googleapis/calendar": "1.0.0",
    "@octokit/rest": "1.0.0",
    "openid-client": "1.0.0"
  }
}`,
		".env": strings.Join([]string{
			"PORT=3000",
			"PUBLIC_URL=http://localhost:3000",
			"DATABASE_PATH=./app.db",
			"UPLOAD_DIR=./uploads",
			"STRIPE_API_BASE=",
			"STRIPE_WEBHOOK_SECRET=",
			"RESEND_BASE_URL=",
			"MAILGUN_WEBHOOK_SIGNING_KEY=",
			"TWILIO_API_BASE=",
			"TWILIO_AUTH_TOKEN=",
			"S3_ENDPOINT=",
			"OPENAI_BASE_URL=",
			"OPENAI_API_KEY=",
			"ANTHROPIC_BASE_URL=",
			"ANTHROPIC_API_KEY=",
			"PAYPAL_API_BASE=",
			"PADDLE_API_BASE=",
			"PADDLE_WEBHOOK_SECRET=",
			"SLACK_API_URL=",
			"SLACK_BOT_TOKEN=",
			"SLACK_WEBHOOK_URL=",
			"UPSTASH_REDIS_REST_URL=",
			"UPSTASH_REDIS_REST_TOKEN=",
			"QSTASH_TOKEN=",
			"QSTASH_CURRENT_SIGNING_KEY=",
			"QSTASH_NEXT_SIGNING_KEY=",
			"RECAPTCHA_SECRET_KEY=",
			"FIREBASE_PROJECT_ID=",
			"GOOGLE_APPLICATION_CREDENTIALS=",
			"GOOGLE_CLOUD_PROJECT=",
			"GITHUB_API_URL=",
			"OIDC_ISSUER=",
		}, "\n") + "\n",
	})

	res, err := Run(Options{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Files) == 0 || res.Files[0].Action != "created" {
		t.Fatalf("expected created config in Files: %+v", res.Files)
	}
	cfg, err := config.Load(filepath.Join(dir, "doppel.json"))
	if err != nil {
		t.Fatal(err)
	}
	placeholder := regexp.MustCompile(`\$\{(DOPPEL_[A-Z0-9_]+)\}`)
	rawCfg, _ := json.Marshal(res.Config)
	matches := placeholder.FindAllStringSubmatch(string(rawCfg), -1)
	if len(matches) == 0 {
		t.Fatal("expected DOPPEL_* placeholders in generated config")
	}
	for _, m := range matches {
		varName := m[1]
		if strings.HasPrefix(varName, "DOPPEL_FAKE_") {
			if !fakes.Generated(cfg.Fakes, varName) {
				t.Errorf("emitted fake var %s is not registered in fakes.Generated", varName)
			}
		} else if !envvars.IsGenerated(nil, varName) {
			t.Errorf("emitted var %s is not registered in envvars.IsGenerated", varName)
		}
	}

	smtpDir := t.TempDir()
	writeTree(t, smtpDir, map[string]string{
		"package.json": `{"name":"smtp-app","dependencies":{"nodemailer":"^6.0.0"}}`,
		".env":         "SMTP_HOST=localhost\nSMTP_PORT=1025\n",
	})
	smtpRes, err := Run(Options{Dir: smtpDir})
	if err != nil {
		t.Fatal(err)
	}
	smtpCfg, err := config.Load(filepath.Join(smtpDir, "doppel.json"))
	if err != nil {
		t.Fatal(err)
	}
	rawSMTP, _ := json.Marshal(smtpRes.Config)
	for _, m := range placeholder.FindAllStringSubmatch(string(rawSMTP), -1) {
		if strings.HasPrefix(m[1], "DOPPEL_FAKE_") && !fakes.Generated(smtpCfg.Fakes, m[1]) {
			t.Errorf("emitted smtp var %s not registered in fakes.Generated", m[1])
		}
	}
}

func TestInitRound3EdgeCases(t *testing.T) {
	dotEnv := "\xef\xbb\xbf" + strings.Join([]string{
		`TLS.PRIVATE-KEY="-----BEGIN PRIVATE KEY-----`,
		`Base64LineEndingInEq=`,
		`-----END PRIVATE KEY-----"`,
		`123_INVALID="line1`,
		`BAD_INNER_LEAK=`,
		`line2"`,
	}, "\n") + "\n"
	secDir := t.TempDir()
	writeTree(t, secDir, map[string]string{
		"package.json": `{
  "name": "sec-edge",
  "scripts": {
    "start": "node server.js --token=tok_eq_1 --password pw_space_2",
    "migrate": "psql POSTGRES://u:pg_upper_pw@host/db -c 'select 1'",
    "seed": "redis-cli -u redis://:redis_pw_3@localhost:6379",
    "extra": "TOKEN=tok_bare_4 curl -H 'Authorization: Bearer hdr_tok_5' https://x.test --api-key api_space_6"
  }
}`,
		".env":      dotEnv,
		"server.js": `console.log("ok");`,
	})
	secRes, err := Run(Options{Dir: secDir, DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	rawSec, err := json.Marshal(secRes)
	if err != nil {
		t.Fatal(err)
	}
	rawSecStr := string(rawSec)
	for _, forbidden := range []string{"Base64LineEndingInEq", "BAD_INNER_LEAK", "tok_eq_1", "pw_space_2", "pg_upper_pw", "redis_pw_3", "tok_bare_4", "hdr_tok_5", "api_space_6"} {
		if strings.Contains(rawSecStr, forbidden) {
			t.Fatalf("leaked secret token %q:\n%s", forbidden, rawSecStr)
		}
	}
	if !strings.Contains(secRes.Detected.Scripts["start"], "--token=<redacted>") || !strings.Contains(secRes.Detected.Scripts["start"], "--password <redacted>") {
		t.Fatalf("missing flag redaction in start script: %q", secRes.Detected.Scripts["start"])
	}
	if !strings.Contains(secRes.Detected.Scripts["migrate"], "POSTGRES://u:<redacted>@host/db") || !strings.Contains(secRes.Detected.Scripts["seed"], "redis://:<redacted>@localhost:6379") {
		t.Fatalf("missing URL redaction in scripts: %+v", secRes.Detected.Scripts)
	}
	secApp, _ := secRes.Config["app"].(map[string]any)
	if !slices.Equal(secApp["command"].([]string), []string{"npm", "run", "start"}) {
		t.Fatalf("expected script fallback when inline secrets redacted, got %v", secApp["command"])
	}

	benignDir := t.TempDir()
	writeTree(t, benignDir, map[string]string{
		"package.json": `{"name":"benign","scripts":{"start":"node server.js --port 3000"}}`,
		"server.js":    `console.log("ok");`,
	})
	benignRes, err := Run(Options{Dir: benignDir, DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	benignApp := benignRes.Config["app"].(map[string]any)
	if !slices.Equal(benignApp["command"].([]string), []string{"node", "server.js", "--port", "3000"}) {
		t.Fatalf("benign node flags should stay direct command, got %v", benignApp["command"])
	}

	jsOnlyDir := t.TempDir()
	writeTree(t, jsOnlyDir, map[string]string{"index.js": `console.log("hi");`})
	jsOnlyRes, err := Run(Options{Dir: jsOnlyDir, DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	jsApp := jsOnlyRes.Config["app"].(map[string]any)
	if !slices.Equal(jsApp["command"].([]string), []string{"node", "index.js"}) {
		t.Fatalf("manifest-less index.js command = %v, want [node index.js]", jsApp["command"])
	}
	if !strings.Contains(strings.Join(jsOnlyRes.ManualSteps, "\n"), "Verify app.command") {
		t.Fatalf("expected Verify app.command manual step for manifest-less index.js: %+v", jsOnlyRes.ManualSteps)
	}

	pyOnlyDir := t.TempDir()
	writeTree(t, pyOnlyDir, map[string]string{"app.py": `print("hi")`})
	pyOnlyRes, err := Run(Options{Dir: pyOnlyDir, DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	pyApp := pyOnlyRes.Config["app"].(map[string]any)
	if !slices.Equal(pyApp["command"].([]string), []string{pythonCommand(), "app.py"}) {
		t.Fatalf("manifest-less app.py command = %v, want Python running app.py", pyApp["command"])
	}
	if !strings.Contains(strings.Join(pyOnlyRes.ManualSteps, "\n"), "Verify app.command") {
		t.Fatalf("expected Verify app.command manual step for manifest-less app.py: %+v", pyOnlyRes.ManualSteps)
	}

	goIdemDir := t.TempDir()
	writeTree(t, goIdemDir, map[string]string{
		"go.mod":  "module example.com/idem\ngo 1.25.0\n",
		"main.go": "package main\nfunc main() {}\n",
	})
	if _, err := Run(Options{Dir: goIdemDir}); err != nil {
		t.Fatal(err)
	}
	cfg1, _ := os.ReadFile(filepath.Join(goIdemDir, "doppel.json"))
	reRun, err := Run(Options{Dir: goIdemDir, Force: true})
	if err != nil {
		t.Fatal(err)
	}
	cfg2, _ := os.ReadFile(filepath.Join(goIdemDir, "doppel.json"))
	if string(cfg1) != string(cfg2) {
		t.Fatalf("go init --force changed doppel.json:\n--- first ---\n%s\n--- second ---\n%s", cfg1, cfg2)
	}
	for _, ev := range reRun.Detected.EnvVars {
		if ev.Name == "APP_URL" || ev.Name == envvars.AppURL {
			t.Fatalf("init --force picked up env var %q from its own stubs: %+v", ev.Name, ev)
		}
	}

	if !pathsCollideForOS("DOPPEL-SEED.MJS", "doppel-seed.mjs", "darwin") {
		t.Fatal("expected darwin case-insensitive collision")
	}
	if !pathsCollideForOS("doppel-seed.mjs.", "doppel-seed.mjs", "windows") {
		t.Fatal("expected windows trailing-dot collision")
	}

	protDir := t.TempDir()
	writeTree(t, protDir, map[string]string{
		"package.json": `{"name":"prot","scripts":{"start":"node run.mjs"}}`,
		"run.mjs":      `console.log("run");`,
	})
	var usageErr *engine.Error
	if _, err := Run(Options{Dir: protDir, ConfigPath: filepath.Join(protDir, "package.json"), Force: true}); !errors.As(err, &usageErr) || usageErr.Code != engine.ErrUsage {
		t.Fatalf("expected ErrUsage on --config package.json --force, got %v", err)
	}
	if _, err := Run(Options{Dir: protDir, ConfigPath: filepath.Join(protDir, "run.mjs"), Force: true}); !errors.As(err, &usageErr) || usageErr.Code != engine.ErrUsage {
		t.Fatalf("expected ErrUsage on --config run.mjs --force, got %v", err)
	}
	if runtime.GOOS == "windows" {
		if _, err := Run(Options{Dir: protDir, ConfigPath: filepath.Join(protDir, "doppel-seed.mjs."), Force: true}); !errors.As(err, &usageErr) || usageErr.Code != engine.ErrUsage {
			t.Fatalf("expected ErrUsage on windows trailing-dot stub alias, got %v", err)
		}
	}

	linkParent := t.TempDir()
	realTarget := filepath.Join(linkParent, "target")
	if err := os.MkdirAll(realTarget, 0o755); err != nil {
		t.Fatal(err)
	}
	rootLink := filepath.Join(linkParent, "root-link")
	if err := linkDir(t, realTarget, rootLink); err != nil {
		t.Fatalf("linkDir: %v", err)
	}
	if _, err := Run(Options{Dir: rootLink}); !errors.As(err, &usageErr) || usageErr.Code != engine.ErrUsage {
		t.Fatalf("expected ErrUsage when dir is a symlink/junction, got %v", err)
	}
	if entries, rerr := os.ReadDir(realTarget); rerr != nil || len(entries) != 0 {
		t.Fatalf("symlink/junction target modified: entries=%v err=%v", entries, rerr)
	}

	customDir := t.TempDir()
	writeTree(t, customDir, map[string]string{
		"package.json": `{"name":"stripe-custom","dependencies":{"stripe":"^16.0.0"}}`,
		"server.js":    `console.log("ok");`,
	})
	customRes, err := Run(Options{Dir: customDir, ConfigPath: filepath.Join(customDir, "doppel.custom.json"), DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	allSteps := strings.Join(customRes.ManualSteps, "\n")
	if !strings.Contains(allSteps, "webhook_path in doppel.custom.json") || !strings.Contains(allSteps, "--config doppel.custom.json") {
		t.Fatalf("expected custom config filename in manual steps:\n%s", allSteps)
	}
}

func TestInitRound4EdgeCases(t *testing.T) {
	secDir := t.TempDir()
	writeTree(t, secDir, map[string]string{
		"package.json": `{
  "name": "sec-r4",
  "scripts": {
    "start": "node server.js --url https://localhost/?token=review-value",
    "migrate": "migrate-tool --endpoint=https://db.test/init?sig=mig_sig_1",
    "esc": "node app.js API_KEY=\"abc\\\"tail_secret\" --port 3000",
    "compact": "FOO=1;TOKEN=sep_tok_1 node server.js --auth-only KEY=x;node s.js",
    "tools": "curl -u admin:curl_pw_2 -H 'X-Api-Key: hdr_xkey_3' https://ghp_1234567890abcdef1234@github.com && redis-cli -a rpass_4 && mysql -pmpass_5 && postgres://u:p@ss@host/db",
    "keycloak": "node app.js KEYCLOAK_URL=http://localhost:8080"
  }
}`,
		"server.js": `console.log("ok");`,
	})
	secRes, err := Run(Options{Dir: secDir, DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	rawSec, err := json.Marshal(secRes)
	if err != nil {
		t.Fatal(err)
	}
	rawSecStr := string(rawSec)
	for _, forbidden := range []string{
		"review-value", "mig_sig_1", "tail_secret", "sep_tok_1",
		"curl_pw_2", "hdr_xkey_3", "ghp_1234567890abcdef1234",
		"rpass_4", "mpass_5", "p@ss",
	} {
		if strings.Contains(rawSecStr, forbidden) {
			t.Fatalf("leaked credential fragment %q:\n%s", forbidden, rawSecStr)
		}
	}
	if !strings.Contains(secRes.Detected.Scripts["keycloak"], "KEYCLOAK_URL=http://localhost:8080") {
		t.Fatalf("over-redacted benign KEYCLOAK_URL: %q", secRes.Detected.Scripts["keycloak"])
	}
	if !strings.Contains(secRes.Detected.Scripts["compact"], "KEY=<redacted>;node s.js") {
		t.Fatalf("semicolon command separator corrupted in script redaction: %q", secRes.Detected.Scripts["compact"])
	}
	secApp := secRes.Config["app"].(map[string]any)
	if !slices.Equal(secApp["command"].([]string), []string{"npm", "run", "start"}) {
		t.Fatalf("app.command with URL query token must fall back to npm run start, got %v", secApp["command"])
	}
	secSnap := secRes.Config["snapshot"].(map[string]any)
	secSetup := secSnap["setup"].([][]string)
	if len(secSetup) == 0 || !slices.Equal(secSetup[0], []string{"npm", "run", "migrate"}) {
		t.Fatalf("snapshot.setup with URL query token must fall back to npm run migrate, got %+v", secSnap)
	}

	owDir := t.TempDir()
	writeTree(t, owDir, map[string]string{
		".git":          "gitdir: /some/parent/.git/worktrees/branch\n",
		"package.json":  `{"name":"ow","scripts":{"start":"node app.js","other":"node worker.js --config settings.json"}}`,
		"app.js":        `console.log("app");`,
		"worker.js":     `console.log("worker");`,
		"settings.json": `{"feature":true}` + "\n",
		"README.md":     "# Project Readme\n",
	})
	var usageErr *engine.Error
	for _, target := range []string{".git", "settings.json", "README.md"} {
		for _, dry := range []bool{true, false} {
			if _, err := Run(Options{Dir: owDir, ConfigPath: filepath.Join(owDir, target), DryRun: dry, Force: true}); !errors.As(err, &usageErr) || usageErr.Code != engine.ErrUsage {
				t.Fatalf("expected ErrUsage overwriting %q (dryRun=%v) with --force, got %v", target, dry, err)
			}
		}
	}
	if b, _ := os.ReadFile(filepath.Join(owDir, ".git")); string(b) != "gitdir: /some/parent/.git/worktrees/branch\n" {
		t.Fatalf(".git file mutated: %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(owDir, "settings.json")); string(b) != "{\"feature\":true}\n" {
		t.Fatalf("settings.json mutated: %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(owDir, "README.md")); string(b) != "# Project Readme\n" {
		t.Fatalf("README.md mutated: %q", b)
	}

	capDir := t.TempDir()
	capFiles := map[string]string{
		"server.mjs": `const port = process.env.HTTP_PORT; const health = "/healthz";`,
	}
	for i := range 299 {
		capFiles[fmt.Sprintf("src/a-%03d.js", i)] = "export const n = 1;\n"
	}
	writeTree(t, capDir, capFiles)
	firstCap, err := Run(Options{Dir: capDir})
	if err != nil {
		t.Fatal(err)
	}
	if firstCap.Detected.ReadyPath != "/healthz" {
		t.Fatalf("firstCap ReadyPath = %q, want /healthz", firstCap.Detected.ReadyPath)
	}
	capCfg1, _ := os.ReadFile(filepath.Join(capDir, "doppel.json"))
	secondCap, err := Run(Options{Dir: capDir, Force: true})
	if err != nil {
		t.Fatal(err)
	}
	if secondCap.Detected.ReadyPath != "/healthz" {
		t.Fatalf("secondCap ReadyPath = %q, want /healthz", secondCap.Detected.ReadyPath)
	}
	capCfg2, _ := os.ReadFile(filepath.Join(capDir, "doppel.json"))
	if string(capCfg1) != string(capCfg2) {
		t.Fatalf("init --force drifted at scan budget:\n--- first ---\n%s\n--- second ---\n%s", capCfg1, capCfg2)
	}

	cjsDir := t.TempDir()
	writeTree(t, cjsDir, map[string]string{"server.cjs": `console.log("cjs");`})
	cjsRes, err := Run(Options{Dir: cjsDir, DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	cjsApp := cjsRes.Config["app"].(map[string]any)
	if !slices.Equal(cjsApp["command"].([]string), []string{"node", "server.cjs"}) {
		t.Fatalf("manifest-less server.cjs command = %v, want [node server.cjs]", cjsApp["command"])
	}
	if !strings.Contains(strings.Join(cjsRes.ManualSteps, "\n"), "Verify app.command") {
		t.Fatalf("expected Verify app.command for manifest-less server.cjs: %+v", cjsRes.ManualSteps)
	}

	noManSeedDir := t.TempDir()
	writeTree(t, noManSeedDir, map[string]string{
		"index.js": `console.log("app");`,
		"seed.js":  `const u = process.env.APP_URL; fetch(u + "/seed");`,
	})
	noManRes, err := Run(Options{Dir: noManSeedDir, DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	noManSnap := noManRes.Config["snapshot"].(map[string]any)
	noManSeed, _ := noManSnap["seed"].([][]string)
	if len(noManSeed) != 1 || !slices.Equal(noManSeed[0], []string{"node", "seed.js"}) {
		t.Fatalf("manifest-less seed.js missed in snapshot.seed: %+v", noManRes.Config["snapshot"])
	}

	quoteDir := t.TempDir()
	writeTree(t, quoteDir, map[string]string{
		"package.json": `{"name":"quote-cfg"}`,
		"server.js":    `console.log("ok");`,
	})
	weirdName := "my`cfg$x.json"
	quoteRes, err := Run(Options{Dir: quoteDir, ConfigPath: filepath.Join(quoteDir, weirdName), DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	lastStep := quoteRes.ManualSteps[len(quoteRes.ManualSteps)-1]
	wantQuoted := `'my` + "`" + `cfg$x.json'`
	if !strings.Contains(lastStep, "--config "+wantQuoted) || strings.Contains(lastStep, `"`+weirdName+`"`) {
		t.Fatalf("expected single-quoted shell-safe --config in %q", lastStep)
	}
}

func TestInitRound5EdgeCases(t *testing.T) {
	secDir := t.TempDir()
	writeTree(t, secDir, map[string]string{
		"package.json": `{
  "name": "sec-r5",
  "scripts": {
    "start": "node server.js --url https://localhost/?client%5Fsecret=enc_secret_1&other=ok",
    "migrate": "psql \"host=db password=psql_pw_8\"",
    "seed": "curl -u \"admin:q_pw_2\" https://api.test && curl -u 'admin:sq_pw_3' https://api.test && curl --user=admin:eq_pw_4 https://api.test && curl -u admin:\"mix_pw_5\" https://api.test",
    "backup": "mysqldump -uroot -pmysql_pw_6 appdb && docker login -u bot -p dkr_pw_7 registry.test",
    "form": "curl -d \"client%5Fsecret=form_pw_9&x=1\" https://auth.test",
    "urlflag": "curl -u \"https://api.example.com\" --key=\"./certs/public.pem\"",
    "envref": "node server.js --token=$TOKEN --key ./certs/key.pem"
  }
}`,
		"server.js": `console.log("ok");`,
	})
	secRes, err := Run(Options{Dir: secDir, DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	rawSec, err := json.Marshal(secRes)
	if err != nil {
		t.Fatal(err)
	}
	rawSecStr := string(rawSec)
	for _, forbidden := range []string{
		"enc_secret_1", "q_pw_2", "sq_pw_3", "eq_pw_4",
		"mix_pw_5", "mysql_pw_6", "dkr_pw_7", "psql_pw_8", "form_pw_9",
	} {
		if strings.Contains(rawSecStr, forbidden) {
			t.Fatalf("leaked credential fragment %q:\n%s", forbidden, rawSecStr)
		}
	}
	if !strings.Contains(secRes.Detected.Scripts["start"], "client%5Fsecret=<redacted>&other=ok") {
		t.Fatalf("unexpected encoded query redaction: %q", secRes.Detected.Scripts["start"])
	}
	if secRes.Detected.Scripts["migrate"] != `psql "host=db password=<redacted>"` {
		t.Fatalf("psql closing quote damaged: %q", secRes.Detected.Scripts["migrate"])
	}
	if !strings.Contains(secRes.Detected.Scripts["urlflag"], "https://api.example.com") {
		t.Fatalf("URL under -u was over-redacted: %q", secRes.Detected.Scripts["urlflag"])
	}
	if secRes.Detected.Scripts["envref"] != "node server.js --token=$TOKEN --key ./certs/key.pem" {
		t.Fatalf("env ref or key path over-redacted: %q", secRes.Detected.Scripts["envref"])
	}
	secApp := secRes.Config["app"].(map[string]any)
	if !slices.Equal(secApp["command"].([]string), []string{"npm", "run", "start"}) {
		t.Fatalf("start script with encoded URL secret must fall back to npm run start, got %v", secApp["command"])
	}

	keyDir := t.TempDir()
	writeTree(t, keyDir, map[string]string{
		"package.json": `{"name":"keypath","scripts":{"start":"node server.js --key ./certs/key.pem","worker":"node worker.js --token=$TOKEN"}}`,
		"server.js":    `console.log("ok");`,
		"worker.js":    `console.log("ok");`,
	})
	keyRes, err := Run(Options{Dir: keyDir, DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	keyApp := keyRes.Config["app"].(map[string]any)
	if !slices.Equal(keyApp["command"].([]string), []string{"node", "server.js", "--key", "./certs/key.pem"}) {
		t.Fatalf("TLS key path should stay direct app.command, got %v", keyApp["command"])
	}
	if keyRes.Detected.Scripts["worker"] != "node worker.js --token=$TOKEN" {
		t.Fatalf("$TOKEN should not be redacted, got %q", keyRes.Detected.Scripts["worker"])
	}
	if strings.Contains(strings.Join(keyRes.ManualSteps, "\n"), "Move inline credentials") {
		t.Fatalf("unexpected credential warning for env ref / key path: %+v", keyRes.ManualSteps)
	}

	validCfgJSON := `{"name":"valid-cfg","state":{"type":"sqlite","databases":["app.db"]},"app":{"command":["node","app.js"]},"scenarios":{"default":{"command":["node","scen.js"]}}}`
	trailDir := t.TempDir()
	notesContent := validCfgJSON + "\n# My Markdown note\n"
	writeTree(t, trailDir, map[string]string{
		"package.json": `{"name":"trail","scripts":{"start":"node app.js"}}`,
		"app.js":       `console.log("ok");`,
		"notes.md":     notesContent,
	})
	var usageErr *engine.Error
	for _, dry := range []bool{true, false} {
		_, err := Run(Options{Dir: trailDir, ConfigPath: filepath.Join(trailDir, "notes.md"), DryRun: dry, Force: true})
		if !errors.As(err, &usageErr) || usageErr.Code != engine.ErrUsage || !strings.Contains(usageErr.Message, "delete or rename") {
			t.Fatalf("expected ErrUsage with delete/rename guidance overwriting notes.md (dryRun=%v), got %v", dry, err)
		}
	}
	if got, _ := os.ReadFile(filepath.Join(trailDir, "notes.md")); string(got) != notesContent {
		t.Fatalf("notes.md modified: %q", got)
	}

	chainDir := t.TempDir()
	writeTree(t, chainDir, map[string]string{
		"package.json": `{
  "name": "chain",
  "scripts": {
    "start": "node app.js",
    "verify": "npm run build && doppel check --config doppel.json --code .",
    "npx": "npx --yes doppel --config doppel.json check --code .",
    "pnpm": "pnpm exec doppel --config=doppel.json check --code .",
    "gorun": "FOO=1 go run ./cmd/doppel --config doppel.json check --code ."
  }
}`,
		"app.js": `console.log("ok");`,
	})
	if _, err := Run(Options{Dir: chainDir}); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(Options{Dir: chainDir, Force: true}); err != nil {
		t.Fatalf("doppel init --force failed when raw script invoked doppel via chain/wrapper: %v", err)
	}

	spaceCfgDir := t.TempDir()
	settingsBody := validCfgJSON + "\n"
	writeTree(t, spaceCfgDir, map[string]string{
		"package.json":       `{"name":"spacecfg","scripts":{"start":"node app.js","worker":"node worker.js --config=\"settings file.json\""}}`,
		"app.js":             `console.log("ok");`,
		"worker.js":          `console.log("w");`,
		"settings file.json": settingsBody,
	})
	for _, dry := range []bool{true, false} {
		if _, err := Run(Options{Dir: spaceCfgDir, ConfigPath: filepath.Join(spaceCfgDir, "settings file.json"), DryRun: dry, Force: true}); !errors.As(err, &usageErr) || usageErr.Code != engine.ErrUsage {
			t.Fatalf("expected ErrUsage overwriting quoted referenced settings file (dryRun=%v), got %v", dry, err)
		}
	}
	if got, _ := os.ReadFile(filepath.Join(spaceCfgDir, "settings file.json")); string(got) != settingsBody {
		t.Fatalf("settings file.json mutated: %q", got)
	}

	mjsDir := t.TempDir()
	writeTree(t, mjsDir, map[string]string{
		"server.mjs": `const h = "/healthz"; console.log(h);`,
	})
	mjsFirst, err := Run(Options{Dir: mjsDir})
	if err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"doppel-seed.mjs", "doppel-scenario.mjs"} {
		if _, err := os.Stat(filepath.Join(mjsDir, rel)); err != nil {
			t.Fatalf("expected %s for manifest-less server.mjs: %v", rel, err)
		}
	}
	if _, err := os.Stat(filepath.Join(mjsDir, "doppel-seed.sh")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("manifest-less server.mjs must not generate shell stubs")
	}
	mjsSnap := mjsFirst.Config["snapshot"].(map[string]any)
	mjsSeed := mjsSnap["seed"].([][]string)
	if len(mjsSeed) != 1 || !slices.Equal(mjsSeed[0], []string{"node", "doppel-seed.mjs"}) {
		t.Fatalf("expected [node doppel-seed.mjs], got %+v", mjsSnap)
	}
	mjsScen := mjsFirst.Config["scenarios"].(map[string]any)["default"].(map[string]any)
	if !slices.Equal(mjsScen["command"].([]string), []string{"node", "doppel-scenario.mjs"}) {
		t.Fatalf("expected [node doppel-scenario.mjs], got %+v", mjsScen)
	}
	mjsCfg1, _ := os.ReadFile(filepath.Join(mjsDir, "doppel.json"))
	if _, err := Run(Options{Dir: mjsDir, Force: true}); err != nil {
		t.Fatal(err)
	}
	mjsCfg2, _ := os.ReadFile(filepath.Join(mjsDir, "doppel.json"))
	if string(mjsCfg1) != string(mjsCfg2) {
		t.Fatalf("manifest-less server.mjs --force drifted:\n--- first ---\n%s\n--- second ---\n%s", mjsCfg1, mjsCfg2)
	}

	truncDir := t.TempDir()
	truncFiles := map[string]string{
		"package.json": `{"name":"trunc-stubs","scripts":{"start":"node server.mjs"}}`,
		"server.mjs":   `console.log("ok");`,
	}
	for i := range 310 {
		truncFiles[fmt.Sprintf("a-%03d.js", i)] = "export const x = 1;\n"
	}
	writeTree(t, truncDir, truncFiles)
	if _, err := Run(Options{Dir: truncDir}); err != nil {
		t.Fatal(err)
	}
	truncCfg1, _ := os.ReadFile(filepath.Join(truncDir, "doppel.json"))
	if _, err := Run(Options{Dir: truncDir, Force: true}); err != nil {
		t.Fatal(err)
	}
	truncCfg2, _ := os.ReadFile(filepath.Join(truncDir, "doppel.json"))
	if string(truncCfg1) != string(truncCfg2) {
		t.Fatalf("truncated root stubs --force drifted:\n--- first ---\n%s\n--- second ---\n%s", truncCfg1, truncCfg2)
	}
}

func TestInitRound6EdgeCases(t *testing.T) {
	secDir := t.TempDir()
	writeTree(t, secDir, map[string]string{
		"package.json": `{
  "name": "sec-r6",
  "scripts": {
    "start": "node server.js --token reviewfixture==",
    "emptyq": "curl \"https://api.test/hook?a=1&b=&sig=hmac_secret_1\"",
    "flagq": "curl \"https://api.test/hook?flag&sig=hmac_secret_2\"",
    "frag": "curl \"https://app.test/#access_token=frag_tok_1\"",
    "emptyuser": "curl -u :empty_user_pw https://api.test && curl -u :540271 https://proxy.test",
    "pctform": "curl -d \"%74oken=pct_tok_1&x=1\" https://auth.test",
    "slashkey": "node server.js --key /8f3KxSecretBase64==",
    "aws": "aws configure set aws_secret_access_key aws_sec_1"
  }
}`,
		"server.js": `console.log("ok");`,
	})
	secRes, err := Run(Options{Dir: secDir, DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	rawSec, err := json.Marshal(secRes)
	if err != nil {
		t.Fatal(err)
	}
	rawSecStr := string(rawSec)
	for _, forbidden := range []string{
		"reviewfixture==", "hmac_secret_1", "hmac_secret_2", "frag_tok_1",
		"empty_user_pw", "540271", "pct_tok_1", "/8f3KxSecretBase64==", "aws_sec_1",
	} {
		if strings.Contains(rawSecStr, forbidden) {
			t.Fatalf("leaked credential %q:\n%s", forbidden, rawSecStr)
		}
	}
	secApp := secRes.Config["app"].(map[string]any)
	if !slices.Equal(secApp["command"].([]string), []string{"npm", "run", "start"}) {
		t.Fatalf("padded --token start script must fall back to npm run start, got %v", secApp["command"])
	}
	if !strings.Contains(secRes.Detected.Scripts["emptyuser"], "curl -u :<redacted> https://api.test && curl -u :<redacted>") {
		t.Fatalf("unexpected empty-user basic auth redaction: %q", secRes.Detected.Scripts["emptyuser"])
	}

	escDir := t.TempDir()
	validCfgJSON := `{"name":"valid-cfg","state":{"type":"sqlite","databases":["app.db"]},"app":{"command":["node","app.js"]},"scenarios":{"default":{"command":["node","scen.js"]}}}`
	escBody := validCfgJSON + "\n"
	writeTree(t, escDir, map[string]string{
		"package.json":      `{"name":"esc-paren","scripts":{"start":"node app.js","worker":"node worker.js --config=settings\\(qa\\).json"}}`,
		"app.js":            `console.log("ok");`,
		"worker.js":         `console.log("w");`,
		"settings(qa).json": escBody,
	})
	var usageErr *engine.Error
	for _, dry := range []bool{true, false} {
		if _, err := Run(Options{Dir: escDir, ConfigPath: filepath.Join(escDir, "settings(qa).json"), DryRun: dry, Force: true}); !errors.As(err, &usageErr) || usageErr.Code != engine.ErrUsage {
			t.Fatalf("expected ErrUsage overwriting escaped-paren referenced file (dryRun=%v), got %v", dry, err)
		}
	}
	if got, _ := os.ReadFile(filepath.Join(escDir, "settings(qa).json")); string(got) != escBody {
		t.Fatalf("settings(qa).json mutated: %q", got)
	}

	quotedSeedDir := t.TempDir()
	writeTree(t, quotedSeedDir, map[string]string{
		"package.json":  `{"name":"qseed","scripts":{"start":"node app.js","seed":"node \"seed data.mjs\""}}`,
		"app.js":        `console.log("ok");`,
		"seed data.mjs": fmt.Sprintf("fetch(process.env.%s + \"/health\");\n", envvars.AppURL),
	})
	qSeedRes, err := Run(Options{Dir: quotedSeedDir, DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	qSnap := qSeedRes.Config["snapshot"].(map[string]any)
	qSeed, _ := qSnap["seed"].([][]string)
	if len(qSeed) != 1 || !slices.Equal(qSeed[0], []string{"npm", "run", "seed"}) {
		t.Fatalf("expected HTTP seed with quoted filename in snapshot.seed, got %+v", qSnap)
	}

	wrapDir := t.TempDir()
	writeTree(t, wrapDir, map[string]string{
		"package.json": `{
  "name": "wrappers",
  "scripts": {
    "start": "node app.js",
    "s1": "doppel check -config doppel.json --code .",
    "s2": "doppel -config=doppel.json check --code .",
    "s3": "npx doppel@latest check --config doppel.json --code .",
    "s4": "go run github.com/LynnfiniteOrg/doppel/cmd/doppel@latest --config doppel.json check --code .",
    "s5": "pnpm --filter web exec doppel --config doppel.json check --code .",
    "s6": "env -u FOO doppel --config doppel.json check --code .",
    "s7": "command doppel --config doppel.json check --code .",
    "s8": "time doppel --config doppel.json check --code .",
    "s9": "` + "`doppel --config doppel.json check --code .`" + `",
    "s10": "prettier --check doppel.json"
  }
}`,
		"app.js": `console.log("ok");`,
	})
	if _, err := Run(Options{Dir: wrapDir}); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(Options{Dir: wrapDir, Force: true}); err != nil {
		t.Fatalf("init --force failed with valid doppel wrapper scripts: %v", err)
	}
}

func TestInitRound7EdgeCases(t *testing.T) {
	secDir := t.TempDir()
	writeTree(t, secDir, map[string]string{
		"package.json": `{
  "name": "sec-r7",
  "scripts": {
    "start": "node server.js --token -round7fixturetoken",
    "doubleamp": "curl \"https://api.test/hook?format=json&&sig=round7sig\"",
    "numauth": "curl -u :540271 https://api.test",
    "providers": "node p.js --openai sk-proj-abcdefghijklmnopqrstuvwx --slack xoxb-1234-5678-abcdefgh whsec_abcdefabcdef",
    "aws": "aws configure set --profile=prod aws_secret_access_key aws_sec_2",
    "escaped": "node server.js --label QA\\ stage"
  }
}`,
		"server.js": `console.log("ok");`,
		"p.js":      `console.log("ok");`,
	})
	secRes, err := Run(Options{Dir: secDir, DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	rawSec, err := json.Marshal(secRes)
	if err != nil {
		t.Fatal(err)
	}
	rawSecStr := string(rawSec)
	for _, forbidden := range []string{
		"-round7fixturetoken", "round7sig", "540271",
		"sk-proj-abcdefghijklmnopqrstuvwx", "xoxb-1234-5678-abcdefgh", "whsec_abcdefabcdef", "aws_sec_2",
	} {
		if strings.Contains(rawSecStr, forbidden) {
			t.Fatalf("leaked credential %q:\n%s", forbidden, rawSecStr)
		}
	}
	secApp := secRes.Config["app"].(map[string]any)
	if !slices.Equal(secApp["command"].([]string), []string{"npm", "run", "start"}) {
		t.Fatalf("dash-prefixed --token start script must fall back to npm run start, got %v", secApp["command"])
	}

	backslashDir := t.TempDir()
	writeTree(t, backslashDir, map[string]string{
		"package.json": `{"name":"bs-cmd","scripts":{"start":"node server.js --label QA\\ stage"}}`,
		"server.js":    `console.log("ok");`,
	})
	bsRes, err := Run(Options{Dir: backslashDir, DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	bsApp := bsRes.Config["app"].(map[string]any)
	if !slices.Equal(bsApp["command"].([]string), []string{"npm", "run", "start"}) {
		t.Fatalf("backslash-escaped start script must fall back to npm run start, got %v", bsApp["command"])
	}

	redirDir := t.TempDir()
	validCfgJSON := `{"name":"valid-cfg","state":{"type":"sqlite","databases":["app.db"]},"app":{"command":["node","app.js"]},"scenarios":{"default":{"command":["node","scen.js"]}}}`
	redirBody := validCfgJSON + "\n"
	writeTree(t, redirDir, map[string]string{
		"package.json":  `{"name":"redir","scripts":{"start":"node server.js <settings.json"}}`,
		"server.js":     `console.log("ok");`,
		"settings.json": redirBody,
	})
	var usageErr *engine.Error
	for _, dry := range []bool{true, false} {
		if _, err := Run(Options{Dir: redirDir, ConfigPath: filepath.Join(redirDir, "settings.json"), DryRun: dry, Force: true}); !errors.As(err, &usageErr) || usageErr.Code != engine.ErrUsage {
			t.Fatalf("expected ErrUsage overwriting shell-redirected settings.json (dryRun=%v), got %v", dry, err)
		}
	}
	if got, _ := os.ReadFile(filepath.Join(redirDir, "settings.json")); string(got) != redirBody {
		t.Fatalf("settings.json mutated: %q", got)
	}

	goCDir := t.TempDir()
	writeTree(t, goCDir, map[string]string{
		"package.json": `{"name":"go-c","scripts":{"start":"node app.js","verify":"go -C sub run ./cmd/doppel --config doppel.json check --code ."}}`,
		"app.js":       `console.log("ok");`,
	})
	if _, err := Run(Options{Dir: goCDir}); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(Options{Dir: goCDir, Force: true}); err != nil {
		t.Fatalf("init --force failed on go -C sub run ./cmd/doppel: %v", err)
	}
}
