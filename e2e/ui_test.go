package e2e

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/proc"
)

func uiRequest(t *testing.T, client *http.Client, method, targetURL, token string, body any) (int, map[string]any) {
	t.Helper()
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, targetURL, r)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("X-Doppel-Token", token)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func waitForJob(t *testing.T, client *http.Client, baseURL, token, jobID string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		code, st := uiRequest(t, client, http.MethodGet, baseURL+"/api/state", token, nil)
		if code != http.StatusOK {
			t.Fatalf("GET /api/state = %d", code)
		}
		jobs, _ := st["jobs"].([]any)
		for _, item := range jobs {
			j, _ := item.(map[string]any)
			if j["id"] == jobID && j["status"] != "running" {
				return j
			}
		}
		time.Sleep(150 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for job %s", jobID)
	return nil
}

func TestUIEndToEnd(t *testing.T) {
	t.Parallel()
	dir := appCopy(t, "", "", "")
	logFile, err := os.Create(filepath.Join(dir, "ui.log"))
	if err != nil {
		t.Fatal(err)
	}
	p, err := proc.Start([]string{bin, "ui", "--listen", "127.0.0.1:0", "--json"}, dir, os.Environ(), logFile, nil)
	if err != nil {
		_ = logFile.Close()
		t.Fatalf("start doppel ui: %v", err)
	}
	stopped := false
	defer func() {
		if !stopped {
			p.Stop(3 * time.Second)
		}
		_ = logFile.Close()
	}()

	var startup struct {
		URL     string `json:"url"`
		Project string `json:"project"`
	}
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		b, _ := os.ReadFile(filepath.Join(dir, "ui.log"))
		sc := bufio.NewScanner(bytes.NewReader(b))
		if sc.Scan() && json.Unmarshal(sc.Bytes(), &startup) == nil && startup.URL != "" {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if startup.URL == "" {
		b, _ := os.ReadFile(filepath.Join(dir, "ui.log"))
		t.Fatalf("doppel ui did not report startup url; output: %s", string(b))
	}
	if startup.Project != "booking" {
		t.Fatalf("expected project booking, got %q", startup.Project)
	}

	u, err := url.Parse(startup.URL)
	if err != nil {
		t.Fatalf("parse startup url: %v", err)
	}
	baseURL := u.Scheme + "://" + u.Host

	token, ok := strings.CutPrefix(u.Fragment, "token=")
	if !ok {
		t.Fatalf("startup url has no token after #: %q", startup.URL)
	}
	client := &http.Client{}
	if code, _ := uiRequest(t, client, http.MethodGet, baseURL+"/", "", nil); code != http.StatusOK {
		t.Fatalf("GET / = %d", code)
	}
	if code, _ := uiRequest(t, client, http.MethodGet, baseURL+"/api/state", "", nil); code != http.StatusUnauthorized {
		t.Fatalf("GET /api/state without token = %d", code)
	}

	sseReq, err := http.NewRequest(http.MethodGet, baseURL+"/api/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	sseReq.Header.Set("X-Doppel-Token", token)
	sseResp, err := client.Do(sseReq)
	if err != nil {
		t.Fatalf("GET /api/events: %v", err)
	}
	defer sseResp.Body.Close()
	if sseResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/events status = %d", sseResp.StatusCode)
	}
	sseLine, err := bufio.NewReader(sseResp.Body).ReadString('\n')
	if err != nil || !strings.Contains(sseLine, "connected") {
		t.Fatalf("expected SSE connected event, got %q err=%v", sseLine, err)
	}

	code, snapJob := uiRequest(t, client, http.MethodPost, baseURL+"/api/jobs/snapshot", token, map[string]any{"name": "base"})
	if code != http.StatusAccepted {
		t.Fatalf("start snapshot job: %d %v", code, snapJob)
	}
	doneSnap := waitForJob(t, client, baseURL, token, snapJob["id"].(string))
	if doneSnap["status"] != "done" {
		t.Fatalf("snapshot job failed: %v", doneSnap)
	}

	code, fkJob := uiRequest(t, client, http.MethodPost, baseURL+"/api/jobs/fork", token, map[string]any{"snapshot": "base", "fork": "session"})
	if code != http.StatusAccepted {
		t.Fatalf("start fork job: %d", code)
	}
	if done := waitForJob(t, client, baseURL, token, fkJob["id"].(string)); done["status"] != "done" {
		t.Fatalf("fork job failed: %v", done)
	}

	code, runJob := uiRequest(t, client, http.MethodPost, baseURL+"/api/jobs/run", token, map[string]any{"fork": "session", "scenario": "default"})
	if code != http.StatusAccepted {
		t.Fatalf("start run job: %d", code)
	}
	if done := waitForJob(t, client, baseURL, token, runJob["id"].(string)); done["status"] != "done" {
		t.Fatalf("run job failed: %v", done)
	}

	code, exported := uiRequest(t, client, http.MethodPost, baseURL+"/api/scenarios/export", token, map[string]any{"fork": "session", "run": 1})
	if code != http.StatusOK {
		t.Fatalf("export scenario: %d %v", code, exported)
	}
	steps, _ := exported["steps"].([]any)
	if len(steps) == 0 {
		t.Fatalf("expected exported replay steps, got %v", exported)
	}

	code, saved := uiRequest(t, client, http.MethodPut, baseURL+"/api/scenario", token, map[string]any{
		"name":        "exported-flow",
		"kind":        "replay",
		"timeout":     "2m",
		"replay_path": "scenarios/exported-flow.json",
		"steps":       steps,
	})
	if code != http.StatusOK {
		t.Fatalf("save exported replay scenario: %d %v", code, saved)
	}

	code, testJob := uiRequest(t, client, http.MethodPost, baseURL+"/api/scenarios/test", token, map[string]any{
		"scenario": "exported-flow",
		"snapshot": "base",
	})
	if code != http.StatusAccepted {
		t.Fatalf("start scenario test: %d %v", code, testJob)
	}
	doneTest := waitForJob(t, client, baseURL, token, testJob["id"].(string))
	if doneTest["status"] != "done" {
		t.Fatalf("exported replay scenario test failed: %v", doneTest)
	}

	code, chkJob := uiRequest(t, client, http.MethodPost, baseURL+"/api/jobs/check", token, map[string]any{
		"code":      dir,
		"scenarios": []string{"all"},
	})
	if code != http.StatusAccepted {
		t.Fatalf("start check job: %d %v", code, chkJob)
	}
	doneChk := waitForJob(t, client, baseURL, token, chkJob["id"].(string))
	if doneChk["status"] != "done" {
		t.Fatalf("multi-scenario check job expected identical behavior (done), got: %v", doneChk)
	}

	call := func(login string) map[string]any {
		return map[string]any{"service": "http.api", "kind": "request", "method": "POST", "path": "/v1", "status": 200, "response": map[string]any{"token": login}}
	}
	report := map[string]any{"a": "base", "b": "branch", "equal": false, "calls": []any{map[string]any{"change": "changed", "a": call("madeUpAna7sQpX3bLm9"), "b": call("madeUpBen4nHc6TyD1f")}}}
	check := map[string]any{"changed": true, "diff": report, "scenarios": []any{map[string]any{"name": "default", "changed": true, "diff": report}}}
	for _, body := range []map[string]any{{"report": report}, {"check": check}} {
		code, copied := uiRequest(t, client, http.MethodPost, baseURL+"/api/markdown", token, body)
		md, _ := copied["markdown"].(string)
		if code != http.StatusOK || strings.Contains(md, "madeUp") || !strings.Contains(md, "[token 1]") || !strings.Contains(md, "[token 2]") {
			t.Fatalf("Copy Markdown must hide logins: %d %v", code, copied)
		}
	}
	e := &env{t: t, b: backends[0], app: dir, store: filepath.Join(t.TempDir(), "store")}
	e.snapshot("base")
	noRefund := appCopy(t, "src/server.ts", `await stripe.refunds.create({ payment_intent: String(booking.payment_intent_id) });`, "")
	kept, refunded := e.run(e.fork("base", "kept").Name, noRefund).Fork, e.run(e.fork("base", "refunded").Name, dir).Fork
	accept := func(name, a, b, change string) string {
		report, code := e.doppel("diff", a, b)
		if code != 1 {
			t.Fatalf("diff %s %s: exit %d %s", a, b, code, report)
		}
		code, made := uiRequest(t, client, http.MethodPost, baseURL+"/api/expectations/rules", token, map[string]any{"report": json.RawMessage(report)})
		raw, _ := made["raw"].(string)
		if code != http.StatusOK || strings.Count(raw, `"change": "`+change) != 3 || !strings.Contains(raw, `"section": "emails"`) {
			t.Fatalf("make rules from what is %s: %d %v", change, code, made)
		}
		if code, saved := uiRequest(t, client, http.MethodPut, baseURL+"/api/expectations/file", token, map[string]any{"path": name, "raw": raw}); code != http.StatusOK {
			t.Fatalf("save rules for what is %s: %d %v", change, code, saved)
		}
		return filepath.Join(dir, name)
	}
	gone := accept("gone.json", refunded, kept, "only_in_a")
	e.ok(nil, "diff", refunded, kept, "--expect", gone)
	e.check(0, "--code", noRefund, "--expect", gone)
	e.ok(nil, "diff", kept, refunded, "--expect", accept("new.json", kept, refunded, "only_in_b"))
	if _, code := e.doppel("diff", kept, refunded, "--expect", gone); code != 1 {
		t.Fatalf("rules for what is gone must not accept what is new: exit %d", code)
	}

	stopStart := time.Now()
	p.Stop(3 * time.Second)
	stopped = true
	if time.Since(stopStart) > 4*time.Second {
		t.Fatalf("doppel ui stop hung with open SSE: %v", time.Since(stopStart))
	}
}
