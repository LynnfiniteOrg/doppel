package ui

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/diff"
	"github.com/LynnfiniteOrg/doppel/internal/engine"
	"github.com/LynnfiniteOrg/doppel/internal/record"
	"github.com/LynnfiniteOrg/doppel/internal/testutil/symlink"
)

const testConfig = `{
  "name": "demo",
  "state": { "type": "sqlite", "databases": ["app.db"] },
  "app": { "command": ["node", "server.js"], "ready": { "path": "/health", "timeout": "10s" } },
  "scenarios": {
    "default": { "command": ["node", "scenario.js"] }
  }
}
`

type testUIHandle struct {
	baseURL string
	token   string
	dir     string
	client  *http.Client
	cancel  context.CancelFunc
	errCh   chan error
}

type reply struct {
	code int
	data map[string]any
	body string
}

func (h *testUIHandle) close(t *testing.T) {
	t.Helper()
	h.cancel()
	select {
	case err := <-h.errCh:
		if err != nil {
			t.Fatalf("ui serve exited with error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for ui server shutdown")
	}
}

func mustWrite(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func setupTestUI(t *testing.T) *testUIHandle {
	t.Helper()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "doppel.json")
	mustWrite(t, cfgPath, testConfig)
	mustWrite(t, filepath.Join(dir, "server.js"), "console.log('ok')\n")

	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan Startup, 1)
	errCh := make(chan error, 1)
	go func() {
		errCh <- Serve(ctx, Options{Listen: "127.0.0.1:0", ConfigPath: cfgPath, Store: filepath.Join(dir, ".doppel")}, func(s Startup) error {
			started <- s
			return nil
		})
	}()
	var st Startup
	select {
	case st = <-started:
	case err := <-errCh:
		t.Fatalf("serve failed: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for ui server")
	}
	fail := func(format string, args ...any) {
		cancel()
		t.Fatalf(format, args...)
	}
	u, err := url.Parse(st.URL)
	if err != nil {
		fail("parse launch url: %v", err)
	}
	token, ok := strings.CutPrefix(u.Fragment, "token=")
	if !ok || len(token) != 64 || u.RawQuery != "" || u.Path != "/" {
		fail("launch url must carry the token only after #: %q", st.URL)
	}
	return &testUIHandle{baseURL: u.Scheme + "://" + u.Host, token: token, dir: dir, client: &http.Client{}, cancel: cancel, errCh: errCh}
}

func send(t *testing.T, client *http.Client, method, target, token string, body any, headers map[string]string) reply {
	t.Helper()
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, target, reader)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("X-Doppel-Token", token)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var parsed map[string]any
	_ = decodeJSONBytes(raw, &parsed)
	return reply{resp.StatusCode, parsed, string(raw)}
}

func (h *testUIHandle) call(t *testing.T, method, path string, body any) reply {
	t.Helper()
	return send(t, h.client, method, h.baseURL+path, h.token, body, nil)
}

func (h *testUIHandle) expect(t *testing.T, want int, method, path string, body any) reply {
	t.Helper()
	r := h.call(t, method, path, body)
	if r.code != want {
		t.Fatalf("%s %s: got %d want %d: %s", method, path, r.code, want, r.body)
	}
	return r
}

func TestLoopbackOnly(t *testing.T) {
	err := Serve(context.Background(), Options{Listen: "0.0.0.0:7846", ConfigPath: "doppel.json"}, nil)
	if err == nil {
		t.Fatal("expected non-loopback listen address to be rejected")
	}
}

