package proxy

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

func TestStableHostRewrites(t *testing.T) {
	const stable = "http://app.doppel.test"
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Seen", fmt.Sprintf("%s|%s|%s", r.Host, r.Header.Get("Origin"), r.Header.Get("Referer")))
		h.Set("Location", stable+"/dashboard?x=1")
		h.Set("Content-Location", stable+"/posts/1")
		h.Add("Link", "<"+stable+"/style.css>; rel=preload, <https://cdn.test/a.js>; rel=preload")
		h.Set("Refresh", "5; url="+stable+"/later")
		h.Set("Access-Control-Allow-Origin", stable)
		h.Add("Set-Cookie", "sid=1; Domain=app.doppel.test; Path=/; HttpOnly")
		h.Add("Set-Cookie", "other=2; Domain=.App.Doppel.Test")
		h.Add("Set-Cookie", "third=3; Domain=elsewhere.test")
		w.WriteHeader(http.StatusFound)
	}))
	defer app.Close()
	file := filepath.Join(t.TempDir(), "calls.jsonl")
	rec, err := record.Create(file)
	if err != nil {
		t.Fatal(err)
	}
	p := New("/_doppel/abc", app.URL, nil, rec, record.NewActivity(), record.NewGate())
	p.SetHost("app.doppel.test")
	self := "http://127.0.0.1:4000"
	for _, tc := range []struct{ origin, referer, seen string }{
		{self, self + "/_doppel/abc/login?next=1", "app.doppel.test|" + stable + "|" + stable + "/login?next=1"},
		{self, self + "/elsewhere", "app.doppel.test|" + stable + "|" + stable + "/elsewhere"},
		{stable, "https://other.test/x", "app.doppel.test|" + stable + "|https://other.test/x"},
		{"", "", "app.doppel.test||"},
	} {
		req := httptest.NewRequest("POST", self+"/_doppel/abc/login", nil)
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		if tc.referer != "" {
			req.Header.Set("Referer", tc.referer)
		}
		w := httptest.NewRecorder()
		p.ServeHTTP(w, req)
		h := w.Header()
		if got := h.Get("Seen"); got != tc.seen {
			t.Errorf("the app saw %q, want %q", got, tc.seen)
		}
		want := map[string]string{
			"Location":                    self + "/_doppel/abc/dashboard?x=1",
			"Content-Location":            self + "/_doppel/abc/posts/1",
			"Link":                        "<" + self + "/_doppel/abc/style.css>; rel=preload, <https://cdn.test/a.js>; rel=preload",
			"Refresh":                     "5; url=" + self + "/_doppel/abc/later",
			"Access-Control-Allow-Origin": self,
		}
		for k, v := range want {
			if h.Get(k) != v {
				t.Errorf("%s = %q, want %q", k, h.Get(k), v)
			}
		}
		if got := strings.Join(h.Values("Set-Cookie"), " | "); got != "sid=1; Path=/; HttpOnly | other=2 | third=3; Domain=elsewhere.test" {
			t.Errorf("Set-Cookie %q", got)
		}
	}
	rec.Close()
	calls, err := record.Load(file)
	if err != nil || len(calls) != 4 {
		t.Fatalf("calls %+v %v", calls, err)
	}
	if calls[0].Headers["location"] != stable+"/dashboard?x=1" {
		t.Fatalf("recorded location %v", calls[0].Headers)
	}
}

func TestNoStableHostRewritesNothing(t *testing.T) {
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Seen", r.Host+"|"+r.Header.Get("Origin"))
		w.Header().Set("Access-Control-Allow-Origin", "http://"+r.Host)
		w.Header().Add("Set-Cookie", "sid=1; Domain=127.0.0.1")
		w.Header().Set("Location", "http://"+r.Host+"/next")
		w.WriteHeader(http.StatusFound)
	}))
	defer app.Close()
	rec, err := record.Create(filepath.Join(t.TempDir(), "calls.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer rec.Close()
	p := New("/_doppel/abc", app.URL, nil, rec, record.NewActivity(), record.NewGate())
	req := httptest.NewRequest("GET", "http://127.0.0.1:4000/_doppel/abc/", nil)
	req.Header.Set("Origin", "http://127.0.0.1:4000")
	w := httptest.NewRecorder()
	p.ServeHTTP(w, req)
	h := w.Header()
	if h.Get("Seen") != "127.0.0.1:4000|http://127.0.0.1:4000" || h.Get("Access-Control-Allow-Origin") != "http://127.0.0.1:4000" ||
		h.Get("Set-Cookie") != "sid=1; Domain=127.0.0.1" || h.Get("Location") != "http://127.0.0.1:4000/_doppel/abc/next" {
		t.Fatalf("headers %v", h)
	}
}

func TestStableHostHeaderURLs(t *testing.T) {
	p := &Proxy{host: "app.doppel.test", prefix: "/_doppel/abc"}
	const self = "http://127.0.0.1:4000"
	const base = self + "/_doppel/abc"
	for input, want := range map[string]string{
		"http://app.doppel.test":                     base,
		"http://app.doppel.test?next=1#top":          base + "?next=1#top",
		"HTTP://APP.DOPPEL.TEST:80/a%2Fb?q=x#top":    base + "/a%2Fb?q=x#top",
		"//app.doppel.test/x":                        "//127.0.0.1:4000/_doppel/abc/x",
		"<http://app.doppel.test>; rel=home":         "<" + base + ">; rel=home",
		`0; url="http://app.doppel.test?x=1"`:        `0; url="` + base + `?x=1"`,
		"https://app.doppel.test/x":                  "https://app.doppel.test/x",
		"http://app.doppel.test:8080/x":              "http://app.doppel.test:8080/x",
		"http://app.doppel.test.evil/x":              "http://app.doppel.test.evil/x",
		"http://other.test/http://app.doppel.test/x": "http://other.test/http://app.doppel.test/x",
		"http://user@app.doppel.test/x":              "http://user@app.doppel.test/x",
	} {
		if got := p.fromApp(input, self); got != want {
			t.Errorf("fromApp(%q) = %q, want %q", input, got, want)
		}
	}
}
