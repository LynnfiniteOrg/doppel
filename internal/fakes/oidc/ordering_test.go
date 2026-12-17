package oidc

import (
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/webhook"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

func TestControlWaitsForWebhooksInDelivery(t *testing.T) {
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls.jsonl")
	rec, err := record.Create(calls)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rec.Close() })
	act := record.NewActivity()
	hooks := webhook.New(act, record.NewGate())
	f, err := New(filepath.Join(dir, "oidc.json"), &Config{}, func() time.Time { return clock }, rec, act)
	if err != nil {
		t.Fatal(err)
	}
	f.SetBaseURL(base)
	hooks.Push(func() {
		time.Sleep(400 * time.Millisecond)
		rec.Add(record.Call{Service: "stripe", Kind: record.Webhook, Method: "POST", Path: "/webhooks/stripe", Status: 200})
	})
	r := httptest.NewRequest("POST", base+ControlPath, strings.NewReader(`{"error":"access_denied"}`))
	w := httptest.NewRecorder()
	f.ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatalf("control: %d %s", w.Code, w.Body)
	}
	hooks.Close()
	f.Close()
	rec.Close()
	got, err := record.Load(calls)
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	for _, c := range got {
		order = append(order, c.Kind+" "+c.Path)
	}
	if want := "webhook /webhooks/stripe, request " + ControlPath; strings.Join(order, ", ") != want {
		t.Fatalf("recorded %s, want %s", strings.Join(order, ", "), want)
	}
}