func TestSecurityGuards(t *testing.T) {
	h := setupTestUI(t)
	defer h.close(t)

	mustWrite(t, filepath.Join(h.dir, "package.json"), `{"name":"demo"}`)
	expectFile := func(path string) any { return map[string]string{"path": path, "raw": `{"expect":[]}`} }
	for _, tc := range []struct {
		name, method, path, token string
		headers                   map[string]string
		body                      any
		want                      int
	}{
		{"missing token", http.MethodPut, "/api/config", "", nil, map[string]string{"raw": "{}"}, http.StatusUnauthorized},
		{"cross-origin", http.MethodGet, "/api/state", h.token, map[string]string{"Origin": "http://evil.example"}, nil, http.StatusForbidden},
		{"cross-site fetch", http.MethodGet, "/api/state", h.token, map[string]string{"Sec-Fetch-Site": "cross-site"}, nil, http.StatusForbidden},
		{"path traversal", http.MethodPut, "/api/expectations/file", h.token, nil, expectFile("../escape.json"), http.StatusBadRequest},
		{"overwrite doppel.json", http.MethodPut, "/api/expectations/file", h.token, nil, expectFile("doppel.json"), http.StatusBadRequest},
		{"hidden path", http.MethodPut, "/api/expectations/file", h.token, nil, expectFile(".git/config.json"), http.StatusBadRequest},
		{"overwrite non-expect JSON", http.MethodPut, "/api/expectations/file", h.token, nil, expectFile("package.json"), http.StatusConflict},
		{"flag-like snapshot name", http.MethodPost, "/api/jobs/snapshot", h.token, nil, map[string]any{"name": "--replace"}, http.StatusBadRequest},
		{"reserved scenario name all", http.MethodPut, "/api/scenario", h.token, nil, map[string]any{"name": "all", "kind": "command", "command": []string{"node", "a.js"}}, http.StatusBadRequest},
	} {
		if r := send(t, h.client, tc.method, h.baseURL+tc.path, tc.token, tc.body, tc.headers); r.code != tc.want {
			t.Errorf("%s: expected %d, got %d", tc.name, tc.want, r.code)
		}
	}
}

func TestScenarioStartEarlyRoundTrip(t *testing.T) {
	h := setupTestUI(t)
	defer h.close(t)
	for _, enabled := range []bool{true, false} {
		sc := h.expect(t, http.StatusOK, http.MethodGet, "/api/scenario?name=default", nil).data
		sc["start_early"] = enabled
		h.expect(t, http.StatusOK, http.MethodPut, "/api/scenario", sc)
		got := h.expect(t, http.StatusOK, http.MethodGet, "/api/scenario?name=default", nil).data
		if (got["start_early"] == true) != enabled {
			t.Fatalf("start_early = %v, want %v", got["start_early"], enabled)
		}
	}
}

func TestScenarioExitCodeRoundTrip(t *testing.T) {
	h := setupTestUI(t)
	defer h.close(t)
	for _, want := range []int{3, 0} {
		sc := h.expect(t, http.StatusOK, http.MethodGet, "/api/scenario?name=default", nil).data
		sc["exit_code"] = want
		h.expect(t, http.StatusOK, http.MethodPut, "/api/scenario", sc)
		got, kept := h.expect(t, http.StatusOK, http.MethodGet, "/api/scenario?name=default", nil).data["exit_code"]
		if kept != (want != 0) || kept && fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("exit_code = %v, want %v", got, want)
		}
	}
}

