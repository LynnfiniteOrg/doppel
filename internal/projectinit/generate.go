package projectinit

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/LynnfiniteOrg/doppel/internal/config"
	"github.com/LynnfiniteOrg/doppel/internal/engine"
	"github.com/LynnfiniteOrg/doppel/internal/envvars"
	"github.com/LynnfiniteOrg/doppel/internal/fakes"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/fake"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/mail"
)

type Options struct {
	Dir        string
	ConfigPath string
	DryRun     bool
	Force      bool
}

type PlannedFile struct {
	Path   string `json:"path"`
	Kind   string `json:"kind"`
	Action string `json:"action"`
}

type Result struct {
	Dir         string         `json:"dir"`
	ConfigPath  string         `json:"config_path"`
	DryRun      bool           `json:"dry_run"`
	Detected    Detected       `json:"detected"`
	Files       []PlannedFile  `json:"files"`
	Config      map[string]any `json:"config"`
	ManualSteps []string       `json:"manual_steps"`
	Warnings    []string       `json:"warnings"`
}

func Run(opts Options) (*Result, error) {
	dir := opts.Dir
	if dir == "" {
		dir = "."
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	linfo, err := os.Lstat(absDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, &engine.Error{Code: engine.ErrUsage, Message: fmt.Sprintf("directory %q does not exist", dir)}
		}
		return nil, err
	}
	if linfo.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
		return nil, &engine.Error{Code: engine.ErrUsage, Message: fmt.Sprintf("refusing to initialize symbolic link directory %q", dir)}
	}
	if !linfo.IsDir() {
		return nil, &engine.Error{Code: engine.ErrUsage, Message: fmt.Sprintf("%q is not a directory", dir)}
	}

	configPath := opts.ConfigPath
	if configPath == "" {
		configPath = filepath.Join(absDir, config.DefaultFile)
	} else if !filepath.IsAbs(configPath) {
		configPath, err = filepath.Abs(configPath)
		if err != nil {
			return nil, err
		}
	}

	cfgDir := filepath.Dir(configPath)
	cfgDirInfo, err := os.Lstat(cfgDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, &engine.Error{Code: engine.ErrUsage, Message: fmt.Sprintf("--config directory %s does not exist", cfgDir)}
		}
		return nil, err
	}
	if cfgDirInfo.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
		return nil, &engine.Error{Code: engine.ErrUsage, Message: fmt.Sprintf("refusing to write --config through symbolic link %s", cfgDir)}
	}
	if !os.SameFile(linfo, cfgDirInfo) {
		return nil, &engine.Error{Code: engine.ErrUsage, Message: fmt.Sprintf("--config (%s) must reside in the inspected directory %s", configPath, absDir)}
	}
	cfgRel := filepath.ToSlash(filepath.Base(configPath))
	if runtime.GOOS == "windows" && (strings.HasSuffix(cfgRel, ".") || strings.HasSuffix(cfgRel, " ")) {
		return nil, &engine.Error{Code: engine.ErrUsage, Message: fmt.Sprintf("invalid --config filename %q", cfgRel)}
	}
	configPath = filepath.Join(absDir, cfgRel)

	ins, err := inspectRepo(absDir)
	if err != nil {
		return nil, err
	}

	plan := buildPlan(ins, absDir, absDir, cfgRel)
	cfgBytes, err := json.MarshalIndent(plan.config, "", "  ")
	if err != nil {
		return nil, err
	}
	cfgBytes = append(cfgBytes, '\n')

	if _, err := config.Parse(cfgBytes, absDir, configPath); err != nil {
		return nil, fmt.Errorf("drafted config failed validation: %w", err)
	}

	if err := checkConfigCollisions(absDir, configPath, cfgRel, ins, plan); err != nil {
		return nil, err
	}

	targets := make([]plannedTarget, 0, 1+len(plan.stubs))
	targets = append(targets, plannedTarget{
		relPath:  cfgRel,
		absPath:  configPath,
		kind:     "config",
		data:     cfgBytes,
		mode:     0o644,
		isConfig: true,
		force:    opts.Force,
	})
	for _, stub := range plan.stubs {
		targets = append(targets, plannedTarget{
			relPath: stub.relPath,
			absPath: stub.absPath,
			kind:    stub.kind,
			data:    []byte(stub.content),
			mode:    stub.mode,
		})
	}

	exists := make([]bool, len(targets))
	for i, target := range targets {
		ex, perr := preflightTarget(absDir, target.relPath, target.force, target.isConfig, opts.DryRun)
		if perr != nil {
			return nil, perr
		}
		exists[i] = ex
	}

	res := &Result{
		Dir:         absDir,
		ConfigPath:  configPath,
		DryRun:      opts.DryRun,
		Detected:    ins.detected,
		Files:       make([]PlannedFile, len(targets)),
		Config:      plan.config,
		ManualSteps: plan.manualSteps,
		Warnings:    append([]string{}, ins.warnings...),
	}

	if opts.DryRun {
		for i, target := range targets {
			action := "would_create"
			if exists[i] {
				if target.force {
					action = "would_overwrite"
				} else {
					action = "would_skip"
					if target.isConfig {
						res.Warnings = append(res.Warnings, fmt.Sprintf("%s already exists; pass --force to overwrite", target.relPath))
					} else {
						res.Warnings = append(res.Warnings, fmt.Sprintf("would keep existing %s", target.relPath))
					}
				}
			}
			res.Files[i] = PlannedFile{Path: target.relPath, Kind: target.kind, Action: action}
		}
		return res, nil
	}

	writeOrder := make([]int, 0, len(targets))
	for i := 1; i < len(targets); i++ {
		writeOrder = append(writeOrder, i)
	}
	writeOrder = append(writeOrder, 0)
	for _, i := range writeOrder {
		target := targets[i]
		action, werr := writeTargetAtomic(absDir, target.relPath, target.data, target.mode, target.force, target.isConfig)
		if werr != nil {
			return nil, werr
		}
		if action == "skipped" {
			res.Warnings = append(res.Warnings, fmt.Sprintf("kept existing %s", target.relPath))
		}
		res.Files[i] = PlannedFile{Path: target.relPath, Kind: target.kind, Action: action}
	}

	return res, nil
}

type plannedTarget struct {
	relPath  string
	absPath  string
	kind     string
	data     []byte
	mode     os.FileMode
	isConfig bool
	force    bool
}

type plannedStub struct {
	relPath string
	absPath string
	kind    string
	content string
	mode    os.FileMode
}

type initPlan struct {
	config          map[string]any
	stubs           []plannedStub
	manualSteps     []string
	referencedFiles []string
}

