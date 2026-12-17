package slack

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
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
}

func newRig(t *testing.T, file string, cfg *Config) *rig {
	t.Helper()
	dir := t.TempDir()
	if file == "" {
		file = filepath.Join(dir, "slack.json")
	}
	if cfg == nil {
		cfg = &Config{}
	}
	if err := cfg.Check(nil); err != nil {
		t.Fatal(err)
	}
	calls := filepath.Join(dir, "calls.jsonl")
	rec, err := record.Create(calls)
	if err != nil {
		t.Fatal(err)
	}
	f, err := New(file, cfg, func() time.Time { return clock }, rec, record.NewActivity())
	if err != nil {
		t.Fatal(err)
	}
	f.SetBaseURL("http://127.0.0.1:9")
	return &rig{t: t, f: f, rec: rec, file: file, calls: calls}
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

func (g *rig) raw(method, path, ctype, body string, header http.Header) *httptest.ResponseRecorder {
	g.t.Helper()
	r := httptest.NewRequest(method, "http://slack"+path, strings.NewReader(body))
	if ctype != "" {
		r.Header.Set("Content-Type", ctype)
	}
	for k, v := range header {
		r.Header[k] = v
	}
	w := httptest.NewRecorder()
	g.f.ServeHTTP(w, r)
	return w
}

func (g *rig) call(method, tok string, form url.Values) map[string]any {
	g.t.Helper()
	h := http.Header{}
	if tok != "" {
		h.Set("Authorization", "Bearer "+tok)
	}
	w := g.raw("POST", "/api/"+method, "application/x-www-form-urlencoded", form.Encode(), h)
	if w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
		g.t.Fatalf("%s: HTTP %d %s", method, w.Code, w.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		g.t.Fatal(err)
	}
	return out
}

func (g *rig) ok(method string, form url.Values) map[string]any {
	g.t.Helper()
	out := g.call(method, BotToken, form)
	if out["ok"] != true {
		g.t.Fatalf("%s %v: %v", method, form, out)
	}
	return out
}

func (g *rig) fails(method string, form url.Values, code string) {
	g.t.Helper()
	out := g.call(method, BotToken, form)
	if out["ok"] != false || out["error"] != code {
		g.t.Fatalf("%s %v: %v, want error %s", method, form, out, code)
	}
}

func v(kv ...string) url.Values {
	out := url.Values{}
	for i := 0; i < len(kv); i += 2 {
		out.Set(kv[i], kv[i+1])
	}
	return out
}

func TestAuth(t *testing.T) {
	g := newRig(t, "", nil)
	if out := g.call("auth.test", "", nil); out["error"] != "not_authed" {
		t.Fatalf("no token: %v", out)
	}
	if out := g.call("auth.test", "nonsense", nil); out["error"] != "invalid_auth" {
		t.Fatalf("bad token: %v", out)
	}
	out := g.ok("auth.test", nil)
	want := map[string]any{"ok": true, "url": "https://doppel.slack.com/", "team": "Doppel", "team_id": "T0000000001", "user": "doppel", "user_id": "UB000000001", "bot_id": "B0000000001", "is_enterprise_install": false}
	if !reflect.DeepEqual(out, want) {
		t.Fatalf("auth.test: %v", out)
	}
	if w := g.raw("POST", "/api/auth.test", "application/x-www-form-urlencoded", "token="+BotToken, nil); !strings.Contains(w.Body.String(), `"ok":true`) {
		t.Fatalf("form token: %s", w.Body.String())
	}
	if w := g.raw("POST", "/api/auth.test", "application/json", `{"token":"`+BotToken+`"}`, nil); !strings.Contains(w.Body.String(), "not_authed") {
		t.Fatalf("JSON token: %s", w.Body.String())
	}
	if out := g.ok("api.test", v("foo", "bar")); !reflect.DeepEqual(out["args"], map[string]any{"foo": "bar"}) {
		t.Fatalf("api.test: %v", out)
	}
	out = g.call("conversations.history", BotToken, v("channel", "C0000000001"))
	if out["error"] != "unknown_method" || out["req_method"] != "conversations.history" {
		t.Fatalf("unimplemented: %v", out)
	}
	if w := g.raw("GET", "/json/version", "", "", nil); w.Code != 404 {
		t.Fatalf("probe: %d", w.Code)
	}
	calls := g.finish()
	if g.rec.Strays() != 3 {
		t.Fatalf("strays: %d", g.rec.Strays())
	}
	for _, c := range calls {
		if strings.Contains(mustJSON(c), BotToken) {
			t.Fatalf("token recorded: %+v", c)
		}
	}
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestPostUpdateDelete(t *testing.T) {
	g := newRig(t, "", nil)
	blocks := `[{"type":"section","text":{"type":"mrkdwn","text":"*hi*"}}]`
	out := g.ok("chat.postMessage", v("channel", "#general", "text", "hello", "blocks", blocks, "username", "Deploys", "icon_emoji", ":rocket:"))
	if out["channel"] != "C0000000001" || out["ts"] != "1767603600.000001" {
		t.Fatalf("post: %v", out)
	}
	msg := out["message"].(map[string]any)
	if msg["text"] != "hello" || msg["user"] != "UB000000001" || msg["bot_id"] != "B0000000001" || msg["blocks"] == nil {
		t.Fatalf("message: %v", msg)
	}
	reply := g.ok("chat.postMessage", v("channel", "C0000000002", "text", "in thread", "thread_ts", "1767603600.000001"))
	if reply["ts"] != "1767603600.000002" {
		t.Fatalf("ts: %v", reply)
	}
	g.fails("chat.postMessage", v("channel", "#nope", "text", "x"), "channel_not_found")
	g.fails("chat.postMessage", v("text", "x"), "channel_not_found")
	g.fails("chat.postMessage", v("channel", "general"), "no_text")
	g.fails("chat.postMessage", v("channel", "general", "blocks", "{"), "invalid_blocks")
	g.fails("chat.postMessage", v("channel", "general", "text", strings.Repeat("x", 40001)), "msg_too_long")

	up := g.ok("chat.update", v("channel", "C0000000001", "ts", "1767603600.000001", "text", "edited"))
	if up["text"] != "edited" || up["message"].(map[string]any)["edited"] == nil {
		t.Fatalf("update: %v", up)
	}
	g.fails("chat.update", v("channel", "C0000000001", "ts", "1.2", "text", "x"), "message_not_found")
	if out := g.call("chat.update", "xoxp-1-2-3", v("channel", "C0000000001", "ts", "1767603600.000001", "text", "x")); out["error"] != "cant_update_message" {
		t.Fatalf("someone else's message: %v", out)
	}
	g.ok("chat.delete", v("channel", "C0000000001", "ts", "1767603600.000001"))
	g.fails("chat.delete", v("channel", "C0000000001", "ts", "1767603600.000001"), "message_not_found")

	eph := g.ok("chat.postEphemeral", v("channel", "general", "user", "U0000000001", "text", "psst"))
	if eph["message_ts"] != "1767603600.000003" {
		t.Fatalf("ephemeral: %v", eph)
	}
	g.fails("chat.postEphemeral", v("channel", "general", "user", "U0000000099", "text", "psst"), "user_not_found")

	dm := g.ok("chat.postMessage", v("channel", "U0000000002", "text", "hi bob"))
	if dm["channel"] != "D0000000001" {
		t.Fatalf("dm: %v", dm)
	}

	calls := g.finish()
	var items []map[string]any
	for _, c := range calls {
		if section, its, ok := Kind.Entries(c); ok {
			if section != "messages" {
				t.Fatalf("section %q", section)
			}
			items = append(items, its...)
		}
	}
	want := []map[string]any{
		{"channel": "#general", "via": "api", "text": "hello", "blocks": []any{map[string]any{"type": "section", "text": map[string]any{"type": "mrkdwn", "text": "*hi*"}}}, "username": "Deploys", "icon": ":rocket:"},
		{"channel": "#random", "via": "api", "text": "in thread", "thread": "1767603600.000001"},
		{"channel": "#general", "via": "api", "text": "psst", "visible_to": "U0000000001"},
		{"channel": "@bob", "via": "api", "text": "hi bob"},
	}
	if mustJSON(items) != mustJSON(want) {
		t.Fatalf("messages\n%s\nwant\n%s", mustJSON(items), mustJSON(want))
	}
}

func TestMembership(t *testing.T) {
	no := false
	cfg := &Config{Channels: []Channel{
		{Name: "general"},
		{Name: "secret", Private: true, BotMember: &no},
		{Name: "outside", BotMember: &no},
		{Name: "old", Archived: true},
		{Name: "team", Private: true, Members: []string{"ada"}},
	}}
	g := newRig(t, "", cfg)
	g.fails("chat.postMessage", v("channel", "secret", "text", "x"), "channel_not_found")
	g.fails("chat.postMessage", v("channel", "old", "text", "x"), "is_archived")
	g.fails("conversations.info", v("channel", "C0000000002"), "channel_not_found")
	g.fails("chat.postEphemeral", v("channel", "team", "user", "U0000000002", "text", "x"), "user_not_in_channel")
	g.ok("chat.postMessage", v("channel", "outside", "text", "x"))

	code := install(t, g, "chat:write,incoming-webhook", "")
	tok := g.call("oauth.v2.access", "", v("client_id", ClientID, "client_secret", ClientSecret, "code", code))["access_token"].(string)
	if out := g.call("chat.postMessage", tok, v("channel", "outside", "text", "x")); out["error"] != "not_in_channel" {
		t.Fatalf("not_in_channel: %v", out)
	}
	j := g.call("conversations.join", tok, v("channel", "C0000000003"))
	if j["ok"] != true || j["channel"].(map[string]any)["is_member"] != true {
		t.Fatalf("join: %v", j)
	}
	if out := g.call("chat.postMessage", tok, v("channel", "outside", "text", "x")); out["ok"] != true {
		t.Fatalf("after join: %v", out)
	}
	if j := g.call("conversations.join", tok, v("channel", "C0000000003")); j["warning"] != "already_in_channel" {
		t.Fatalf("join again: %v", j)
	}
	g.fails("conversations.join", v("channel", "C0000000005"), "method_not_supported_for_channel_type")
	g.finish()
}

func TestConversationsAndUsers(t *testing.T) {
	cfg := &Config{Channels: []Channel{{Name: "a"}, {Name: "b"}, {Name: "c", Archived: true}, {Name: "p", Private: true}}}
	g := newRig(t, "", cfg)
	var names []string
	cur := ""
	for i := 0; i < 10; i++ {
		out := g.ok("conversations.list", v("limit", "2", "cursor", cur, "exclude_archived", "true"))
		for _, ch := range out["channels"].([]any) {
			names = append(names, ch.(map[string]any)["name"].(string))
		}
		cur = out["response_metadata"].(map[string]any)["next_cursor"].(string)
		if cur == "" {
			break
		}
	}
	if strings.Join(names, " ") != "a b" {
		t.Fatalf("pages: %v", names)
	}
	all := g.ok("conversations.list", v("types", "public_channel,private_channel"))["channels"].([]any)
	if len(all) != 4 {
		t.Fatalf("all: %v", all)
	}
	first := all[0].(map[string]any)
	if first["is_general"] != true || first["num_members"].(float64) != 3 || first["is_member"] != true || first["is_channel"] != true {
		t.Fatalf("channel object: %v", first)
	}
	g.fails("conversations.list", v("cursor", "garbage"), "invalid_cursor")
	g.fails("conversations.list", v("types", "nope"), "invalid_types")

	open := g.ok("conversations.open", v("users", "U0000000001"))
	if open["channel"].(map[string]any)["id"] != "D0000000001" || open["already_open"] != nil {
		t.Fatalf("open: %v", open)
	}
	if again := g.ok("conversations.open", v("users", "U0000000001", "return_im", "true")); again["already_open"] != true || again["channel"].(map[string]any)["is_im"] != true {
		t.Fatalf("open again: %v", again)
	}
	mp := g.ok("conversations.open", v("users", "U0000000002,U0000000001"))
	if mp["channel"].(map[string]any)["id"] != "G0000000001" {
		t.Fatalf("mpim: %v", mp)
	}
	g.fails("conversations.open", nil, "users_list_not_supplied")
	g.fails("conversations.open", v("users", "U9"), "user_not_found")

	users := g.ok("users.list", v("limit", "2"))
	if len(users["members"].([]any)) != 2 || users["response_metadata"].(map[string]any)["next_cursor"] == "" {
		t.Fatalf("users.list: %v", users)
	}
	ada := g.ok("users.lookupByEmail", v("email", "ADA@example.com"))["user"].(map[string]any)
	if ada["id"] != "U0000000001" || ada["profile"].(map[string]any)["email"] != "ada@example.com" || ada["is_admin"] != true {
		t.Fatalf("lookup: %v", ada)
	}
	g.fails("users.lookupByEmail", v("email", "nobody@example.com"), "users_not_found")
	if bot := g.ok("users.info", v("user", "UB000000001"))["user"].(map[string]any); bot["is_bot"] != true {
		t.Fatalf("bot: %v", bot)
	}
	g.fails("users.info", v("user", "U404"), "user_not_found")
	g.finish()
}

func TestJSONBodies(t *testing.T) {
	g := newRig(t, "", nil)
	h := http.Header{"Authorization": {"Bearer " + BotToken}}
	w := g.raw("POST", "/api/chat.postMessage", "application/json; charset=utf-8", `{"channel":"C0000000001","text":"j","attachments":[{"text":"a"}],"reply_broadcast":true}`, h)
	if !strings.Contains(w.Body.String(), `"ok":true`) {
		t.Fatalf("JSON post: %s", w.Body.String())
	}
	calls := g.finish()
	_, items, _ := Kind.Entries(calls[0])
	want := `[{"attachments":[{"text":"a"}],"broadcast":true,"channel":"#general","text":"j","via":"api"}]`
	if mustJSON(items) != want {
		t.Fatalf("entry %s", mustJSON(items))
	}
}

func TestFileUpload(t *testing.T) {
	g := newRig(t, "", nil)
	up := g.ok("files.getUploadURLExternal", v("filename", "report.csv", "length", "5"))
	if up["file_id"] != "F0000000001" || up["upload_url"] != "http://127.0.0.1:9/upload/v1/F0000000001" {
		t.Fatalf("upload url: %v", up)
	}
	g.fails("files.getUploadURLExternal", v("filename", "x"), "invalid_arguments")
	g.fails("files.completeUploadExternal", v("files", `[{"id":"F0000000001"}]`), "file_upload_not_completed")
	if w := g.raw("POST", "/upload/v1/F0000000001", "text/csv", "a,b\n1", nil); w.Code != 200 || w.Body.String() != "OK - 5" {
		t.Fatalf("upload: %d %s", w.Code, w.Body.String())
	}
	done := g.ok("files.completeUploadExternal", v("files", `[{"id":"F0000000001","title":"Report"}]`, "channel_id", "C0000000001", "initial_comment", "the report"))
	f := done["files"].([]any)[0].(map[string]any)
	if f["title"] != "Report" || f["size"].(float64) != 5 || f["mimetype"] != "text/csv" || f["channels"].([]any)[0] != "C0000000001" {
		t.Fatalf("file: %v", f)
	}
	g.fails("files.completeUploadExternal", v("files", `[{"id":"F0000000001"}]`), "file_not_found")
	calls := g.finish()
	var items []map[string]any
	for _, c := range calls {
		if _, its, ok := Kind.Entries(c); ok {
			items = append(items, its...)
		}
	}
	if mustJSON(items) != `[{"channel":"#general","files":[{"name":"report.csv","size":5,"title":"Report"}],"text":"the report","via":"api"}]` {
		t.Fatalf("entries %s", mustJSON(items))
	}
	for _, c := range calls {
		if c.Path == "/upload/v1/F0000000001" && !strings.Contains(mustJSON(c.Request), "sha256") {
			t.Fatalf("upload recorded as %v", c.Request)
		}
	}
}

func TestIncomingWebhooks(t *testing.T) {
	g := newRig(t, "", nil)
	hook := strings.TrimPrefix(g.f.DefaultWebhookURL(), "http://127.0.0.1:9")
	if hook != "/services/T0000000001/B0000000002/doppel000000000000000002" {
		t.Fatalf("default webhook %s", hook)
	}
	send := func(ctype, body string) (int, string) {
		w := g.raw("POST", hook, ctype, body, nil)
		return w.Code, w.Body.String()
	}
	if code, body := send("application/json", `{"text":"deployed","username":"ci"}`); code != 200 || body != "ok" {
		t.Fatalf("json: %d %s", code, body)
	}
	if code, body := send("application/x-www-form-urlencoded", "payload="+url.QueryEscape(`{"text":"form"}`)); code != 200 || body != "ok" {
		t.Fatalf("form: %d %s", code, body)
	}
	for _, tc := range []struct {
		ctype, body string
		code        int
		want        string
	}{
		{"application/json", `not json`, 400, "invalid_payload"},
		{"application/json", `{"username":"x"}`, 400, "no_text"},
		{"application/x-www-form-urlencoded", "text=x", 400, "invalid_payload"},
	} {
		if code, body := send(tc.ctype, tc.body); code != tc.code || body != tc.want {
			t.Fatalf("%s: %d %s, want %d %s", tc.body, code, body, tc.code, tc.want)
		}
	}
	for path, want := range map[string]string{
		"/services/T999/B1/x":                   "no_team",
		"/services/T0000000001":                 "no_service_id",
		"/services/T0000000001/B0000000002/bad": "no_service",
	} {
		if w := g.raw("POST", path, "application/json", `{"text":"x"}`, nil); w.Body.String() != want {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body.String())
		}
	}
	calls := g.finish()
	var items []map[string]any
	for _, c := range calls {
		if _, its, ok := Kind.Entries(c); ok {
			items = append(items, its...)
		}
	}
	if mustJSON(items) != `[{"channel":"#general","text":"deployed","username":"ci","via":"webhook"},{"channel":"#general","text":"form","via":"webhook"}]` {
		t.Fatalf("entries %s", mustJSON(items))
	}
}

func install(t *testing.T, g *rig, scope, userScope string) string {
	t.Helper()
	q := v("client_id", ClientID, "scope", scope, "redirect_uri", "http://app.test/slack/oauth?x=1", "state", "s1")
	if userScope != "" {
		q.Set("user_scope", userScope)
	}
	w := g.raw("GET", "/oauth/v2/authorize?"+q.Encode(), "", "", nil)
	if w.Code != 302 {
		t.Fatalf("authorize: %d %s", w.Code, w.Body.String())
	}
	loc, _ := url.Parse(w.Header().Get("Location"))
	if loc.Host != "app.test" || loc.Path != "/slack/oauth" || loc.Query().Get("state") != "s1" || loc.Query().Get("x") != "1" {
		t.Fatalf("redirect: %s", loc)
	}
	return loc.Query().Get("code")
}

func TestOAuth(t *testing.T) {
	g := newRig(t, "", nil)
	if w := g.raw("GET", "/oauth/v2/authorize?scope=chat:write&redirect_uri=http://a.test/", "", "", nil); w.Code != 400 || !strings.Contains(w.Body.String(), "invalid_client_id") {
		t.Fatalf("no client: %d %s", w.Code, w.Body.String())
	}
	code := install(t, g, "chat:write,incoming-webhook", "identity.basic")
	if code != "0000000001.1767603600.0000000000000000000000000000000000000001" {
		t.Fatalf("code %s", code)
	}
	if out := g.call("oauth.v2.access", "", v("client_id", ClientID, "code", code)); out["error"] != "bad_client_secret" {
		t.Fatalf("no secret: %v", out)
	}
	if out := g.call("oauth.v2.access", "", v("client_id", ClientID, "client_secret", "s", "code", code, "redirect_uri", "http://other.test/")); out["error"] != "bad_redirect_uri" {
		t.Fatalf("redirect mismatch: %v", out)
	}
	out := g.call("oauth.v2.access", "", v("client_id", ClientID, "client_secret", ClientSecret, "code", code))
	want := map[string]any{
		"ok": true, "access_token": "xoxb-0000000001-0000000001-doppel000000000000000001", "token_type": "bot",
		"scope": "chat:write,incoming-webhook", "bot_user_id": "UB000000001", "app_id": "A0000000001",
		"team": map[string]any{"id": "T0000000001", "name": "Doppel"}, "enterprise": nil, "is_enterprise_install": false,
		"authed_user": map[string]any{"id": "U0000000001", "scope": "identity.basic", "access_token": "xoxp-0000000001-0000000002-doppel000000000000000002", "token_type": "user"},
		"incoming_webhook": map[string]any{
			"channel": "#general", "channel_id": "C0000000001",
			"url":               "http://127.0.0.1:9/services/T0000000001/B0000000003/doppel000000000000000003",
			"configuration_url": "https://doppel.slack.com/services/B0000000003",
		},
	}
	if !reflect.DeepEqual(out, want) {
		t.Fatalf("access\n%v\nwant\n%v", out, want)
	}
	if again := g.call("oauth.v2.access", "", v("client_id", ClientID, "client_secret", ClientSecret, "code", code)); again["error"] != "invalid_code" {
		t.Fatalf("code reused: %v", again)
	}
	if me := g.call("auth.test", out["authed_user"].(map[string]any)["access_token"].(string), nil); me["user"] != "ada" || me["bot_id"] != nil {
		t.Fatalf("user token: %v", me)
	}
	hook := strings.TrimPrefix(out["incoming_webhook"].(map[string]any)["url"].(string), "http://127.0.0.1:9")
	if w := g.raw("POST", hook, "application/json", `{"text":"installed"}`, nil); w.Body.String() != "ok" {
		t.Fatalf("installed webhook: %s", w.Body.String())
	}
	calls := g.finish()
	for _, c := range calls {
		if strings.Contains(mustJSON(c), ClientSecret) {
			t.Fatalf("secret recorded: %+v", c)
		}
		if c.Path == "/oauth/v2/authorize" && c.Status == 302 && c.Headers["location"] == nil {
			t.Fatalf("redirect not recorded: %+v", c)
		}
	}
}

func TestStateContinues(t *testing.T) {
	file := filepath.Join(t.TempDir(), "slack.json")
	g := newRig(t, file, nil)
	g.ok("chat.postMessage", v("channel", "general", "text", "one"))
	g.finish()
	g = newRig(t, file, nil)
	if out := g.ok("chat.postMessage", v("channel", "general", "text", "two")); out["ts"] != "1767603600.000002" {
		t.Fatalf("ts: %v", out)
	}
	g.ok("chat.update", v("channel", "C0000000001", "ts", "1767603600.000001", "text", "one, edited"))
	g.finish()
}

func TestConfigCheck(t *testing.T) {
	c := &Config{}
	if err := c.Check(nil); err != nil {
		t.Fatal(err)
	}
	if c.Team.ID != "T0000000001" || c.Users[1].ID != "U0000000002" || c.Channels[1].ID != "C0000000002" || c.WebhookChannel != "general" || len(c.Channels[0].Members) != 2 {
		t.Fatalf("defaults: %+v", c)
	}
	for _, tc := range []struct {
		cfg  Config
		want string
	}{
		{Config{Team: Team{ID: "x"}}, `fakes.slack.team.id "x"`},
		{Config{Users: []User{{Name: "Ada"}}}, `fakes.slack.users[0].name "Ada"`},
		{Config{Channels: []Channel{}}, "fakes.slack.channels must not be empty"},
		{Config{Channels: []Channel{{Name: "a", Members: []string{"zed"}}}}, `fakes.slack.channels[0].members[0] "zed"`},
		{Config{WebhookChannel: "#nope"}, `fakes.slack.webhook_channel "nope"`},
		{Config{Channels: []Channel{{Name: "a"}, {Name: "a"}}}, `fakes.slack.channels[1] repeats "a"`},
	} {
		if err := tc.cfg.Check(nil); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%+v: %v, want %q", tc.cfg, err, tc.want)
		}
	}
}

