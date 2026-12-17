package projectinit

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

type Detected struct {
	Name           string             `json:"name"`
	Runtime        string             `json:"runtime"`
	Language       string             `json:"language"`
	PackageManager string             `json:"package_manager,omitempty"`
	Frameworks     []string           `json:"frameworks"`
	Databases      []DetectedDatabase `json:"databases"`
	Services       []DetectedService  `json:"services"`
	EnvVars        []DetectedEnvVar   `json:"env_vars"`
	Scripts        map[string]string  `json:"scripts"`
	ReadyPath      string             `json:"ready_path"`
}

type DetectedDatabase struct {
	Type     string   `json:"type"`
	ORM      string   `json:"orm,omitempty"`
	Evidence []string `json:"evidence"`
}

type DetectedService struct {
	Name     string   `json:"name"`
	Fake     string   `json:"fake,omitempty"`
	Evidence []string `json:"evidence"`
}

type DetectedEnvVar struct {
	Name    string `json:"name"`
	WiredTo string `json:"wired_to,omitempty"`
	Source  string `json:"source"`
}

type inspection struct {
	detected        Detected
	dir             string
	deps            map[string][]string
	envSources      map[string][]string
	envHints        map[string]string
	readyHits       map[string]bool
	rawScripts      map[string]string
	nodePkgMgr      string
	webhookPath     string
	startScript     string
	startCmd        string
	migrateCmd      []string
	seedCmd         []string
	seedFile        string
	seedScriptBody  string
	scenarioCmd     []string
	scenarioFile    string
	entryFile       string
	prismaDir       bool
	djangoDir       bool
	django          djangoSettings
	alembicIni      bool
	railsBin        bool
	hasTS           bool
	protectedFiles  []string
	redactedScripts []string
	warnings        []string
}

const (
	maxWalkFiles = 300
	maxFileBytes = 128 << 10
)

var skippedDirs = map[string]bool{
	".git":         true,
	".doppel":      true,
	"node_modules": true,
	"vendor":       true,
	".venv":        true,
	"venv":         true,
	"__pycache__":  true,
	"dist":         true,
	"build":        true,
	".next":        true,
	"target":       true,
	"coverage":     true,
}

var (
	jsEnvDotPattern          = regexp.MustCompile(`process\.env\.([A-Z][A-Z0-9_]*)`)
	jsEnvBracketPat          = regexp.MustCompile(`process\.env\[['"]([A-Z][A-Z0-9_]*)['"]\]`)
	goEnvPattern             = regexp.MustCompile(`os\.(?:Getenv|LookupEnv)\(\s*['"]([A-Z][A-Z0-9_]*)['"]\s*\)`)
	pyEnvPattern             = regexp.MustCompile(`os\.(?:environ(?:\.get)?|getenv)\s*[\(\[]\s*['"]([A-Z][A-Z0-9_]*)['"]`)
	djangoURLPattern         = regexp.MustCompile(`(?m)^[^#\n]*['"]DATABASE_URL['"]\s+in\s+os\.environ\b`)
	rbEnvPattern             = regexp.MustCompile(`ENV\s*(?:\[|\.fetch\()\s*['"]([A-Z][A-Z0-9_]*)['"]`)
	goRequirePattern         = regexp.MustCompile(`^\s*(?:require\s+)?([^\s/]+(?:/[^\s]+)+)\s+v[0-9]`)
	gemPattern               = regexp.MustCompile(`^\s*gem\s+['"]([A-Za-z0-9_.-]+)['"]`)
	pyReqPattern             = regexp.MustCompile(`^\s*([A-Za-z0-9_.-]+)`)
	scriptAssignGenericPat   = regexp.MustCompile(`(?i)(^|[\s;&|("'#])((?:--?)?(?:[A-Za-z0-9_.-]|%[0-9A-Fa-f]{2})+)=('[^']*'|"(?:[^"\\]|\\.)*"|[^\s;&|()"']+)`)
	scriptFlagGenericPat     = regexp.MustCompile(`(?i)(^|[\s;&|(])(--?[A-Za-z0-9_.-]+)(\s+)('[^']*'|"(?:[^"\\]|\\.)*"|[^\s;&|()]+)`)
	scriptURLSecretPat       = regexp.MustCompile(`(?i)((?:https?|postgres(?:ql)?|mysql|mariadb|mongodb(?:\+srv)?|rediss?|amqps?|smtps?|ftps?|wss?)://[^/\s:@?"']*:)([^\s/?#"']+)(@)`)
	scriptURLUserTokenPat    = regexp.MustCompile(`(?i)((?:https?|postgres(?:ql)?|mysql|mariadb|mongodb(?:\+srv)?|rediss?|amqps?|smtps?|ftps?|wss?)://)([^/\s:@?"']+)(@)`)
	scriptQueryChainPat      = regexp.MustCompile(`[?#][^#\s"'|;)]+`)
	scriptAuthHeaderPat      = regexp.MustCompile(`(?i)((?:(?:proxy-)?authorization\s*:\s*(?:(?:bearer|basic|token|apikey|digest)\s+)?|(?:x-)?(?:api[-_]?key|auth[-_]?token|access[-_]?token|secret[-_]?key)\s*:\s*))([^\s"'\\]+)`)
	scriptUserPassDoublePat  = regexp.MustCompile(`(?i)(^|[\s;&|(])(-u|--user|-U|--proxy-user)(\s+|=)"((?:[^"\s:/=][^":\s=]*)?:)((?:[^"\\]|\\.)*)"`)
	scriptUserPassSinglePat  = regexp.MustCompile(`(?i)(^|[\s;&|(])(-u|--user|-U|--proxy-user)(\s+|=)'((?:[^'\s:/=][^':\s=]*)?:)([^']*)'`)
	scriptUserPassBarePat    = regexp.MustCompile(`(?i)(^|[\s;&|(])(-u|--user|-U|--proxy-user)(\s+|=)([^\s:'";&|()/=]*:)('[^']*'|"(?:[^"\\]|\\.)*"|[^\s;&|()"']+)`)
	scriptRedisAuthPat       = regexp.MustCompile(`(?i)(^|[\s;&|(])(redis-cli\b[^;&|\n]*?\s+-a)(\s+)('[^']*'|"(?:[^"\\]|\\.)*"|[^\s;&|()]+)`)
	scriptMySQLPassPat       = regexp.MustCompile(`(?i)(^|[\s;&|(])(mysql(?:dump)?\b[^;&|\n]*?\s+-p)('[^']*'|"(?:[^"\\]|\\.)*"|[^\s;&|()-][^\s;&|()]*)`)
	scriptDockerLoginPassPat = regexp.MustCompile(`(?i)(^|[\s;&|(])(docker\s+login\b[^;&|\n]*?\s+-p)(\s+|=)('[^']*'|"(?:[^"\\]|\\.)*"|[^\s;&|()-][^\s;&|()]*)`)
	scriptAWSConfigSetPat    = regexp.MustCompile(`(?i)(^|[\s;&|(])(aws(?:\s+--?[A-Za-z0-9_-]+(?:=\S+|\s+[^\s;&|()-][^\s;&|()]*)?)*\s+configure\s+set\s+(?:--?[A-Za-z0-9_-]+(?:=\S+|\s+\S+)\s+)*[A-Za-z0-9_.-]*(?:secret|token|password|access_key)[A-Za-z0-9_.-]*)(\s+)('[^']*'|"(?:[^"\\]|\\.)*"|[^\s;&|()-][^\s;&|()]*)`)
	scriptBareTokenPat       = regexp.MustCompile(`\b(?:(?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{16,}|(?:sk|rk)_(?:live|test)_[A-Za-z0-9]{12,}|github_pat_[A-Za-z0-9_]{20,}|AKIA[0-9A-Z]{16}|sk-(?:proj|ant)-[A-Za-z0-9_-]{12,}|xox[abprs]-[A-Za-z0-9-]{10,}|whsec_[A-Za-z0-9]{10,})\b`)
	readyRouteLiterals       = []string{"/healthz", "/health", "/readyz", "/ready", "/api/health"}
	stripeWebhookPaths       = []string{"/api/webhooks/stripe", "/webhooks/stripe", "/webhook/stripe"}
	knownStubSeedPaths       = []string{
		"doppel-seed.mjs", "doppel-seed.js", "doppel-seed.ts", "doppel-seed.py", "doppel-seed.rb", "doppel-seed.sh", "doppel/seed/main.go",
	}
	knownStubScenarioPaths = []string{
		"doppel-scenario.mjs", "doppel-scenario.js", "doppel-scenario.ts", "doppel-scenario.py", "doppel-scenario.rb", "doppel-scenario.sh", "doppel/scenario/main.go",
	}
)