func TestConfigScenarioAndExpectAPI(t *testing.T) {
	h := setupTestUI(t)
	defer h.close(t)

	st := h.expect(t, http.StatusOK, http.MethodGet, "/api/state", nil).data
	if st["project"] != "demo" {
		t.Fatalf("unexpected state: %v", st)
	}
	if _, ok := st["comparisons"].([]any); !ok {
		t.Fatalf("expected non-null comparisons slice, got %#v", st["comparisons"])
	}
	rev, _ := st["config_revision"].(string)
	if rev == "" {
		t.Fatal("expected non-empty config_revision")
	}
	h.expect(t, http.StatusConflict, http.MethodPut, "/api/config", map[string]string{"raw": st["raw_config"].(string), "revision": "stale-revision"})

	replay := func(name, revision string, steps ...map[string]any) map[string]any {
		return map[string]any{"name": name, "kind": "replay", "replay_path": "scenarios/checkout.json", "revision": revision, "steps": steps}
	}
	get := map[string]any{"method": "GET", "path": "/health", "status": 200}
	saved := replay("checkout", rev,
		map[string]any{"method": "POST", "path": "/users", "status": 201, "body_text": `{"email":"a@b.test"}`},
		map[string]any{"method": "GET", "path": "/users/1", "status": 200, "bindings": []map[string]any{{"target": "path", "index": 2, "ref": map[string]any{"step": 0, "pointer": "/id"}}}})
	saved["timeout"] = "2m"
	rSave := h.expect(t, http.StatusOK, http.MethodPut, "/api/scenario", saved)
	if _, err := os.Stat(filepath.Join(h.dir, "scenarios", "checkout.json")); err != nil {
		t.Fatalf("replay file not written: %v", err)
	}
	rev2, _ := rSave.data["revision"].(string)

	h.expect(t, http.StatusConflict, http.MethodPut, "/api/scenario", replay("other", rev2, get))
	if sc := h.expect(t, http.StatusOK, http.MethodGet, "/api/scenario?name=checkout", nil).data; sc["kind"] != "replay" || sc["replay_revision"] == "" {
		t.Fatalf("get replay scenario failed: %v", sc)
	}
	if scDef := h.expect(t, http.StatusOK, http.MethodGet, "/api/scenario?name=default", nil).data; scDef["timeout"] != nil && scDef["timeout"] != "" {
		t.Fatalf("expected absent timeout to remain empty, got %v", scDef)
	}
	stale := replay("checkout", rev2, get)
	stale["replay_revision"] = "stale-replay-rev"
	h.expect(t, http.StatusConflict, http.MethodPut, "/api/scenario", stale)
	h.expect(t, http.StatusOK, http.MethodDelete, "/api/scenario?name=checkout&revision="+rev2, nil)

	report := &diff.Report{
		A: "main", B: "branch",
		Database: []diff.RowDiff{{
			Table: "slots",
			Key:   map[string]any{"id": "slot_1"},
			A:     &diff.ChangeView{Kind: "update", Columns: map[string]diff.FromTo{"status": {From: "booked", To: "open"}}},
		}},
	}
	rules := h.expect(t, http.StatusOK, http.MethodPost, "/api/expectations/rules", map[string]any{"report": report, "section": "database", "index": 0})
	rulesList, _ := rules.data["rules"].([]any)
	if len(rulesList) != 1 {
		t.Fatalf("expected 1 generated rule, got %d", len(rulesList))
	}
	expJSON := func(rules []any) string {
		b, _ := json.Marshal(map[string]any{"expect": rules})
		return string(b)
	}
	asExpected := func(payload map[string]any) {
		t.Helper()
		data := h.expect(t, http.StatusOK, http.MethodPost, "/api/expectations/evaluate", payload).data
		if ev, _ := data["evaluation"].(map[string]any); data["valid"] != true || ev["as_expected"] != true {
			t.Fatalf("expected as_expected=true, got %v", data)
		}
	}
	asExpected(map[string]any{"raw": expJSON(rulesList), "report": report})

	multiCheck := &engine.CheckResult{
		Changed: true,
		Scenarios: []engine.ScenarioCheckResult{
			{Name: "one", Base: &engine.RunResult{OK: true}, Branch: &engine.RunResult{OK: true}, Diff: &diff.Report{A: "a1", B: "b1", Equal: true}},
			{Name: "two", Changed: true, Base: &engine.RunResult{OK: true}, Branch: &engine.RunResult{OK: false, ExitCode: 1}, Diff: report},
		},
	}
	mRules, _ := h.expect(t, http.StatusOK, http.MethodPost, "/api/expectations/rules", map[string]any{"check": multiCheck}).data["rules"].([]any)
	if len(mRules) != 2 {
		t.Fatalf("expected 2 rules (database + scenario outcome), got %d: %v", len(mRules), mRules)
	}
	asExpected(map[string]any{"raw": expJSON(mRules), "check": multiCheck})

	expSave := h.expect(t, http.StatusOK, http.MethodPut, "/api/expectations/file", map[string]string{"path": "expected.json", "raw": expJSON(rulesList)})
	if expSave.data["revision"] == "" {
		t.Fatalf("save expect file failed: %v", expSave.data)
	}
	h.expect(t, http.StatusConflict, http.MethodPut, "/api/expectations/file", map[string]string{"path": "expected.json", "raw": expJSON(rulesList), "revision": "stale-exp-rev"})

	md := h.expect(t, http.StatusOK, http.MethodPost, "/api/markdown", map[string]any{"report": report})
	if !strings.Contains(md.data["markdown"].(string), "**Behavior changed.**") {
		t.Fatalf("markdown export failed: %v", md.data)
	}
	h.expect(t, http.StatusBadRequest, http.MethodPost, "/api/markdown", map[string]any{"check": map[string]any{}})

	bigReport := `{"a":"main","b":"branch","equal":false,"database":[{"table":"items","key":{"id":9007199254740993},"a":null,"b":{"kind":"insert","row":{"id":9007199254740993}}}]}`
	mustWrite(t, filepath.Join(h.dir, ".doppel", "history", "comparisons", "bigint.json"), `{"report":`+bigReport+`}`)
	bigRaw, _ := h.expect(t, http.StatusOK, http.MethodPost, "/api/expectations/rules", map[string]any{"comparison_id": "bigint.json"}).data["raw"].(string)
	if !strings.Contains(bigRaw, "9007199254740993") {
		t.Fatalf("expected 64-bit integer precision preserved in raw output, got %s", bigRaw)
	}
	asExpected(map[string]any{"comparison_id": "bigint.json", "raw": bigRaw})
}

