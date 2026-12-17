package webhooks

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

type rig struct {
	t     *testing.T
	f     *Fake
	rec   *record.Recorder
	calls string
}

func newRig(t *testing.T, file string, cfg *Config) *rig {
	t.Helper()
	dir := t.TempDir()
	if file == "" {
		file = filepath.Join(dir, "webhooks.json")
	}
	if cfg != nil {
		if err := cfg.Check(nil); err != nil {
			t.Fatal(err)
		}
	}
	calls := filepath.Join(dir, "calls.jsonl")
	rec, err := record.Create(calls)
	if err != nil {
		t.Fatal(err)
	}
	f, err := New(file, cfg, rec, record.NewActivity())
	if err != nil {
		t.Fatal(err)
	}
	return &rig{t: t, f: f, rec: rec, calls: calls}
}

func (g *rig) do(method, path, ctype, body string, headers map[string]string) *httptest.ResponseRecorder {
	g.t.Helper()
	r := httptest.NewRequest(method, "http://sink"+path, strings.NewReader(body))
	if ctype != "" {
		r.Header.Set("Content-Type", ctype)
	}
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	g.f.ServeHTTP(w, r)
	return w
}

func (g *rig) finish() []record.Call {
	g.t.Helper()
	if err := g.f.Close(); err != nil {
		g.t.Fatal(err)
	}
	g.rec.Close()
	calls, err := record.Load(g.calls)
	if err != nil {
		g.t.Fatal(err)
	}
	return calls
}

func normal(t *testing.T, v any) any {
	t.Helper()
	b, _ := json.Marshal(v)
	var out any
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.UseNumber()
	if err := dec.Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestDeliveriesAreAcceptedAndRecorded(t *testing.T) {
	g := newRig(t, "", nil)
	w := g.do("POST", "/hooks/ghost/post?site=1", "application/json", `{"post":{"current":{"title":"Hi"}}}`, map[string]string{
		"X-Ghost-Signature": "sha256=abc, t=1767603600000", "User-Agent": "Ghost/6.0", "Accept-Encoding": "gzip",
		"Idempotency-Key": "k1", "Authorization": "Bearer secret-token",
	})
	if w.Code != 200 || w.Body.String() != "{}" || w.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("default answer: %d %q %v", w.Code, w.Body.String(), w.Header())
	}
	g.do("PUT", "/hooks/x", "application/x-www-form-urlencoded", "a=1&b[c]=2", map[string]string{"X-GitHub-Event": "push"})
	g.do("DELETE", "/hooks", "text/plain", "plain words", nil)
	g.do("POST", "/hooks/bin", "application/octet-stream", "\xff\x00\xfe", nil)
	g.do("POST", "/hooks/untyped", "", `{"type":"order.created","id":1}`, nil)
	calls := g.finish()
	if len(calls) != 5 {
		t.Fatalf("got %d calls", len(calls))
	}
	section, items, ok := Kind.Entries(calls[0])
	if !ok || section != "webhooks" || len(items) != 1 {
		t.Fatalf("entries: %v %v %v", section, items, ok)
	}
	want := normal(t, map[string]any{
		"url": "http://doppel-fake-webhooks/hooks/ghost/post?site=1", "method": "POST", "status": 200,
		"headers": map[string]any{
			"content-type": "application/json", "x-ghost-signature": "sha256=abc, t=1767603600000",
			"idempotency-key": "k1", "authorization": "Bearer [redacted]",
		},
		"body": map[string]any{"post": map[string]any{"current": map[string]any{"title": "Hi"}}},
	})
	if got := normal(t, items[0]); !reflect.DeepEqual(got, want) {
		t.Fatalf("entry\n%v\nwant\n%v", got, want)
	}
	if calls[0].Path != "/hooks/ghost/post" || !reflect.DeepEqual(calls[0].Query, map[string]any{"site": "1"}) {
		t.Fatalf("path and query: %+v", calls[0])
	}
	check := func(i int, field string, want any) {
		t.Helper()
		_, items, _ := Kind.Entries(calls[i])
		if got := normal(t, items[0][field]); !reflect.DeepEqual(got, normal(t, want)) {
			t.Fatalf("call %d %s = %v, want %v", i, field, got, want)
		}
	}
	check(1, "body", map[string]any{"a": "1", "b": map[string]any{"c": "2"}})
	check(1, "event", "push")
	check(1, "method", "PUT")
	check(2, "body", "plain words")
	check(3, "body", map[string]any{"size": 3, "sha256": "58c2d8a5cfd8e7c4a5f12ba9fb4e5a8a99a67c0d09d6ded0bda3fd0ec1bb4b92"[:0] + sha("\xff\x00\xfe")})
	check(4, "body", map[string]any{"type": "order.created", "id": 1})
	check(4, "event", "order.created")
}