type packageJSON struct {
	Name            string            `json:"name"`
	Type            string            `json:"type"`
	Scripts         map[string]string `json:"scripts"`
	Dependencies    map[string]string `json:"dependencies"`
	DevDependencies map[string]string `json:"devDependencies"`
}

func inspectRepo(dir string) (*inspection, error) {
	ins := &inspection{
		dir: dir,
		detected: Detected{
			Name:       filepath.Base(dir),
			Runtime:    "unknown",
			Language:   "unknown",
			Frameworks: []string{},
			Databases:  []DetectedDatabase{},
			Services:   []DetectedService{},
			EnvVars:    []DetectedEnvVar{},
			Scripts:    map[string]string{},
			ReadyPath:  "/",
		},
		deps:       map[string][]string{},
		envSources: map[string][]string{},
		envHints:   map[string]string{},
		readyHits:  map[string]bool{},
		rawScripts: map[string]string{},
	}

	ins.inspectManifests()
	ins.walkRepo()
	ins.classify()
	return ins, nil
}

func (ins *inspection) addDep(name, evidence string) {
	if name == "" {
		return
	}
	low := strings.ToLower(name)
	if !slices.Contains(ins.deps[low], evidence) {
		ins.deps[low] = append(ins.deps[low], evidence)
	}
}

func (ins *inspection) addEnv(name, source string) {
	if name == "" {
		return
	}
	if !slices.Contains(ins.envSources[name], source) {
		ins.envSources[name] = append(ins.envSources[name], source)
	}
}

func (ins *inspection) addProtected(rel string) {
	clean := strings.Trim(filepath.ToSlash(filepath.Clean(rel)), "/")
	if clean == "" || clean == "." {
		return
	}
	ins.protectedFiles = appendUnique(ins.protectedFiles, clean)
}

func (ins *inspection) inspectManifests() {
	if pkgData, err := ins.readRepoFileWarn("package.json"); err == nil {
		var pkg packageJSON
		if json.Unmarshal(pkgData, &pkg) == nil {
			ins.detected.Runtime = "node"
			ins.detected.Language = "javascript"
			if n := sanitizeProjectName(pkg.Name); n != "" {
				ins.detected.Name = n
			}
			for k, v := range pkg.Scripts {
				ins.rawScripts[k] = v
				ins.detected.Scripts[k] = redactScriptSecrets(v)
			}
			for k := range pkg.Dependencies {
				ins.addDep(k, "package.json")
			}
			for k := range pkg.DevDependencies {
				ins.addDep(k, "package.json")
			}
			if ins.repoFileExists("tsconfig.json") || ins.hasDep("typescript") || ins.hasDep("tsx") || ins.hasDep("ts-node") {
				ins.detected.Language = "typescript"
			}
			ins.nodePkgMgr = detectNodePkgMgr(ins.dir)
			ins.detected.PackageManager = ins.nodePkgMgr
		}
	}

	if data, err := ins.readRepoFileWarn("go.mod"); err == nil {
		if ins.detected.Runtime == "unknown" {
			ins.detected.Runtime = "go"
			ins.detected.Language = "go"
			ins.detected.PackageManager = "go"
		}
		for line := range strings.SplitSeq(string(data), "\n") {
			trimmed := strings.TrimSpace(line)
			if mod, ok := strings.CutPrefix(trimmed, "module "); ok && ins.detected.Name == filepath.Base(ins.dir) {
				if base := path.Base(strings.TrimSpace(mod)); base != "" && base != "." && base != "/" {
					ins.detected.Name = sanitizeProjectName(base)
				}
			}
			if m := goRequirePattern.FindStringSubmatch(line); len(m) == 2 {
				ins.addDep(m[1], "go.mod")
			}
		}
	}

	hasPy := false
	for _, pyFile := range []string{"pyproject.toml", "requirements.txt", "Pipfile", "manage.py"} {
		if ins.repoFileExists(pyFile) {
			hasPy = true
			break
		}
	}
	if hasPy {
		if ins.detected.Runtime == "unknown" {
			ins.detected.Runtime = "python"
			ins.detected.Language = "python"
			ins.detected.PackageManager = detectPythonPkgMgr(ins.dir)
		}
		ins.parseRequirements("requirements.txt")
		ins.parsePyProject("pyproject.toml")
		if ins.repoFileExists("manage.py") {
			ins.inspectDjango()
		}
		if ins.repoFileExists("alembic.ini") {
			ins.alembicIni = true
			ins.addDep("alembic", "alembic.ini")
		}
	}

	if data, err := ins.readRepoFileWarn("Gemfile"); err == nil {
		if ins.detected.Runtime == "unknown" {
			ins.detected.Runtime = "ruby"
			ins.detected.Language = "ruby"
			ins.detected.PackageManager = "bundler"
		}
		for line := range strings.SplitSeq(string(data), "\n") {
			if m := gemPattern.FindStringSubmatch(line); len(m) == 2 {
				ins.addDep(m[1], "Gemfile")
			}
		}
		if ins.repoFileExists("bin/rails") {
			ins.railsBin = true
			ins.addDep("rails", "bin/rails")
		}
	}

	if data, err := ins.readRepoFileWarn("prisma/schema.prisma"); err == nil {
		ins.prismaDir = true
		ins.addDep("prisma", "prisma/schema.prisma")
		low := strings.ToLower(string(data))
		switch {
		case strings.Contains(low, `"postgresql"`) || strings.Contains(low, `"postgres"`):
			ins.addDep("prisma-postgres", "prisma/schema.prisma")
		case strings.Contains(low, `"sqlite"`):
			ins.addDep("prisma-sqlite", "prisma/schema.prisma")
		case strings.Contains(low, `"mysql"`):
			ins.addDep("prisma-mysql", "prisma/schema.prisma")
		}
	}
	for _, lockRel := range []string{
		"go.sum", "Gemfile.lock",
		"pnpm-lock.yaml", "yarn.lock", "bun.lock", "bun.lockb", "package-lock.json", "npm-shrinkwrap.json",
		"uv.lock", "poetry.lock", "Pipfile.lock",
	} {
		_ = ins.repoFileExists(lockRel)
	}
}

func (ins *inspection) parseRequirements(rel string) {
	data, err := ins.readRepoFileWarn(rel)
	if err != nil {
		return
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "-") {
			continue
		}
		if m := pyReqPattern.FindStringSubmatch(line); len(m) == 2 {
			ins.addDep(m[1], rel)
		}
	}
}

