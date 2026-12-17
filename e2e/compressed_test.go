package e2e

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func TestCompressedResponses(t *testing.T) {
	t.Parallel()
	b := backend{"sqlite", "doppel.gzip.json"}
	e := &env{t: t, b: b, app: fixtureApp(t, "gzip", "", "", ""), store: filepath.Join(t.TempDir(), "store")}
	e.snapshot("base")
	a := e.run(e.fork("base", "a").Name, "")
	other := e.run(e.fork("base", "b").Name, "")

	for _, r := range []runOut{a, other} {
		for _, w := range r.Warnings {
			if strings.Contains(w, "recorded as sent") {
				t.Fatalf("fork %s: %s", r.Fork, w)
			}
		}
		calls := map[string]map[string]any{}
		for _, c := range serviceCalls(t, filepath.Join(r.Dir, "calls.jsonl"), "app") {
			if c.Headers["content-encoding"] != "gzip" {
				t.Fatalf("fork %s: %s %s recorded headers %v, want content-encoding gzip", r.Fork, c.Method, c.Path, c.Headers)
			}
			calls[c.Path] = map[string]any{"response": c.Response}
		}
		cfg, _ := calls["/config"]["response"].(map[string]any)
		if cfg["verify_url"] != "http://doppel-fake-captcha/siteverify" || cfg["greeting"] != "hello" {
			t.Fatalf("fork %s: /config recorded %#v, want decoded JSON naming doppel-fake-captcha", r.Fork, calls["/config"]["response"])
		}
		if seen, _ := cfg["accept_encoding"].(string); seen == "" || strings.Contains(seen, "br") || strings.Contains(seen, "zstd") {
			t.Fatalf("fork %s: the app was offered %q", r.Fork, seen)
		}
		page, _ := calls["/page"]["response"].(string)
		if !strings.Contains(page, `<a href="http://doppel-fake-captcha/siteverify">`) || !strings.Contains(page, "Asked for: gzip;q=0.9</p>") {
			t.Fatalf("fork %s: /page recorded %q", r.Fork, page)
		}
		if note, _ := calls["/notes"]["response"].(map[string]any); note["id"] == nil {
			t.Fatalf("fork %s: /notes recorded %#v", r.Fork, calls["/notes"]["response"])
		}
	}
	if d := e.diff(a.Fork, other.Fork); !d.Equal {
		t.Fatalf("the same code must give an empty diff: %+v", d)
	}

	changed := fixtureApp(t, "gzip", "gzip/server.mjs", `const GREETING = "hello";`, `const GREETING = "hi there";`)
	c := e.run(e.fork("base", "c").Name, changed)
	d := e.diff(a.Fork, c.Fork)
	if d.Equal || len(d.Responses) != 3 {
		t.Fatalf("the greeting must change all three responses: %+v", d)
	}
	report, _ := e.doppel("diff", a.Fork, c.Fork)
	var parsed struct {
		Responses []struct {
			Fields []struct {
				Path string `json:"path"`
				A, B any
			} `json:"fields"`
		} `json:"responses"`
	}
	if err := json.Unmarshal(report, &parsed); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, r := range parsed.Responses {
		for _, f := range r.Fields {
			found = found || (f.Path == "response.greeting" && f.A == "hello" && f.B == "hi there")
		}
	}
	if !found || strings.Contains(string(report), "base64:") {
		t.Fatalf("the change must read as text:\n%s", report)
	}
}