func buildPlan(ins *inspection, repoDir, cfgDir, cfgRel string) initPlan {
	var steps []string
	envMap := map[string]string{}
	appEnv := map[string]string{
		"PORT": "${" + envvars.Port + "}",
	}
	wired := map[string]string{
		"PORT": "app.env.PORT",
	}

	for _, name := range []string{"APP_PORT", "HTTP_PORT"} {
		if ins.hasEnv(name) {
			appEnv[name] = "${" + envvars.Port + "}"
			wired[name] = "app.env." + name
		}
	}
	for _, name := range []string{"PUBLIC_URL", "APP_URL", "BASE_URL", "NEXT_PUBLIC_APP_URL"} {
		if ins.hasEnv(name) {
			appEnv[name] = "${" + envvars.AppURL + "}"
			wired[name] = "app.env." + name
		}
	}

	hasSQLite, hasPostgres := false, false
	var unsupportedDBs []string
	for _, db := range ins.detected.Databases {
		switch db.Type {
		case "sqlite":
			hasSQLite = true
		case "postgres":
			hasPostgres = true
		default:
			unsupportedDBs = appendUnique(unsupportedDBs, db.Type)
		}
	}

	stateType := "sqlite"
	if hasPostgres && !hasSQLite {
		stateType = "postgres"
	}
	if ins.django.backend != "" {
		stateType = ins.django.backend
		steps = append(steps, fmt.Sprintf("Django settings %s default to %s. To override, change state.type and the matching env mappings together (doppel help config).", ins.django.module, stateType))
	} else if hasPostgres && hasSQLite {
		steps = append(steps, "Both sqlite and postgres were detected; drafted sqlite by default (switch state.type to \"postgres\" if preferred).")
	}
	if !hasPostgres && !hasSQLite {
		steps = append(steps, fmt.Sprintf("No SQLite or Postgres driver was detected; confirm state.type and database connection env vars in %s.", cfgRel))
	}
	if len(unsupportedDBs) > 0 {
		steps = append(steps, fmt.Sprintf("Detected %s; doppel manages state only for sqlite and postgres (use fakes.upstash for Upstash Redis).", strings.Join(unsupportedDBs, ", ")))
	}

	stateMap := map[string]any{"type": stateType}
	dbBase := safeDBIdentifier(ins.detected.Name)
	if stateType == "postgres" {
		stateMap["database"] = dbBase
	} else {
		stateMap["databases"] = []string{dbBase + ".db"}
	}

	wireDBEnv(ins, stateType, envMap, wired, &steps)
	if ins.django.testProject {
		if envMap["DJANGO_SETTINGS_MODULE"] == "" {
			envMap["DJANGO_SETTINGS_MODULE"] = ins.django.module
		}
		steps = append(steps, "manage.py selects a Django test project. Install its test dependencies and review python -m django migrate --run-syncdb for apps without migrations.",
			fmt.Sprintf("If the test project only allows localhost, create doppel_settings.py with 'from %s import *' and 'ALLOWED_HOSTS = [\"127.0.0.1\", \"localhost\"]' on separate lines. Set env.DJANGO_SETTINGS_MODULE to doppel_settings and choose a working test URL for readiness, seed and scenario.", ins.django.module))
	}
	if ins.djangoDir && ins.hasEnv("ALLOWED_HOSTS") {
		appEnv["ALLOWED_HOSTS"] = "127.0.0.1,localhost"
		wired["ALLOWED_HOSTS"] = "app.env.ALLOWED_HOSTS"
		steps = append(steps, "Check that ALLOWED_HOSTS accepts comma-separated host names for local requests.")
	}
	if ins.prismaDir {
		envMap["CHECKPOINT_DISABLE"] = "1"
		envMap["PRISMA_HIDE_UPDATE_MESSAGE"] = "1"
	}

	var fileDirs []string
	for name := range ins.envSources {
		switch {
		case name == "UPLOAD_DIR":
			envMap[name] = "${" + envvars.FilesDir + "}/uploads"
			wired[name] = "env." + name
			fileDirs = appendUnique(fileDirs, "uploads")
		case name == "RECEIPTS_DIR":
			envMap[name] = "${" + envvars.FilesDir + "}/receipts"
			wired[name] = "env." + name
			fileDirs = appendUnique(fileDirs, "receipts")
		case name == "FILES_DIR" || name == "STORAGE_DIR" || name == "DATA_DIR" || strings.HasSuffix(name, "_FILES_DIR"):
			envMap[name] = "${" + envvars.FilesDir + "}"
			wired[name] = "env." + name
		}
	}

	fakesMap := wireFakes(ins, cfgRel, envMap, wired, &steps)

	appCmd, cmdInferred := chooseAppCommand(ins)
	if ins.hasDep("next") && slices.Equal(strings.Fields(ins.startCmd), []string{"next", "start"}) {
		steps = append(steps, "Run the Next.js production build in both checkouts before checking them. Rebuild after edits because next start serves the existing .next output.")
	}
	if cmdInferred {
		steps = append(steps, fmt.Sprintf("Verify app.command (%s) starts the server listening on ${%s} or ${%s}.", strings.Join(appCmd, " "), envvars.Port, envvars.AppSocket))
	}
	if len(appCmd) > 0 {
		switch appCmd[0] {
		case "npm", "pnpm", "yarn", "bun":
			steps = append(steps, fmt.Sprintf("Prefer a direct runtime command (such as node ...) over the %q wrapper in app.command so doppel shims reach the app process directly.", strings.Join(appCmd, " ")))
		}
	}
	for _, scriptKey := range ins.redactedScripts {
		steps = append(steps, fmt.Sprintf("Move inline credentials out of package script %q into deterministic local test values in %s env.", scriptKey, cfgRel))
	}
	if ins.detected.ReadyPath == "/" {
		steps = append(steps, "Set app.ready.path to a side-effect-free health endpoint (defaulted to \"/\").")
	}
	if ins.detected.Runtime == "go" {
		steps = append(steps, fmt.Sprintf("Go servers do not load the Node socket shim; bind ${%s} or configure runtime.image for isolated TCP networking.", envvars.AppSocket))
	}
	if ins.detected.Runtime == "ruby" && ins.railsBin && ins.hasDep("puma") {
		steps = append(steps, fmt.Sprintf("For Rails on a Unix host, bind Puma to the private socket (bundle exec puma -C - -b unix://${%s}) or configure runtime.image for isolated TCP networking.", envvars.AppSocket))
	}

	var stubs []plannedStub
	setupCmds := [][]string{}
	seedCmds := [][]string{}
	runSetupCmds := [][]string{}

	if len(ins.migrateCmd) > 0 {
		setupCmds = append(setupCmds, ins.migrateCmd)
		runSetupCmds = append(runSetupCmds, ins.migrateCmd)
	}

	stubRT := stubRuntimeFor(ins.detected.Runtime, ins.entryFile)

	if len(ins.seedCmd) > 0 {
		if seedUsesAppURL(repoDir, ins.seedCmd, ins.seedScriptBody, ins.seedFile) {
			seedCmds = append(seedCmds, ins.seedCmd)
		} else {
			setupCmds = append(setupCmds, ins.seedCmd)
		}
		steps = append(steps, fmt.Sprintf("Verify whether the detected seed command belongs in snapshot.setup (offline DB writes before app start) or snapshot.seed (HTTP requests using ${%s}).", envvars.AppURL))
	} else {
		relPath, content, mode, cmd := seedStub(stubRT, ins.detected.ReadyPath)
		stubs = append(stubs, plannedStub{
			relPath: relPath,
			absPath: filepath.Join(cfgDir, filepath.FromSlash(relPath)),
			kind:    "seed",
			content: content,
			mode:    mode,
		})
		seedCmds = append(seedCmds, cmd)
		steps = append(steps, fmt.Sprintf("Expand %s to seed realistic baseline data before snapshots are forked.", relPath))
	}

	var defaultScenarioCmd []string
	if len(ins.scenarioCmd) > 0 {
		defaultScenarioCmd = ins.scenarioCmd
	} else {
		relPath, content, mode, cmd := scenarioStub(stubRT, ins.detected.ReadyPath, ins.djangoDir || ins.django.library)
		stubs = append(stubs, plannedStub{
			relPath: relPath,
			absPath: filepath.Join(cfgDir, filepath.FromSlash(relPath)),
			kind:    "scenario",
			content: content,
			mode:    mode,
		})
		defaultScenarioCmd = cmd
		steps = append(steps, fmt.Sprintf("Expand %s to exercise the critical user flows, database tables, and external services.", relPath))
	}

	var unwired []string
	for _, name := range slices.Sorted(maps.Keys(ins.envSources)) {
		srcs := slices.Clone(ins.envSources[name])
		slices.Sort(srcs)
		w := wired[name]
		ins.detected.EnvVars = append(ins.detected.EnvVars, DetectedEnvVar{
			Name:    name,
			WiredTo: w,
			Source:  strings.Join(srcs, ", "),
		})
		if w == "" && !isStandardRuntimeEnv(name) {
			unwired = append(unwired, name)
		}
	}
	if len(unwired) > 12 {
		steps = append(steps, fmt.Sprintf("Review %d unwired environment names in detected.env_vars with init --dry-run --json. Supply only required local values in %s env.", len(unwired), cfgRel))
	} else if len(unwired) > 0 {
		steps = append(steps, fmt.Sprintf("Review unwired env vars and add deterministic local values in %s env if required at startup: %s.", cfgRel, strings.Join(unwired, ", ")))
	}
	configFlag := ""
	if cfgRel != config.DefaultFile {
		configFlag = " --config " + shellQuote(cfgRel)
	}
	steps = append(steps, "After reviewing the config, run doppel snapshot"+configFlag+" from the project directory.",
		"Run doppel check"+configFlag+" --code . --json twice. Verify both runs succeeded and coverage.endpoints shows the intended paths and statuses. See doppel help check to compare a second checkout.")

	cfg := map[string]any{
		"name":  ins.detected.Name,
		"state": stateMap,
		"app": map[string]any{
			"command": appCmd,
			"env":     appEnv,
			"ready": map[string]any{
				"path":    ins.detected.ReadyPath,
				"timeout": "30s",
			},
		},
		"scenarios": map[string]any{
			"default": map[string]any{
				"command": defaultScenarioCmd,
				"env": map[string]string{
					"APP_URL": "${" + envvars.AppURL + "}",
				},
			},
		},
	}
	if len(fileDirs) > 0 {
		slices.Sort(fileDirs)
		cfg["files"] = map[string]any{"dirs": fileDirs}
	}
	if len(envMap) > 0 {
		cfg["env"] = envMap
	}
	if len(setupCmds) > 0 || len(seedCmds) > 0 {
		snap := map[string]any{}
		if len(setupCmds) > 0 {
			snap["setup"] = setupCmds
		}
		if len(seedCmds) > 0 {
			snap["seed"] = seedCmds
		}
		cfg["snapshot"] = snap
	}
	if len(runSetupCmds) > 0 {
		cfg["run"] = map[string]any{"setup": runSetupCmds}
	}
	if len(fakesMap) > 0 {
		cfg["fakes"] = fakesMap
	}

	var referenced []string
	for _, argv := range append([][]string{appCmd, defaultScenarioCmd}, append(setupCmds, append(seedCmds, runSetupCmds...)...)...) {
		collectReferencedPaths(repoDir, argv, &referenced)
	}
	for _, key := range slices.Sorted(maps.Keys(ins.rawScripts)) {
		for _, sub := range splitScriptSubcommands(ins.rawScripts[key]) {
			collectReferencedPaths(repoDir, sub, &referenced)
		}
	}

	return initPlan{
		config:          cfg,
		stubs:           stubs,
		manualSteps:     steps,
		referencedFiles: referenced,
	}
}