func TestAcceptedLostIdempotencyKey(t *testing.T) {
	h := setupTestUI(t)
	defer h.close(t)
	compare := func(base, branch string) *diff.Report {
		side := func(name, key string) *diff.Side {
			return &diff.Side{Name: name, Calls: []record.Call{{Seq: 1, Service: "stripe", Kind: record.Request, Method: "POST", Path: "/v1/payment_intents", Status: 200,
				Request: map[string]any{"amount": "100"}, IdempotencyKey: key}}}
		}
		return diff.Compare(side("main", base), side("branch", branch), nil)
	}
	lost, gained := compare(record.KeySent, record.KeyNotSent), compare(record.KeyNotSent, record.KeySent)
	raw := h.expect(t, http.StatusOK, http.MethodPost, "/api/expectations/rules", map[string]any{"report": lost}).data["raw"]
	h.expect(t, http.StatusOK, http.MethodPut, "/api/expectations/file", map[string]any{"path": "lost-key.json", "raw": raw})
	saved, err := os.ReadFile(filepath.Join(h.dir, "lost-key.json"))
	if err != nil {
		t.Fatal(err)
	}
	for report, want := range map[*diff.Report]bool{lost: true, gained: false} {
		data := h.expect(t, http.StatusOK, http.MethodPost, "/api/expectations/evaluate", map[string]any{"raw": string(saved), "report": report}).data
		if ev, _ := data["evaluation"].(map[string]any); data["valid"] != true || ev["as_expected"] != want {
			t.Fatalf("want as expected %v: %v", want, data)
		}
	}
}

