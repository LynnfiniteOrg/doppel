package inbox

import (
	"context"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

func testExtract(c record.Call) (string, []map[string]any, bool) {
	switch c.Service {
	case "mail":
		if m, ok := c.Request.(map[string]any); ok {
			return "emails", []map[string]any{m}, true
		}
	case "sms":
		if m, ok := c.Request.(map[string]any); ok {
			return "sms", []map[string]any{m}, true
		}
	case "webhooks":
		if m, ok := c.Request.(map[string]any); ok {
			return "webhooks", []map[string]any{m}, true
		}
	case "slack":
		if m, ok := c.Request.(map[string]any); ok {
			return "messages", []map[string]any{m}, true
		}
	case "stripe":
		return "", nil, true
	case "fcm":
		if m, ok := c.Request.(map[string]any); ok {
			return "push", []map[string]any{m}, true
		}
	}
	return "", nil, false
}

func TestFilterAndParseFilter(t *testing.T) {
	in := New(testExtract)
	in.RecordCall(record.Call{
		Service: "mail",
		Request: map[string]any{
			"from":    "noreply@example.test",
			"to":      []any{"Ada Lovelace <ada@example.test>"},
			"cc":      []any{"Bob <bob@example.test>"},
			"bcc":     []any{"audit@example.test"},
			"subject": "Your Magic Link",
			"text":    "Visit https://site.test/auth?token=tok1&a=1",
			"html":    "<p>Click here</p>",
		},
	})
	in.RecordCall(record.Call{
		Service: "sms",
		Request: map[string]any{
			"To":      "+12025550101",
			"Channel": "sms",
			"Body":    "Your OTP is 482910",
		},
	})
	in.RecordCall(record.Call{
		Service: "webhooks",
		Status:  200,
		Request: map[string]any{
			"url":   "http://doppel-fake-webhooks/hooks/post-published",
			"event": "post.published",
			"body":  map[string]any{"id": "p1", "link": "https://site.test/a&b"},
		},
	})
	in.RecordCall(record.Call{
		Service: "webhooks",
		Status:  500,
		Request: map[string]any{
			"url":   "http://doppel-fake-webhooks/hooks/post-failed",
			"event": "post.failed",
		},
	})
	in.RecordCall(record.Call{
		Service: "slack",
		Request: map[string]any{
			"channel": "#general",
			"text":    "New post published",
		},
	})
	in.RecordCall(record.Call{
		Service: "slack",
		Request: map[string]any{
			"channel": "@ada",
			"text":    "Direct ping",
		},
	})
	in.RecordCall(record.Call{
		Service: "stripe",
		Request: map[string]any{"amount": 500},
	})
	in.RecordCall(record.Call{
		Service: "fcm",
		Request: map[string]any{"to": "dev1"},
	})

	all, total := in.List(Filter{})
	if total != 5 || len(all) != 5 {
		t.Fatalf("total=%d len=%d", total, len(all))
	}
	if got, _ := in.List(Filter{To: "ADA@example.test"}); len(got) != 1 || got[0].Index != 1 {
		t.Fatalf("bare address filter: %+v", got)
	}
	if got, _ := in.List(Filter{To: "audit@example.test", Subject: "magic", Text: "tok1&a=1"}); len(got) != 1 {
		t.Fatalf("email bcc/subject/text filter: %+v", got)
	}
	if got, _ := in.List(Filter{Kind: KindSMS, To: "+12025550101", Channel: "SMS", Text: "482910"}); len(got) != 1 {
		t.Fatalf("sms filter: %+v", got)
	}
	if got, _ := in.List(Filter{Kind: KindWebhook, Event: "post.published", URL: "/post-published", Text: `"link":"https://site.test/a&b"`}); len(got) != 1 {
		t.Fatalf("webhook filter: %+v", got)
	}
	if got, _ := in.List(Filter{Kind: KindSlack, Channel: "GENERAL"}); len(got) != 1 || got[0].Item["text"] != "New post published" {
		t.Fatalf("slack #general filter: %+v", got)
	}
	if got, _ := in.List(Filter{Kind: KindSlack, Channel: "@ADA"}); len(got) != 1 || got[0].Item["text"] != "Direct ping" {
		t.Fatalf("slack @ada filter: %+v", got)
	}
	if got, _ := in.List(Filter{After: 3}); len(got) != 2 || got[0].Index != 4 || got[1].Index != 5 {
		t.Fatalf("after filter: %+v", got)
	}
	if got, _ := in.List(Filter{Kind: KindEmail, To: "missing@example.test"}); got == nil || len(got) != 0 {
		t.Fatalf("empty result must be non-nil slice: %#v", got)
	}

	if _, err := ParseFilter(url.Values{"bogus": {"1"}}); err == nil {
		t.Fatal("expected unknown query parameter error")
	}
	if _, err := ParseFilter(url.Values{"kind": {"push"}}); err == nil {
		t.Fatal("expected invalid kind error")
	}
	if _, err := ParseFilter(url.Values{"after": {"-1"}}); err == nil {
		t.Fatal("expected invalid after error")
	}
	f, err := ParseFilter(url.Values{"kind": {"email"}, "after": {"2"}, "count": {"1"}}, "count")
	if err != nil || f.Kind != KindEmail || f.After != 2 {
		t.Fatalf("ParseFilter: %+v err=%v", f, err)
	}
}

func TestAttachAndWait(t *testing.T) {
	rec, err := record.Create(filepath.Join(t.TempDir(), "calls.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer rec.Close()

	in := New(testExtract)
	in.Attach(rec)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	done := make(chan bool, 1)
	go func() {
		items, total, ok := in.Wait(ctx, Filter{Kind: KindEmail, To: "user@example.test"}, 2)
		done <- ok && total == 2 && len(items) == 2 && items[1].Index == 2
	}()

	time.AfterFunc(15*time.Millisecond, func() {
		rec.Add(record.Call{Service: "mail", Kind: record.Request, Method: "POST", Path: "/emails", Status: 200, Request: map[string]any{"to": []any{"user@example.test"}, "subject": "First"}})
		rec.Add(record.Call{Service: "stripe", Kind: record.Request, Method: "POST", Path: "/v1/charges", Status: 200, Request: map[string]any{"amount": 100}})
		rec.Add(record.Call{Service: "mail", Kind: record.Request, Method: "POST", Path: "/emails", Status: 200, Request: map[string]any{"to": []any{"user@example.test"}, "subject": "Second"}})
	})

	if !<-done {
		t.Fatal("Wait did not receive both matching emails")
	}

	shortCtx, shortCancel := context.WithTimeout(context.Background(), 15*time.Millisecond)
	defer shortCancel()
	items, total, ok := in.Wait(shortCtx, Filter{Kind: KindSMS}, 1)
	if ok || total != 2 || len(items) != 0 {
		t.Fatalf("expected timeout: ok=%v total=%d len=%d", ok, total, len(items))
	}
}
