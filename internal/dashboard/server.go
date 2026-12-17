package dashboard

import (
	"context"
	"embed"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/localhttp"
)

//go:embed web/*
var assets embed.FS

const logGone = "Log unavailable (not retained or pruned)."

var assetTypes = map[string]string{
	"index.html": "text/html; charset=utf-8",
	"app.js":     "text/javascript; charset=utf-8",
	"style.css":  "text/css; charset=utf-8",
}

type Options struct {
	Listen string
	Roots  []string
	Store  string
}

type Startup struct {
	URL   string   `json:"url"`
	Roots []string `json:"roots"`
}

func Serve(ctx context.Context, opts Options, ready func(Startup) error) error {
	listen, err := localhttp.NormalizeListen(opts.Listen, "127.0.0.1:7845", "dashboard")
	if err != nil {
		return err
	}
	if len(opts.Roots) == 0 && opts.Store == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return err
		}
		opts.Roots = []string{cwd}
	}
	if opts.Store != "" {
		opts.Roots = []string{opts.Store}
	}
	for i, p := range opts.Roots {
		abs, err := filepath.Abs(p)
		if err != nil {
			return err
		}
		if abs, err = filepath.EvalSymlinks(abs); err != nil {
			return err
		}
		info, err := os.Stat(abs)
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("root is not a directory: %s", abs)
		}
		opts.Roots[i] = abs
	}
	if opts.Store != "" {
		opts.Store = opts.Roots[0]
	}
	return localhttp.Serve(ctx, listen,
		func(address string) http.Handler { return handler(opts, address) },
		localhttp.ServerOpts{IdleTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second, MaxHeaderBytes: 16 << 10},
		func(address string) error { return ready(Startup{"http://" + address, opts.Roots}) })
}

func handler(opts Options, address string) http.Handler {
	return handlerWithCache(opts, address, newFingerprintCache())
}

func handlerWithCache(opts Options, address string, fpCache *fingerprintCache) http.Handler {
	return localhttp.Guard("local dashboard", address, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", "GET")
			localhttp.Error(w, http.StatusMethodNotAllowed, "dashboard is read-only")
			return
		}
		id := r.URL.Query().Get("id")
		switch r.URL.Path {
		case "/api/state":
			localhttp.JSON(w, http.StatusOK, collectWith(opts.Roots, opts.Store, detailQuery{}, fpCache, false).State)
		case "/api/run":
			v, ok := collectWith(opts.Roots, opts.Store, detailQuery{run: id}, nil, true).runs[id]
			if !ok {
				localhttp.Error(w, http.StatusNotFound, "unknown run id")
				return
			}
			if v.Logs == nil {
				v.Logs = unavailableLogs(logGone)
			}
			localhttp.JSON(w, http.StatusOK, v)
		case "/api/comparison":
			v, ok := collectWith(opts.Roots, opts.Store, detailQuery{comparison: id}, nil, true).comparisons[id]
			if !ok {
				localhttp.Error(w, http.StatusNotFound, "unknown comparison id")
				return
			}
			localhttp.JSON(w, http.StatusOK, v)
		case "/":
			localhttp.ServeAsset(w, assets, "index.html", assetTypes)
		case "/app.js", "/style.css":
			localhttp.ServeAsset(w, assets, r.URL.Path[1:], assetTypes)
		default:
			localhttp.Error(w, http.StatusNotFound, "unknown resource")
		}
	}))
}