func (ins *inspection) parsePyProject(rel string) {
	data, err := ins.readRepoFileWarn(rel)
	if err != nil {
		return
	}
	text := string(data)
	for _, pkg := range []string{
		"django", "dj-database-url", "fastapi", "flask", "starlette", "uvicorn",
		"psycopg", "psycopg2", "psycopg2-binary", "asyncpg", "sqlalchemy", "alembic", "aiosqlite",
		"stripe", "resend", "sendgrid", "twilio", "boto3", "openai", "anthropic",
		"slack-sdk", "slack_sdk", "upstash-redis", "qstash", "firebase-admin",
		"pywebpush", "pygithub", "authlib", "sentry-sdk", "pymysql", "pymongo", "redis",
	} {
		if containsWordInsensitive(text, pkg) {
			ins.addDep(pkg, rel)
		}
	}
}

func (ins *inspection) walkRepo() {
	count := 0
	truncated := false
	var candidates []string
	var goMains []string
	var userSeeds, userScenarios []string
	var stubSeedFile, stubScenarioFile string
	var stubSeeds []string
	var stubScenarios []string

	visitFile := func(rel string, d fs.DirEntry) bool {
		if d.Type()&(fs.ModeSymlink|fs.ModeIrregular) != 0 {
			return false
		}
		base := d.Name()
		isStubSeed := isGeneratedStubSeed(rel)
		isStubScen := isGeneratedStubScenario(rel)
		if isStubSeed || isStubScen {
			ins.addProtected(rel)
			if isStubSeed {
				stubSeeds = append(stubSeeds, rel)
			}
			if isStubScen {
				stubScenarios = append(stubScenarios, rel)
			}
			return false
		}
		isEnv := isEnvFile(base)
		isComp := isComposeFile(base)
		isSrc := isSourceFile(base)
		if !isEnv && !isComp && !isSrc {
			return false
		}
		count++
		if count > maxWalkFiles {
			truncated = true
			return true
		}
		ins.addProtected(rel)
		switch {
		case isEnv:
			ins.scanEnvFile(rel, isSampleEnvFile(base))
		case isComp:
			ins.scanComposeFile(rel)
		default:
			if isSrc {
				if ext := strings.ToLower(filepath.Ext(base)); ext == ".ts" || ext == ".tsx" {
					ins.hasTS = true
				}
				ins.scanSourceFile(rel)
			}
			switch {
			case base == "main.go":
				goMains = append(goMains, rel)
			case isEntrypointCandidate(rel):
				candidates = append(candidates, rel)
			case isSeedCandidate(rel):
				userSeeds = append(userSeeds, rel)
			case isScenarioCandidate(rel):
				userScenarios = append(userScenarios, rel)
			}
		}
		return false
	}

	rootEntries, err := os.ReadDir(ins.dir)
	var subDirs []string
	if err == nil {
		for _, entry := range rootEntries {
			if entry.Type()&(fs.ModeSymlink|fs.ModeIrregular) != 0 {
				continue
			}
			name := entry.Name()
			if entry.IsDir() {
				if skippedDirs[name] || strings.HasPrefix(name, ".") {
					continue
				}
				subDirs = append(subDirs, name)
				continue
			}
			if visitFile(name, entry) {
				break
			}
		}
	}

	if !truncated {
		for _, sub := range subDirs {
			subRoot := filepath.Join(ins.dir, sub)
			_ = filepath.WalkDir(subRoot, func(p string, d fs.DirEntry, err error) error {
				if err != nil {
					return nil
				}
				rel, rerr := filepath.Rel(ins.dir, p)
				if rerr != nil {
					return nil
				}
				rel = filepath.ToSlash(rel)
				if d.IsDir() {
					if d.Type()&(fs.ModeSymlink|fs.ModeIrregular) != 0 || (rel != "." && (skippedDirs[d.Name()] || strings.HasPrefix(d.Name(), "."))) {
						return filepath.SkipDir
					}
					return nil
				}
				if d.Type()&(fs.ModeSymlink|fs.ModeIrregular) != 0 {
					return nil
				}
				if visitFile(rel, d) {
					return fs.SkipAll
				}
				return nil
			})
			if truncated {
				break
			}
		}
	}

	if ins.detected.Runtime == "go" && len(goMains) > 0 && ins.entryFile == "" {
		ins.entryFile = selectGoEntrypoint(goMains)
	}
	if ins.entryFile == "" && len(candidates) > 0 {
		ins.entryFile = selectEntrypoint(ins.detected.Runtime, candidates)
	}
	ins.checkDjangoLibrary()
	if ins.detected.Runtime == "node" && ins.railsBin && ins.entryFile == "" && ins.nodeStartScript() == "" {
		ins.detected.Runtime, ins.detected.Language = "ruby", "ruby"
		ins.detected.PackageManager = "bundler"
	}

	stubRT := stubRuntimeFor(ins.detected.Runtime, ins.entryFile)
	slices.Sort(stubSeeds)
	for _, rel := range stubSeeds {
		if stubMatchesRuntime(stubRT, rel) {
			stubSeedFile = rel
			break
		}
	}
	slices.Sort(stubScenarios)
	for _, rel := range stubScenarios {
		if stubMatchesRuntime(stubRT, rel) {
			stubScenarioFile = rel
			break
		}
	}

	if truncated {
		ins.warnings = append(ins.warnings, fmt.Sprintf("stopped scanning after %d source/config files; review detected routes, env vars, and scripts", maxWalkFiles))
		if stubSeedFile == "" {
			for _, rel := range knownStubSeedPaths {
				if stubMatchesRuntime(stubRT, rel) && ins.repoFileExists(rel) {
					stubSeedFile = rel
					break
				}
			}
		}
		if stubScenarioFile == "" {
			for _, rel := range knownStubScenarioPaths {
				if stubMatchesRuntime(stubRT, rel) && ins.repoFileExists(rel) {
					stubScenarioFile = rel
					break
				}
			}
		}
	}

	if userSeedFile := userScript(ins.detected.Runtime, userSeeds); userSeedFile != "" {
		ins.seedFile = userSeedFile
		ins.seedCmd = commandForFile(ins.detected.Runtime, userSeedFile)
	} else if stubSeedFile != "" {
		ins.seedFile = stubSeedFile
		ins.seedCmd = commandForFile(stubRT, stubSeedFile)
	}
	if userScenarioFile := userScript(ins.detected.Runtime, userScenarios); userScenarioFile != "" {
		ins.scenarioFile = userScenarioFile
		ins.scenarioCmd = commandForFile(ins.detected.Runtime, userScenarioFile)
	} else if stubScenarioFile != "" {
		ins.scenarioFile = stubScenarioFile
		ins.scenarioCmd = commandForFile(stubRT, stubScenarioFile)
	}
}

func (ins *inspection) scanEnvFile(rel string, allowHints bool) {
	data, err := readRepoFile(ins.dir, rel)
	if err != nil {
		return
	}
	parseDotEnv(data, func(key, val string) {
		ins.addEnv(key, rel)
		if allowHints {
			lowVal := strings.ToLower(strings.TrimSpace(val))
			switch {
			case strings.Contains(lowVal, "postgres://") || strings.Contains(lowVal, "postgresql://"):
				ins.envHints["postgres"] = rel
			case strings.Contains(lowVal, "sqlite") || strings.HasPrefix(lowVal, "file:"):
				ins.envHints["sqlite"] = rel
			}
		}
	})
}

func (ins *inspection) scanComposeFile(rel string) {
	data, err := readRepoFile(ins.dir, rel)
	if err != nil {
		return
	}
	low := strings.ToLower(string(data))
	if strings.Contains(low, "postgres") {
		ins.addDep("compose-postgres", rel)
	}
	if strings.Contains(low, "mysql") {
		ins.addDep("compose-mysql", rel)
	}
	if strings.Contains(low, "mongo") {
		ins.addDep("compose-mongo", rel)
	}
}