func wireDBEnv(ins *inspection, stateType string, envMap, wired map[string]string, steps *[]string) {
	if key := ins.django.variable; key != "" {
		value := "${" + envvars.SQLitePath + "}"
		if stateType == "postgres" {
			value = "${" + envvars.DatabaseURL + "}"
		} else if ins.django.url {
			value = "sqlite:///" + value
		}
		envMap[key] = value
		wired[key] = "env." + key
		*steps = append(*steps, fmt.Sprintf("Mapped env.%s to %s for setup, app and scenarios.", key, value))
		return
	}
	if ins.django.needsOverride() {
		envMap["DJANGO_SETTINGS_MODULE"] = "doppel_settings"
		*steps = append(*steps, fmt.Sprintf("No SQLite path variable was detected. Before migrations, create doppel_settings.py with 'import os', 'from %s import *' and 'DATABASES[\"default\"][\"NAME\"] = os.environ[%q]' on separate lines. The draft selects it via env.DJANGO_SETTINGS_MODULE.", ins.django.module, envvars.SQLitePath))
		return
	}
	if stateType == "postgres" {
		anyDB := false
		if ins.hasEnv("DATABASE_URL") {
			envMap["DATABASE_URL"] = "${" + envvars.DatabaseURL + "}"
			wired["DATABASE_URL"] = "env.DATABASE_URL"
			anyDB = true
		}
		for _, pair := range [][2]string{
			{"PGHOST", envvars.PGHost},
			{"PGPORT", envvars.PGPort},
			{"PGUSER", envvars.PGUser},
			{"PGDATABASE", envvars.PGDatabase},
		} {
			if ins.hasEnv(pair[0]) {
				envMap[pair[0]] = "${" + pair[1] + "}"
				wired[pair[0]] = "env." + pair[0]
				anyDB = true
			}
		}
		if !anyDB {
			envMap["DATABASE_URL"] = "${" + envvars.DatabaseURL + "}"
			*steps = append(*steps, fmt.Sprintf("Wired DATABASE_URL to ${%s}; confirm your app reads DATABASE_URL for Postgres.", envvars.DatabaseURL))
		}
		return
	}

	anySQLite := false
	for _, k := range []string{"DATABASE_PATH", "SQLITE_PATH", "DB_PATH"} {
		if ins.hasEnv(k) {
			envMap[k] = "${" + envvars.SQLitePath + "}"
			wired[k] = "env." + k
			anySQLite = true
		}
	}
	railsSQLite := ins.detected.Runtime == "ruby" && ins.railsBin && ins.hasDep("sqlite3")
	if ins.hasEnv("DATABASE_URL") || (railsSQLite && !anySQLite) {
		switch {
		case ins.prismaDir:
			envMap["DATABASE_URL"] = "file:${" + envvars.SQLitePath + "}"
		case railsSQLite:
			envMap["DATABASE_URL"] = "sqlite3:${" + envvars.SQLitePath + "}"
		case ins.djangoDir && ins.hasDep("dj-database-url"):
			envMap["DATABASE_URL"] = "sqlite:///${" + envvars.SQLitePath + "}"
		default:
			envMap["DATABASE_URL"] = "${" + envvars.SQLitePath + "}"
		}
		wired["DATABASE_URL"] = "env.DATABASE_URL"
		anySQLite = true
	}
	if !anySQLite {
		envMap["DATABASE_PATH"] = "${" + envvars.SQLitePath + "}"
		*steps = append(*steps, fmt.Sprintf("Wired DATABASE_PATH to ${%s}; adjust the env key if your SQLite code reads another variable.", envvars.SQLitePath))
	}
}

