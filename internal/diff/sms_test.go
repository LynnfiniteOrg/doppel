package diff

import (
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

const smsPath = "/2010-04-01/Accounts/AC1/Messages.json"

func text(to, body string) record.Call {
	return record.Call{Service: "sms", Kind: record.Request, Method: "POST", Path: smsPath, Status: 201,
		Request:  map[string]any{"To": to, "From": "+15005550006", "Body": body, "StatusCallback": "http://doppel-app/webhooks/twilio"},
		Response: map[string]any{"sid": "SM1", "status": "queued"}}
}

func callback(status string) record.Call {
	return record.Call{Service: "sms", Kind: record.Webhook, Method: "POST", Path: "/webhooks/twilio", Status: 200,
		Request: map[string]any{"MessageSid": "SM1", "MessageStatus": status, "To": "+12025550142"}, Response: map[string]any{"ok": true}}
}

func TestSMSHasItsOwnSection(t *testing.T) {
	calls := []record.Call{text("+12025550142", "Booking received"), callback("sent"), callback("delivered")}
	r := Compare(&Side{Name: "a", Calls: calls}, &Side{Name: "b", Calls: calls}, nil)
	if !r.Equal || len(r.SMS) != 0 {
		t.Fatalf("same messages: %+v", r)
	}

	r = Compare(&Side{Name: "a", Calls: calls}, &Side{Name: "b"}, nil)
	if r.Equal || len(r.SMS) != 1 || r.SMS[0].Change != "only_in_a" || len(r.Calls) != 2 || len(r.Emails) != 0 {
		t.Fatalf("skipped message: sms %+v calls %+v", r.SMS, r.Calls)
	}
	msg := r.SMS[0].A.(map[string]any)
	if msg["To"] != "+12025550142" || msg["Body"] != "Booking received" || msg["StatusCallback"] == nil || msg["method"] != nil {
		t.Fatalf("a message is everything the app sent, under Twilio's names: %v", msg)
	}
	for _, c := range r.Calls {
		if c.Change != "only_in_a" || c.A.(map[string]any)["service"] != "sms" {
			t.Fatalf("callback: %+v", c)
		}
	}
}

func TestChangedSMSBody(t *testing.T) {
	a := &Side{Name: "a", Calls: []record.Call{text("+12025550142", "Booking received")}}
	b := &Side{Name: "b", Calls: []record.Call{text("+12025550142", "Booking cancelled")}}
	r := Compare(a, b, nil)
	if len(r.SMS) != 1 || r.SMS[0].Change != "changed" || len(r.SMS[0].Fields) != 1 || r.SMS[0].Fields[0].Path != "Body" {
		t.Fatalf("%+v", r.SMS)
	}
}

func TestSMSNoiseStaysOnItsMessage(t *testing.T) {
	a := &Side{Name: "a", Calls: []record.Call{text("+12025550142", "Your code is 481516"), text("+12025550143", "You paid $50")}}
	c := &Side{Name: "c", Calls: []record.Call{text("+12025550142", "Your code is 234234"), text("+12025550143", "You paid $50")}}
	same := &Side{Name: "b", Calls: []record.Call{text("+12025550142", "Your code is 777123"), text("+12025550143", "You paid $50")}}
	if r := Compare(a, same, c); !r.Equal {
		t.Fatalf("a random code is noise: %+v", r.SMS)
	}
	b := &Side{Name: "b", Calls: []record.Call{text("+12025550142", "Your code is 777123"), text("+12025550143", "You paid $5000")}}
	r := Compare(a, b, c)
	if len(r.SMS) != 1 || r.SMS[0].Fields[0].Path != "Body" || r.SMS[0].A.(map[string]any)["To"] != "+12025550143" {
		t.Fatalf("the other message's change must show: %+v", r.SMS)
	}
}

func TestFailedSMSIsACall(t *testing.T) {
	failed := record.Call{Service: "sms", Kind: record.Request, Method: "POST", Path: smsPath, Status: 400, Request: map[string]any{"To": "+15005550001"}}
	fetch := record.Call{Service: "sms", Kind: record.Request, Method: "GET", Path: "/2010-04-01/Accounts/AC1/Messages/SM1.json", Status: 200}
	r := Compare(&Side{Name: "a", Calls: []record.Call{failed, fetch}}, &Side{Name: "b"}, nil)
	if len(r.Calls) != 2 || len(r.SMS) != 0 {
		t.Fatalf("calls %+v sms %+v", r.Calls, r.SMS)
	}
}

func TestSMSMediaUrlIsAlwaysAList(t *testing.T) {
	one, two := text("+12025550142", "x"), text("+12025550142", "x")
	one.Request.(map[string]any)["MediaUrl"] = "https://x/a.png"
	two.Request.(map[string]any)["MediaUrl"] = []any{"https://x/a.png"}
	if r := Compare(&Side{Name: "a", Calls: []record.Call{one}}, &Side{Name: "b", Calls: []record.Call{two}}, nil); !r.Equal {
		t.Fatalf("%+v", r.SMS)
	}
}

func TestSMSExpectations(t *testing.T) {
	calls := []record.Call{text("+12025550142", "Booking received"), callback("sent")}
	r := Compare(&Side{Name: "a", Calls: calls}, &Side{Name: "b"}, nil)
	data := jsonBytes(t, r)
	e := expectations(t, string(data))
	res := e.Match(r, nil)
	if !res.AsExpected {
		t.Fatalf("approving a report's sms and callback findings must cover them: %+v", res)
	}
	if _, err := ParseExpectations([]byte(`{"expect":[{"section":"sms","match":{"change":"only_in_a","a":{"From":"+1"},"b":null}}]}`)); err == nil {
		t.Fatal("an sms match without To was accepted")
	}
	if _, err := ParseExpectations([]byte(`{"expect":[{"section":"sms","match":{"change":"only_in_a","a":{"To":"+12025550142","Body":"x"},"b":null}}]}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := ParseExpectations([]byte(`{"expect":[{"section":"calls","match":{"change":"only_in_a","a":{"service":"sms","kind":"webhook","method":"POST","path":"/w","request":{"MessageStatus":"sent"}},"b":null}}]}`)); err != nil {
		t.Fatal(err)
	}
}
