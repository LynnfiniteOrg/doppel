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
	proxy := New("/private", app.URL, nil, rec, record.NewActivity(), record.NewGate())
	proxy.NumberRequests(requests)
	for i, path := range []string{"/private/a", "/elsewhere", "/private/b", "/private/c"} {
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
	if strings.Join(got, " ") != "1 2 3" {
		t.Fatalf("the app saw numbers %q, want 1 2 3 (the stray is not numbered)", got)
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
