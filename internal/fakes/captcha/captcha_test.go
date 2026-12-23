package captcha

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

var clock = time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC)

type rig struct {
	t     *testing.T
	f     *Fake
	rec   *record.Recorder
	calls string
}

func newRig(t *testing.T, cfg Config) *rig {
	t.Helper()
	if err := cfg.Check(nil); err != nil {
		t.Fatal(err)
	}
	calls := filepath.Join(t.TempDir(), "calls.jsonl")
	rec, err := record.Create(calls)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rec.Close() })
	return &rig{t: t, f: New(&cfg, func() time.Time { return clock }, rec, record.NewActivity()), rec: rec, calls: calls}
}

func (g *rig) do(method, path, contentType, body string) (int, map[string]any) {
	g.t.Helper()
	r := httptest.NewRequest(method, "http://fake"+path, strings.NewReader(body))
	if contentType != "" {
		r.Header.Set("Content-Type", contentType)
	}
	w := httptest.NewRecorder()
	g.f.ServeHTTP(w, r)
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		g.t.Fatalf("%s %s: %v: %s", method, path, err, w.Body)
	}
	return w.Code, out
}

func (g *rig) form(path string, v url.Values) map[string]any {
	g.t.Helper()
	status, out := g.do("POST", path, "application/x-www-form-urlencoded", v.Encode())
	if status != 200 {
		g.t.Fatalf("%s: %d %v", path, status, out)
	}
	return out
}

func (g *rig) finish() []record.Call {
	g.t.Helper()
	g.rec.Close()
	calls, err := record.Load(g.calls)
	if err != nil {
		g.t.Fatal(err)
	}
	return calls
}

const (
	turnstile = "/turnstile/v0/siteverify"
	recaptcha = "/recaptcha/api/siteverify"
	hcaptcha  = "/siteverify"
)

func codes(out map[string]any) []string {
	var s []string
	for _, c := range out["error-codes"].([]any) {
		s = append(s, c.(string))
	}
	return s
}

func TestTurnstilePassesAnyToken(t *testing.T) {
	g := newRig(t, Config{})
	out := g.form(turnstile, url.Values{"secret": {"0x4AAA"}, "response": {"anything?action=login&cdata=sess-1"}, "remoteip": {"10.0.0.1"}})
	want := map[string]any{
		"success": true, "error-codes": []any{}, "messages": []any{}, "challenge_ts": "2026-01-05T09:00:00.000Z",
		"hostname": "localhost", "action": "login", "cdata": "sess-1", "metadata": map[string]any{"interactive": false},
	}
	if !reflect.DeepEqual(out, want) {
		t.Fatalf("got %v\nwant %v", out, want)
	}
	status, out := g.do("POST", turnstile, "application/json", `{"secret":"s","response":"tok","idempotency_key":"k"}`)
	if status != 200 || out["success"] != true || out["action"] != "" || out["cdata"] != "" {
		t.Fatalf("%d %v", status, out)
	}
	calls := g.finish()
	if len(calls) != 2 || calls[0].Service != "captcha" || calls[0].Path != turnstile || calls[0].Status != 200 {
		t.Fatalf("calls: %+v", calls)
	}
	req := calls[0].Request.(map[string]any)
	if _, ok := req["secret"]; ok || req["response"] != "anything?action=login&cdata=sess-1" || req["remoteip"] != "10.0.0.1" {
		t.Fatalf("recorded request: %v", req)
	}
	if _, ok := calls[1].Request.(map[string]any)["secret"]; ok {
		t.Fatalf("recorded JSON request keeps the secret: %v", calls[1].Request)
	}
}

func TestTurnstileFailures(t *testing.T) {
	g := newRig(t, Config{})
	for _, c := range []struct {
		secret, token string
		want          []string
	}{
		{"s", TokenInvalid, []string{"invalid-input-response"}},
		{"s", TokenExpired, []string{"timeout-or-duplicate"}},
		{"s", TokenUsed, []string{"timeout-or-duplicate"}},
		{"s", strings.Repeat("x", 2049), []string{"invalid-input-response"}},
		{SecretInvalid, "tok", []string{"invalid-input-secret"}},
		{"", "tok", []string{"missing-input-secret"}},
		{"s", "", []string{"missing-input-response"}},
		{turnstileFail, "tok", []string{"invalid-input-response"}},
		{turnstileSpent, "tok", []string{"timeout-or-duplicate"}},
	} {
		out := g.form(turnstile, url.Values{"secret": {c.secret}, "response": {c.token}})
		if out["success"] != false || !reflect.DeepEqual(codes(out), c.want) || out["messages"] == nil {
			t.Errorf("%q %q: %v, want %v", c.secret, c.token, out, c.want)
		}
	}
	if out := g.form(turnstile, url.Values{"secret": {turnstilePass}, "response": {TokenInvalid}}); out["success"] != true {
		t.Errorf("the always-passes secret: %v", out)
	}
}

