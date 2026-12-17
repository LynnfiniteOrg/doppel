package httpfake

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/testutil/fakerig"
)

func newFake(t *testing.T, file, origin string, online bool) *Fake {
	t.Helper()
	rig := fakerig.New(t)
	f, err := New(file, "api", origin, online, rig.Rec, rig.Act)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func closeFake(t *testing.T, f *Fake, wantErr bool) {
	t.Helper()
	if err := f.Close(); (err != nil) != wantErr {
		t.Fatalf("close: %v, want error %v", err, wantErr)
	}
}

func request(f *Fake, method, path, contentType, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://fake"+f.Prefix()+path, strings.NewReader(body))
	r.Header.Set("Content-Type", contentType)
	w := httptest.NewRecorder()
	f.ServeHTTP(w, r)
	return w
}

func startRelay(t *testing.T, origin string) string {
	t.Helper()
	socket := relaySocketPath(t)
	stop, err := StartRelay(socket, []string{origin})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	t.Setenv("DOPPEL_INTERNAL_CAPTURE_SOCKET", socket)
	return socket
}

func TestNormalizedSequencesReplayOffline(t *testing.T) {
	var n atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.EscapedPath() != "/a%2Fb" {
			t.Errorf("escaped path lost: %s", r.URL.EscapedPath())
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("X-Result", "saved")
		w.WriteHeader(201)
		w.Write([]byte{0, byte(n.Add(1)), 255})
	}))
	defer upstream.Close()
	file := filepath.Join(t.TempDir(), "fixture.json")
	f := newFake(t, file, upstream.URL, true)
	for i := 0; i < 2; i++ {
		if w := request(f, "POST", "/a%2Fb?z=3&a=1", "application/json", `{"b":2,"a":1}`); w.Code != 201 {
			t.Fatal(w.Body.String())
		}
	}
	closeFake(t, f, false)
	info, err := os.Stat(file)
	if err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0600) {
		t.Fatalf("cassette permissions: %v %v", info, err)
	}
	upstream.Close()
	for run := 0; run < 2; run++ {
		f := newFake(t, file, upstream.URL, false)
		for i := 0; i < 2; i++ {
			w := request(f, "POST", "/a%2Fb?a=1&z=3", "application/json; charset=utf-8", "{\n\"a\":1,\"b\":2}")
			if w.Code != 201 || w.Header().Get("X-Result") != "saved" || string(w.Body.Bytes()) != string([]byte{0, byte(i + 1), 255}) {
				t.Fatalf("bad replay: %d %v %v", w.Code, w.Header(), w.Body.Bytes())
			}
		}
		if w := request(f, "POST", "/a%2Fb?z=3&a=1", "application/json", `{"b":2,"a":1}`); w.Code != 502 || !strings.Contains(w.Body.String(), "unmatched_http_request") {
			t.Fatal(w.Body.String())
		}
		closeFake(t, f, false)
	}
}

func TestUnlistedRedirectAndStrayNeverReachNetwork(t *testing.T) {
	var n atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { n.Add(1) }))
	defer other.Close()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, other.URL+"/private", 302) }))
	defer upstream.Close()
	f := newFake(t, filepath.Join(t.TempDir(), "fixture.json"), upstream.URL, true)
	w := httptest.NewRecorder()
	f.ServeHTTP(w, httptest.NewRequest("GET", "http://fake/", nil))
	if w.Code != 403 {
		t.Fatal(w.Code)
	}
	w = request(f, "POST", "/redirect", "text/plain", "")
	if w.Code != 302 || w.Header().Get("Location") != other.URL+"/private" || n.Load() != 0 {
		t.Fatalf("redirect followed: %d %d", w.Code, n.Load())
	}
	closeFake(t, f, false)
}

func TestMissingCassetteIsOfflineAndErrorsFailRecording(t *testing.T) {
	var n atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { n.Add(1); io.WriteString(w, "online") }))
	file := filepath.Join(t.TempDir(), "fixture.json")
	f := newFake(t, file, upstream.URL, false)
	if w := request(f, "POST", "/new", "text/plain", ""); w.Code != 502 || n.Load() != 0 {
		t.Fatal("offline fake contacted upstream")
	}
	f.Close()
	upstream.Close()
	f = newFake(t, file, upstream.URL, true)
	if w := request(f, "POST", "/new", "text/plain", ""); w.Code != 502 {
		t.Fatal(w.Code)
	}
	closeFake(t, f, true)
}

func TestRedirectsStayOnFakeAndRelayIsAllowlisted(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/start" {
			http.Redirect(w, r, "/next", 302)
			return
		}
		if r.URL.Path == "/absolute" {
			http.Redirect(w, r, "http://"+r.Host+"/next", 302)
			return
		}
		io.WriteString(w, "done")
	}))
	defer upstream.Close()
	socket := startRelay(t, upstream.URL)
	file := filepath.Join(t.TempDir(), "fixture.json")
	followRedirects := func(online bool) {
		t.Helper()
		f := newFake(t, file, upstream.URL, online)
		srv := httptest.NewServer(f)
		defer srv.Close()
		for _, path := range []string{"/start", "/absolute"} {
			resp, err := http.Get(srv.URL + f.Prefix() + path)
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != 200 || string(body) != "done" {
				t.Fatalf("redirect failed (online %v): %d %s", online, resp.StatusCode, body)
			}
		}
		srv.Close()
		closeFake(t, f, false)
	}
	followRedirects(true)
	upstream.Close()
	followRedirects(false)

	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}
	defer transport.CloseIdleConnections()
	req, _ := http.NewRequest("GET", "http://relay/", nil)
	req.Header.Set("Doppel-Capture-Target", "http://unlisted.invalid/private")
	resp, err := transport.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("relay allowed unlisted origin: %d", resp.StatusCode)
	}
}

func TestRelayRejectsTruncatedUpstreamBody(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "10")
		io.WriteString(w, "abc")
	}))
	defer upstream.Close()
	startRelay(t, upstream.URL)
	f := newFake(t, filepath.Join(t.TempDir(), "fixture.json"), upstream.URL, true)
	if w := request(f, "POST", "/truncated", "text/plain", ""); w.Code != 502 {
		t.Fatalf("truncated body saved: %d %s", w.Code, w.Body.String())
	}
	closeFake(t, f, true)
}

func TestHeadLengthPreserved(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Header().Set("Content-Length", "1234") }))
	defer upstream.Close()
	file := filepath.Join(t.TempDir(), "fixture.json")
	for _, online := range []bool{true, false} {
		f := newFake(t, file, upstream.URL, online)
		if w := request(f, "HEAD", "/object", "", ""); w.Code != 200 || w.Header().Get("Content-Length") != "1234" {
			t.Fatalf("HEAD metadata lost: %d %v", w.Code, w.Header())
		}
		closeFake(t, f, false)
		upstream.Close()
	}
}
