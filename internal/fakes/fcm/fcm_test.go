package fcm

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/googleauth"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/webpush"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

var clock = time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC)

const project = DefaultProject

type rig struct {
	t     *testing.T
	f     *Fake
	rec   *record.Recorder
	file  string
	calls string
	token string
}

func newRig(t *testing.T, file string) *rig {
	t.Helper()
	dir := t.TempDir()
	if file == "" {
		file = filepath.Join(dir, "fcm.json")
	}
	calls := filepath.Join(dir, "calls.jsonl")
	rec, err := record.Create(calls)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rec.Close() })
	f, err := New(file, project, func() time.Time { return clock }, rec, record.NewActivity())
	if err != nil {
		t.Fatal(err)
	}
	f.SetBaseURL(StableURL)
	g := &rig{t: t, f: f, rec: rec, file: file, calls: calls}
	g.token = g.exchange(assertion(t, nil, nil))["access_token"].(string)
	return g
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

func (g *rig) do(method, path, ctype, body string, header http.Header) (int, map[string]any, http.Header) {
	g.t.Helper()
	r := httptest.NewRequest(method, StableURL+path, strings.NewReader(body))
	if ctype != "" {
		r.Header.Set("Content-Type", ctype)
	}
	for k, v := range header {
		r.Header[http.CanonicalHeaderKey(k)] = v
	}
	w := httptest.NewRecorder()
	g.f.ServeHTTP(w, r)
	var out map[string]any
	if w.Body.Len() > 0 {
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			g.t.Fatalf("%s %s: not JSON: %s", method, path, w.Body)
		}
	}
	return w.Code, out, w.Header()
}

func (g *rig) exchange(assertion string) map[string]any {
	g.t.Helper()
	form := url.Values{"grant_type": {"urn:ietf:params:oauth:grant-type:jwt-bearer"}, "assertion": {assertion}}
	_, out, _ := g.do("POST", TokenPath, "application/x-www-form-urlencoded", form.Encode(), nil)
	return out
}

func (g *rig) send(body string) (int, map[string]any) {
	g.t.Helper()
	code, out, _ := g.do("POST", "/v1/projects/"+project+"/messages:send", "application/json", body, http.Header{"Authorization": {"Bearer " + g.token}})
	return code, out
}