func TestRecaptchaV3(t *testing.T) {
	g := newRig(t, Config{Hostname: "shop.example.com"})
	out := g.form(recaptcha, url.Values{"secret": {"6Lc"}, "response": {"tok?action=checkout"}})
	want := map[string]any{"success": true, "challenge_ts": "2026-01-05T09:00:00Z", "hostname": "shop.example.com", "score": Score, "action": "checkout"}
	if !reflect.DeepEqual(out, want) {
		t.Fatalf("got %v\nwant %v", out, want)
	}
	if out := g.form(recaptcha, url.Values{"secret": {"6Lc"}, "response": {TokenLowScore + "?action=checkout"}}); out["success"] != true || out["score"] != LowScore {
		t.Fatalf("low score: %v", out)
	}
	status, out := g.do("POST", recaptcha+"?secret=6Lc&response="+TokenExpired, "", "")
	if status != 200 || out["success"] != false || !reflect.DeepEqual(codes(out), []string{"timeout-or-duplicate"}) {
		t.Fatalf("%d %v", status, out)
	}
	if _, ok := out["score"]; ok {
		t.Fatalf("a failure has no score: %v", out)
	}
	for token, want := range map[string]string{TokenInvalid: "invalid-input-response", TokenUsed: "timeout-or-duplicate"} {
		if out := g.form(recaptcha, url.Values{"secret": {"6Lc"}, "response": {token}}); !reflect.DeepEqual(codes(out), []string{want}) {
			t.Errorf("%s: %v", token, out)
		}
	}
	out = g.form(recaptcha, url.Values{"remoteip": {"1.2.3.4"}})
	if !reflect.DeepEqual(codes(out), []string{"missing-input-secret", "missing-input-response"}) {
		t.Fatalf("missing both: %v", out)
	}
	calls := g.finish()
	if len(calls) != 5 {
		t.Fatalf("want 5 calls and the request without a secret or token as a stray: %d", len(calls))
	}
	if q, _ := calls[2].Query.(map[string]any); q["response"] != TokenExpired || q["secret"] != nil {
		t.Fatalf("query recorded without the secret: %v", q)
	}
	if g.rec.Strays() != 1 {
		t.Fatalf("strays: %d", g.rec.Strays())
	}
}

func TestRecaptchaV2HasNoScore(t *testing.T) {
	g := newRig(t, Config{Recaptcha: "v2"})
	out := g.form(recaptcha, url.Values{"secret": {"6Le"}, "response": {TokenLowScore}})
	want := map[string]any{"success": true, "challenge_ts": "2026-01-05T09:00:00Z", "hostname": "localhost"}
	if !reflect.DeepEqual(out, want) {
		t.Fatalf("got %v", out)
	}
}

func TestHCaptcha(t *testing.T) {
	g := newRig(t, Config{})
	out := g.form(hcaptcha, url.Values{"secret": {"0x0000000000000000000000000000000000000000"}, "response": {"10000000-aaaa-bbbb-cccc-000000000001"}, "sitekey": {"10000000-ffff-ffff-ffff-000000000001"}})
	want := map[string]any{"success": true, "challenge_ts": "2026-01-05T09:00:00Z", "hostname": "localhost", "credit": false}
	if !reflect.DeepEqual(out, want) {
		t.Fatalf("got %v", out)
	}
	for token, want := range map[string]string{TokenInvalid: "invalid-input-response", TokenExpired: "expired-input-response", TokenUsed: "already-seen-response"} {
		out := g.form(hcaptcha, url.Values{"secret": {"s"}, "response": {token}})
		if out["success"] != false || !reflect.DeepEqual(codes(out), []string{want}) {
			t.Errorf("%s: %v", token, out)
		}
		if _, ok := out["messages"]; ok {
			t.Errorf("hCaptcha has no messages: %v", out)
		}
	}
}