func wireFakes(ins *inspection, cfgRel string, envMap, wired map[string]string, steps *[]string) map[string]any {
	fakesMap := map[string]any{}
	var unmapped []string

	wireIfSeen := func(envKey, value string) {
		if ins.hasEnv(envKey) {
			envMap[envKey] = value
			wired[envKey] = "env." + envKey
		}
	}

	hasResend, hasSMTP := false, false
	for _, svc := range ins.detected.Services {
		if svc.Fake == "mail" {
			if svc.Name == "resend" {
				hasResend = true
			} else if svc.Name == "smtp" {
				hasSMTP = true
			}
		}
	}
	if hasResend {
		fakesMap["mail"] = map[string]any{"provider": "resend"}
		wireIfSeen("RESEND_BASE_URL", fakePlaceholder("mail", &mail.Config{Provider: "resend"}, "_URL"))
		wireIfSeen("RESEND_API_KEY", "re_doppel")
	} else if hasSMTP {
		fakesMap["mail"] = map[string]any{"provider": "smtp"}
		wireIfSeen("SMTP_HOST", fakePlaceholder("mail", &mail.Config{Provider: "smtp"}, "_HOST"))
		wireIfSeen("SMTP_PORT", fakePlaceholder("mail", &mail.Config{Provider: "smtp"}, "_PORT"))
	}

	for _, svc := range ins.detected.Services {
		if svc.Fake == "" {
			unmapped = appendUnique(unmapped, svc.Name)
			continue
		}
		switch svc.Fake {
		case "stripe":
			if ins.webhookPath != "" {
				fakesMap["stripe"] = map[string]any{"webhook_path": ins.webhookPath}
			} else {
				fakesMap["stripe"] = map[string]any{}
				*steps = append(*steps, fmt.Sprintf("Set fakes.stripe.webhook_path in %s if your app receives Stripe webhooks.", cfgRel))
			}
			wireIfSeen("STRIPE_API_BASE", fakePlaceholder("stripe", nil, "_URL"))
			wireIfSeen("STRIPE_SECRET_KEY", "sk_test_doppel")
			wireIfSeen("STRIPE_API_KEY", "sk_test_doppel")
			wireIfSeen("STRIPE_WEBHOOK_SECRET", fakePlaceholder("stripe", nil, "_WEBHOOK_SECRET"))
		case "mail":
		case "sendgrid":
			fakesMap["sendgrid"] = map[string]any{}
			wireIfSeen("SENDGRID_API_KEY", "SG.doppel_fake")
		case "mailgun":
			fakesMap["mailgun"] = map[string]any{}
			wireIfSeen("MAILGUN_API_KEY", "key-doppel-fake")
			wireIfSeen("MAILGUN_WEBHOOK_SIGNING_KEY", fakePlaceholder("mailgun", nil, "_WEBHOOK_SIGNING_KEY"))
		case "postmark":
			fakesMap["postmark"] = map[string]any{}
			wireIfSeen("POSTMARK_SERVER_TOKEN", "pm-doppel-fake")
			wireIfSeen("POSTMARK_API_TOKEN", "pm-doppel-fake")
		case "ses":
			fakesMap["ses"] = map[string]any{}
		case "sms":
			fakesMap["sms"] = map[string]any{"provider": "twilio"}
			wireIfSeen("TWILIO_API_BASE", fakePlaceholder("sms", nil, "_URL"))
			wireIfSeen("TWILIO_ACCOUNT_SID", "AC00000000000000000000000000000001")
			wireIfSeen("TWILIO_AUTH_TOKEN", fakePlaceholder("sms", nil, "_AUTH_TOKEN"))
		case "s3":
			fakesMap["s3"] = map[string]any{"buckets": []string{"uploads"}}
			wireIfSeen("S3_ENDPOINT", fakePlaceholder("s3", nil, "_URL"))
			wireIfSeen("AWS_ENDPOINT_URL_S3", fakePlaceholder("s3", nil, "_URL"))
			wireIfSeen("AWS_REGION", "us-east-1")
			wireIfSeen("AWS_ACCESS_KEY_ID", "doppel")
			wireIfSeen("AWS_SECRET_ACCESS_KEY", "doppel-secret")
			*steps = append(*steps, "Confirm fakes.s3.buckets lists every S3 bucket your app uses.")
		case "openai":
			fakesMap["openai"] = map[string]any{}
			wireIfSeen("OPENAI_BASE_URL", fakePlaceholder("openai", nil, "_URL"))
			wireIfSeen("OPENAI_API_KEY", fakePlaceholder("openai", nil, "_API_KEY"))
		case "anthropic":
			fakesMap["anthropic"] = map[string]any{}
			wireIfSeen("ANTHROPIC_BASE_URL", fakePlaceholder("anthropic", nil, "_URL"))
			wireIfSeen("ANTHROPIC_API_KEY", fakePlaceholder("anthropic", nil, "_API_KEY"))
		case "paypal":
			fakesMap["paypal"] = map[string]any{}
			wireIfSeen("PAYPAL_API_BASE", fakePlaceholder("paypal", nil, "_URL"))
		case "paddle":
			fakesMap["paddle"] = map[string]any{}
			wireIfSeen("PADDLE_API_BASE", fakePlaceholder("paddle", nil, "_URL"))
			wireIfSeen("PADDLE_WEBHOOK_SECRET", fakePlaceholder("paddle", nil, "_WEBHOOK_SECRET"))
		case "slack":
			fakesMap["slack"] = map[string]any{}
			wireIfSeen("SLACK_API_URL", fakePlaceholder("slack", nil, "_API_URL"))
			wireIfSeen("SLACK_BOT_TOKEN", fakePlaceholder("slack", nil, "_BOT_TOKEN"))
			wireIfSeen("SLACK_WEBHOOK_URL", fakePlaceholder("slack", nil, "_WEBHOOK_URL"))
		case "upstash":
			fakesMap["upstash"] = map[string]any{}
			wireIfSeen("UPSTASH_REDIS_REST_URL", fakePlaceholder("upstash", nil, "_URL"))
			wireIfSeen("UPSTASH_REDIS_REST_TOKEN", fakePlaceholder("upstash", nil, "_REDIS_TOKEN"))
			wireIfSeen("QSTASH_TOKEN", fakePlaceholder("upstash", nil, "_QSTASH_TOKEN"))
			wireIfSeen("QSTASH_CURRENT_SIGNING_KEY", fakePlaceholder("upstash", nil, "_QSTASH_CURRENT_SIGNING_KEY"))
			wireIfSeen("QSTASH_NEXT_SIGNING_KEY", fakePlaceholder("upstash", nil, "_QSTASH_NEXT_SIGNING_KEY"))
		case "captcha":
			fakesMap["captcha"] = map[string]any{}
		case "fcm":
			fakesMap["fcm"] = map[string]any{}
			wireIfSeen("FIREBASE_PROJECT_ID", fakePlaceholder("fcm", nil, "_PROJECT_ID"))
			wireIfSeen("GOOGLE_APPLICATION_CREDENTIALS", fakePlaceholder("fcm", nil, "_SERVICE_ACCOUNT"))
		case "webpush":
			fakesMap["webpush"] = map[string]any{}
		case "gcal":
			fakesMap["gcal"] = map[string]any{}
			wireIfSeen("GOOGLE_CLOUD_PROJECT", fakePlaceholder("gcal", nil, "_PROJECT_ID"))
		case "github":
			fakesMap["github"] = map[string]any{}
			wireIfSeen("GITHUB_API_URL", fakePlaceholder("github", nil, "_API_URL"))
		case "oidc":
			fakesMap["oidc"] = map[string]any{}
			wireIfSeen("OIDC_ISSUER", fakePlaceholder("oidc", nil, "_ISSUER"))
		}
	}
	if len(unmapped) > 0 {
		*steps = append(*steps, fmt.Sprintf("Third-party SDKs without a dedicated built-in fake (%s): configure fakes.http record/replay or disable telemetry so offline checks do not fail on blocked calls.", strings.Join(unmapped, ", ")))
	}
	return fakesMap
}