func sha(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func TestLongTextIsHashed(t *testing.T) {
	long := strings.Repeat("a", maxText+1)
	b, ok := RecordBody("text/plain", []byte(long)).(map[string]any)
	if !ok || b["size"] != maxText+1 || len(b["sha256"].(string)) != 64 {
		t.Fatalf("long text: %v", b)
	}
}

func TestStraysAreNotRecorded(t *testing.T) {
	g := newRig(t, "", nil)
	for _, p := range []string{"/", "/json/version", "/hooksx", "/favicon.ico"} {
		if w := g.do("GET", p, "", "", nil); w.Code != 404 {
			t.Fatalf("%s: %d", p, w.Code)
		}
	}
	if calls := g.finish(); len(calls) != 0 {
		t.Fatalf("strays recorded: %v", calls)
	}
	if g.rec.Strays() != 4 {
		t.Fatalf("strays: %d", g.rec.Strays())
	}
}

func TestConfiguredResponses(t *testing.T) {
	cfg := &Config{Responses: []Response{
		{Path: "/flaky", Status: 503, Times: 2, Headers: map[string]string{"Retry-After": "1"}},
		{Path: "/flaky", Status: 202, Body: json.RawMessage(`{"accepted":true}`)},
		{Path: "/text", Method: "post", Status: 400, Body: json.RawMessage(`"bad payload"`)},
		{Path: "/gone/", Status: 410},
	}}
	file := filepath.Join(t.TempDir(), "webhooks.json")
	g := newRig(t, file, cfg)
	expect := func(path, method string, status int, body, ctype string) {
		t.Helper()
		w := g.do(method, "/hooks"+path, "application/json", "{}", nil)
		got, _ := io.ReadAll(w.Body)
		if w.Code != status || string(got) != body || w.Header().Get("Content-Type") != ctype {
			t.Fatalf("%s %s: %d %q %q, want %d %q %q", method, path, w.Code, got, w.Header().Get("Content-Type"), status, body, ctype)
		}
	}
	expect("/flaky/a", "POST", 503, "", "")
	g.finish()
	g = newRig(t, file, cfg)
	expect("/flaky", "POST", 503, "", "")
	expect("/flaky", "POST", 202, `{"accepted":true}`, "application/json")
	expect("/flaky", "POST", 202, `{"accepted":true}`, "application/json")
	expect("/flakyness", "POST", 200, "{}", "application/json")
	expect("/text", "POST", 400, "bad payload", "text/plain; charset=utf-8")
	expect("/text", "GET", 200, "{}", "application/json")
	expect("/gone/x", "POST", 410, "", "")
	expect("/gone", "POST", 410, "", "")
	calls := g.finish()
	if calls[0].Status != 503 {
		t.Fatalf("recorded status: %+v", calls[0])
	}
	b, _ := os.ReadFile(file)
	var d data
	json.Unmarshal(b, &d)
	if d.Deliveries != 9 || d.Answered["0"] != 2 || d.Answered["1"] != 2 {
		t.Fatalf("state: %s", b)
	}
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "http://sink/hooks/flaky", nil)
	g2 := newRig(t, file, cfg)
	g2.f.ServeHTTP(w, r)
	g2.finish()
	if w.Header().Get("Retry-After") != "" {
		t.Fatal("rule with no answers left still applied")
	}
}

