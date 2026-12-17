package webpush

import (
	"bytes"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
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
	file  string
	calls string
	vapid *ecdsa.PrivateKey
}

func newRig(t *testing.T, file string) *rig {
	t.Helper()
	dir := t.TempDir()
	if file == "" {
		file = filepath.Join(dir, "webpush.json")
	}
	calls := filepath.Join(dir, "calls.jsonl")
	rec, err := record.Create(calls)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rec.Close() })
	f, err := New(file, func() time.Time { return clock }, rec, record.NewActivity())
	if err != nil {
		t.Fatal(err)
	}
	f.SetBaseURL(StableURL)
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	return &rig{t: t, f: f, rec: rec, file: file, calls: calls, vapid: key}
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

func (g *rig) do(method, path string, body []byte, header http.Header) *httptest.ResponseRecorder {
	g.t.Helper()
	r := httptest.NewRequest(method, StableURL+path, bytes.NewReader(body))
	for k, v := range header {
		r.Header[http.CanonicalHeaderKey(k)] = v
	}
	w := httptest.NewRecorder()
	g.f.ServeHTTP(w, r)
	return w
}

type sub struct {
	Endpoint       string `json:"endpoint"`
	ExpirationTime any    `json:"expirationTime"`
	Keys           struct {
		P256dh string `json:"p256dh"`
		Auth   string `json:"auth"`
	} `json:"keys"`
}

func (g *rig) subscribe(body string) sub {
	g.t.Helper()
	w := g.do("POST", SubscribePath, []byte(body), nil)
	if w.Code != 201 {
		g.t.Fatalf("subscribe: %d %s", w.Code, w.Body)
	}
	var s sub
	if err := json.Unmarshal(w.Body.Bytes(), &s); err != nil {
		g.t.Fatal(err)
	}
	return s
}

func (g *rig) path(s sub) string { return strings.TrimPrefix(s.Endpoint, StableURL) }

func (g *rig) send(s sub, msg string, header http.Header) *httptest.ResponseRecorder {
	g.t.Helper()
	as, _ := ecdh.P256().GenerateKey(rand.Reader)
	salt := make([]byte, 16)
	rand.Read(salt)
	body := encrypt128(g.t, as, mustB64(g.t, s.Keys.P256dh), mustB64(g.t, s.Keys.Auth), salt, []byte(msg), 4096)
	h := http.Header{"Ttl": {"60"}, "Content-Encoding": {"aes128gcm"}, "Authorization": {g.auth(StableURL, time.Hour)}}
	for k, v := range header {
		h[http.CanonicalHeaderKey(k)] = v
	}
	return g.do("POST", g.path(s), body, h)
}

func (g *rig) auth(aud string, life time.Duration) string {
	jwt := signVAPID(g.t, g.vapid, map[string]any{"aud": aud, "exp": clock.Add(life).Unix(), "sub": "mailto:ops@example.com"})
	return "vapid t=" + jwt + ", k=" + b64.EncodeToString(vapidKey(g.vapid))
}

