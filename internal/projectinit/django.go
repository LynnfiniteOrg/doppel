package projectinit

import (
	"fmt"
	"regexp"
	"runtime"
	"slices"
	"strings"
)

func pythonCommand() string {
	if runtime.GOOS == "windows" {
		return "python"
	}
	return "python3"
}

type djangoSettings struct {
	module      string
	file        string
	testProject bool
	library     bool
	djangoDB
}

type djangoDB struct {
	backend  string
	variable string
	url      bool
}

func (d djangoSettings) needsOverride() bool {
	return d.backend == "sqlite" && d.variable == ""
}

func (d djangoSettings) command() []string {
	if d.library || d.needsOverride() {
		return []string{pythonCommand(), "-m", "django"}
	}
	return []string{pythonCommand(), "manage.py"}
}

var (
	settingsModule = regexp.MustCompile(`(?m)^[ \t]*os\.environ(?:\.setdefault\(\s*|\[)['"]DJANGO_SETTINGS_MODULE['"](?:\s*,\s*|\]\s*=\s*)['"]([a-zA-Z_]\w*(?:\.[a-zA-Z_]\w*)*)['"]`)
	defaultDB      = regexp.MustCompile(`(?m)^DATABASES(?:[ \t]*:[^=\n]+)?\s*=\s*\{\s*['"]default['"]\s*:\s*`)
	dbEngine       = regexp.MustCompile(`['"]ENGINE['"]\s*:\s*['"]django\.db\.backends\.(sqlite3|postgresql)['"]`)
	commentLine    = regexp.MustCompile(`(?m)^[ \t]*#.*$`)
	dbName         = regexp.MustCompile(`['"]NAME['"]\s*:\s*os\.(?:getenv\(|environ(?:\.get\(|\[))\s*['"]([A-Z][A-Z0-9_]*)['"]`)
	dbURLDefault   = regexp.MustCompile(`\bdefault\s*=\s*['"](sqlite|postgres|postgresql)://`)
	dbURLEnv       = regexp.MustCompile(`\benv\s*=\s*['"]([A-Z][A-Z0-9_]*)['"]`)
)

func djangoDefaultDB(text string) djangoDB {
	text = commentLine.ReplaceAllString(text, "")
	loc := defaultDB.FindStringIndex(text)
	if loc == nil {
		return djangoDB{}
	}
	body := text[loc[1]:]
	if strings.HasPrefix(body, "dj_database_url.config(") {
		args, _, _ := strings.Cut(body, ")")
		db := djangoDB{url: true, variable: "DATABASE_URL"}
		if m := dbURLEnv.FindStringSubmatch(args); m != nil {
			db.variable = m[1]
		}
		if m := dbURLDefault.FindStringSubmatch(args); m != nil {
			db.backend = m[1]
			if db.backend == "postgresql" {
				db.backend = "postgres"
			}
		}
		return db
	}
	if !strings.HasPrefix(body, "{") {
		return djangoDB{}
	}
	body, _, _ = strings.Cut(body, "}")
	var db djangoDB
	if m := dbEngine.FindStringSubmatch(body); m != nil {
		switch m[1] {
		case "sqlite3":
			db.backend = "sqlite"
		case "postgresql":
			db.backend = "postgres"
		}
	}
	if m := dbName.FindStringSubmatch(body); m != nil && db.backend == "sqlite" {
		db.variable = m[1]
	}
	return db
}

func (ins *inspection) inspectDjango() {
	data, err := ins.readRepoFileWarn("manage.py")
	if err != nil {
		return
	}
	m := settingsModule.FindSubmatch(data)
	if m == nil && !strings.Contains(string(data), "django.core.management") && !ins.djangoDependency() {
		return
	}
	ins.djangoDir = true
	ins.addDep("django", "manage.py")
	if ins.detected.Runtime == "node" {
		ins.warnings = append(ins.warnings, "Found both manage.py and package.json. Drafted Django commands. If Node serves the app, set app.command and review setup and scenario commands before taking a snapshot.")
	}
	ins.detected.Runtime, ins.detected.Language = "python", "python"
	ins.detected.PackageManager = detectPythonPkgMgr(ins.dir)
	if m == nil {
		return
	}
	module := string(m[1])
	ins.django.module = module
	rel := strings.ReplaceAll(module, ".", "/") + ".py"
	data, err = ins.readRepoFileWarn(rel)
	if err != nil {
		ins.warnings = append(ins.warnings, fmt.Sprintf("Check DJANGO_SETTINGS_MODULE=%s and its database settings before running migrations.", module))
		return
	}
	text := string(data)
	ins.django.testProject = slices.Contains(strings.Split(module, "."), "tests")
	ins.django.djangoDB = djangoDefaultDB(text)
	if ins.django.needsOverride() && djangoURLPattern.MatchString(text) && strings.Contains(text, "dj_database_url.config(") {
		ins.django.variable, ins.django.url = "DATABASE_URL", true
	}
	db := ins.django.djangoDB
	switch db.backend {
	case "sqlite":
		ins.addDep("sqlite3", rel)
	case "postgres":
		ins.addDep("postgres", rel)
	}
	if db.url {
		ins.addDep("dj-database-url", rel)
	}
	if db.variable != "" {
		ins.addEnv(db.variable, rel)
	}
	if djangoURLPattern.MatchString(text) {
		ins.addEnv("DATABASE_URL", rel)
	}
	if db.backend == "" {
		ins.warnings = append(ins.warnings, fmt.Sprintf("Could not confirm the default database in %s. Review state.type and env against DATABASES before taking a snapshot (doppel help config).", rel))
	}
	ins.django.file = rel
	ins.scanSourceText(rel, text)
}

func (ins *inspection) checkDjangoLibrary() {
	if ins.djangoDir || ins.entryFile != "" || !ins.djangoDependency() {
		return
	}
	if ins.detected.Runtime == "node" {
		if ins.rawScripts["start"] != "" || ins.rawScripts["serve"] != "" || ins.rawScripts["dev"] != "" {
			ins.warnings = append(ins.warnings, "Found Django dependencies and Node scripts but no root manage.py. Verify which server to check, or run doppel init in the Django project directory.")
			return
		}
		ins.detected.Runtime, ins.detected.Language = "python", "python"
		ins.detected.PackageManager = detectPythonPkgMgr(ins.dir)
	}
	if ins.detected.Runtime == "python" {
		ins.django.library = true
		ins.warnings = append(ins.warnings, "Found Django dependencies but no server entry point. Run doppel init beside the demo or test project's manage.py, or set env.DJANGO_SETTINGS_MODULE and configure migrations before using the Django development server.")
	}
}

func (ins *inspection) djangoDependency() bool {
	return slices.Contains(ins.deps["django"], "requirements.txt") || slices.Contains(ins.deps["django"], "pyproject.toml")
}
