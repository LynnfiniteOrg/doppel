package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/localhttp"
)

type server struct {
	root string
	hub  *localhttp.SSEHub

	mu      sync.Mutex
	pkgs    []Package
	byPath  map[string]Package
	current *run
	nextID  int
	closing bool
}

func newServer(root string) *server {
	return &server{root: root, hub: localhttp.NewSSEHub(4096, true)}
}

func (s *server) routes(static http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /", static)
	mux.HandleFunc("GET /api/tests", s.handleTests)
	mux.HandleFunc("GET /api/events", s.handleEvents)
	mux.HandleFunc("GET /api/output", s.handleOutput)
	mux.HandleFunc("POST /api/run", s.handleRun)
	mux.HandleFunc("POST /api/stop", s.handleStop)
	return sameOrigin(mux)
}

func sameOrigin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.Host)
		if err != nil {
			host = r.Host
		}
		if !localhttp.Loopback(host) {
			http.Error(w, "forbidden host", http.StatusForbidden)
			return
		}
		if r.Method != http.MethodGet && !localhttp.SameOrigin(r) {
			http.Error(w, "cross-origin request refused", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Cache-Control", "no-store")
	localhttp.JSON(w, code, v)
}

func fail(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

func (s *server) currentRun() *run { s.mu.Lock(); defer s.mu.Unlock(); return s.current }

func (s *server) handleTests(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	pkgs := s.pkgs
	s.mu.Unlock()
	if pkgs == nil || r.URL.Query().Has("refresh") {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
		defer cancel()
		found, err := discover(ctx, s.root)
		if err != nil {
			fail(w, http.StatusInternalServerError, err.Error())
			return
		}
		byPath := map[string]Package{}
		for _, p := range found {
			byPath[p.Path] = p
		}
		s.mu.Lock()
		s.pkgs, s.byPath, pkgs = found, byPath, found
		s.mu.Unlock()
	}
	writeJSON(w, http.StatusOK, map[string]any{"root": s.root, "packages": pkgs})
}

func (s *server) handleRun(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Select []Selection `json:"select"`
		Failed bool        `json:"failed"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		fail(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.current != nil && s.current.isRunning():
		fail(w, http.StatusConflict, "a run is already in progress")
		return
	case s.closing:
		fail(w, http.StatusServiceUnavailable, "testui is stopping")
		return
	case s.byPath == nil:
		fail(w, http.StatusConflict, "tests haven't been listed yet")
		return
	case req.Failed && s.current == nil:
		fail(w, http.StatusBadRequest, "no earlier run")
		return
	}
	sel := req.Select
	if req.Failed {
		sel = s.current.failures()
	}
	if err := s.validate(sel); err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	s.nextID++
	rn := newRun(s.nextID, sel, s.byPath, s.hub.Broadcast)
	s.current = rn
	s.hub.Broadcast("snapshot", rn.snapshot())
	go rn.execute(s.root, sel)
	writeJSON(w, http.StatusAccepted, map[string]int{"id": s.nextID})
}

func (s *server) validate(sel []Selection) error {
	if len(sel) == 0 {
		return fmt.Errorf("nothing selected")
	}
	seen := map[string]bool{}
	for _, x := range sel {
		p, ok := s.byPath[x.Pkg]
		if !ok {
			return fmt.Errorf("unknown package %q", x.Pkg)
		}
		if seen[x.Pkg] {
			return fmt.Errorf("package %q selected twice", x.Pkg)
		}
		seen[x.Pkg] = true
		if x.Tests != nil && len(x.Tests) == 0 {
			return fmt.Errorf("package %q: empty test list", x.Pkg)
		}
		listed := map[string]bool{}
		for _, t := range x.Tests {
			if !slices.Contains(p.Tests, t) {
				return fmt.Errorf("package %q has no test %q", x.Pkg, t)
			}
			if listed[t] {
				return fmt.Errorf("package %q: test %q selected twice", x.Pkg, t)
			}
			listed[t] = true
		}
	}
	return nil
}

func (s *server) handleStop(w http.ResponseWriter, r *http.Request) {
	rn := s.currentRun()
	if rn == nil || !rn.isRunning() {
		fail(w, http.StatusConflict, "nothing is running")
		return
	}
	go rn.stop()
	writeJSON(w, http.StatusAccepted, map[string]bool{"stopping": true})
}

func (s *server) shutdown(wait time.Duration) {
	s.mu.Lock()
	s.closing = true
	rn := s.current
	s.mu.Unlock()
	if rn == nil || !rn.isRunning() {
		return
	}
	rn.stop()
	select {
	case <-rn.done:
	case <-time.After(wait):
	}
}

func (s *server) handleOutput(w http.ResponseWriter, r *http.Request) {
	rn := s.currentRun()
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if rn == nil {
		return
	}
	q := r.URL.Query()
	fmt.Fprint(w, rn.outputOf(q.Get("pkg"), q.Get("test")))
}

func (s *server) handleEvents(w http.ResponseWriter, r *http.Request) {
	s.hub.Serve(w, r, func() []byte {
		rn := s.currentRun()
		var snapshot any = map[string]any{"run": nil}
		if rn != nil {
			snapshot = rn.snapshot()
		}
		first, _ := localhttp.SSEFrame("snapshot", snapshot)
		return first
	}, false, func(w http.ResponseWriter) {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
	})
}