func assertion(t *testing.T, edit func(map[string]any), key *rsa.PrivateKey) string {
	t.Helper()
	claims := map[string]any{"iss": ClientEmail(project), "scope": "https://www.googleapis.com/auth/firebase.messaging https://www.googleapis.com/auth/cloud-platform",
		"aud": "https://oauth2.googleapis.com/token", "iat": clock.Unix(), "exp": clock.Unix() + 3600}
	if edit != nil {
		edit(claims)
	}
	if key == nil {
		key = googleauth.PrivateKey
	}
	h, _ := json.Marshal(map[string]string{"alg": "RS256"})
	c, _ := json.Marshal(claims)
	input := b64.EncodeToString(h) + "." + b64.EncodeToString(c)
	sum := sha256.Sum256([]byte(input))
	sig, err := rsa.SignPKCS1v15(nil, key, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	return input + "." + b64.EncodeToString(sig)
}

func googleErr(t *testing.T, out map[string]any) (string, string) {
	t.Helper()
	e, ok := out["error"].(map[string]any)
	if !ok {
		t.Fatalf("not a Google error: %v", out)
	}
	code := ""
	if d, ok := e["details"].([]any); ok {
		for _, x := range d {
			if m := x.(map[string]any); m["@type"] == "type.googleapis.com/google.firebase.fcm.v1.FcmError" {
				code, _ = m["errorCode"].(string)
			}
		}
	}
	return e["status"].(string), code
}

func TestTokenEndpoint(t *testing.T) {
	g := newRig(t, "")
	ok := g.exchange(assertion(t, nil, nil))
	if ok["token_type"] != "Bearer" || ok["expires_in"] != float64(3599) || ok["access_token"] != g.token || !strings.HasPrefix(g.token, "ya29.") {
		t.Fatalf("%v", ok)
	}
	if out := g.exchange(assertion(t, func(c map[string]any) { c["aud"] = StableURL + TokenPath }, nil)); out["access_token"] == nil {
		t.Fatalf("token_uri aud: %v", out)
	}
	other, _ := rsa.GenerateKey(rand.Reader, 2048)
	for name, tc := range map[string]struct {
		assertion, code, desc string
	}{
		"other key":      {assertion(t, nil, other), "invalid_grant", "Invalid JWT Signature."},
		"unknown iss":    {assertion(t, func(c map[string]any) { c["iss"] = "someone@else.iam.gserviceaccount.com" }, nil), "invalid_grant", "Invalid grant: account not found"},
		"wrong aud":      {assertion(t, func(c map[string]any) { c["aud"] = "https://fcm.googleapis.com" }, nil), "invalid_grant", "aud"},
		"over an hour":   {assertion(t, func(c map[string]any) { c["exp"] = clock.Unix() + 3601 }, nil), "invalid_grant", "short-lived"},
		"expired":        {assertion(t, func(c map[string]any) { c["iat"], c["exp"] = clock.Unix()-7200, clock.Unix()-3600 }, nil), "invalid_grant", "short-lived"},
		"no scope":       {assertion(t, func(c map[string]any) { delete(c, "scope") }, nil), "invalid_scope", "Invalid OAuth scope"},
		"delegation":     {assertion(t, func(c map[string]any) { c["sub"] = "ada@example.com" }, nil), "unauthorized_client", ""},
		"not a JWT":      {"abc", "invalid_grant", "not a JWT"},
		"id token asked": {assertion(t, func(c map[string]any) { c["target_audience"] = "https://x" }, nil), "invalid_request", "ID tokens"},
	} {
		out := g.exchange(tc.assertion)
		if out["error"] != tc.code || !strings.Contains(out["error_description"].(string), tc.desc) || out["access_token"] != nil {
			t.Errorf("%s: %v", name, out)
		}
	}
	for _, form := range []string{"grant_type=refresh_token&refresh_token=x", "grant_type=password", "assertion=x"} {
		code, out, _ := g.do("POST", TokenPath, "application/x-www-form-urlencoded", form, nil)
		if code != 400 || out["error"] == nil {
			t.Errorf("%s: %d %v", form, code, out)
		}
	}
	if code, _, _ := g.do("POST", TokenPath, "application/json", `{}`, nil); code != 400 {
		t.Errorf("JSON token request: %d", code)
	}
	for _, c := range g.finish() {
		b, _ := json.Marshal(c)
		if strings.Contains(string(b), "ya29.") || strings.Contains(string(b), "eyJ") {
			t.Fatalf("credential recorded: %s", b)
		}
	}
}

func TestSend(t *testing.T) {
	g := newRig(t, "")
	code, out := g.send(`{"message": {"token": "device-1", "notification": {"title": "Booked", "body": "Room 4"}, "data": {"booking": "42"},
		"android": {"priority": "high", "ttl": "3600s", "collapseKey": "bookings"}, "fcmOptions": {"analyticsLabel": "booking"}}}`)
	if code != 200 || out["name"] != "projects/doppel-fake-project/messages/0:1767603600000000%doppel0000000001" {
		t.Fatalf("%d %v", code, out)
	}
	if code, out := g.send(`{"message": {"topic": "news", "notification": {"title": "News"}}}`); code != 200 || !strings.HasSuffix(out["name"].(string), "doppel0000000002") {
		t.Fatalf("topic: %d %v", code, out)
	}
	if code, _ := g.send(`{"message": {"condition": "'news' in topics || 'sport' in topics", "data": {"a": "b"}}}`); code != 200 {
		t.Fatalf("condition: %d", code)
	}
	if code, _ := g.send(`{"message": {"fid": "fid-1", "webpush": {"headers": {"TTL": "60"}}, "apns": {"payload": {"aps": {"badge": 1}}}}}`); code != 200 {
		t.Fatalf("fid: %d", code)
	}
	if code, out := g.send(`{"validateOnly": true, "message": {"token": "device-2"}}`); code != 200 || out["name"] != "projects/doppel-fake-project/messages/fake_message_id" {
		t.Fatalf("dry run: %d %v", code, out)
	}

	var items []map[string]any
	for _, c := range g.finish() {
		if c.Service != "fcm" {
			t.Fatalf("service %q", c.Service)
		}
		if section, its, ok := entries(c); ok {
			if section != "push" {
				t.Fatalf("section %q", section)
			}
			items = append(items, its...)
		}
	}
	if len(items) != 4 {
		t.Fatalf("%d items: %v", len(items), items)
	}
	b, _ := json.Marshal(items[0])
	want := `{"android":{"collapse_key":"bookings","priority":"high","ttl":"3600s"},"data":{"booking":"42"},"fcm_options":{"analytics_label":"booking"},"notification":{"body":"Room 4","title":"Booked"},"title":"Booked","to":"device-1","via":"fcm"}`
	if string(b) != want {
		t.Fatalf("first\n%s\nwant\n%s", b, want)
	}
	if items[1]["to"] != "/topics/news" || items[2]["to"] != "'news' in topics || 'sport' in topics" || items[3]["to"] != "fid-1" {
		t.Fatalf("targets %v", items)
	}
}

func TestSendErrors(t *testing.T) {
	g := newRig(t, "")
	path := "/v1/projects/" + project + "/messages:send"
	msg := `{"message": {"token": "device-1"}}`
	scoped := g.exchange(assertion(t, func(c map[string]any) { c["scope"] = "https://www.googleapis.com/auth/userinfo.email" }, nil))["access_token"].(string)
	for name, tc := range map[string]struct {
		path, auth string
		status     int
		want       string
	}{
		"no auth":            {path, "", 401, "UNAUTHENTICATED"},
		"server key":         {path, "key=AAAA", 401, "UNAUTHENTICATED"},
		"forged token":       {path, "Bearer ya29.doppel.abc.def", 401, "UNAUTHENTICATED"},
		"insufficient scope": {path, "Bearer " + scoped, 403, "PERMISSION_DENIED"},
		"other project":      {"/v1/projects/someone-else/messages:send", "Bearer " + g.token, 403, "PERMISSION_DENIED"},
	} {
		code, out, _ := g.do("POST", tc.path, "application/json", msg, http.Header{"Authorization": {tc.auth}})
		if status, _ := googleErr(t, out); code != tc.status || status != tc.want {
			t.Errorf("%s: %d %v", name, code, out)
		}
	}

	big := strings.Repeat("x", 4097)
	for name, tc := range map[string]struct{ body, want string }{
		"not JSON":        {`{`, "Invalid JSON payload"},
		"unknown field":   {`{"message": {"token": "a", "priority": "high"}}`, `Unknown name "priority" at 'message'`},
		"unknown top":     {`{"msg": {}}`, `Unknown name "msg"`},
		"no message":      {`{}`, "message is required"},
		"no target":       {`{"message": {"data": {"a": "b"}}}`, "Recipient of the message is not set."},
		"two targets":     {`{"message": {"token": "a", "topic": "b"}}`, "oneof field 'target' is already set"},
		"number in data":  {`{"message": {"token": "a", "data": {"n": 1}}}`, "TYPE_STRING"},
		"reserved key":    {`{"message": {"token": "a", "data": {"google.x": "1"}}}`, "Invalid data payload key: google.x"},
		"from key":        {`{"message": {"token": "a", "data": {"from": "1"}}}`, "Invalid data payload key: from"},
		"topic prefix":    {`{"message": {"topic": "/topics/news"}}`, "Invalid topic name"},
		"bad notif field": {`{"message": {"token": "a", "notification": {"sound": "x"}}}`, `Unknown name "sound" at 'message.notification'`},
		"bad android":     {`{"message": {"token": "a", "android": {"ttl": "3600"}}}`, "google.protobuf.Duration"},
		"long android":    {`{"message": {"token": "a", "android": {"ttl": "2419201s"}}}`, "4 weeks"},
		"too big":         {`{"message": {"token": "a", "data": {"k": "` + big + `"}}}`, "Message is too big"},
		"too big topic":   {`{"message": {"topic": "t", "data": {"k": "` + big[:2048] + `"}}}`, "limit is 2048"},
		"validate type":   {`{"validate_only": "yes", "message": {"token": "a"}}`, "TYPE_BOOL"},
	} {
		code, out := g.send(tc.body)
		status, fcm := googleErr(t, out)
		if code != 400 || status != "INVALID_ARGUMENT" || fcm != "INVALID_ARGUMENT" || !strings.Contains(errMessage(out), tc.want) {
			t.Errorf("%s: %d %v", name, code, out)
		}
	}
	if code, _ := g.send(`{"message": {"token": "a", "android": {"ttl": "2419200s"}}}`); code != 200 {
		t.Errorf("four weeks exactly: %d", code)
	}
	if code, _, _ := g.do("GET", path, "", "", http.Header{"Authorization": {"Bearer " + g.token}}); code != 405 {
		t.Errorf("GET: %d", code)
	}
}

func TestErrorTokens(t *testing.T) {
	g := newRig(t, "")
	send := func(tok string) (int, string, string) {
		code, out := g.send(`{"message": {"token": "` + tok + `", "notification": {"title": "t"}}}`)
		if code == 200 {
			return code, "", ""
		}
		s, c := googleErr(t, out)
		return code, s, c
	}
	for _, tc := range []struct {
		tok, status, code string
		http              int
	}{
		{TokenUnregistered + "-1", "NOT_FOUND", "UNREGISTERED", 404},
		{TokenInvalid + "-1", "INVALID_ARGUMENT", "INVALID_ARGUMENT", 400},
		{TokenMismatch + "-1", "PERMISSION_DENIED", "SENDER_ID_MISMATCH", 403},
		{TokenQuota + "-1", "RESOURCE_EXHAUSTED", "QUOTA_EXCEEDED", 429},
		{TokenUnavailable + "-1", "UNAVAILABLE", "UNAVAILABLE", 503},
	} {
		if code, status, fcm := send(tc.tok); code != tc.http || status != tc.status || fcm != tc.code {
			t.Errorf("%s: %d %s %s", tc.tok, code, status, fcm)
		}
	}
	if code, _, _ := send(TokenQuota + "-1"); code != 200 {
		t.Errorf("quota retry: %d", code)
	}
	if code, _, _ := send(TokenUnavailable + "-1"); code != 200 {
		t.Errorf("unavailable retry: %d", code)
	}
	if code, _, _ := send(TokenUnregistered + "-1"); code != 404 {
		t.Errorf("unregistered again: %d", code)
	}
	if code, _ := g.send(`{"validate_only": true, "message": {"token": "` + TokenUnregistered + `-2"}}`); code != 404 {
		t.Errorf("dry run: %d", code)
	}
	if code, _ := g.send(`{"message": {"token": "device-1"}}`); code != 200 {
		t.Fatal(code)
	}
	if code, out, _ := g.do("POST", UnregisterPath, "application/json", `{"token": "device-1"}`, nil); code != 200 || out["state"] != "unregistered" {
		t.Fatalf("unregister: %d %v", code, out)
	}
	if code, _, fcm := send("device-1"); code != 404 || fcm != "UNREGISTERED" {
		t.Fatalf("after unregister: %d %s", code, fcm)
	}
	if code, _, _ := g.do("POST", UnregisterPath, "application/json", `{"tok": "x"}`, nil); code != 400 {
		t.Fatalf("bad unregister: %d", code)
	}
	if code, _, hdr := g.do("POST", "/v1/projects/"+project+"/messages:send", "application/json", `{"message": {"token": "`+TokenUnavailable+`-9"}}`, http.Header{"Authorization": {"Bearer " + g.token}}); code != 503 || hdr.Get("Retry-After") == "" {
		t.Fatalf("Retry-After: %d %v", code, hdr)
	}

	calls := g.finish()
	n := 0
	for _, c := range calls {
		if _, _, ok := entries(c); ok {
			n++
		}
	}
	if n != 3 {
		t.Fatalf("%d push entries, want 3", n)
	}

	h := newRig(t, g.file)
	if code, out := h.send(`{"message": {"token": "` + TokenQuota + `-1"}}`); code != 200 || !strings.HasSuffix(out["name"].(string), "doppel0000000004") {
		t.Fatalf("after reload: %d %v", code, out)
	}
	if code, _ := h.send(`{"message": {"token": "device-1"}}`); code != 404 {
		t.Fatalf("unregistered after reload: %d", code)
	}
}

func TestTopicManagement(t *testing.T) {
	g := newRig(t, "")
	auth := http.Header{"Authorization": {"Bearer " + g.token}, "access_token_auth": {"true"}}
	body := `{"to": "/topics/news", "registration_tokens": ["device-1", "` + TokenUnregistered + `", "` + TokenInvalid + `"]}`
	for _, p := range []string{BatchAddPath, BatchRemovePath} {
		code, out, _ := g.do("POST", p, "application/json", body, auth)
		b, _ := json.Marshal(out)
		if code != 200 || string(b) != `{"results":[{},{"error":"NOT_FOUND"},{"error":"INVALID_ARGUMENT"}]}` {
			t.Fatalf("%s: %d %s", p, code, b)
		}
	}
	for name, tc := range map[string]struct {
		body   string
		header http.Header
		status int
	}{
		"no auth":              {body, nil, 401},
		"server key":           {body, http.Header{"Authorization": {"key=AAAA"}}, 401},
		"no access_token_auth": {body, http.Header{"Authorization": {"Bearer " + g.token}}, 401},
		"bad topic":            {`{"to": "news", "registration_tokens": ["a"]}`, auth, 400},
		"no tokens":            {`{"to": "/topics/news", "registration_tokens": []}`, auth, 400},
	} {
		if code, _, _ := g.do("POST", BatchAddPath, "application/json", tc.body, tc.header); code != tc.status {
			t.Errorf("%s: %d", name, code)
		}
	}
	code, out, _ := g.do("POST", "/v1/projects/"+project+"/registrations/device-1/topicSubscriptions", "application/json", `{}`, auth)
	if code != 501 || !strings.Contains(mustString(out), "does not implement") {
		t.Fatalf("registrations: %d %v", code, out)
	}
	code, out, _ = g.do("POST", "/fcm/send", "application/json", `{}`, auth)
	if code != 404 || !strings.Contains(mustString(out), "legacy API") {
		t.Fatalf("legacy: %d %v", code, out)
	}
}

func TestServiceAccountAndStrays(t *testing.T) {
	g := newRig(t, "")
	code, sa, _ := g.do("GET", ServiceAccountPath, "", "", nil)
	if code != 200 || sa["token_uri"] != StableURL+TokenPath || sa["client_email"] != ClientEmail(project) || sa["project_id"] != project || sa["type"] != "service_account" {
		t.Fatalf("%d %v", code, sa)
	}
	if sa["private_key"] != googleauth.KeyPEM {
		t.Fatal("service account key differs from the configured Google key")
	}
	for _, p := range []string{"/", "/json/version"} {
		if code, _, _ := g.do("GET", p, "", "", nil); code != 404 {
			t.Fatalf("%s: %d", p, code)
		}
	}
	strays := 0
	g.finish()
	strays = g.rec.Strays()
	if strays != 2 {
		t.Fatalf("strays %d", strays)
	}
}

func TestConfig(t *testing.T) {
	c := &Config{}
	if err := c.Check(nil); err != nil || c.ProjectID != DefaultProject {
		t.Fatalf("%v %v", c, err)
	}
	for _, bad := range []string{"Upper", "abc", "my_project", "1project", "ends-"} {
		if err := (&Config{ProjectID: bad}).Check(nil); err == nil || !strings.Contains(err.Error(), "fakes.fcm.project_id") {
			t.Errorf("%s: %v", bad, err)
		}
	}
}

func TestSharedSectionDeclaration(t *testing.T) {
	if !reflect.DeepEqual(Section, webpush.Section) || !reflect.DeepEqual(Kind.Sections, webpush.Kind.Sections) {
		t.Fatalf("%+v != %+v", Section, webpush.Section)
	}
}

func mustString(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func errMessage(out map[string]any) string {
	e, _ := out["error"].(map[string]any)
	s, _ := e["message"].(string)
	return s
}