func (ins *inspection) scanSourceFile(rel string) {
	if rel == ins.django.file {
		return
	}
	data, err := readRepoFile(ins.dir, rel)
	if err != nil {
		return
	}
	ins.scanSourceText(rel, string(data))
}

func (ins *inspection) scanSourceText(rel, text string) {
	if ins.djangoDir && ins.django.module == "" && path.Base(rel) == "settings.py" {
		if djangoDefaultDB(text).backend == "sqlite" {
			ins.addDep("sqlite3", rel)
		}
		if djangoURLPattern.MatchString(text) {
			ins.addEnv("DATABASE_URL", rel)
		}
	}
	for _, pat := range []*regexp.Regexp{jsEnvDotPattern, jsEnvBracketPat, goEnvPattern, pyEnvPattern, rbEnvPattern} {
		for _, m := range pat.FindAllStringSubmatch(text, -1) {
			if len(m) == 2 {
				ins.addEnv(m[1], rel)
			}
		}
	}
	if strings.Contains(text, "node:sqlite") {
		ins.addDep("node:sqlite", rel)
	}
	if strings.Contains(text, "net/http") && ins.detected.Runtime == "go" {
		ins.addDep("net/http", rel)
	}
	for _, route := range readyRouteLiterals {
		if strings.Contains(text, `"`+route+`"`) || strings.Contains(text, `'`+route+`'`) || strings.Contains(text, "`"+route+"`") {
			ins.readyHits[route] = true
		}
	}
	if ins.webhookPath == "" {
		for _, wh := range stripeWebhookPaths {
			if strings.Contains(text, wh) {
				ins.webhookPath = wh
				break
			}
		}
	}
}

func (ins *inspection) classify() {
	if ins.detected.Runtime == "node" && ins.hasTS {
		ins.detected.Language = "typescript"
	}
	frameworkCatalog := []struct {
		name string
		deps []string
	}{
		{"next", []string{"next"}},
		{"express", []string{"express"}},
		{"fastify", []string{"fastify"}},
		{"nestjs", []string{"@nestjs/core"}},
		{"hono", []string{"hono"}},
		{"koa", []string{"koa"}},
		{"remix", []string{"@remix-run/node"}},
		{"sveltekit", []string{"@sveltejs/kit"}},
		{"django", []string{"django"}},
		{"fastapi", []string{"fastapi"}},
		{"flask", []string{"flask"}},
		{"starlette", []string{"starlette"}},
		{"gin", []string{"github.com/gin-gonic/gin"}},
		{"echo", []string{"github.com/labstack/echo"}},
		{"fiber", []string{"github.com/gofiber/fiber"}},
		{"chi", []string{"github.com/go-chi/chi"}},
		{"net/http", []string{"net/http"}},
		{"rails", []string{"rails"}},
		{"sinatra", []string{"sinatra"}},
	}
	for _, fw := range frameworkCatalog {
		if ins.anyDep(fw.deps...) {
			ins.detected.Frameworks = append(ins.detected.Frameworks, fw.name)
		}
	}

	orm := ins.detectORM()
	if ev := ins.collectEvidence("pg", "postgres", "@neondatabase/serverless", "psycopg", "psycopg2", "psycopg2-binary", "asyncpg", "github.com/jackc/pgx", "github.com/lib/pq", "prisma-postgres", "compose-postgres"); len(ev) > 0 || ins.envHints["postgres"] != "" {
		if ins.envHints["postgres"] != "" {
			ev = appendUnique(ev, ins.envHints["postgres"])
		}
		ins.detected.Databases = append(ins.detected.Databases, DetectedDatabase{Type: "postgres", ORM: orm, Evidence: ev})
	}
	if ev := ins.collectEvidence("better-sqlite3", "sqlite3", "sqlite", "node:sqlite", "@libsql/client", "modernc.org/sqlite", "github.com/mattn/go-sqlite3", "aiosqlite", "prisma-sqlite"); len(ev) > 0 || ins.envHints["sqlite"] != "" || ins.hasEnv("DATABASE_PATH", "SQLITE_PATH", "DB_PATH") {
		if ins.envHints["sqlite"] != "" {
			ev = appendUnique(ev, ins.envHints["sqlite"])
		}
		for _, k := range []string{"DATABASE_PATH", "SQLITE_PATH", "DB_PATH"} {
			if srcs := ins.envSources[k]; len(srcs) > 0 {
				ev = appendUnique(ev, srcs[0])
			}
		}
		ins.detected.Databases = append(ins.detected.Databases, DetectedDatabase{Type: "sqlite", ORM: orm, Evidence: ev})
	}
	for _, other := range []struct {
		kind string
		deps []string
	}{
		{"mysql", []string{"mysql", "mysql2", "pymysql", "github.com/go-sql-driver/mysql", "prisma-mysql", "compose-mysql"}},
		{"mongodb", []string{"mongodb", "mongoose", "pymongo", "compose-mongo"}},
		{"redis", []string{"redis", "ioredis"}},
	} {
		if ev := ins.collectEvidence(other.deps...); len(ev) > 0 {
			ins.detected.Databases = append(ins.detected.Databases, DetectedDatabase{Type: other.kind, Evidence: ev})
		}
	}

	ins.detectServices()

	for _, r := range readyRouteLiterals {
		if ins.readyHits[r] {
			ins.detected.ReadyPath = r
			break
		}
	}
	ins.detectCommands()
}

func (ins *inspection) detectORM() string {
	for _, item := range []struct {
		orm  string
		deps []string
	}{
		{"prisma", []string{"prisma", "@prisma/client"}},
		{"drizzle", []string{"drizzle-orm"}},
		{"knex", []string{"knex"}},
		{"typeorm", []string{"typeorm"}},
		{"sequelize", []string{"sequelize"}},
		{"sqlalchemy", []string{"sqlalchemy"}},
		{"alembic", []string{"alembic"}},
		{"django", []string{"django"}},
		{"gorm", []string{"gorm.io/gorm"}},
		{"activerecord", []string{"activerecord", "rails"}},
	} {
		if ins.anyDep(item.deps...) {
			return item.orm
		}
	}
	return ""
}

