package fakerig

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/webhook"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

type Rig struct {
	t     testing.TB
	Dir   string
	Path  string
	Rec   *record.Recorder
	Act   *record.Activity
	Gate  *record.Gate
	Hooks *webhook.Queue
}

func New(t testing.TB) *Rig {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "calls.jsonl")
	rec, err := record.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	act := record.NewActivity()
	gate := record.NewGate()
	hooks := webhook.New(act, gate)
	r := &Rig{t: t, Dir: dir, Path: path, Rec: rec, Act: act, Gate: gate, Hooks: hooks}
	t.Cleanup(func() {
		hooks.Close()
		_ = rec.Close()
	})
	return r
}

func (r *Rig) Calls() []record.Call {
	r.t.Helper()
	r.Hooks.Close()
	if err := r.Rec.Close(); err != nil {
		r.t.Fatal(err)
	}
	f, err := os.Open(r.Path)
	if err != nil {
		r.t.Fatal(err)
	}
	defer f.Close()
	calls, err := record.Read(f)
	if err != nil {
		r.t.Fatal(err)
	}
	return calls
}