func TestAcceptedChangeKeepsItsIdempotencyKeyWhereTheControlHasNone(t *testing.T) {
	const yes, no = record.KeySent, record.KeyNotSent
	h := setupTestUI(t)
	defer h.close(t)
	side := func(name, amount, firstKey, secondKey string) *diff.Side {
		s := &diff.Side{Name: name}
		for i, c := range [][2]string{{amount, firstKey}, {"200", secondKey}} {
			s.Calls = append(s.Calls, record.Call{Seq: i + 1, Service: "stripe", Kind: record.Request, Method: "POST", Path: "/v1/payment_intents", Status: 200,
				Request: map[string]any{"amount": c[0]}, Response: map[string]any{"object": "x"}, IdempotencyKey: c[1]})
		}
		return s
	}
	base, control := side("a", "100", yes, no), side("c", "100", no, no)
	report := diff.Compare(base, side("b", "999", yes, no), control)
	raw := h.expect(t, http.StatusOK, http.MethodPost, "/api/expectations/rules", map[string]any{"report": report}).data["raw"]
	h.expect(t, http.StatusOK, http.MethodPut, "/api/expectations/file", map[string]any{"path": "changed.json", "raw": raw})
	for _, c := range []struct {
		report *diff.Report
		want   bool
	}{{report, true}, {diff.Compare(base, side("b", "999", no, no), control), false}} {
		data := h.expect(t, http.StatusOK, http.MethodPost, "/api/expectations/evaluate", map[string]any{"raw": raw, "report": c.report}).data
		if ev, _ := data["evaluation"].(map[string]any); data["valid"] != true || ev["as_expected"] != c.want {
			t.Fatalf("want as expected %v: %v\nrules: %v", c.want, data, raw)
		}
	}
}

func TestAcceptedOneSidedCallKeepsItsIdempotencyKey(t *testing.T) {
	const yes, no = record.KeySent, record.KeyNotSent
	h := setupTestUI(t)
	defer h.close(t)
	side := func(name string, keys ...string) *diff.Side {
		s := &diff.Side{Name: name}
		for i, key := range keys {
			s.Calls = append(s.Calls, record.Call{Seq: i + 1, Service: "stripe", Kind: record.Request, Method: "POST", Path: "/v1/payment_intents", Status: 200,
				Request: map[string]any{"amount": fmt.Sprint(100 * (i + 1))}, Response: map[string]any{"object": "x"}, IdempotencyKey: key})
		}
		return s
	}
	for name, c := range map[string]struct {
		fewer, more, lost []string
	}{
		"to a new resource":        {nil, []string{yes}, []string{no}},
		"beside a call with a key": {[]string{yes}, []string{yes, yes}, []string{yes, no}},
		"beside a call without":    {[]string{no}, []string{no, yes}, []string{no, no}},
	} {
		for _, control := range []*diff.Side{nil, side("c", c.fewer...)} {
			added := func(keys []string) map[string]any {
				return map[string]any{"report": diff.Compare(side("a", c.fewer...), side("b", keys...), control)}
			}
			_, raw := h.acceptAll(t, added(c.more), 1)
			if !h.accepts(t, raw, added(c.more)) || h.accepts(t, raw, added(c.lost)) {
				t.Fatalf("a new call %s, control %v: it should be accepted with its key and not without: %v", name, control != nil, raw)
			}
		}
		removed := func(keys []string) map[string]any {
			return map[string]any{"report": diff.Compare(side("a", keys...), side("b", c.fewer...), nil)}
		}
		_, raw := h.acceptAll(t, removed(c.more), 1)
		if !h.accepts(t, raw, removed(c.more)) || h.accepts(t, raw, removed(c.lost)) {
			t.Fatalf("a removed call %s: it should be accepted with its key and not without: %v", name, raw)
		}
	}
}

