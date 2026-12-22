package proxy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

func TestWireTrafficRetainsEscapedPathsAndHeaders(t *testing.T) {
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.EscapedPath() != "/objects/a%2Fb" || r.URL.RawQuery != "x=1&x=2" {
			t.Errorf("URL changed: %s", r.URL.String())
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"new-id"}`)
	}))
	defer app.Close()
	file := filepath.Join(t.TempDir(), "calls.jsonl")
	rec, err := record.Create(file)
	if err != nil {
		t.Fatal(err)
	}
	proxy := New("/private", app.URL, nil, rec, record.NewActivity(), record.NewGate())
	req := httptest.NewRequest("POST", "http://proxy/private/objects/a%2Fb?x=1&x=2", strings.NewReader(`{"unchanged": true}`))
	req.Header.Set("Authorization", "Bearer test-token")
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	proxy.ServeHTTP(w, req)
	rec.Close()
	calls, err := record.Load(file)
	if err != nil || len(calls) != 1 {
		t.Fatalf("calls: %+v %v", calls, err)
	}
	wire := calls[0].Traffic
	if wire == nil || wire.Path != "/objects/a%2Fb" || wire.Query != "x=1&x=2" || wire.Headers.Get("Authorization") != "Bearer test-token" || string(wire.Body) != `{"unchanged": true}` || string(wire.ResponseBody) != `{"id":"new-id"}` {
		t.Fatalf("lost wire data: %+v", wire)
	}
}

func TestResponseCacheControlIsCompared(t *testing.T) {
	app := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Cache-Control", "private")
		w.Header().Add("Cache-Control", "no-store")
		w.Header().Set("Location", "/next")
		io.WriteString(w, "ok")
	})
	x := through(t, app, [2]string{}, get(""))
	if x.call.Headers["cache-control"] != "private, no-store" || x.call.Headers["location"] != "/next" {
		t.Fatalf("recorded headers: %v", x.call.Headers)
	}
}

func TestResponseRetainsTrailingJSONData(t *testing.T) {
	const first = `{"paid":true}`
	for _, suffix := range []string{"\n" + `{"error":"capture failed"}`, " debug", "\u00a0"} {
		body := first + suffix
		x := through(t, compressing("application/problem+json", "gzip", gzipped(body)), [2]string{}, get("gzip"))
		if x.call.Response != body {
			t.Errorf("recorded %#v, want full body %q", x.call.Response, body)
		}
	}
	x := through(t, compressing("application/json", "gzip", gzipped(first+" \r\n\t")), [2]string{}, get("gzip"))
	if got, _ := x.call.Response.(map[string]any); got["paid"] != true {
		t.Fatalf("valid JSON with trailing whitespace: %#v", x.call.Response)
	}
}

func TestRequestsAreNumbered(t *testing.T) {
	var got []string
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Header.Get(record.RequestHeader))
		io.WriteString(w, "ok")
	}))
	defer app.Close()
	file := filepath.Join(t.TempDir(), "calls.jsonl")
	rec, err := record.Create(file)
	if err != nil {
		t.Fatal(err)
	}
	requests := record.NewRequests()
	requests.KeepPollsApart()
	proxy := New("/private", app.URL, nil, rec, record.NewActivity(), record.NewGate())
	proxy.NumberRequests(requests)
	for i, path := range []string{"/private/a", "/elsewhere", "/private/b", "/private/socket.io/?EIO=4&transport=polling&sid=a", "/private/c"} {
		req := httptest.NewRequest("GET", "http://proxy"+path, nil)
		if i == 2 {
			req.Header.Set(record.RequestHeader, "99")
		}
		proxy.ServeHTTP(httptest.NewRecorder(), req)
		if i == 2 {
			if d := requests.Delivery(); d != "2.w1" {
				t.Errorf("delivery after request 2 = %q", d)
			}
		}
	}
	rec.Close()
	if strings.Join(got, " ") != "1 2 2.p1 3" {
		t.Fatalf("the app saw numbers %q, want 1 2 2.p1 3 (the stray is not numbered, the poll belongs to 2)", got)
	}
	calls, err := record.Load(file)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range calls {
		if c.Traffic == nil {
			continue
		}
		if v := c.Traffic.Headers.Get(record.RequestHeader); v != "" && v != "99" {
			t.Errorf("%s recorded the proxy's number %q", c.Path, v)
		}
	}
}