func fakePlaceholder(kind string, cfg fake.Config, suffix string) string {
	return "${" + fakes.VarFor(kind, cfg, suffix) + "}"
}

func chooseAppCommand(ins *inspection) ([]string, bool) {
	if ins.djangoDir || ins.django.library {
		return append(ins.django.command(), "runserver", "127.0.0.1:${"+envvars.Port+"}", "--noreload"), ins.django.library
	}
	if ins.startCmd != "" {
		cmd := scriptCommand(ins.detected.PackageManager, ins.startScript, ins.startCmd)
		return cmd, false
	}
	if ins.entryFile != "" {
		return commandForFile(ins.detected.Runtime, ins.entryFile), ins.detected.Runtime == "unknown"
	}
	switch ins.detected.Runtime {
	case "node":
		return []string{"node", "server.js"}, true
	case "python":
		if ins.anyDep("fastapi") {
			return []string{"uvicorn", "main:app", "--host", "127.0.0.1", "--port", "${" + envvars.Port + "}"}, true
		}
		return []string{pythonCommand(), "app.py"}, true
	case "go":
		return []string{"go", "run", "."}, false
	case "ruby":
		if ins.railsBin {
			return []string{"bundle", "exec", "rails", "server", "-b", "127.0.0.1", "-p", "${" + envvars.Port + "}"}, false
		}
		return []string{"ruby", "app.rb"}, true
	default:
		return []string{"./start.sh"}, true
	}
}

func seedUsesAppURL(repoDir string, cmd []string, rawScript, seedFile string) bool {
	if seedFile != "" {
		if data, err := readRepoFile(repoDir, seedFile); err == nil {
			s := string(data)
			if strings.Contains(s, "APP_URL") || strings.Contains(s, envvars.AppURL) {
				return true
			}
		}
	}
	if strings.Contains(rawScript, "APP_URL") || strings.Contains(rawScript, envvars.AppURL) {
		return true
	}
	tokens := slices.Clone(cmd)
	for _, sub := range splitScriptSubcommands(rawScript) {
		tokens = append(tokens, sub...)
	}
	for _, arg := range tokens {
		arg = strings.Trim(arg, `"'`)
		if arg == "" || strings.HasPrefix(arg, "-") {
			continue
		}
		clean := filepath.ToSlash(filepath.Clean(arg))
		if data, err := readRepoFile(repoDir, clean); err == nil {
			s := string(data)
			if strings.Contains(s, "APP_URL") || strings.Contains(s, envvars.AppURL) {
				return true
			}
		}
		if clean != "." && filepath.IsLocal(filepath.FromSlash(clean)) && repoDirExists(repoDir, clean) {
			if data, err := readRepoFile(repoDir, path.Join(clean, "main.go")); err == nil {
				s := string(data)
				if strings.Contains(s, "APP_URL") || strings.Contains(s, envvars.AppURL) {
					return true
				}
			}
		}
	}
	return false
}

var knownStubPaths = append(slices.Clone(knownStubSeedPaths), knownStubScenarioPaths...)

func checkConfigCollisions(absDir, configPath, cfgRel string, ins *inspection, plan initPlan) error {
	for _, reserved := range []string{".git", ".doppel"} {
		if pathsCollide(cfgRel, reserved) {
			return &engine.Error{Code: engine.ErrUsage, Message: fmt.Sprintf("--config path %s collides with reserved path %s", cfgRel, reserved)}
		}
	}
	for _, stubRel := range knownStubPaths {
		if pathsCollide(cfgRel, stubRel) {
			return &engine.Error{Code: engine.ErrUsage, Message: fmt.Sprintf("--config path %s collides with stub filename %s", cfgRel, stubRel)}
		}
	}
	for _, stub := range plan.stubs {
		if pathsCollide(cfgRel, stub.relPath) {
			return &engine.Error{Code: engine.ErrUsage, Message: fmt.Sprintf("--config path %s collides with generated %s stub (%s)", cfgRel, stub.kind, stub.relPath)}
		}
	}
	var protected []string
	for _, p := range ins.protectedFiles {
		protected = appendUnique(protected, p)
	}
	for _, p := range []string{ins.seedFile, ins.scenarioFile, ins.entryFile} {
		protected = appendUnique(protected, p)
	}
	for _, p := range plan.referencedFiles {
		protected = appendUnique(protected, p)
	}
	for _, p := range protected {
		if pathsCollide(cfgRel, p) {
			return &engine.Error{Code: engine.ErrUsage, Message: fmt.Sprintf("--config path %s collides with project file %s", cfgRel, p)}
		}
	}
	if cfgLInfo, err := os.Lstat(configPath); err == nil {
		for _, p := range append(append([]string{".git", ".doppel"}, knownStubPaths...), protected...) {
			if p == "" {
				continue
			}
			if pLInfo, perr := os.Lstat(filepath.Join(absDir, filepath.FromSlash(p))); perr == nil && os.SameFile(cfgLInfo, pLInfo) {
				return &engine.Error{Code: engine.ErrUsage, Message: fmt.Sprintf("--config path %s collides with existing project file %s", cfgRel, p)}
			}
		}
	}
	return nil
}