func errno(t *testing.T, w *httptest.ResponseRecorder) (int, int) {
	t.Helper()
	var e struct {
		Code  int    `json:"code"`
		Errno int    `json:"errno"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &e); err != nil || e.Code != w.Code || e.Error == "" {
		t.Fatalf("not an autopush error: %d %s", w.Code, w.Body)
	}
	return e.Code, e.Errno
}

func TestSubscribeIsRepeatable(t *testing.T) {
	a, b := newRig(t, ""), newRig(t, "")
	s1, s2 := a.subscribe(""), a.subscribe("{}")
	if s1.Endpoint != StableURL+"/push/sub_doppel00000000000001" || s2.Endpoint != StableURL+"/push/sub_doppel00000000000002" || s1.ExpirationTime != nil {
		t.Fatalf("%+v %+v", s1, s2)
	}
	if len(mustB64(t, s1.Keys.P256dh)) != 65 || len(mustB64(t, s1.Keys.Auth)) != 16 || s1.Keys == s2.Keys {
		t.Fatalf("keys %+v", s1.Keys)
	}
	w := a.do("POST", SubscribePath, nil, nil)
	var raw map[string]any
	json.Unmarshal(w.Body.Bytes(), &raw)
	if len(raw) != 3 || raw["keys"] == nil {
		t.Fatalf("%s", w.Body)
	}
	if c := b.subscribe(""); !reflect.DeepEqual(c, s1) {
		t.Fatalf("%+v != %+v", c, s1)
	}
	if w := a.do("POST", SubscribePath, []byte(`{"userVisibleOnly": true}`), nil); w.Code != 400 {
		t.Fatalf("unknown field: %d", w.Code)
	}
	if w := a.do("POST", SubscribePath, []byte(`{"applicationServerKey": "abc"}`), nil); w.Code != 400 {
		t.Fatalf("bad key: %d", w.Code)
	}
	if w := a.do("GET", SubscribePath, nil, nil); w.Code != 405 || w.Header().Get("Allow") != "POST" {
		t.Fatalf("GET: %d", w.Code)
	}
}

func TestPush(t *testing.T) {
	g := newRig(t, "")
	s := g.subscribe("")
	w := g.send(s, `{"title":"Booking confirmed","body":"Room 4, 9:00"}`, http.Header{"Urgency": {"high"}, "Topic": {"booking-42"}})
	if w.Code != 201 || w.Header().Get("Location") != StableURL+"/m/msg_doppel00000000000001" || w.Header().Get("TTL") != "60" || w.Body.Len() != 0 {
		t.Fatalf("%d %v %s", w.Code, w.Header(), w.Body)
	}
	if w := g.send(s, "plain words", nil); w.Code != 201 {
		t.Fatalf("text: %d %s", w.Code, w.Body)
	}
	if w := g.do("POST", g.path(s), nil, http.Header{"TTL": {"0"}}); w.Code != 201 {
		t.Fatalf("empty: %d %s", w.Code, w.Body)
	}
	as, _ := ecdh.P256().GenerateKey(rand.Reader)
	salt := bytes.Repeat([]byte{3}, 16)
	legacy := encryptLegacy(t, as, mustB64(t, s.Keys.P256dh), mustB64(t, s.Keys.Auth), salt, []byte(`{"title":"Legacy"}`))
	jwt := signVAPID(t, g.vapid, map[string]any{"aud": StableURL, "exp": clock.Add(time.Hour).Unix()})
	w = g.do("POST", g.path(s), legacy, http.Header{
		"TTL": {"30"}, "Content-Encoding": {"aesgcm"}, "Encryption": {"salt=" + b64.EncodeToString(salt)},
		"Crypto-Key":    {"dh=" + b64.EncodeToString(as.PublicKey().Bytes()) + ";p256ecdsa=" + b64.EncodeToString(vapidKey(g.vapid))},
		"Authorization": {"WebPush " + jwt},
	})
	if w.Code != 201 {
		t.Fatalf("aesgcm: %d %s", w.Code, w.Body)
	}
	if w := g.do("POST", g.path(s), bytes.Repeat([]byte{1}, 120), http.Header{"TTL": {"5"}, "Content-Encoding": {"aes128gcm"}}); w.Code != 201 {
		t.Fatalf("garbage: %d %s", w.Code, w.Body)
	}

	calls := g.finish()
	var items []map[string]any
	for _, c := range calls {
		if c.Service != "webpush" {
			t.Fatalf("service %q", c.Service)
		}
		if section, its, ok := entries(c); ok {
			if section != "push" {
				t.Fatalf("section %q", section)
			}
			items = append(items, its...)
		}
	}
	if len(items) != 5 {
		t.Fatalf("items %v", items)
	}
	first := mustJSONString(t, items[0])
	want := `{"encoding":"aes128gcm","payload":{"body":"Room 4, 9:00","title":"Booking confirmed"},"title":"Booking confirmed","to":"http://doppel-fake-webpush/push/sub_doppel00000000000001","topic":"booking-42","ttl":60,"urgency":"high","vapid":{"key":"` + b64.EncodeToString(vapidKey(g.vapid)) + `","subject":"mailto:ops@example.com"},"via":"webpush"}`
	if first != want {
		t.Fatalf("first\n%s\nwant\n%s", first, want)
	}
	if items[1]["payload"] != "plain words" || items[1]["urgency"] != "normal" || items[1]["title"] != nil {
		t.Fatalf("text %v", items[1])
	}
	if _, ok := items[2]["payload"]; ok || items[2]["vapid"] != nil {
		t.Fatalf("empty %v", items[2])
	}
	if items[3]["encoding"] != "aesgcm" || items[3]["title"] != "Legacy" {
		t.Fatalf("aesgcm %v", items[3])
	}
	if e, _ := items[4]["error"].(string); !strings.Contains(e, "aes128gcm") || items[4]["payload"] != nil {
		t.Fatalf("garbage %v", items[4])
	}
	for _, c := range calls {
		if strings.Contains(mustJSONString(t, c), "base64:") {
			t.Fatalf("ciphertext recorded: %v", c)
		}
	}
}

func TestPushErrors(t *testing.T) {
	g := newRig(t, "")
	s := g.subscribe("")
	k := b64.EncodeToString(vapidKey(g.vapid))
	other, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	restricted := g.subscribe(`{"applicationServerKey": "` + k + `"}`)
	wrongKey := g.subscribe(`{"applicationServerKey": "` + b64.EncodeToString(vapidKey(other)) + `"}`)

	cases := []struct {
		name          string
		w             *httptest.ResponseRecorder
		status, errno int
	}{
		{"unknown", g.do("POST", "/push/sub_doppel99999999999999", nil, http.Header{"TTL": {"1"}}), 404, 102},
		{"no TTL", g.send(s, "x", http.Header{"Ttl": nil}), 400, 111},
		{"bad TTL", g.send(s, "x", http.Header{"Ttl": {"-1"}}), 400, 112},
		{"bad urgency", g.send(s, "x", http.Header{"Urgency": {"urgent"}}), 400, 999},
		{"two urgencies", g.send(s, "x", http.Header{"Urgency": {"low", "high"}}), 400, 999},
		{"bad topic", g.send(s, "x", http.Header{"Topic": {"has space"}}), 400, 113},
		{"long topic", g.send(s, "x", http.Header{"Topic": {strings.Repeat("a", 33)}}), 400, 113},
		{"too large", g.send(s, strings.Repeat("a", 3994), nil), 413, 104},
		{"no encoding", g.do("POST", g.path(s), []byte("abc"), http.Header{"TTL": {"1"}}), 400, 111},
		{"other encoding", g.do("POST", g.path(s), []byte("abc"), http.Header{"TTL": {"1"}, "Content-Encoding": {"gzip"}}), 400, 110},
		{"aesgcm without salt", g.do("POST", g.path(s), []byte("abc"), http.Header{"TTL": {"1"}, "Content-Encoding": {"aesgcm"}}), 400, 101},
		{"wrong aud", g.send(s, "x", http.Header{"Authorization": {g.auth("https://fcm.googleapis.com", time.Hour)}}), 403, 109},
		{"expired JWT", g.send(s, "x", http.Header{"Authorization": {g.auth(StableURL, -time.Minute)}}), 403, 109},
		{"JWT over 24h", g.send(s, "x", http.Header{"Authorization": {g.auth(StableURL, 25*time.Hour)}}), 403, 109},
		{"bearer", g.send(s, "x", http.Header{"Authorization": {"Bearer abc"}}), 401, 109},
		{"vapid without k", g.send(s, "x", http.Header{"Authorization": {"vapid t=abc"}}), 401, 109},
		{"restricted, no VAPID", g.send(restricted, "x", http.Header{"Authorization": nil}), 401, 109},
		{"restricted, other key", g.send(wrongKey, "x", nil), 403, 109},
		{"GET", g.do("GET", g.path(s), nil, nil), 405, 999},
		{"receipt", g.do("GET", "/m/msg_doppel00000000000001", nil, nil), 501, 999},
	}
	for _, c := range cases {
		status, n := errno(t, c.w)
		if status != c.status || n != c.errno {
			t.Errorf("%s: %d errno %d, want %d errno %d: %s", c.name, status, n, c.status, c.errno, c.w.Body)
		}
	}
	if w := g.send(restricted, "ok", nil); w.Code != 201 {
		t.Fatalf("restricted with its key: %d %s", w.Code, w.Body)
	}
	if w := g.send(s, strings.Repeat("a", 3993), nil); w.Code != 201 {
		t.Fatalf("at the limit: %d %s", w.Code, w.Body)
	}

	if w := g.do("POST", ThrottlePath, []byte(`{"count": 2, "retry_after": 30}`), nil); w.Code != 200 {
		t.Fatalf("throttle: %d %s", w.Code, w.Body)
	}
	for i := 0; i < 2; i++ {
		w := g.send(s, "x", nil)
		if status, n := errno(t, w); status != 429 || n != 201 || w.Header().Get("Retry-After") != "30" {
			t.Fatalf("throttled %d: %d %d %v", i, status, n, w.Header())
		}
	}
	if w := g.send(s, "x", nil); w.Code != 201 {
		t.Fatalf("after throttling: %d", w.Code)
	}
	if w := g.do("POST", ThrottlePath, []byte(`{"count": -1}`), nil); w.Code != 400 {
		t.Fatalf("bad throttle: %d", w.Code)
	}

	if w := g.do("POST", ExpirePath, []byte(`{"endpoint": "`+s.Endpoint+`"}`), nil); w.Code != 200 || !strings.Contains(w.Body.String(), `"state":"expired"`) {
		t.Fatalf("expire: %d %s", w.Code, w.Body)
	}
	if status, n := errno(t, g.send(s, "x", nil)); status != 410 || n != 103 {
		t.Fatalf("expired: %d %d", status, n)
	}
	if w := g.do("POST", ExpirePath, []byte(`{"endpoint": "`+restricted.Endpoint+`", "reason": "unsubscribed"}`), nil); w.Code != 200 {
		t.Fatalf("unsubscribe: %d %s", w.Code, w.Body)
	}
	if status, n := errno(t, g.send(restricted, "x", nil)); status != 410 || n != 106 {
		t.Fatalf("unsubscribed: %d %d", status, n)
	}
	for _, body := range []string{`{}`, `{"endpoint": "http://doppel-fake-webpush/push/nope"}`, `{"endpoint": "` + s.Endpoint + `", "reason": "gone"}`} {
		if w := g.do("POST", ExpirePath, []byte(body), nil); w.Code < 400 {
			t.Fatalf("expire %s: %d", body, w.Code)
		}
	}

	n := 0
	for _, c := range g.finish() {
		if _, _, ok := entries(c); ok {
			n++
		}
	}
	if n != 3 {
		t.Fatalf("%d push entries, want 3", n)
	}
}

func TestStrays(t *testing.T) {
	g := newRig(t, "")
	for _, p := range []string{"/", "/json/version", "/favicon.ico"} {
		if w := g.do("GET", p, nil, nil); w.Code != 404 {
			t.Fatalf("%s: %d", p, w.Code)
		}
	}
	if calls := g.finish(); len(calls) != 0 || g.rec.Strays() != 3 {
		t.Fatalf("calls %v, strays %d", calls, g.rec.Strays())
	}
}

func TestStateContinues(t *testing.T) {
	g := newRig(t, "")
	s := g.subscribe("")
	g.send(s, "one", nil)
	g.do("POST", ThrottlePath, []byte(`{"count": 1}`), nil)
	g.finish()

	h := newRig(t, g.file)
	if w := h.send(s, "two", nil); w.Code != 429 {
		t.Fatalf("throttle lost: %d", w.Code)
	}
	if w := h.send(s, "two", nil); w.Code != 201 || !strings.HasSuffix(w.Header().Get("Location"), "msg_doppel00000000000002") {
		t.Fatalf("%d %v", w.Code, w.Header())
	}
	if next := h.subscribe(""); !strings.HasSuffix(next.Endpoint, "sub_doppel00000000000002") {
		t.Fatalf("next %s", next.Endpoint)
	}
}

func TestSharedSectionDeclaration(t *testing.T) {
	want := `{"name":"push","title":"Push notifications","key":["to"],"label":["to","title"],"required":["to"]}`
	if got := mustJSONString(t, Section); got != want || len(Kind.Sections) != 1 {
		t.Fatalf("%s", got)
	}
}

func mustJSONString(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestRefusedPushRecordsNoCiphertext(t *testing.T) {
	g := newRig(t, "")
	s := g.subscribe("")
	g.do("POST", ExpirePath, []byte(`{"endpoint": "`+s.Endpoint+`"}`), nil)
	if w := g.send(s, "secret words", http.Header{"Topic": {"t1"}}); w.Code != 410 {
		t.Fatalf("%d", w.Code)
	}
	calls := g.finish()
	got := mustJSONString(t, calls[len(calls)-1].Request)
	want := `{"content-encoding":"aes128gcm","payload":"secret words","to":"http://doppel-fake-webpush/push/sub_doppel00000000000001","topic":"t1","ttl":60}`
	if got != want {
		t.Fatalf("%s\nwant\n%s", got, want)
	}
	if strings.Contains(mustJSONString(t, calls), "base64:") {
		t.Fatal("ciphertext recorded")
	}

	h := newRig(t, "")
	s = h.subscribe("")
	h.do("POST", ExpirePath, []byte(`{"endpoint": "`+s.Endpoint+`"}`), nil)
	h.do("POST", h.path(s), bytes.Repeat([]byte{1}, 120), http.Header{"TTL": {"5"}, "Content-Encoding": {"aes128gcm"}})
	calls = h.finish()
	if got := mustJSONString(t, calls[len(calls)-1].Request); !strings.Contains(got, `"size":120`) || strings.Contains(got, "payload") {
		t.Fatalf("undecryptable: %s", got)
	}
}

func TestVAPIDAudienceFollowsTheScheme(t *testing.T) {
	g := newRig(t, "")
	s := g.subscribe("")
	https := "https://" + strings.TrimPrefix(StableURL, "http://")
	push := func(scheme, aud string) int {
		as, _ := ecdh.P256().GenerateKey(rand.Reader)
		body := encrypt128(t, as, mustB64(t, s.Keys.P256dh), mustB64(t, s.Keys.Auth), make([]byte, 16), []byte("hi"), 4096)
		r := httptest.NewRequest("POST", scheme+strings.TrimPrefix(s.Endpoint, "http"), bytes.NewReader(body))
		r.Header.Set("TTL", "60")
		r.Header.Set("Content-Encoding", "aes128gcm")
		r.Header.Set("Authorization", g.auth(aud, time.Hour))
		w := httptest.NewRecorder()
		g.f.ServeHTTP(w, r)
		return w.Code
	}
	for _, tc := range []struct {
		scheme, aud string
		want        int
	}{
		{"https", https, 201},
		{"http", StableURL, 201},
		{"https", StableURL, 201},
		{"https", "https://example.com", 403},
		{"http", https, 403},
	} {
		if got := push(tc.scheme, tc.aud); got != tc.want {
			t.Errorf("%s with aud %s: %d, want %d", tc.scheme, tc.aud, got, tc.want)
		}
	}
}