func (ins *inspection) detectServices() {
	type svcRule struct {
		name string
		fake string
		deps []string
		envs []string
	}
	rules := []svcRule{
		{"stripe", "stripe", []string{"stripe", "github.com/stripe/stripe-go"}, []string{"STRIPE_SECRET_KEY", "STRIPE_API_KEY", "STRIPE_WEBHOOK_SECRET", "STRIPE_API_BASE"}},
		{"resend", "mail", []string{"resend", "github.com/resend/resend-go"}, []string{"RESEND_API_KEY", "RESEND_BASE_URL"}},
		{"smtp", "mail", []string{"nodemailer"}, []string{"SMTP_HOST", "SMTP_PORT"}},
		{"sendgrid", "sendgrid", []string{"@sendgrid/mail", "sendgrid", "github.com/sendgrid/sendgrid-go"}, []string{"SENDGRID_API_KEY"}},
		{"mailgun", "mailgun", []string{"mailgun.js", "mailgun-js"}, []string{"MAILGUN_API_KEY", "MAILGUN_WEBHOOK_SIGNING_KEY"}},
		{"postmark", "postmark", []string{"postmark", "postmarker"}, []string{"POSTMARK_SERVER_TOKEN", "POSTMARK_API_TOKEN"}},
		{"ses", "ses", []string{"@aws-sdk/client-ses", "@aws-sdk/client-sesv2"}, nil},
		{"twilio", "sms", []string{"twilio", "github.com/twilio/twilio-go"}, []string{"TWILIO_ACCOUNT_SID", "TWILIO_AUTH_TOKEN", "TWILIO_API_BASE"}},
		{"s3", "s3", []string{"@aws-sdk/client-s3", "aws-sdk", "boto3", "github.com/aws/aws-sdk-go-v2/service/s3"}, []string{"S3_ENDPOINT", "AWS_ENDPOINT_URL_S3", "S3_BUCKET", "AWS_S3_BUCKET"}},
		{"openai", "openai", []string{"openai", "github.com/sashabaranov/go-openai", "github.com/openai/openai-go"}, []string{"OPENAI_API_KEY", "OPENAI_BASE_URL"}},
		{"anthropic", "anthropic", []string{"@anthropic-ai/sdk", "anthropic", "github.com/anthropics/anthropic-sdk-go"}, []string{"ANTHROPIC_API_KEY", "ANTHROPIC_BASE_URL"}},
		{"paypal", "paypal", []string{"@paypal/checkout-server-sdk", "paypalrestsdk"}, []string{"PAYPAL_CLIENT_ID", "PAYPAL_CLIENT_SECRET"}},
		{"paddle", "paddle", []string{"@paddle/paddle-node-sdk", "paddle-python-sdk"}, []string{"PADDLE_API_KEY", "PADDLE_WEBHOOK_SECRET"}},
		{"slack", "slack", []string{"@slack/web-api", "slack-sdk", "slack_sdk", "github.com/slack-go/slack"}, []string{"SLACK_BOT_TOKEN", "SLACK_WEBHOOK_URL"}},
		{"upstash", "upstash", []string{"@upstash/redis", "@upstash/qstash", "@upstash/ratelimit", "upstash-redis", "qstash"}, []string{"UPSTASH_REDIS_REST_URL", "UPSTASH_REDIS_REST_TOKEN", "QSTASH_TOKEN"}},
		{"captcha", "captcha", []string{"@marsidev/react-turnstile"}, []string{"RECAPTCHA_SECRET_KEY", "TURNSTILE_SECRET_KEY", "HCAPTCHA_SECRET"}},
		{"fcm", "fcm", []string{"firebase-admin"}, []string{"FIREBASE_PROJECT_ID"}},
		{"webpush", "webpush", []string{"web-push", "pywebpush"}, []string{"VAPID_PUBLIC_KEY", "VAPID_PRIVATE_KEY"}},
		{"gcal", "gcal", []string{"@googleapis/calendar", "googleapis"}, []string{"GOOGLE_CALENDAR_ID"}},
		{"github", "github", []string{"@octokit/rest", "octokit", "pygithub", "github.com/google/go-github"}, []string{"GITHUB_CLIENT_ID", "GITHUB_TOKEN"}},
		{"oidc", "oidc", []string{"openid-client", "next-auth", "@auth/core", "authlib"}, []string{"OIDC_ISSUER", "OIDC_CLIENT_ID"}},
		{"sentry", "", []string{"@sentry/node", "@sentry/nextjs", "sentry-sdk", "github.com/getsentry/sentry-go"}, []string{"SENTRY_DSN"}},
		{"datadog", "", []string{"dd-trace"}, []string{"DD_API_KEY"}},
		{"algolia", "", []string{"algoliasearch"}, []string{"ALGOLIA_APP_ID"}},
		{"braintree", "", []string{"braintree"}, []string{"BRAINTREE_MERCHANT_ID"}},
		{"adyen", "", []string{"@adyen/api-library"}, []string{"ADYEN_API_KEY"}},
		{"segment", "", []string{"@segment/analytics-node"}, []string{"SEGMENT_WRITE_KEY"}},
		{"mixpanel", "", []string{"mixpanel"}, []string{"MIXPANEL_TOKEN"}},
		{"clerk", "", []string{"@clerk/nextjs", "@clerk/clerk-sdk-node"}, []string{"CLERK_SECRET_KEY"}},
		{"auth0", "", []string{"auth0", "express-openid-connect"}, []string{"AUTH0_CLIENT_SECRET"}},
	}
	for _, r := range rules {
		ev := ins.collectEvidence(r.deps...)
		for _, envName := range r.envs {
			for _, src := range ins.envSources[envName] {
				ev = appendUnique(ev, src)
			}
		}
		if len(ev) > 0 {
			ins.detected.Services = append(ins.detected.Services, DetectedService{
				Name:     r.name,
				Fake:     r.fake,
				Evidence: ev,
			})
		}
	}
}

func (ins *inspection) nodeStartScript() string {
	for _, key := range []string{"start", "serve", "dev"} {
		if strings.TrimSpace(ins.rawScripts[key]) != "" {
			return key
		}
	}
	return ""
}

func (ins *inspection) detectCommands() {
	if ins.django.library {
		return
	}
	if ins.djangoDir {
		ins.migrateCmd = append(ins.django.command(), "migrate", "--noinput")
		if ins.django.testProject {
			ins.migrateCmd = []string{pythonCommand(), "-m", "django", "migrate", "--noinput", "--run-syncdb"}
		}
		return
	}
	recordScript := func(key, raw string) {
		if redactScriptSecrets(raw) != raw {
			ins.redactedScripts = appendUnique(ins.redactedScripts, key)
		}
	}
	if key := ins.nodeStartScript(); key != "" {
		ins.startScript = key
		ins.startCmd = ins.rawScripts[key]
		recordScript(key, ins.startCmd)
	}
	for _, key := range []string{"db:migrate", "migrate", "prisma:migrate"} {
		if v, ok := ins.rawScripts[key]; ok && strings.TrimSpace(v) != "" {
			ins.migrateCmd = scriptCommand(ins.nodePkgMgr, key, v)
			recordScript(key, v)
			break
		}
	}
	if len(ins.migrateCmd) == 0 {
		switch {
		case ins.prismaDir:
			if repoDirExists(ins.dir, "prisma/migrations") {
				ins.migrateCmd = []string{"npx", "--no-install", "prisma", "migrate", "deploy"}
			} else {
				ins.migrateCmd = []string{"npx", "--no-install", "prisma", "db", "push"}
			}
		case ins.alembicIni:
			ins.migrateCmd = []string{"alembic", "upgrade", "head"}
		case ins.railsBin:
			ins.migrateCmd = []string{"bundle", "exec", "rails", "db:migrate"}
		}
	}
	for _, key := range []string{"seed", "db:seed"} {
		if v, ok := ins.rawScripts[key]; ok && strings.TrimSpace(v) != "" {
			ins.seedFile = ""
			ins.seedScriptBody = v
			ins.seedCmd = scriptCommand(ins.nodePkgMgr, key, v)
			recordScript(key, v)
			break
		}
	}
	for _, key := range []string{"scenario", "doppel:scenario"} {
		if v, ok := ins.rawScripts[key]; ok && strings.TrimSpace(v) != "" {
			ins.scenarioFile = ""
			ins.scenarioCmd = scriptCommand(ins.nodePkgMgr, key, v)
			recordScript(key, v)
			break
		}
	}
}

func (ins *inspection) hasDep(name string) bool {
	return len(ins.deps[strings.ToLower(name)]) > 0
}

func (ins *inspection) anyDep(names ...string) bool {
	for _, n := range names {
		low := strings.ToLower(n)
		if len(ins.deps[low]) > 0 {
			return true
		}
		for k := range ins.deps {
			if strings.HasPrefix(k, low+"/") {
				return true
			}
		}
	}
	return false
}