func splitScriptSubcommands(script string) [][]string {
	var subs [][]string
	var cur []string
	var tok strings.Builder
	inTok := false
	inSingle := false
	inDouble := false

	flushTok := func() {
		if inTok {
			cur = append(cur, tok.String())
			tok.Reset()
			inTok = false
		}
	}
	flushSub := func() {
		flushTok()
		if len(cur) > 0 {
			subs = append(subs, cur)
			cur = nil
		}
	}

	for i := 0; i < len(script); i++ {
		c := script[i]
		if inSingle {
			if c == '\'' {
				inSingle = false
				continue
			}
			tok.WriteByte(c)
			inTok = true
			continue
		}
		if inDouble {
			if c == '"' {
				inDouble = false
				continue
			}
			if c == '\\' && i+1 < len(script) {
				next := script[i+1]
				if next == '"' || next == '\\' || next == '$' || next == '`' {
					tok.WriteByte(next)
					inTok = true
					i++
					continue
				}
			}
			tok.WriteByte(c)
			inTok = true
			continue
		}
		switch c {
		case '\'':
			inSingle = true
			inTok = true
		case '"':
			inDouble = true
			inTok = true
		case '\\':
			if i+1 < len(script) {
				next := script[i+1]
				switch next {
				case ' ', '\t', '"', '\'', '(', ')', ';', '&', '|', '<', '>', '`', '\\':
					tok.WriteByte(next)
					inTok = true
					i++
					continue
				}
			}
			tok.WriteByte(c)
			inTok = true
		case ' ', '\t', '\r', '<', '>':
			flushTok()
		case '\n', ';', '|', '&', '(', ')', '`':
			flushSub()
		default:
			tok.WriteByte(c)
			inTok = true
		}
	}
	flushSub()
	return subs
}

func unwrapScriptCommand(tokens []string) string {
	advanceWrapperFlags := func(start int, valueFlags ...string) int {
		j := start
		for j < len(tokens) {
			t := strings.Trim(tokens[j], `"'`)
			if t == "--" {
				return j + 1
			}
			if !strings.HasPrefix(t, "-") || strings.Contains(t, "=") {
				if strings.HasPrefix(t, "-") {
					j++
					continue
				}
				return j
			}
			j++
			if slices.Contains(valueFlags, t) && j < len(tokens) {
				j++
			}
		}
		return j
	}

	i := 0
	for i < len(tokens) {
		tok := strings.Trim(tokens[i], `"'`)
		if tok == "" || strings.Contains(tok, "=") {
			i++
			continue
		}
		base := strings.ToLower(path.Base(filepath.ToSlash(tok)))
		if name, _, hasVer := strings.Cut(base, "@"); hasVer && name != "" {
			base = name
		}
		switch base {
		case "doppel", "doppel.exe":
			return "doppel"
		case "prettier", "biome", "dprint", "eslint", "jq", "jsonlint":
			return "formatter"
		case "command", "time", "nohup":
			i = advanceWrapperFlags(i + 1)
		case "exec":
			i = advanceWrapperFlags(i+1, "-a")
		case "nice":
			i = advanceWrapperFlags(i+1, "-n", "--adjustment")
		case "timeout":
			i = advanceWrapperFlags(i+1, "-k", "-s", "--kill-after", "--signal")
			if i < len(tokens) {
				i++
			}
		case "env", "cross-env":
			i = advanceWrapperFlags(i+1, "-u", "-C", "-S", "--unset", "--chdir", "--split-string")
		case "npx", "bunx":
			i = advanceWrapperFlags(i+1, "-p", "--package", "-c", "--call")
		case "pnpm", "yarn", "npm", "bun":
			i = advanceWrapperFlags(i+1, "--filter", "-F", "-C", "--dir", "--prefix", "--cwd", "--workspace", "-w", "-p", "--package", "--config")
			if i < len(tokens) {
				sub := strings.ToLower(strings.Trim(tokens[i], `"'`))
				if sub == "exec" || sub == "dlx" || sub == "x" {
					i = advanceWrapperFlags(i + 1)
				}
			}
		case "go":
			j := advanceWrapperFlags(i+1, "-C")
			if j < len(tokens) && strings.Trim(tokens[j], `"'`) == "run" {
				j = advanceWrapperFlags(j+1, "-C", "-tags", "-mod", "-exec", "-gcflags", "-ldflags", "-overlay")
				if j < len(tokens) {
					target := filepath.ToSlash(strings.Trim(tokens[j], `"'`))
					target, _, _ = strings.Cut(target, "@")
					target = strings.TrimSuffix(target, "/")
					clean := path.Clean(target)
					if target == "./cmd/doppel" || clean == "cmd/doppel" || strings.HasSuffix(clean, "/cmd/doppel") || clean == "doppel" || strings.HasSuffix(clean, "/doppel") {
						return "doppel"
					}
				}
			}
			return ""
		default:
			return ""
		}
	}
	return ""
}

func collectReferencedPaths(repoDir string, tokens []string, out *[]string) {
	skipNext := false
	cmdKind := unwrapScriptCommand(tokens)
	for _, raw := range tokens {
		if skipNext {
			skipNext = false
			continue
		}
		tok := strings.Trim(raw, `"'`)
		if tok == "" {
			continue
		}
		if cmdKind == "doppel" {
			if tok == "--config" || tok == "-config" {
				skipNext = true
				continue
			}
			if strings.HasPrefix(tok, "--config=") || strings.HasPrefix(tok, "-config=") {
				continue
			}
		}
		cand := tok
		if strings.HasPrefix(tok, "-") {
			_, val, ok := strings.Cut(tok, "=")
			if !ok || val == "" {
				continue
			}
			cand = strings.Trim(val, `"'`)
		}
		if cand == "" || strings.Contains(cand, "${") {
			continue
		}
		clean := strings.Trim(filepath.ToSlash(filepath.Clean(cand)), "/")
		if clean == "" || clean == "." || !filepath.IsLocal(filepath.FromSlash(clean)) {
			continue
		}
		if cmdKind == "formatter" && clean == config.DefaultFile {
			continue
		}
		if _, _, err := validateRelNoSymlink(repoDir, clean); err == nil {
			*out = appendUnique(*out, clean)
		}
	}
}