func TestDashboardAcceptsOneSidedDifferences(t *testing.T) {
	h := setupTestUI(t)
	defer h.close(t)
	full := &diff.Side{Name: "full", Calls: []record.Call{
		{Seq: 1, Service: "stripe", Kind: record.Request, Method: "POST", Path: "/v1/customers", Status: 200},
		{Seq: 2, Service: "blocked", Kind: record.Request, Method: "GET", Host: "api.example.com", Path: "/rates"},
	}}
	empty := &diff.Side{Name: "empty"}
	for name, c := range map[string]struct {
		report  *diff.Report
		missing string
	}{"only in the branch": {diff.Compare(empty, full, nil), "a"}, "only in base": {diff.Compare(full, empty, nil), "b"}} {
		for i, body := range []map[string]any{
			{"report": c.report},
			{"report": c.report, "section": "calls", "index": 0},
			{"report": c.report, "section": "blocked", "index": 0},
		} {
			made := h.expect(t, http.StatusOK, http.MethodPost, "/api/expectations/rules", body).data
			rules, _ := made["rules"].([]any)
			if want := []int{2, 1, 1}[i]; len(rules) != want {
				t.Fatalf("%s, %v: %d rules, want %d", name, body["section"], len(rules), want)
			}
			for _, rule := range rules {
				match := rule.(map[string]any)["match"].(map[string]any)
				if side, ok := match[c.missing]; !ok || side != nil {
					t.Fatalf("%s: side %s should be null: %v", name, c.missing, match)
				}
			}
			h.expect(t, http.StatusOK, http.MethodPut, "/api/expectations/file", map[string]any{"path": fmt.Sprintf("%s-%d.json", c.missing, i), "raw": made["raw"]})
			data := h.expect(t, http.StatusOK, http.MethodPost, "/api/expectations/evaluate", map[string]any{"raw": made["raw"], "report": c.report}).data
			if ev, _ := data["evaluation"].(map[string]any); data["valid"] != true || ev["as_expected"] != (i == 0) {
				t.Fatalf("%s, %v: %v", name, body["section"], data)
			}
		}
	}
}

func oneSidedReports(t *testing.T) map[string]*diff.Report {
	t.Helper()
	full := &diff.Side{Name: "full", Calls: []record.Call{
		{Seq: 1, Service: "stripe", Kind: record.Request, Method: "POST", Path: "/v1/customers", Status: 200, Request: map[string]any{"email": "a@example.com"}, Response: map[string]any{"object": "customer"}},
		{Seq: 2, Service: "blocked", Kind: record.Request, Method: "GET", Host: "api.example.com", Path: "/rates", Query: map[string]any{"base": "usd"}},
		{Seq: 3, Service: "app", Kind: record.Response, Method: "POST", Path: "/bookings", Status: 201, Request: map[string]any{"slot": "s1"}, Response: map[string]any{"ok": true}},
		{Seq: 4, Service: "sms", Kind: record.Request, Method: "POST", Path: "/2010-04-01/Accounts/AC1/Messages.json", Status: 201,
			Request: map[string]any{"To": "+12025550142", "From": "+15005550006", "Body": "Booked"}, Response: map[string]any{"sid": "SM1", "status": "queued"}},
		{Seq: 5, Service: "webhooks", Kind: record.Request, Method: "POST", Path: "/hooks/paid", Status: 200, Request: map[string]any{"url": "https://partner.example.com/paid", "event": "paid", "body": map[string]any{"type": "paid"}}, Response: map[string]any{"ok": true}},
	}}
	empty := &diff.Side{Name: "empty"}
	reports := map[string]*diff.Report{"only_in_b": diff.Compare(empty, full, nil), "only_in_a": diff.Compare(full, empty, nil)}
	for change, r := range reports {
		if len(r.Calls) != 1 || len(r.Blocked) != 1 || len(r.Responses) != 1 || len(r.SMS) != 1 || len(r.Extra["webhooks"]) != 1 {
			t.Fatalf("%s: every kind of list should have one: %+v", change, r)
		}
	}
	return reports
}

func (h *testUIHandle) acceptAll(t *testing.T, target map[string]any, want int) ([]any, any) {
	t.Helper()
	made := h.expect(t, http.StatusOK, http.MethodPost, "/api/expectations/rules", target).data
	rules, _ := made["rules"].([]any)
	if len(rules) != want {
		t.Fatalf("%d rules, want %d: %v", len(rules), want, rules)
	}
	h.expect(t, http.StatusOK, http.MethodPut, "/api/expectations/file", map[string]any{"path": fmt.Sprintf("rules-%d.json", time.Now().UnixNano()), "raw": made["raw"]})
	return rules, made["raw"]
}

