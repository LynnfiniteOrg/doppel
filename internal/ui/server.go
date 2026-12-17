package ui

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/diff"
	"github.com/LynnfiniteOrg/doppel/internal/engine"
	"github.com/LynnfiniteOrg/doppel/internal/localhttp"
)

//go:embed web/*
var assets embed.FS

const (
	sessionCookieName = "doppel_ui_session"
	launchHint        = "open the launch URL printed by doppel ui to authenticate"
)

var (
	validEntityName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	assetTypes      = map[string]string{
		"app.js":    "text/javascript; charset=utf-8",
		"style.css": "text/css; charset=utf-8",
	}
)

type Options struct {
	Listen              string
	ConfigPath          string
	Store               string
	Binary              string
	RenderDiffMarkdown  func(io.Writer, *diff.Report)
	RenderCheckMarkdown func(io.Writer, *engine.CheckResult)
}

type Startup struct {
	URL     string `json:"url"`
	Project string `json:"project"`
	Config  string `json:"config"`
	Dir     string `json:"dir"`
	Store   string `json:"store"`
}

type app struct {
	configPath    string
	configDir     string
	configFile    string
	store         string
	binary        string
	token         string
	renderDiffMD  func(io.Writer, *diff.Report)
	renderCheckMD func(io.Writer, *engine.CheckResult)
	writeMu       sync.Mutex
	snapMu        sync.Mutex
	jobs          *jobManager
}

func isValidEntityName(name string) bool {
	if !validEntityName.MatchString(name) || strings.HasSuffix(name, ".") {
		return false
	}
	stem, _, _ := strings.Cut(strings.ToLower(name), ".")
	return !reservedDeviceStem(stem)
}

func reservedDeviceStem(stem string) bool {
	switch stem {
	case "con", "prn", "aux", "nul":
		return true
	}
	return len(stem) == 4 && (stem[:3] == "com" || stem[:3] == "lpt") && stem[3] >= '0' && stem[3] <= '9'
}