func TestGhostShapedWebhook(t *testing.T) {
	g := newRig(t, "", nil)
	hook := strings.TrimPrefix(g.f.DefaultWebhookURL(), "http://127.0.0.1:9")
	body := `{"text":"Notification from *My post* :ghost:","unfurl_links":true,"icon_url":"https://ghost.test/icon.png","username":"Ghost",` +
		`"attachments":[{"title":"My post","title_link":"https://ghost.test/my-post/","author_name":"Ada","image_url":"https://ghost.test/a.png","color":"#008952","fields":[{"title":"Description","value":"Hi","short":false}]},` +
		`{"fields":[{"title":"Author","value":"Ada","short":true}],"thumb_url":"https://ghost.test/t.png","footer":"Ghost","footer_icon":"https://ghost.test/f.png","ts":1767603600}]}`
	h := http.Header{}
	w := g.raw("POST", hook, "application/json", body, h)
	if w.Code != 200 || w.Body.String() != "ok" {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	calls := g.finish()
	_, items, _ := Kind.Entries(calls[0])
	var sent map[string]any
	json.Unmarshal([]byte(body), &sent)
	got := normalJSON(t, items[0])
	if !reflect.DeepEqual(got["attachments"], sent["attachments"]) || got["unfurl_links"] != true || got["icon"] != "https://ghost.test/icon.png" || got["username"] != "Ghost" || got["channel"] != "#general" {
		t.Fatalf("entry %s", mustJSON(items[0]))
	}
}

func normalJSON(t *testing.T, v any) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal([]byte(mustJSON(v)), &out); err != nil {
		t.Fatal(err)
	}
	return out
}