func (h *testUIHandle) accepts(t *testing.T, raw any, target map[string]any) bool {
	t.Helper()
	data := h.expect(t, http.StatusOK, http.MethodPost, "/api/expectations/evaluate", map[string]any{"raw": raw, "report": target["report"], "check": target["check"]}).data
	ev, _ := data["evaluation"].(map[string]any)
	if data["valid"] != true || ev == nil {
		t.Fatalf("the rules can't be read: %v", data)
	}
	return ev["as_expected"] == true
}

func TestDashboardRulesKeepAllThatOneVersionDid(t *testing.T) {
	h := setupTestUI(t)
	defer h.close(t)
	reports := oneSidedReports(t)
	for change, report := range reports {
		present, missing := "a", "b"
		if change == "only_in_b" {
			present, missing = "b", "a"
		}
		b, err := json.Marshal(report)
		if err != nil {
			t.Fatal(err)
		}
		var listed map[string]any
		if err := json.Unmarshal(b, &listed); err != nil {
			t.Fatal(err)
		}
		target := map[string]any{"report": report}
		rules, raw := h.acceptAll(t, target, 5)
		seen := map[string]bool{}
		for _, item := range rules {
			rule := item.(map[string]any)
			section := rule["section"].(string)
			seen[section] = true
			want, wantErr := json.Marshal(listed[section].([]any)[0].(map[string]any)[present])
			match := rule["match"].(map[string]any)
			got, gotErr := json.Marshal(match[present])
			if wantErr != nil || gotErr != nil {
				t.Fatal(wantErr, gotErr)
			}
			if side, ok := match[missing]; !ok || side != nil || match["change"] != change || string(got) != string(want) {
				t.Errorf("%s, %s: %v\nthe side that is there should be\n%s", section, change, match, want)
			}
		}
		if len(seen) != 5 || !h.accepts(t, raw, target) {
			t.Errorf("%s: rules for %v don't accept what they were made from", change, seen)
		}
		for other, r := range reports {
			if other != change && h.accepts(t, raw, map[string]any{"report": r}) {
				t.Errorf("rules for %s accept %s", change, other)
			}
		}
	}
}

func TestDashboardAcceptsOneSidedDifferencesOfACheck(t *testing.T) {
	h := setupTestUI(t)
	defer h.close(t)
	ok, reports := &engine.RunResult{OK: true}, oneSidedReports(t)
	single := func(change string) map[string]any {
		return map[string]any{"check": &engine.CheckResult{Changed: true, Base: ok, Branch: ok, Diff: reports[change]}}
	}
	scenarios := func(first, second string) map[string]any {
		return map[string]any{"check": &engine.CheckResult{Changed: true, Scenarios: []engine.ScenarioCheckResult{
			{Name: "book", Changed: true, Base: ok, Branch: ok, Diff: reports[first]},
			{Name: "cancel", Changed: true, Base: ok, Branch: ok, Diff: reports[second]},
		}}}
	}
	for _, c := range []struct {
		name         string
		made, others map[string]any
		perScenario  map[any]int
	}{
		{"a check of one scenario, new", single("only_in_b"), single("only_in_a"), map[any]int{nil: 5}},
		{"a check of one scenario, gone", single("only_in_a"), single("only_in_b"), map[any]int{nil: 5}},
		{"a check of two scenarios", scenarios("only_in_a", "only_in_b"), scenarios("only_in_b", "only_in_a"), map[any]int{"book": 5, "cancel": 5}},
	} {
		total := 0
		for _, n := range c.perScenario {
			total += n
		}
		rules, raw := h.acceptAll(t, c.made, total)
		got := map[any]int{}
		for _, rule := range rules {
			got[rule.(map[string]any)["scenario"]]++
		}
		if !reflect.DeepEqual(got, c.perScenario) {
			t.Errorf("%s: rules by scenario %v, want %v", c.name, got, c.perScenario)
		}
		if !h.accepts(t, raw, c.made) || h.accepts(t, raw, c.others) {
			t.Errorf("%s: its rules must accept it, and not the same the other way round", c.name)
		}
	}
}

