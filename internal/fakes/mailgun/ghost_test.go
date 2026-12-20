package mailgun

import (
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func BenchmarkGhostNewsletter(b *testing.B) {
	form := url.Values{
		"from":    {"news@mg.example.com"},
		"subject": {"Issue 1"},
		"html":    {"<p>Hi %recipient.name%</p>" + strings.Repeat("<p>Market news</p>", 1800) + "<a href='/u/%recipient.id%'>Unsubscribe</a>"},
	}
	vars := make(map[string]any)
	for i := range 400 {
		address := "member" + itoa(i) + "@example.com"
		form.Add("to", address)
		vars[address] = map[string]any{"name": "Member " + itoa(i), "id": i}
	}
	data, err := json.Marshal(vars)
	if err != nil {
		b.Fatal(err)
	}
	form.Set("recipient-variables", string(data))
	f, err := New(filepath.Join(b.TempDir(), "mailgun.json"), func() time.Time { return clock }, nil, nil)
	if err != nil {
		b.Fatal(err)
	}
	r := httptest.NewRequest("POST", "/v3/mg.example.com/messages", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	code, response, request := f.send(r, "mg.example.com", false)
	if code != 200 {
		b.Fatalf("%d %v", code, response)
	}
	b.Run("render", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			Emails(request.(map[string]any))
		}
	})
	b.Run("save", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if err := f.Close(); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func TestGhostNewsletter(t *testing.T) {
	g := newRig(t, "")
	fields := [][2]string{
		{"from", "Ghost <noreply@mg.example.com>"}, {"to", "ada@example.com"}, {"to", "bob@example.com"},
		{"subject", "Issue 1"}, {"html", "<p>Hi %recipient.name%</p>"}, {"text", "Hi %recipient.name%"},
		{"recipient-variables", `{"ada@example.com":{"name":"Ada","uuid":"u1","list_unsubscribe":"https://x/u/u1"},"bob@example.com":{"name":"Bob","uuid":"u2","list_unsubscribe":"https://x/u/u2"}}`},
		{"h:Reply-To", "reply@example.com"}, {"h:Sender", "noreply@mg.example.com"}, {"h:Auto-Submitted", "auto-generated"},
		{"h:X-Auto-Response-Suppress", "OOF, AutoReply"}, {"h:List-Unsubscribe", "<%recipient.list_unsubscribe%>, <mailto:u@x>"},
		{"h:List-Unsubscribe-Post", "List-Unsubscribe=One-Click"}, {"h:Message-Id", "<%recipient.uuid%@ghost>"},
		{"v:email-id", "e1"}, {"o:tag", "ghost-email"}, {"o:tag", "bulk-email"}, {"o:tracking-opens", "true"}, {"o:testmode", "yes"},
	}
	ct, body := multipartBody(t, fields, nil)
	if code, out := g.do("POST", "/v3/mg.example.com/messages", ct, body, true); code != 200 || !strings.Contains(out, `"id":"<20260105090000.000001@mg.example.com>"`) {
		t.Fatalf("%d %s", code, out)
	}
	q := url.Values{"event": {"delivered OR opened OR failed OR unsubscribed OR complained"}, "tags": {"ghost-email"}, "limit": {"300"},
		"begin": {"1767603000"}, "end": {"1767604000"}, "ascending": {"yes"}}
	ev := g.events("/v3/mg.example.com/events?" + q.Encode())
	if got := eventList(ev); strings.Join(got, ", ") != "delivered ada@example.com, delivered bob@example.com" {
		t.Fatalf("events %v", got)
	}
	first := ev["items"].([]any)[0].(map[string]any)
	if first["user-variables"].(map[string]any)["email-id"] != "e1" || first["message"].(map[string]any)["headers"].(map[string]any)["message-id"] != "20260105090000.000001@mg.example.com" {
		t.Fatalf("event %v", first)
	}
	if first["flags"].(map[string]any)["is-test-mode"] != true {
		t.Fatalf("test-mode flags %v", first["flags"])
	}
	next := ev["paging"].(map[string]any)["next"].(string)
	if items := g.events(strings.TrimPrefix(next, "http://fake"))["items"].([]any); len(items) != 0 {
		t.Fatalf("next page: %v", items)
	}
	email := func(name, addr, uuid string) map[string]any {
		return map[string]any{"from": "Ghost <noreply@mg.example.com>", "to": []string{addr}, "reply_to": []string{"reply@example.com"},
			"subject": "Issue 1", "html": "<p>Hi " + name + "</p>", "text": "Hi " + name,
			"headers": map[string]any{"Sender": "noreply@mg.example.com", "Auto-Submitted": "auto-generated", "X-Auto-Response-Suppress": "OOF, AutoReply",
				"List-Unsubscribe-Post": "List-Unsubscribe=One-Click", "List-Unsubscribe": "<https://x/u/" + uuid + ">, <mailto:u@x>"},
			"metadata": map[string]any{"email-id": "e1"}, "tags": []string{"ghost-email", "bulk-email"},
			"options":             map[string]any{"testmode": "yes", "tracking-opens": "true"},
			"recipient_variables": map[string]any{"name": name, "uuid": uuid, "list_unsubscribe": "https://x/u/" + uuid}}
	}
	same(t, emails(t, g.finish()), []map[string]any{email("Ada", "ada@example.com", "u1"), email("Bob", "bob@example.com", "u2")})
	b, _ := os.ReadFile(g.file)
	var st state
	json.Unmarshal(b, &st)
	if st.Messages["<20260105090000.000001@mg.example.com>"].SentHeaders["Message-Id"] != "<%recipient.uuid%@ghost>" {
		t.Fatalf("state: %s", b)
	}
}

func TestSuppressions(t *testing.T) {
	g := newRig(t, "")
	for _, c := range []struct{ kind, form string }{
		{"bounces", "address=Ada%40example.com&code=550&error=No+such+user"},
		{"unsubscribes", "address=bob%40example.com&tag=bulk-email"},
	} {
		code, out := g.do("POST", "/v3/mg.example.com/"+c.kind, "application/x-www-form-urlencoded", []byte(c.form), true)
		if code != 200 || !strings.Contains(out, "has been added to the "+c.kind+" table") {
			t.Fatalf("%s: %d %s", c.kind, code, out)
		}
	}
	if code, out := g.do("GET", "/v3/mg.example.com/bounces/ada%40example.com", "", nil, true); code != 200 || !strings.Contains(out, `"error":"No such user"`) {
		t.Fatalf("get: %d %s", code, out)
	}
	g.form("/v3/mg.example.com/messages", url.Values{"from": {"a@mg.example.com"}, "to": {"ada@example.com", "bob@example.com", "carol@example.com"},
		"text": {"x"}, "o:tag": {"bulk-email"}, "recipient-variables": {"{}"}})
	ev := g.events("/v3/mg.example.com/events?event=failed+OR+delivered&ascending=yes")
	if got := strings.Join(eventList(ev), ", "); got != "failed ada@example.com, failed bob@example.com, delivered carol@example.com" {
		t.Fatalf("events: %s", got)
	}
	failed := ev["items"].([]any)[0].(map[string]any)
	ds := failed["delivery-status"].(map[string]any)
	if failed["severity"] != "permanent" || failed["reason"] != "suppress-bounce" || ds["code"] != float64(605) || ds["enhanced-code"] != "" {
		t.Fatalf("failed event: %v", failed)
	}
	for i, want := range []string{`"message":"Bounced address has been removed"`, `"message":"Address not found in bounces table"`} {
		code, out := g.do("DELETE", "/v3/mg.example.com/bounces/ada@example.com", "", nil, true)
		if code != []int{200, 404}[i] || !strings.Contains(out, want) {
			t.Fatalf("delete %d: %d %s", i, code, out)
		}
	}
	for _, kind := range []string{"complaints", "unsubscribes"} {
		if code, _ := g.do("DELETE", "/v3/mg.example.com/"+kind+"/carol@example.com", "", nil, true); code != 404 {
			t.Fatalf("%s: %d", kind, code)
		}
	}
	if code, out := g.do("DELETE", "/v3/mg.example.com/unsubscribes/bob@example.com", "", nil, true); code != 200 || !strings.Contains(out, "Unsubscribe event has been removed") {
		t.Fatalf("unsubscribe: %d %s", code, out)
	}
	g.finish()
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

func TestPagingLinksUseTheStableAddress(t *testing.T) {
	g := newRig(t, "")
	g.f.self = "http://doppel-fake-mailgun"
	g.form("/v3/mg.example.com/messages", url.Values{"from": {"a@mg.example.com"}, "to": {"b@example.com"}, "text": {"x"}})
	paging := g.events("/v3/mg.example.com/events?limit=1")["paging"].(map[string]any)
	for _, k := range []string{"first", "last", "next", "previous"} {
		if !strings.HasPrefix(paging[k].(string), "http://doppel-fake-mailgun/v3/mg.example.com/events/") {
			t.Fatalf("%s: %v", k, paging[k])
		}
	}
	g.finish()
}