func TestUnsupported(t *testing.T) {
	g := newRig(t, Config{})
	if status, out := g.do("POST", "/v1/verify", "application/x-www-form-urlencoded", "secret=s&response=t"); status != 404 || out["success"] != false {
		t.Fatalf("unknown path: %d %v", status, out)
	}
	if status, out := g.do("GET", turnstile+"?secret=s&response=t", "", ""); status != 405 || codes(out)[0] != "bad-request" {
		t.Fatalf("GET: %d %v", status, out)
	}
	if status, out := g.do("POST", hcaptcha, "application/json", `{"secret":"s","response":"t"}`); status != 400 || codes(out)[0] != "bad-request" {
		t.Fatalf("hCaptcha JSON: %d %v", status, out)
	}
	if status, out := g.do("POST", recaptcha, "application/x-www-form-urlencoded", "secret=s&response=t&extra=1"); status != 400 || codes(out)[0] != "bad-request" {
		t.Fatalf("unknown parameter: %d %v", status, out)
	}
	if status, _ := g.do("POST", turnstile, "application/json", `{"secret":"s"`); status != 400 {
		t.Fatalf("bad JSON: %d", status)
	}
}

func TestConfig(t *testing.T) {
	c := Config{}
	if err := c.Check(nil); err != nil || c.Hostname != "localhost" || c.Recaptcha != "v3" {
		t.Fatalf("%v %+v", err, c)
	}
	if err := (&Config{Recaptcha: "v1"}).Check(nil); err == nil || !strings.Contains(err.Error(), "fakes.captcha.recaptcha") {
		t.Fatal(err)
	}
	if err := (&Config{Hostname: "http://x"}).Check(nil); err == nil || !strings.Contains(err.Error(), "fakes.captcha.hostname") {
		t.Fatal(err)
	}
}

func multipartBody(t *testing.T, boundary string, fields ...string) (contentType, body string) {
	t.Helper()
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	if err := w.SetBoundary(boundary); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < len(fields); i += 2 {
		if err := w.WriteField(fields[i], fields[i+1]); err != nil {
			t.Fatal(err)
		}
	}
	w.Close()
	return w.FormDataContentType(), b.String()
}

func TestTurnstileAcceptsFormData(t *testing.T) {
	g := newRig(t, Config{})
	for _, boundary := range []string{"----formdata-undici-012345678901", "----formdata-undici-998877665544"} {
		contentType, body := multipartBody(t, boundary, "secret", "s3cret", "response", "tok?action=login", "remoteip", "203.0.113.7", "idempotency_key", "k")
		if status, out := g.do("POST", turnstile, contentType, body); status != 200 || out["success"] != true || out["action"] != "login" {
			t.Fatalf("%d %v", status, out)
		}
	}
	contentType, body := multipartBody(t, "b1", "secret", "s", "response", TokenInvalid)
	if status, out := g.do("POST", turnstile, contentType, body); status != 200 || !reflect.DeepEqual(codes(out), []string{"invalid-input-response"}) {
		t.Fatalf("%d %v", status, out)
	}
	calls := g.finish()
	want := map[string]any{"response": "tok?action=login", "remoteip": "203.0.113.7", "idempotency_key": "k"}
	if len(calls) != 3 || !reflect.DeepEqual(calls[0].Request, any(want)) || !reflect.DeepEqual(calls[1].Request, any(want)) {
		t.Fatalf("recorded requests: %+v", calls)
	}
}

func TestRefusedFormData(t *testing.T) {
	g := newRig(t, Config{})
	good, body := multipartBody(t, "b1", "secret", "s3cret", "response", "tok")
	unknown, unknownBody := multipartBody(t, "b1", "secret", "s3cret", "response", "tok", "extra", "1")
	file := strings.Replace(body, `name="response"`, `name="response"; filename="token.txt"`, 1)
	for name, c := range map[string]struct{ path, contentType, body string }{
		"hcaptcha":      {hcaptcha, good, body},
		"recaptcha":     {recaptcha, good, body},
		"cut short":     {turnstile, good, body[:len(body)-12]},
		"no boundary":   {turnstile, "multipart/form-data", body},
		"a file":        {turnstile, good, file},
		"unknown field": {turnstile, unknown, unknownBody},
	} {
		if status, out := g.do("POST", c.path, c.contentType, c.body); status != 400 || !reflect.DeepEqual(codes(out), []string{"bad-request"}) {
			t.Errorf("%s: %d %v", name, status, out)
		}
	}
	g.finish()
	files, _ := filepath.Glob(filepath.Join(filepath.Dir(g.calls), "*"))
	for _, name := range files {
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(b, []byte("s3cret")) || bytes.Contains(b, []byte("--b1")) {
			t.Errorf("%s holds the secret or a boundary:\n%s", filepath.Base(name), b)
		}
	}
}