func isValidComparisonID(id string) bool {
	return id != "" && !strings.ContainsAny(id, `/\`) && !strings.HasPrefix(id, ".") && strings.HasSuffix(id, ".json")
}

func Serve(ctx context.Context, opts Options, ready func(Startup) error) error {
	listen, err := localhttp.NormalizeListen(opts.Listen, "127.0.0.1:7846", "ui")
	if err != nil {
		return err
	}
	p, err := engine.Open(opts.ConfigPath, opts.Store)
	if err != nil {
		return err
	}
	absConfig, err := filepath.Abs(opts.ConfigPath)
	if err != nil {
		return err
	}
	binary := opts.Binary
	if binary == "" {
		if binary, err = os.Executable(); err != nil {
			return err
		}
	}
	tokBytes := make([]byte, 32)
	if _, err := rand.Read(tokBytes); err != nil {
		return err
	}
	a := &app{
		configPath:    absConfig,
		configDir:     p.Config.Dir,
		configFile:    p.ConfigFile,
		store:         p.Store,
		binary:        binary,
		token:         hex.EncodeToString(tokBytes),
		renderDiffMD:  opts.RenderDiffMarkdown,
		renderCheckMD: opts.RenderCheckMarkdown,
	}
	a.jobs = newJobManager(a)
	return localhttp.Serve(ctx, listen, a.handler,
		localhttp.ServerOpts{IdleTimeout: 60 * time.Second, MaxHeaderBytes: 32 << 10, TrackNewConns: true, OnStop: func() { a.jobs.stopAll(8 * time.Second) }},
		func(address string) error {
			if ready == nil {
				return nil
			}
			return ready(Startup{URL: "http://" + address + "/?token=" + a.token, Project: p.Config.Name, Config: absConfig, Dir: p.Config.Dir, Store: p.Store})
		})
}

func (a *app) tokenMatches(given string) bool {
	return subtle.ConstantTimeCompare([]byte(given), []byte(a.token)) == 1
}

func (a *app) hasSessionAuth(r *http.Request) bool {
	if a.tokenMatches(r.Header.Get("X-Doppel-Token")) {
		return true
	}
	c, err := r.Cookie(sessionCookieName)
	return err == nil && a.tokenMatches(c.Value)
}

func (a *app) routes() *http.ServeMux {
	mux := http.NewServeMux()
	for pattern, h := range map[string]http.HandlerFunc{
		"GET /{$}":                        a.handleIndex,
		"GET /app.js":                     a.handleAsset,
		"GET /style.css":                  a.handleAsset,
		"GET /api/state":                  api(a.handleState),
		"GET /api/events":                 a.jobs.handleEvents,
		"GET /api/run":                    api(a.handleRunDetail),
		"GET /api/comparison":             api(a.handleComparisonDetail),
		"POST /api/markdown":              api(a.handleMarkdown),
		"POST /api/config/validate":       api(a.handleConfigValidate),
		"PUT /api/config":                 api(a.handleConfigSave),
		"GET /api/scenario":               api(a.handleScenarioGet),
		"PUT /api/scenario":               api(a.handleScenarioSave),
		"DELETE /api/scenario":            api(a.handleScenarioDelete),
		"POST /api/scenarios/export":      api(a.handleScenarioExport),
		"POST /api/scenarios/test":        api(a.handleScenarioTest),
		"GET /api/expectations/file":      api(a.handleExpectGet),
		"PUT /api/expectations/file":      api(a.handleExpectSave),
		"POST /api/expectations/evaluate": api(a.handleExpectEvaluate),
		"POST /api/expectations/rules":    api(a.handleExpectRules),
		"POST /api/jobs/snapshot":         jobHandler(a, "snapshot", buildSnapshot),
		"POST /api/jobs/fork":             jobHandler(a, "fork", buildFork),
		"POST /api/jobs/run":              jobHandler(a, "run", buildRun),
		"POST /api/jobs/diff":             jobHandler(a, "diff", buildDiff),
		"POST /api/jobs/check":            jobHandler(a, "check", buildCheck),
		"POST /api/jobs/rm":               jobHandler(a, "rm", buildRM),
		"POST /api/jobs/prune":            jobHandler(a, "prune", buildPrune),
		"POST /api/jobs/cancel":           api(a.handleJobCancel),
	} {
		mux.HandleFunc(pattern, h)
	}
	return mux
}

func (a *app) handler(address string) http.Handler {
	mux := a.routes()
	return localhttp.Guard("local UI server", address, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		readOnly := r.Method == http.MethodGet || r.Method == http.MethodHead
		if r.URL.Path == "/" && readOnly {
			if qTok := r.URL.Query().Get("token"); qTok != "" {
				if !a.tokenMatches(qTok) {
					localhttp.Error(w, http.StatusUnauthorized, "invalid launch token")
					return
				}
				http.SetCookie(w, &http.Cookie{Name: sessionCookieName, Value: a.token, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode})
				http.Redirect(w, r, "/", http.StatusSeeOther)
				return
			}
			if !a.hasSessionAuth(r) {
				localhttp.Error(w, http.StatusUnauthorized, launchHint)
				return
			}
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			switch {
			case !readOnly && !a.tokenMatches(r.Header.Get("X-Doppel-Token")):
				localhttp.Error(w, http.StatusForbidden, "missing or invalid X-Doppel-Token")
				return
			case readOnly && !a.hasSessionAuth(r):
				localhttp.Error(w, http.StatusUnauthorized, "missing or invalid session authentication")
				return
			}
		}
		mux.ServeHTTP(w, r)
	}))
}

func (a *app) handleIndex(w http.ResponseWriter, r *http.Request) {
	if !a.hasSessionAuth(r) {
		localhttp.Error(w, http.StatusUnauthorized, launchHint)
		return
	}
	b, err := assets.ReadFile("web/index.html")
	if err != nil {
		localhttp.Error(w, http.StatusNotFound, "asset unavailable")
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(bytes.Replace(b, []byte("__DOPPEL_TOKEN__"), []byte(a.token), 1))
}

func (a *app) handleAsset(w http.ResponseWriter, r *http.Request) {
	localhttp.ServeAsset(w, assets, strings.TrimPrefix(r.URL.Path, "/"), assetTypes)
}