func shellQuote(s string) string {
	if s == "" {
		return "''"
	}
	safe := true
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || strings.ContainsRune("._/@:+-", rune(c)) {
			continue
		}
		safe = false
		break
	}
	if safe {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func pathsCollide(a, b string) bool {
	return pathsCollideForOS(a, b, runtime.GOOS)
}

func pathsCollideForOS(a, b, goos string) bool {
	if a == "" || b == "" {
		return false
	}
	a = normalizeCollisionPath(a, goos)
	b = normalizeCollisionPath(b, goos)
	if a == "" || b == "" {
		return false
	}
	return a == b || strings.HasPrefix(b, a+"/") || strings.HasPrefix(a, b+"/")
}

func normalizeCollisionPath(p, goos string) string {
	p = strings.Trim(filepath.ToSlash(filepath.Clean(p)), "/")
	if p == "" || p == "." {
		return ""
	}
	if goos == "windows" || goos == "darwin" {
		p = strings.ToLower(p)
	}
	if goos == "windows" {
		segs := strings.Split(p, "/")
		for i, seg := range segs {
			segs[i] = strings.TrimRight(seg, ". ")
		}
		p = strings.Join(segs, "/")
	}
	return strings.Trim(p, "/")
}

func seedStub(runtime, readyPath string) (relPath, content string, mode os.FileMode, cmd []string) {
	switch runtime {
	case "node":
		relPath = "doppel-seed.mjs"
		content = fmt.Sprintf(`const base = process.env.%s ?? process.env.APP_URL;
if (!base) throw new Error("APP_URL is not set");
const res = await fetch(base + %q);
if (res.status >= 500) throw new Error("seed probe failed: " + res.status);
`, envvars.AppURL, readyPath)
		return relPath, content, 0o644, []string{"node", relPath}
	case "python":
		relPath = "doppel-seed.py"
		content = fmt.Sprintf(`import os
import urllib.error
import urllib.request

base = os.environ.get(%q) or os.environ.get("APP_URL")
if not base:
    raise RuntimeError("APP_URL is not set")
try:
    with urllib.request.urlopen(base + %q) as resp:
        if resp.status >= 500:
            raise RuntimeError(f"seed probe failed: {resp.status}")
except urllib.error.HTTPError as err:
    if err.code >= 500:
        raise RuntimeError(f"seed probe failed: {err.code}") from err
`, envvars.AppURL, readyPath)
		return relPath, content, 0o644, []string{pythonCommand(), relPath}
	case "go":
		relPath = "doppel/seed/main.go"
		content = fmt.Sprintf(`package main

import (
	"fmt"
	"net/http"
	"os"
)

func main() {
	base := os.Getenv(%q)
	if base == "" {
		base = os.Getenv("APP_URL")
	}
	if base == "" {
		fmt.Fprintln(os.Stderr, "APP_URL is not set")
		os.Exit(1)
	}
	resp, err := http.Get(base + %q)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	resp.Body.Close()
	if resp.StatusCode >= 500 {
		fmt.Fprintf(os.Stderr, "seed probe failed: %%d\n", resp.StatusCode)
		os.Exit(1)
	}
}
`, envvars.AppURL, readyPath)
		return relPath, content, 0o644, []string{"go", "run", "./doppel/seed"}
	case "ruby":
		relPath = "doppel-seed.rb"
		content = fmt.Sprintf(`require "net/http"
require "uri"

base = ENV[%q] || ENV["APP_URL"]
abort("APP_URL is not set") if base.nil? || base.empty?
res = Net::HTTP.get_response(URI(base + %q))
abort("seed probe failed: #{res.code}") if res.code.to_i >= 500
`, envvars.AppURL, readyPath)
		return relPath, content, 0o644, []string{"ruby", relPath}
	default:
		relPath = "doppel-seed.sh"
		content = fmt.Sprintf(`#!/bin/sh
set -eu
BASE="${%s:-${APP_URL:-}}"
if [ -z "$BASE" ]; then
  echo "APP_URL is not set" >&2
  exit 1
fi
curl -fsS "$BASE%s" >/dev/null
`, envvars.AppURL, readyPath)
		return relPath, content, 0o755, []string{"sh", relPath}
	}
}

func scenarioStub(runtime, readyPath string, django bool) (relPath, content string, mode os.FileMode, cmd []string) {
	switch runtime {
	case "node":
		relPath = "doppel-scenario.mjs"
		content = fmt.Sprintf(`const base = process.env.%s ?? process.env.APP_URL;
if (!base) throw new Error("APP_URL is not set");
const res = await fetch(base + %q);
if (res.status >= 500) throw new Error("request failed: " + res.status);
`, envvars.AppURL, readyPath)
		return relPath, content, 0o644, []string{"node", relPath}
	case "python":
		relPath = "doppel-scenario.py"
		content = fmt.Sprintf(`import os
import urllib.error
import urllib.request

base = os.environ.get(%q) or os.environ.get("APP_URL")
if not base:
    raise RuntimeError("APP_URL is not set")
try:
    with urllib.request.urlopen(base + %q) as resp:
        if resp.status >= 500:
            raise RuntimeError(f"request failed: {resp.status}")
except urllib.error.HTTPError as err:
    if err.code >= 500:
        raise RuntimeError(f"request failed: {err.code}") from err
`, envvars.AppURL, readyPath)
		if django {
			content += `    raise RuntimeError(f"request failed: {err.code}. Check the scenario path and Django ALLOWED_HOSTS") from err
`
		}
		return relPath, content, 0o644, []string{pythonCommand(), relPath}
	case "go":
		relPath = "doppel/scenario/main.go"
		content = fmt.Sprintf(`package main

import (
	"fmt"
	"net/http"
	"os"
)

func main() {
	base := os.Getenv(%q)
	if base == "" {
		base = os.Getenv("APP_URL")
	}
	if base == "" {
		fmt.Fprintln(os.Stderr, "APP_URL is not set")
		os.Exit(1)
	}
	resp, err := http.Get(base + %q)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	resp.Body.Close()
	if resp.StatusCode >= 500 {
		fmt.Fprintf(os.Stderr, "request failed: %%d\n", resp.StatusCode)
		os.Exit(1)
	}
}
`, envvars.AppURL, readyPath)
		return relPath, content, 0o644, []string{"go", "run", "./doppel/scenario"}
	case "ruby":
		relPath = "doppel-scenario.rb"
		content = fmt.Sprintf(`require "net/http"
require "uri"

base = ENV[%q] || ENV["APP_URL"]
abort("APP_URL is not set") if base.nil? || base.empty?
res = Net::HTTP.get_response(URI(base + %q))
abort("request failed: #{res.code}") if res.code.to_i >= 500
`, envvars.AppURL, readyPath)
		return relPath, content, 0o644, []string{"ruby", relPath}
	default:
		relPath = "doppel-scenario.sh"
		content = fmt.Sprintf(`#!/bin/sh
set -eu
BASE="${%s:-${APP_URL:-}}"
if [ -z "$BASE" ]; then
  echo "APP_URL is not set" >&2
  exit 1
fi
curl -fsS "$BASE%s" >/dev/null
`, envvars.AppURL, readyPath)
		return relPath, content, 0o755, []string{"sh", relPath}
	}
}

func safeDBIdentifier(name string) string {
	var b strings.Builder
	for i := 0; i < len(name); i++ {
		c := name[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' {
			b.WriteByte(c)
		} else {
			b.WriteByte('_')
		}
	}
	out := strings.Trim(b.String(), "_-")
	if out == "" {
		return "app"
	}
	return strings.ToLower(out)
}

func isStandardRuntimeEnv(name string) bool {
	switch name {
	case "NODE_ENV", "PATH", "HOME", "TMPDIR", "TEMP", "TMP", "CI":
		return true
	}
	return strings.HasPrefix(name, "DOPPEL_")
}

func preflightTarget(absDir, rel string, force, isConfig, dryRun bool) (bool, error) {
	if !filepath.IsLocal(filepath.FromSlash(rel)) {
		return false, &engine.Error{Code: engine.ErrUsage, Message: fmt.Sprintf("invalid relative path %q", rel)}
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	cur := absDir
	exists := false
	for i, part := range parts {
		cur = filepath.Join(cur, part)
		linfo, err := os.Lstat(cur)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				break
			}
			return false, err
		}
		if linfo.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
			return false, &engine.Error{Code: engine.ErrUsage, Message: fmt.Sprintf("refusing to write through symbolic link %s", cur)}
		}
		if i < len(parts)-1 {
			if !linfo.IsDir() {
				return false, &engine.Error{Code: engine.ErrUsage, Message: fmt.Sprintf("%s is not a directory", cur)}
			}
			continue
		}
		if linfo.IsDir() {
			return false, &engine.Error{Code: engine.ErrUsage, Message: fmt.Sprintf("%s is a directory", cur)}
		}
		exists = true
	}
	if exists && isConfig {
		if !force {
			if !dryRun {
				return false, &engine.Error{Code: engine.ErrInitExists, Message: fmt.Sprintf("%s already exists; pass --force to overwrite or --dry-run to preview", filepath.Join(absDir, filepath.FromSlash(rel)))}
			}
		} else {
			if verr := verifyExistingDoppelConfig(absDir, rel); verr != nil {
				return false, verr
			}
		}
	}
	return exists, nil
}

