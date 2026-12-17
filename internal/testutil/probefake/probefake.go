package probefake

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"sync"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/fake"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

type Config struct{}

func (*Config) Check([]string) error { return nil }

var Kind = fake.Kind{
	Name:   "probe",
	Config: func() fake.Config { return &Config{} },
	Vars:   func(fake.Config) []string { return []string{"DOPPEL_FAKE_PROBE_URL"} },
	Start: func(_ fake.Config, h *fake.Host) (fake.Instance, error) {
		f := &Fake{path: h.StateFile(), rec: h.Recorder, act: h.Activity}
		if b, err := os.ReadFile(f.path); err == nil {
			if err := json.Unmarshal(b, &f.state); err != nil {
				return nil, err
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		url, err := h.ServeStable(f)
		if err != nil {
			return nil, err
		}
		f.env = map[string]string{"DOPPEL_FAKE_PROBE_URL": url}
		return f, nil
	},
}

type Fake struct {
	path  string
	rec   *record.Recorder
	act   *record.Activity
	env   map[string]string
	mu    sync.Mutex
	state struct {
		Count int `json:"count"`
	}
}

func (f *Fake) Env() map[string]string { return f.env }

func (f *Fake) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	b, err := json.Marshal(f.state)
	if err != nil {
		return err
	}
	return os.WriteFile(f.path, b, 0o644)
}

func (f *Fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.act.Begin()
	defer f.act.End()
	raw, _ := io.ReadAll(r.Body)
	call := record.Call{Service: "probe", Kind: record.Request, Method: r.Method, Path: r.URL.Path, Request: record.Body(r.Header.Get("Content-Type"), raw)}
	if r.Header.Get("Authorization") != "Bearer probe" {
		call.Status = http.StatusUnauthorized
		f.rec.AddStray(call)
		http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
		return
	}
	f.mu.Lock()
	f.state.Count++
	n := f.state.Count
	f.mu.Unlock()
	body, _ := json.Marshal(map[string]any{"n": n, "method": r.Method, "path": r.URL.Path, "host": r.Host, "body": string(raw), "self": "http://" + r.Host + "/self"})
	call.Status = http.StatusOK
	call.Response = record.Body("application/json", body)
	w.Header().Set("Content-Type", "application/json")
	w.Write(body)
	f.rec.Add(call)
}