func (ins *inspection) collectEvidence(deps ...string) []string {
	var out []string
	for _, d := range deps {
		low := strings.ToLower(d)
		for k, srcs := range ins.deps {
			if k == low || strings.HasPrefix(k, low+"/") {
				for _, s := range srcs {
					out = appendUnique(out, s)
				}
			}
		}
	}
	slices.Sort(out)
	return out
}

func (ins *inspection) hasEnv(names ...string) bool {
	for _, n := range names {
		if len(ins.envSources[n]) > 0 {
			return true
		}
	}
	return false
}

func appendUnique(list []string, item string) []string {
	if item != "" && !slices.Contains(list, item) {
		return append(list, item)
	}
	return list
}

var errSymlink = errors.New("refusing symbolic link")

func validateRelNoSymlink(root, rel string) (string, os.FileInfo, error) {
	clean := filepath.ToSlash(filepath.Clean(rel))
	if clean == "." || clean == "" || !filepath.IsLocal(filepath.FromSlash(clean)) {
		return "", nil, fmt.Errorf("invalid relative path %q", rel)
	}
	cur := root
	var info os.FileInfo
	for _, part := range strings.Split(clean, "/") {
		cur = filepath.Join(cur, part)
		linfo, err := os.Lstat(cur)
		if err != nil {
			return "", nil, err
		}
		if linfo.Mode()&(fs.ModeSymlink|fs.ModeIrregular) != 0 {
			return "", nil, fmt.Errorf("%w %s", errSymlink, clean)
		}
		info = linfo
	}
	return cur, info, nil
}

func (ins *inspection) repoFileExists(rel string) bool {
	_, info, err := validateRelNoSymlink(ins.dir, rel)
	if err != nil {
		if errors.Is(err, errSymlink) {
			ins.warnings = appendUnique(ins.warnings, fmt.Sprintf("skipped symlinked %s during inspection", rel))
		}
		return false
	}
	if info.Mode().IsRegular() {
		ins.addProtected(rel)
		return true
	}
	return false
}

func repoDirExists(root, rel string) bool {
	_, info, err := validateRelNoSymlink(root, rel)
	return err == nil && info.IsDir()
}

func (ins *inspection) readRepoFileWarn(rel string) ([]byte, error) {
	data, err := readRepoFile(ins.dir, rel)
	if err == nil {
		ins.addProtected(rel)
	} else if errors.Is(err, errSymlink) {
		ins.warnings = appendUnique(ins.warnings, fmt.Sprintf("skipped symlinked %s during inspection", rel))
	}
	return data, err
}

func readRepoFile(root, rel string) ([]byte, error) {
	abs, info, err := validateRelNoSymlink(root, rel)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", rel)
	}
	f, err := os.Open(abs)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, maxFileBytes))
}

func parseDotEnv(data []byte, fn func(key, val string)) {
	data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	data = bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n"))
	data = bytes.ReplaceAll(data, []byte("\r"), []byte("\n"))
	i := 0
	for i < len(data) {
		for i < len(data) && (data[i] == ' ' || data[i] == '\t') {
			i++
		}
		if i >= len(data) {
			break
		}
		if data[i] == '\n' {
			i++
			continue
		}
		if data[i] == '#' {
			for i < len(data) && data[i] != '\n' {
				i++
			}
			continue
		}
		if bytes.HasPrefix(data[i:], []byte("export")) && i+6 < len(data) && (data[i+6] == ' ' || data[i+6] == '\t') {
			i += 6
			for i < len(data) && (data[i] == ' ' || data[i] == '\t') {
				i++
			}
		}
		eq := i
		for eq < len(data) && data[eq] != '\n' && data[eq] != '=' && data[eq] != '#' {
			eq++
		}
		if eq >= len(data) || data[eq] != '=' {
			for i < len(data) && data[i] != '\n' {
				i++
			}
			continue
		}
		rawKey := strings.TrimSpace(string(data[i:eq]))
		i = eq + 1
		for i < len(data) && (data[i] == ' ' || data[i] == '\t') {
			i++
		}
		var val string
		if i < len(data) && (data[i] == '"' || data[i] == '\'' || data[i] == '`') {
			q := data[i]
			i++
			valStart := i
			for i < len(data) {
				if q != '\'' && data[i] == '\\' && i+1 < len(data) {
					i += 2
					continue
				}
				if data[i] == q {
					break
				}
				i++
			}
			val = string(data[valStart:i])
			if i < len(data) && data[i] == q {
				i++
			}
			for i < len(data) && data[i] != '\n' {
				i++
			}
		} else {
			valStart := i
			for i < len(data) && data[i] != '\n' {
				i++
			}
			lineVal := string(data[valStart:i])
			if idx := strings.Index(lineVal, " #"); idx >= 0 {
				lineVal = lineVal[:idx]
			}
			val = strings.TrimSpace(lineVal)
		}
		if isEnvKey(rawKey) {
			fn(rawKey, val)
		}
	}
}

func isEnvKey(s string) bool {
	if len(s) == 0 || !isEnvKeyStart(s[0]) {
		return false
	}
	for i := 1; i < len(s); i++ {
		if !isEnvKeyCont(s[i]) {
			return false
		}
	}
	return true
}

func isEnvKeyStart(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_'
}

func isEnvKeyCont(b byte) bool {
	return isEnvKeyStart(b) || (b >= '0' && b <= '9') || b == '.' || b == '-'
}

func redactScriptSecrets(s string) string {
	s = scriptURLSecretPat.ReplaceAllString(s, "${1}<redacted>${3}")
	s = scriptURLUserTokenPat.ReplaceAllString(s, "${1}<redacted>${3}")
	s = redactURLQueryParams(s)
	s = replaceSubmatchGroupIf(s, scriptAuthHeaderPat, 2, func(sub []string) (string, bool) {
		return "<redacted>", !isEnvVarRef(sub[2])
	})
	skipURLOrEnv := func(sub []string) (string, bool) {
		pass := sub[5]
		if pass == "" || strings.HasPrefix(pass, "//") || isEnvVarRef(pass) {
			return "", false
		}
		return "<redacted>", true
	}
	s = replaceSubmatchGroupIf(s, scriptUserPassDoublePat, 5, skipURLOrEnv)
	s = replaceSubmatchGroupIf(s, scriptUserPassSinglePat, 5, skipURLOrEnv)
	s = replaceSubmatchGroupIf(s, scriptUserPassBarePat, 5, skipURLOrEnv)
	s = replaceSubmatchGroupIf(s, scriptRedisAuthPat, 4, func(sub []string) (string, bool) {
		return "<redacted>", !isEnvVarRef(sub[4])
	})
	s = replaceSubmatchGroupIf(s, scriptMySQLPassPat, 3, func(sub []string) (string, bool) {
		return "<redacted>", !isEnvVarRef(sub[3])
	})
	s = replaceSubmatchGroupIf(s, scriptDockerLoginPassPat, 4, func(sub []string) (string, bool) {
		return "<redacted>", !isEnvVarRef(sub[4])
	})
	s = replaceSubmatchGroupIf(s, scriptAWSConfigSetPat, 4, func(sub []string) (string, bool) {
		return "<redacted>", !isEnvVarRef(sub[4])
	})
	s = replaceSubmatchGroupIf(s, scriptAssignGenericPat, 3, func(sub []string) (string, bool) {
		key, val := sub[2], sub[3]
		if !isSensitiveKeyName(key, keyContextAssign) || isEnvVarRef(val) || (isKeyPathFlag(key) && isLikelyKeyFilePath(val)) {
			return "", false
		}
		return "<redacted>", true
	})
	s = replaceSubmatchGroupIf(s, scriptFlagGenericPat, 4, func(sub []string) (string, bool) {
		key, val := sub[2], sub[4]
		if !isSensitiveKeyName(key, keyContextFlag) || isEnvVarRef(val) || (isKeyPathFlag(key) && isLikelyKeyFilePath(val)) {
			return "", false
		}
		if strings.HasPrefix(val, "--") || (len(val) == 2 && val[0] == '-') {
			return "", false
		}
		return "<redacted>", true
	})
	return scriptBareTokenPat.ReplaceAllString(s, "<redacted>")
}