func TestGracefulShutdownWithOpenSSE(t *testing.T) {
	h := setupTestUI(t)
	req, err := http.NewRequest(http.MethodGet, h.baseURL+"/api/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Doppel-Token", h.token)
	sseResp, err := h.client.Do(req)
	if err != nil {
		h.cancel()
		t.Fatalf("GET /api/events: %v", err)
	}
	defer sseResp.Body.Close()
	if sseResp.StatusCode != http.StatusOK {
		h.cancel()
		t.Fatalf("GET /api/events status = %d", sseResp.StatusCode)
	}
	line, err := bufio.NewReader(sseResp.Body).ReadString('\n')
	if err != nil || !strings.Contains(line, "connected") {
		h.cancel()
		t.Fatalf("expected connected SSE line, got %q err=%v", line, err)
	}

	start := time.Now()
	h.cancel()
	select {
	case err := <-h.errCh:
		if err != nil {
			t.Fatalf("expected nil shutdown error with open SSE, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("shutdown hung with an open /api/events SSE stream")
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("shutdown took too long: %v", time.Since(start))
	}
}

func TestSecurityHeadersAndTargetGuards(t *testing.T) {
	h := setupTestUI(t)
	defer h.close(t)

	launchResp, err := h.client.Get(h.baseURL + "/")
	if err != nil {
		t.Fatal(err)
	}
	_ = launchResp.Body.Close()
	csp := launchResp.Header.Get("Content-Security-Policy")
	for _, directive := range []string{"default-src 'self'", "script-src 'self'", "style-src 'self'", "connect-src 'self'", "frame-ancestors 'none'", "base-uri 'none'"} {
		if !strings.Contains(csp, directive) {
			t.Errorf("CSP %q missing %q", csp, directive)
		}
	}
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "doppel.json")
	mustWrite(t, cfgPath, testConfig)
	mustWrite(t, filepath.Join(dir, "server.js"), "console.log('ok')\n")
	outside := filepath.Join(t.TempDir(), "outside.json")
	mustWrite(t, outside, "{}\n")
	symlink.Make(t, outside, filepath.Join(dir, "link.json"))
	a := &app{configDir: dir, configFile: "doppel.json", store: filepath.Join(dir, "customstore")}
	if _, err := a.validateProjectJSONTarget("customstore/exp.json"); err == nil {
		t.Error("expected store path write to be rejected")
	}
	if err := safeWriteAtomic(dir, "link.json", []byte(`{"expect":[]}`), 0o600); err == nil {
		t.Error("expected symlink write to be rejected")
	}
}

func TestReplayJSONEditorRoundTrip(t *testing.T) {
	steps := []uiStep{{Method: "POST", Path: "/", Status: 201, BodyText: `{"ok":true}`, IsJSON: true, ExpectJSON: true}}
	saved, err := uiToSteps(steps)
	if err != nil {
		t.Fatal(err)
	}
	if !saved[0].ExpectJSON || string(saved[0].JSONBody) != steps[0].BodyText || saved[0].Body != nil {
		t.Fatalf("saved step: %+v", saved[0])
	}
	got := stepsToUI(saved)[0]
	if !got.ExpectJSON || !got.IsJSON || got.BodyText != steps[0].BodyText {
		t.Fatalf("opened step: %+v", got)
	}
	steps[0].IsBinary = true
	if _, err := uiToSteps(steps); err == nil {
		t.Fatal("accepted ambiguous body type")
	}
}
