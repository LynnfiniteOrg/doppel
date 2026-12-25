package upstash

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

const site = "https://x.test"

func (h *harness) send(target, body string, header map[string]string) (int, string) {
	h.t.Helper()
	conn, err := net.Dial("tcp", h.srv.Listener.Addr().String())
	if err != nil {
		h.t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(20 * time.Second))
	var b strings.Builder
	fmt.Fprintf(&b, "POST %s HTTP/1.1\r\nHost: x\r\nConnection: close\r\nAuthorization: Bearer %s\r\nContent-Length: %d\r\n", target, QStashToken, len(body))
	for k, v := range header {
		fmt.Fprintf(&b, "%s: %s\r\n", k, v)
	}
	io.WriteString(conn, b.String()+"\r\n"+body)
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		h.t.Fatalf("%s: %v", target, err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	h.act.WaitIdle(10 * time.Second)
	return resp.StatusCode, string(out)
}

func signedFor(t *testing.T, d delivery) string {
	t.Helper()
	parts := strings.Split(d.header.Get("Upstash-Signature"), ".")
	if len(parts) != 3 {
		t.Fatalf("no signature: %+v", d)
	}
	raw, _ := base64.RawURLEncoding.DecodeString(parts[1])
	var claims struct{ Sub string }
	json.Unmarshal(raw, &claims)
	return claims.Sub
}

var addresses = []struct{ given, called string }{
	{"/files/a/b", "/files/a/b"},
	{"/files/a%2Fb", "/files/a%2Fb"},
	{"/files/a%2fb", "/files/a%2fb"},
	{"/files/a%3Fb", "/files/a%3Fb"},
	{"/files/a%23b", "/files/a%23b"},
	{"/files/a%25b", "/files/a%25b"},
	{"/files/a%252Fb", "/files/a%252Fb"},
	{"/files/a%20b", "/files/a%20b"},
	{"/files/caf%C3%A9", "/files/caf%C3%A9"},
	{"/files/a%2Fb|c", "/files/a/b%7Cc"},
	{"/q?n=x%26m=1", "/q?n=x%26m=1"},
	{"/q?n=x&m=1", "/q?n=x&m=1"},
	{"/q?n=50%25", "/q?n=50%25"},
	{"/files/a%2Fb?n=a%2Fb", "/files/a%2Fb?n=a%2Fb"},
}

func TestQStashAddressesStayAsGiven(t *testing.T) {
	answer := func(url string) string { return `"url":"` + strings.ReplaceAll(url, "&", `\u0026`) + `"` }
	jsonText := func(s string) string { b, _ := json.Marshal(s); return string(b) }
	routes := map[string]func(h *harness, ap *app, url string) string{
		"publish": func(h *harness, _ *app, url string) string {
			status, out := h.send("/v2/publish/"+url, "x", nil)
			if status != 201 || !strings.Contains(out, answer(url)) {
				h.t.Errorf("publish %s: %d %s", url, status, out)
			}
			return "/v2/publish/" + withoutQuery(url)
		},
		"enqueue": func(h *harness, _ *app, url string) string {
			status, out := h.send("/v2/enqueue/mail%20out/"+url, "x", nil)
			if status != 201 || !strings.Contains(out, answer(url)) {
				h.t.Errorf("enqueue %s: %d %s", url, status, out)
			}
			return "/v2/enqueue/mail out/" + withoutQuery(url)
		},
		"batch": func(h *harness, _ *app, url string) string {
			status, out := h.send("/v2/batch", `[{"destination":`+jsonText(url)+`}]`, nil)
			if status != 201 || !strings.Contains(out, answer(url)) {
				h.t.Errorf("batch %s: %d %s", url, status, out)
			}
			return "/v2/batch"
		},
		"schedule": func(h *harness, _ *app, url string) string {
			status, out := h.send("/v2/schedules/"+url, "x", map[string]string{"Upstash-Cron": "0 3 * * *", "Upstash-Schedule-Id": "s"})
			if status != 201 {
				h.t.Errorf("schedule %s: %d %s", url, status, out)
			}
			h.send("/_doppel/qstash/schedules/s/trigger", "", nil)
			return "/v2/schedules/" + withoutQuery(url)
		},
		"callback": func(h *harness, ap *app, url string) string {
			h.send("/v2/publish/"+site+"/first", "x", map[string]string{"Upstash-Callback": url})
			return "/v2/publish/" + site + "/first"
		},
		"failure callback": func(h *harness, ap *app, url string) string {
			ap.statuses["/first"] = []int{500}
			h.send("/v2/publish/"+site+"/first", "x", map[string]string{"Upstash-Failure-Callback": url, "Upstash-Retries": "0"})
			return "/v2/publish/" + site + "/first"
		},
	}
	for name, route := range routes {
		t.Run(name, func(t *testing.T) {
			for _, c := range addresses {
				h := newHarness(t, t.TempDir())
				ap := newApp(t)
				h.f.SetApp(ap.srv.URL, nil)
				recorded := route(h, ap, site+c.given)
				if len(ap.got) == 0 {
					t.Errorf("%s: nothing was delivered", c.given)
					continue
				}
				last := ap.got[len(ap.got)-1]
				if last.path != c.called || signedFor(t, last) != site+c.given {
					t.Errorf("%s: called %s, signed for %s", c.given, last.path, signedFor(t, last))
				}
				h.close()
				calls, err := record.Load(h.calls)
				if err != nil {
					t.Fatal(err)
				}
				if calls[0].Path != recorded {
					t.Errorf("%s: the request was recorded as %s, want %s", c.given, calls[0].Path, recorded)
				}
				if hook := calls[len(calls)-1]; hook.Kind != record.Webhook || hook.Path != withoutQuery(c.called) {
					t.Errorf("%s: the delivery was recorded as %s %s", c.given, hook.Kind, hook.Path)
				}
			}
		})
	}
}

func TestQStashAddressEncodedAsAWhole(t *testing.T) {
	const whole, plain = "https%3A%2F%2Fx.test%2Ffiles%2Fa%252Fb%3Fn%3Dx%2526m%3D1", site + "/files/a%2Fb?n=x%26m=1"
	run := func(url string) (string, []delivery, string) {
		h := newHarness(t, t.TempDir())
		ap := newApp(t)
		h.f.SetApp(ap.srv.URL, nil)
		_, published := h.send("/v2/publish/"+url, "x", nil)
		_, enqueued := h.send("/v2/enqueue/q/"+url, "x", nil)
		_, batched := h.send("/v2/batch", `[{"destination":"`+url+`"}]`, nil)
		h.close()
		calls, _ := record.Load(h.calls)
		for i := range calls {
			if strings.HasSuffix(calls[i].Path, "/batch") {
				calls[i].Request = nil
			}
		}
		return published + enqueued + batched, ap.got, show(calls)
	}
	answers, got, calls := run(whole)
	plainAnswers, plainGot, plainCalls := run(plain)
	if answers != plainAnswers || calls != plainCalls {
		t.Errorf("not the same address:\n%s\n%s\n%s\n%s", answers, plainAnswers, calls, plainCalls)
	}
	if len(got) != 3 || len(plainGot) != 3 {
		t.Fatalf("deliveries: %d and %d", len(got), len(plainGot))
	}
	for i := range got {
		if got[i].path != "/files/a%2Fb?n=x%26m=1" || got[i].path != plainGot[i].path || signedFor(t, got[i]) != plain {
			t.Errorf("delivery %d: %s and %s, signed for %s", i, got[i].path, plainGot[i].path, signedFor(t, got[i]))
		}
	}
}

func TestQStashScheduleRecordsItsQuery(t *testing.T) {
	h := newHarness(t, t.TempDir())
	cron := map[string]string{"Upstash-Cron": "0 3 * * *"}
	targets := []struct{ query, want string }{
		{"", "null"}, {"?n=1", `{"n":"1"}`}, {"?n=2", `{"n":"2"}`}, {"?n=x%26m=1", `{"n":"x\u0026m=1"}`}, {"?n=x&m=1", `{"m":"1","n":"x"}`},
		{"?a=1;b=2", `"a=1;b=2"`}, {"?upstash-method=PUT&n=1", `{"n":"1"}`},
	}
	for _, c := range targets {
		h.send("/v2/schedules/"+site+"/a"+c.query, "x", cron)
	}
	for _, header := range []map[string]string{nil, {"Upstash-Cron": "never"}, {"Upstash-Cron": "0 3 * * *", "Upstash-Unknown": "1"}} {
		if status, out := h.send("/v2/schedules/"+site+"/a%2Fb?n=1", "x", header); status != 400 {
			t.Errorf("%v: %d %s", header, status, out)
		}
	}
	h.send("/v2/publish/"+site+"/a?n=1", "x", nil)
	h.close()
	calls, _ := record.Load(h.calls)
	var requests []record.Call
	for _, c := range calls {
		if c.Kind == record.Request {
			requests = append(requests, c)
		}
	}
	if len(requests) != len(targets)+4 {
		t.Fatalf("requests: %s", show(requests))
	}
	for i, c := range targets {
		if got := requests[i]; got.Path != "/v2/schedules/"+site+"/a" || show(got.Query) != c.want {
			t.Errorf("%q was recorded as %s %s, want %s", c.query, got.Path, show(got.Query), c.want)
		}
	}
	for _, c := range requests[len(targets) : len(targets)+3] {
		if c.Path != "/v2/schedules/"+site+"/a%2Fb" || show(c.Query) != `{"n":"1"}` {
			t.Errorf("a refused schedule was recorded as %s %s", c.Path, show(c.Query))
		}
	}
	if last := requests[len(requests)-1]; last.Query != nil {
		t.Errorf("a publish shows its query in the answer already: %s", show(last))
	}
}

func TestQStashRefusedAddresses(t *testing.T) {
	h := newHarness(t, t.TempDir())
	for body, want := range map[string]string{
		`[{"destination":"https://x.test/a%zz"}]`: "invalid destination https://x.test/a%zz",
		`[{"destination":"ftp://x.test/a"}]`:      "invalid destination url: ftp://x.test/a",
		`[{"destination":"a%2Fgroup"}]`:           "(a/group) are not implemented",
	} {
		if status, out := h.send("/v2/batch", body, nil); status != 400 || !strings.Contains(out, want) {
			t.Errorf("%s: %d %s", body, status, out)
		}
	}
	if status, out := h.send("/v2/publish/my%2Fgroup", "x", nil); status != 501 || !strings.Contains(out, "(my/group)") {
		t.Errorf("url group: %d %s", status, out)
	}
}

func TestQStashScheduleFromOlderState(t *testing.T) {
	dir := t.TempDir()
	h := newHarness(t, dir)
	h.send("/v2/schedules/"+site+"/files/a%2Fb", "x", map[string]string{"Upstash-Cron": "0 3 * * *", "Upstash-Schedule-Id": "new"})
	h.send("/v2/schedules/"+site+"/OLD", "x", map[string]string{"Upstash-Cron": "0 3 * * *", "Upstash-Schedule-Id": "old"})
	h.close()
	path := filepath.Join(dir, "state.json")
	state, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	older := strings.Replace(string(state), site+"/OLD", site+"/files/a b/é", 1)
	if older == string(state) {
		t.Fatalf("no schedule in the state: %s", state)
	}
	if err := os.WriteFile(path, []byte(older), 0o600); err != nil {
		t.Fatal(err)
	}
	h2 := newHarness(t, dir)
	ap := newApp(t)
	h2.f.SetApp(ap.srv.URL, nil)
	h2.send("/_doppel/qstash/schedules/old/trigger", "", nil)
	h2.send("/_doppel/qstash/schedules/new/trigger", "", nil)
	if len(ap.got) != 2 || ap.got[0].path != "/files/a%20b/%C3%A9" || ap.got[1].path != "/files/a%2Fb" {
		t.Fatalf("deliveries: %+v", ap.got)
	}
}