type keyContext int

const (
	keyContextAssign keyContext = iota
	keyContextFlag
	keyContextURLQuery
)

func redactURLQueryParams(s string) string {
	return scriptQueryChainPat.ReplaceAllStringFunc(s, func(chain string) string {
		parts := strings.Split(chain[1:], "&")
		changed := false
		for i, p := range parts {
			rawKey, val, ok := strings.Cut(p, "=")
			if !ok || rawKey == "" || val == "" || val == "<redacted>" {
				continue
			}
			if isSensitiveKeyName(rawKey, keyContextURLQuery) && !isEnvVarRef(val) {
				parts[i] = rawKey + "=<redacted>"
				changed = true
			}
		}
		if !changed {
			return chain
		}
		return chain[:1] + strings.Join(parts, "&")
	})
}

func replaceSubmatchGroupIf(s string, pat *regexp.Regexp, group int, repl func(sub []string) (string, bool)) string {
	locs := pat.FindAllStringSubmatchIndex(s, -1)
	if len(locs) == 0 {
		return s
	}
	numGroups := pat.NumSubexp() + 1
	var b strings.Builder
	last := 0
	changed := false
	for _, loc := range locs {
		gs, ge := loc[2*group], loc[2*group+1]
		if gs < 0 || ge < 0 {
			continue
		}
		subs := make([]string, numGroups)
		for i := range numGroups {
			if loc[2*i] >= 0 && loc[2*i+1] >= 0 {
				subs[i] = s[loc[2*i]:loc[2*i+1]]
			}
		}
		if subs[group] == "<redacted>" {
			continue
		}
		val, ok := repl(subs)
		if !ok || subs[group] == val {
			continue
		}
		b.WriteString(s[last:gs])
		b.WriteString(val)
		last = ge
		changed = true
	}
	if !changed {
		return s
	}
	b.WriteString(s[last:])
	return b.String()
}

func decodeKeyName(raw string) string {
	cur := raw
	for range 2 {
		next, err := url.QueryUnescape(cur)
		if err != nil {
			next, err = url.PathUnescape(cur)
			if err != nil {
				break
			}
		}
		if next == cur {
			break
		}
		cur = next
	}
	return cur
}

func isSensitiveKeyName(raw string, ctx keyContext) bool {
	key := strings.TrimLeft(raw, "-")
	key = strings.ToLower(decodeKeyName(key))
	if key == "" {
		return false
	}
	for _, sub := range []string{
		"secret", "token", "password", "passwd", "passphrase",
		"credential", "dsn", "apikey", "accesskey", "secretkey",
		"privatekey", "signingkey", "authkey", "bearer", "jwt",
	} {
		if strings.Contains(key, sub) {
			return true
		}
	}
	tokens := strings.FieldsFunc(key, func(r rune) bool {
		return r == '_' || r == '-' || r == '.' || r == '/' || r == ':' || r == '[' || r == ']' || r == ' ' || r == '\t'
	})
	if len(tokens) == 0 {
		return false
	}
	if ctx == keyContextFlag {
		last := tokens[len(tokens)-1]
		return last == "key" || last == "pass" || last == "pwd" || last == "auth"
	}
	for _, tok := range tokens {
		switch tok {
		case "key", "pass", "pwd", "auth":
			return true
		case "sig", "signature":
			if ctx == keyContextURLQuery {
				return true
			}
		}
	}
	return false
}

func trimMatchingQuotes(val string) string {
	val = strings.TrimSpace(val)
	if len(val) >= 2 {
		if (val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'') {
			return val[1 : len(val)-1]
		}
	}
	return val
}

func isEnvVarRef(val string) bool {
	if len(val) >= 2 && val[0] == '\'' && val[len(val)-1] == '\'' {
		return false
	}
	v := trimMatchingQuotes(val)
	if len(v) < 2 {
		return false
	}
	if strings.HasPrefix(v, "${") && strings.HasSuffix(v, "}") {
		return isPlainIdent(v[2 : len(v)-1])
	}
	if strings.HasPrefix(v, "$") {
		return isPlainIdent(v[1:])
	}
	if len(v) >= 3 && strings.HasPrefix(v, "%") && strings.HasSuffix(v, "%") {
		return isPlainIdent(v[1 : len(v)-1])
	}
	return false
}

func isPlainIdent(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		ok := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c == '_' || (i > 0 && c >= '0' && c <= '9')
		if !ok {
			return false
		}
	}
	return true
}

func isKeyPathFlag(raw string) bool {
	key := strings.ReplaceAll(strings.ToLower(strings.TrimLeft(raw, "-")), "-", "_")
	if key != "key" && !strings.HasSuffix(key, "_key") {
		return false
	}
	for _, s := range []string{"api", "secret", "auth", "access", "signing"} {
		if strings.Contains(key, s) {
			return false
		}
	}
	return true
}

func isLikelyKeyFilePath(val string) bool {
	v := trimMatchingQuotes(val)
	if v == "" || strings.Contains(v, "://") || strings.Contains(v, "=") {
		return false
	}
	switch strings.ToLower(path.Ext(strings.ReplaceAll(v, "\\", "/"))) {
	case ".pem", ".key", ".crt", ".cer", ".pub", ".p12", ".pfx", ".jks", ".der", ".keystore", ".truststore":
		return true
	}
	for _, prefix := range []string{"./", "../", "~/"} {
		if strings.HasPrefix(v, prefix) {
			return true
		}
	}
	return strings.HasPrefix(v, "/") && strings.Contains(v[1:], "/")
}

func sanitizeProjectName(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	s = strings.TrimPrefix(s, "@")
	s = strings.ReplaceAll(s, "/", "-")
	return s
}

func detectNodePkgMgr(dir string) string {
	for _, item := range []struct {
		file string
		mgr  string
	}{
		{"pnpm-lock.yaml", "pnpm"},
		{"yarn.lock", "yarn"},
		{"bun.lock", "bun"},
		{"bun.lockb", "bun"},
		{"package-lock.json", "npm"},
		{"npm-shrinkwrap.json", "npm"},
	} {
		if _, info, err := validateRelNoSymlink(dir, item.file); err == nil && info.Mode().IsRegular() {
			return item.mgr
		}
	}
	return "npm"
}

func detectPythonPkgMgr(dir string) string {
	for _, item := range []struct {
		file string
		mgr  string
	}{
		{"uv.lock", "uv"},
		{"poetry.lock", "poetry"},
		{"Pipfile.lock", "pipenv"},
		{"Pipfile", "pipenv"},
	} {
		if _, info, err := validateRelNoSymlink(dir, item.file); err == nil && info.Mode().IsRegular() {
			return item.mgr
		}
	}
	return "pip"
}

func isEnvFile(name string) bool {
	return name == ".env" || strings.HasPrefix(name, ".env.")
}

func isSampleEnvFile(name string) bool {
	return strings.HasSuffix(name, ".example") || strings.HasSuffix(name, ".sample") || strings.HasSuffix(name, ".template") || strings.HasSuffix(name, ".dist")
}