func verifyExistingDoppelConfig(absDir, rel string) error {
	invalidErr := &engine.Error{
		Code:    engine.ErrUsage,
		Message: fmt.Sprintf("refusing to overwrite %s: existing file is not a valid config for this doppel version (delete or rename it first if you want to replace it)", rel),
	}
	abs, info, err := validateRelNoSymlink(absDir, rel)
	if err != nil {
		return &engine.Error{Code: engine.ErrUsage, Message: fmt.Sprintf("refusing to overwrite %s: %v", rel, err)}
	}
	if !info.Mode().IsRegular() || info.Size() > maxFileBytes {
		return invalidErr
	}
	f, err := os.Open(abs)
	if err != nil {
		return &engine.Error{Code: engine.ErrUsage, Message: fmt.Sprintf("refusing to overwrite %s: %v", rel, err)}
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxFileBytes+1))
	if err != nil {
		return &engine.Error{Code: engine.ErrUsage, Message: fmt.Sprintf("refusing to overwrite %s: %v", rel, err)}
	}
	if len(data) > maxFileBytes {
		return invalidErr
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	var doc any
	if err := dec.Decode(&doc); err != nil {
		return invalidErr
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return invalidErr
	}
	if _, err := config.Parse(data, absDir, abs); err != nil {
		return invalidErr
	}
	return nil
}

func mkdirNoSymlink(absDir, relDir string) error {
	clean := filepath.ToSlash(filepath.Clean(relDir))
	if clean == "." || clean == "" {
		return nil
	}
	cur := absDir
	for _, part := range strings.Split(clean, "/") {
		cur = filepath.Join(cur, part)
		linfo, err := os.Lstat(cur)
		if err == nil {
			if linfo.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
				return &engine.Error{Code: engine.ErrUsage, Message: fmt.Sprintf("refusing to write through symbolic link %s", cur)}
			}
			if !linfo.IsDir() {
				return &engine.Error{Code: engine.ErrUsage, Message: fmt.Sprintf("%s is not a directory", cur)}
			}
			continue
		}
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err := os.Mkdir(cur, 0o755); err != nil {
			if !errors.Is(err, os.ErrExist) {
				return err
			}
			linfo, lerr := os.Lstat(cur)
			if lerr != nil {
				return lerr
			}
			if linfo.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
				return &engine.Error{Code: engine.ErrUsage, Message: fmt.Sprintf("refusing to write through symbolic link %s", cur)}
			}
			if !linfo.IsDir() {
				return &engine.Error{Code: engine.ErrUsage, Message: fmt.Sprintf("%s is not a directory", cur)}
			}
		}
	}
	return nil
}

func writeTargetAtomic(absDir, rel string, data []byte, mode os.FileMode, force, isConfig bool) (string, error) {
	if err := mkdirNoSymlink(absDir, filepath.Dir(filepath.FromSlash(rel))); err != nil {
		return "", err
	}
	absPath := filepath.Join(absDir, filepath.FromSlash(rel))
	linfo, err := os.Lstat(absPath)
	exists := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if exists {
		if linfo.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
			return "", &engine.Error{Code: engine.ErrUsage, Message: fmt.Sprintf("refusing to write through symbolic link %s", absPath)}
		}
		if linfo.IsDir() {
			return "", &engine.Error{Code: engine.ErrUsage, Message: fmt.Sprintf("%s is a directory", absPath)}
		}
		if !force {
			if isConfig {
				return "", &engine.Error{Code: engine.ErrInitExists, Message: fmt.Sprintf("%s already exists; pass --force to overwrite or --dry-run to preview", absPath)}
			}
			return "skipped", nil
		}
		tmp, err := os.CreateTemp(filepath.Dir(absPath), ".doppel-init-*")
		if err != nil {
			return "", err
		}
		tmpName := tmp.Name()
		cleanup := true
		defer func() {
			if cleanup {
				_ = os.Remove(tmpName)
			}
		}()
		if _, err := tmp.Write(data); err != nil {
			_ = tmp.Close()
			return "", err
		}
		if err := tmp.Close(); err != nil {
			return "", err
		}
		if err := os.Chmod(tmpName, mode); err != nil {
			return "", err
		}
		if err := os.Rename(tmpName, absPath); err != nil {
			return "", err
		}
		cleanup = false
		return "overwritten", nil
	}

	f, err := os.OpenFile(absPath, os.O_CREATE|os.O_WRONLY|os.O_EXCL, mode)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			if isConfig && !force {
				return "", &engine.Error{Code: engine.ErrInitExists, Message: fmt.Sprintf("%s already exists; pass --force to overwrite or --dry-run to preview", absPath)}
			}
			return "skipped", nil
		}
		return "", err
	}
	_, werr := f.Write(data)
	cerr := f.Close()
	if werr != nil {
		_ = os.Remove(absPath)
		return "", werr
	}
	if cerr != nil {
		_ = os.Remove(absPath)
		return "", cerr
	}
	return "created", nil
}
