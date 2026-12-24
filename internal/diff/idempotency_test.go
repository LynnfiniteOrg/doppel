package diff

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

func paid(seq int, path, key string) record.Call {
	return record.Call{Seq: seq, Service: "stripe", Kind: record.Request, Method: "POST", Path: path, Status: 200,
		Request: map[string]any{"amount": "1200"}, Response: map[string]any{"object": "x"}, IdempotencyKey: key}
}

func paidWithKeys(name string, keys ...string) *Side {
	s := &Side{Name: name}
	for i, k := range keys {
		s.Calls = append(s.Calls, paid(i+1, "/v1/payment_intents", k))
	}
	return s
}

func TestLostIdempotencyKeyIsADifference(t *testing.T) {
	const yes, no = record.KeySent, record.KeyNotSent
	for _, c := range []struct {
		name string
		a, b *Side
		same bool
	}{
		{"lost", paidWithKeys("a", yes), paidWithKeys("b", no), false},
		{"added", paidWithKeys("a", no), paidWithKeys("b", yes), false},
		{"one of two lost", paidWithKeys("a", yes, yes), paidWithKeys("b", yes, no), false},
		{"always sent", paidWithKeys("a", yes, yes), paidWithKeys("b", yes, yes), true},
		{"never sent", paidWithKeys("a", no, no), paidWithKeys("b", no, no), true},
		{"sent sometimes", paidWithKeys("a", yes, no), paidWithKeys("b", yes, no), true},
		{"a retry with the same key", paidWithKeys("a", yes, yes, yes), paidWithKeys("b", yes, yes, yes), true},
		{"old recording, sent since", paidWithKeys("a", ""), paidWithKeys("b", yes), true},
		{"old recording, not sent since", paidWithKeys("a", "", ""), paidWithKeys("b", no, yes), true},
		{"against an old recording", paidWithKeys("a", no), paidWithKeys("b", ""), true},
		{"two old recordings", paidWithKeys("a", ""), paidWithKeys("b", ""), true},
	} {
		for _, control := range []*Side{nil, {Name: "c", Calls: c.a.Calls}} {
			r := Compare(c.a, c.b, control)
			if r.Equal != c.same || SidesEqual(c.a, c.b) != c.same {
				t.Errorf("%s, control %v: equal %v, %v, calls %+v", c.name, control != nil, r.Equal, SidesEqual(c.a, c.b), r.Calls)
			}
			if c.same {
				continue
			}
			if len(r.Calls) != 1 || len(r.Calls[0].Fields) != 1 || r.Calls[0].Fields[0].Path != "idempotency_key" {
				t.Errorf("%s, control %v: %+v", c.name, control != nil, r.Calls)
			}
		}
	}
}

func TestIdempotencyKeyIsComparedPerResource(t *testing.T) {
	side := func(name, refund, pay string) *Side {
		return &Side{Name: name, Calls: []record.Call{paid(1, "/v1/refunds", refund), paid(2, "/v1/payment_intents", pay), paid(3, "/v1/payment_intents/pi_1/confirm", record.KeySent)}}
	}
	a, b := side("a", record.KeySent, record.KeySent), side("b", record.KeySent, record.KeyNotSent)
	r := Compare(a, b, nil)
	if r.Equal || len(r.Calls) != 1 {
		t.Fatalf("%+v", r.Calls)
	}
	a, b = paidWithKeys("a", record.KeySent), paidWithKeys("b", record.KeyNotSent)
	a.Calls[0].Path, b.Calls[0].Path = "/v1/products/plus", "/v1/products/pro"
	if r := Compare(a, b, nil); r.Calls[0].A.(map[string]any)["idempotency_key"] != record.KeySent {
		t.Fatalf("%+v", r.Calls)
	}
	a, b = side("a", "", record.KeySent), side("b", record.KeySent, record.KeyNotSent)
	if r := Compare(a, b, nil); r.Equal || len(r.Calls) != 1 {
		t.Fatalf("%+v", r.Calls)
	}
}

func TestReportsLeaveOutIdempotencyKeysThatSayNothing(t *testing.T) {
	for _, k := range []string{record.KeySent, record.KeyNotSent, ""} {
		a, b := paidWithKeys("a", k, k), paidWithKeys("b", k, k)
		b.Calls[1].Request = map[string]any{"amount": "1300"}
		r := Compare(a, b, nil)
		out, err := json.Marshal(r)
		if err != nil || r.Equal || strings.Contains(string(out), "idempotency_key") {
			t.Fatalf("%q: %v %s", k, err, out)
		}
	}
}

func TestComparingLeavesTheRecordingAlone(t *testing.T) {
	a, b := paidWithKeys("a", ""), paidWithKeys("b", record.KeySent)
	Compare(a, b, nil)
	if b.Calls[0].IdempotencyKey != record.KeySent {
		t.Fatal("changed the calls it was given")
	}
}

func TestLostIdempotencyKeyAcrossVersions(t *testing.T) {
	side := func(name, version, key string) *Side {
		s := paidWithKeys(name, key)
		s.Calls[0].APIVersion = version
		if version == "1.0" {
			s.Calls[0].Response, s.Calls[0].Newest = map[string]any{"old": "x"}, map[string]any{"object": "x"}
		}
		return s
	}
	if r := Compare(side("a", "1.0", record.KeySent), side("b", "2.0", record.KeySent), nil); !r.Equal {
		t.Fatalf("an upgrade alone: %+v", r.Calls)
	}
	r := Compare(side("a", "1.0", record.KeySent), side("b", "2.0", record.KeyNotSent), nil)
	if r.Equal || len(r.Calls) != 1 || len(r.Calls[0].Fields) != 1 || r.Calls[0].Fields[0].Path != "idempotency_key" {
		t.Fatalf("%+v", r.Calls)
	}
}

func TestReusedIdempotencyKeyIsNotShown(t *testing.T) {
	side := func(name, shown string) *Side {
		s := paidWithKeys(name, record.KeySent)
		s.Calls[0].Status = 400
		s.Calls[0].Response = map[string]any{"error": map[string]any{"type": "idempotency_error",
			"message": "Keys for idempotent requests can only be used with the same parameters they were first used with. Try using a key other than '" + shown + "' if you meant to execute a different request."}}
		return s
	}
	if r := Compare(side("a", "order-1"), side("b", "[key]"), nil); !r.Equal {
		t.Fatalf("%+v", r.Calls)
	}
}

func TestSavedReportsStillMatchAroundIdempotencyKeys(t *testing.T) {
	compare := func(key string) *Report {
		a, b := paidWithKeys("a", key, key), paidWithKeys("b", key, key)
		b.Calls[1].Request = map[string]any{"amount": "1300"}
		return Compare(a, b, nil)
	}
	saved, err := json.Marshal(compare(""))
	if err != nil {
		t.Fatal(err)
	}
	e, err := ParseExpectations(saved)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{record.KeySent, record.KeyNotSent} {
		if res := e.Match(compare(key), nil); !res.AsExpected {
			t.Fatalf("%s: %+v", key, res)
		}
	}
}