func isComposeFile(name string) bool {
	return name == "compose.yml" || name == "compose.yaml" || name == "docker-compose.yml" || name == "docker-compose.yaml"
}

func isSourceFile(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".js", ".jsx", ".ts", ".tsx", ".mjs", ".cjs", ".py", ".go", ".rb":
		return true
	}
	return false
}

func isGeneratedStubSeed(rel string) bool {
	switch rel {
	case "doppel-seed.mjs", "doppel-seed.js", "doppel-seed.ts", "doppel-seed.py", "doppel-seed.rb", "doppel-seed.sh", "doppel/seed/main.go":
		return true
	}
	return false
}

func isGeneratedStubScenario(rel string) bool {
	switch rel {
	case "doppel-scenario.mjs", "doppel-scenario.js", "doppel-scenario.ts", "doppel-scenario.py", "doppel-scenario.rb", "doppel-scenario.sh", "doppel/scenario/main.go":
		return true
	}
	return false
}

func stubRuntimeFor(detectedRuntime, entryFile string) string {
	if detectedRuntime != "unknown" && detectedRuntime != "" {
		return detectedRuntime
	}
	switch strings.ToLower(path.Ext(entryFile)) {
	case ".js", ".mjs", ".cjs", ".ts":
		return "node"
	case ".py":
		return "python"
	case ".rb":
		return "ruby"
	case ".go":
		return "go"
	default:
		return "unknown"
	}
}

func stubMatchesRuntime(runtime, rel string) bool {
	switch runtime {
	case "go":
		return strings.HasSuffix(rel, ".go")
	case "node":
		return strings.HasSuffix(rel, ".mjs") || strings.HasSuffix(rel, ".js") || strings.HasSuffix(rel, ".ts") || strings.HasSuffix(rel, ".cjs")
	case "python":
		return strings.HasSuffix(rel, ".py")
	case "ruby":
		return strings.HasSuffix(rel, ".rb")
	case "unknown":
		return strings.HasSuffix(rel, ".sh")
	}
	return false
}

func userScript(runtime string, files []string) string {
	for _, rel := range files {
		if runtime == "unknown" || stubMatchesRuntime(runtime, rel) {
			return rel
		}
	}
	return ""
}

func selectGoEntrypoint(mains []string) string {
	sorted := slices.Clone(mains)
	slices.Sort(sorted)
	for _, rel := range sorted {
		if rel == "main.go" {
			return rel
		}
	}
	for _, rel := range sorted {
		parts := strings.Split(rel, "/")
		if len(parts) == 3 && parts[0] == "cmd" && parts[2] == "main.go" {
			return rel
		}
	}
	for _, rel := range sorted {
		if !strings.HasPrefix(rel, "examples/") && !strings.HasPrefix(rel, "example/") && !strings.HasPrefix(rel, "testdata/") && !strings.HasPrefix(rel, "tools/") {
			return rel
		}
	}
	return sorted[0]
}

func selectEntrypoint(runtime string, candidates []string) string {
	var matching []string
	for _, rel := range candidates {
		if entryMatchesRuntime(runtime, rel) {
			matching = append(matching, rel)
		}
	}
	if len(matching) == 0 {
		if runtime != "unknown" {
			return ""
		}
		matching = slices.Clone(candidates)
	}
	slices.SortFunc(matching, func(a, b string) int {
		da := strings.Count(a, "/")
		db := strings.Count(b, "/")
		if da != db {
			return da - db
		}
		return strings.Compare(a, b)
	})
	return matching[0]
}

func entryMatchesRuntime(runtime, rel string) bool {
	ext := strings.ToLower(path.Ext(rel))
	switch runtime {
	case "node":
		return ext == ".js" || ext == ".mjs" || ext == ".ts" || ext == ".cjs"
	case "python":
		return ext == ".py"
	case "ruby":
		return ext == ".rb"
	case "go":
		return ext == ".go"
	default:
		return true
	}
}

func isEntrypointCandidate(rel string) bool {
	switch rel {
	case "server.js", "server.ts", "server.mjs", "server.cjs",
		"src/server.ts", "src/server.js", "src/server.mjs", "src/server.cjs",
		"index.js", "index.ts", "index.mjs", "index.cjs",
		"src/index.ts", "src/index.js", "src/index.mjs", "src/index.cjs",
		"app.js", "app.ts", "app.mjs", "app.cjs",
		"src/app.ts", "src/app.js", "src/app.mjs", "src/app.cjs",
		"app.py", "main.py", "src/main.py", "app.rb":
		return true
	}
	return false
}

func isSeedCandidate(rel string) bool {
	switch rel {
	case "seed.ts", "seed.js", "seed.mjs", "seed.cjs", "src/seed.ts", "src/seed.js", "src/seed.mjs", "src/seed.cjs", "prisma/seed.ts", "prisma/seed.js", "seed.py", "seed.rb":
		return true
	}
	return false
}

func isScenarioCandidate(rel string) bool {
	switch rel {
	case "scenario.ts", "scenario.js", "scenario.mjs", "scenario.cjs", "scenario.py", "scenario.rb":
		return true
	}
	return false
}

func containsWordInsensitive(haystack, needle string) bool {
	low := strings.ToLower(haystack)
	nlow := strings.ToLower(needle)
	idx := 0
	for {
		pos := strings.Index(low[idx:], nlow)
		if pos < 0 {
			return false
		}
		start := idx + pos
		end := start + len(nlow)
		leftOK := start == 0 || !isIdentChar(low[start-1])
		rightOK := end == len(low) || !isIdentChar(low[end])
		if leftOK && rightOK {
			return true
		}
		idx = end
	}
}

func isIdentChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '_' || b == '-'
}

func scriptCommand(pkgMgr, scriptName, raw string) []string {
	hasURLQueryOrUser := strings.Contains(raw, "://") && strings.ContainsAny(raw, "?#@")
	if !hasURLQueryOrUser && redactScriptSecrets(raw) == raw {
		if fields, ok := splitSimpleCommand(raw); ok && len(fields) > 0 {
			switch fields[0] {
			case "node", "python", "python3", "ruby":
				return fields
			}
		}
	}
	if pkgMgr == "" {
		pkgMgr = "npm"
	}
	return []string{pkgMgr, "run", scriptName}
}

func splitSimpleCommand(raw string) ([]string, bool) {
	if strings.ContainsAny(raw, "&|;><$`\n\r") {
		return nil, false
	}
	if strings.ContainsAny(raw, `"'\`) {
		return nil, false
	}
	fields := strings.Fields(raw)
	if len(fields) == 0 {
		return nil, false
	}
	if strings.Contains(fields[0], "=") {
		return nil, false
	}
	return fields, true
}

func commandForFile(runtime, rel string) []string {
	switch runtime {
	case "node":
		if strings.HasSuffix(rel, ".ts") {
			return []string{"node", "--experimental-strip-types", "--no-warnings", rel}
		}
		return []string{"node", rel}
	case "python":
		return []string{pythonCommand(), rel}
	case "go":
		dir := path.Dir(rel)
		if dir == "." {
			return []string{"go", "run", "."}
		}
		return []string{"go", "run", "./" + dir}
	case "ruby":
		return []string{"ruby", rel}
	default:
		switch strings.ToLower(path.Ext(rel)) {
		case ".ts":
			return []string{"node", "--experimental-strip-types", "--no-warnings", rel}
		case ".js", ".mjs", ".cjs":
			return []string{"node", rel}
		case ".py":
			return []string{pythonCommand(), rel}
		case ".rb":
			return []string{"ruby", rel}
		default:
			return []string{"sh", rel}
		}
	}
}