func TestConfigCheck(t *testing.T) {
	for _, tc := range []struct {
		cfg  Config
		want string
	}{
		{Config{Responses: []Response{{Path: "x"}}}, `fakes.webhooks.responses[0].path "x" must start with /`},
		{Config{Responses: []Response{{Path: "/x", Status: 99}}}, "fakes.webhooks.responses[0].status 99 is not supported"},
		{Config{Responses: []Response{{Path: "/x", Times: -1}}}, "times -1"},
		{Config{Responses: []Response{{Path: "/x", Body: json.RawMessage("{")}}}, "body is not valid JSON"},
		{Config{Responses: []Response{{Path: "/x", Headers: map[string]string{"content-length": "1"}}}}, "is not supported"},
	} {
		if err := tc.cfg.Check(nil); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%+v: %v, want %q", tc.cfg, err, tc.want)
		}
	}
	c := Config{Responses: []Response{{Path: "/x"}}}
	if err := c.Check(nil); err != nil || c.Responses[0].Status != 200 {
		t.Fatalf("defaults: %v %+v", err, c)
	}
}

func TestHeadersDropTransport(t *testing.T) {
	h := http.Header{}
	for _, k := range []string{"Host", "User-Agent", "Content-Length", "Connection", "Accept", "Sec-Fetch-Mode", "X-Forwarded-For", "Traceparent"} {
		h.Set(k, "x")
	}
	h.Set("Webhook-Signature", "v1,abc")
	h.Set("Webhook-Timestamp", "1767603600")
	h.Set("Webhook-Id", "msg_1")
	h.Set("X-Hub-Signature-256", "sha256=1")
	got := Headers(h)
	if strings.Join(keys(got), " ") != "webhook-id webhook-signature webhook-timestamp x-hub-signature-256" {
		t.Fatalf("headers: %v", got)
	}
}

func keys(m map[string]any) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func TestGhostShapedDelivery(t *testing.T) {
	g := newRig(t, "", &Config{Responses: []Response{{Path: "/ghost/gone", Status: 410}}})
	html := strings.Repeat("<p>Lorem ipsum dolor sit amet.</p>", 4000)
	body := `{"event":"post.published","post":{"current":{"id":"1","title":"Hi","html":"` + html + `","tags":[]},"previous":{}}}`
	if len(body) <= maxText {
		t.Fatal("body should be over the text limit")
	}
	headers := map[string]string{
		"Content-Version":   "v6.77",
		"User-Agent":        "Ghost/6.77.0 (https://github.com/TryGhost/Ghost)",
		"X-Ghost-Signature": "sha256=abc, t=1767603600000",
	}
	g.do("POST", "/hooks/ghost/published", "application/json", body, headers)
	if w := g.do("POST", "/hooks/ghost/gone", "application/json", `{"event":"site.changed"}`, nil); w.Code != 410 {
		t.Fatalf("gone: %d", w.Code)
	}
	calls := g.finish()
	_, items, _ := Kind.Entries(calls[0])
	e := items[0]
	b, ok := e["body"].(map[string]any)
	if !ok || e["event"] != "post.published" {
		t.Fatalf("entry: event %v, body %T", e["event"], e["body"])
	}
	if cur := b["post"].(map[string]any)["current"].(map[string]any); cur["html"] != html {
		t.Fatal("html lost")
	}
	h := e["headers"].(map[string]any)
	if h["content-version"] != "v6.77" || h["x-ghost-signature"] != "sha256=abc, t=1767603600000" || h["user-agent"] != nil {
		t.Fatalf("headers %v", h)
	}
	_, items, _ = Kind.Entries(calls[1])
	if items[0]["event"] != "site.changed" || items[0]["status"] != 410 {
		t.Fatalf("site.changed: %v", items[0])
	}
}
