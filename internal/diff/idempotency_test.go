package diff

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"slices"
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
		for _, control := range []*Side{nil, a, fromBeforeKeys(a)} {
			r := Compare(a, b, control)
			out, err := json.Marshal(r)
			if err != nil || r.Equal || strings.Contains(string(out), "idempotency_key") {
				t.Fatalf("%q: %v %s", k, err, out)
			}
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

func fromBeforeKeys(s *Side) *Side {
	old := &Side{Name: s.Name}
	for _, c := range s.Calls {
		c.IdempotencyKey = ""
		old.Calls = append(old.Calls, c)
	}
	return old
}

func savedReport(t *testing.T, a, b *Side) *Expectations {
	t.Helper()
	return expectations(t, string(jsonBytes(t, Compare(a, b, nil))))
}

func TestSavedNewResourceNoticesALostIdempotencyKey(t *testing.T) {
	const yes, no = record.KeySent, record.KeyNotSent
	none, sent, lost := paidWithKeys("a"), paidWithKeys("b", yes), paidWithKeys("b", no)
	for _, c := range []struct {
		name         string
		a, saved, by *Side
		same         bool
	}{
		{"only the new version calls it, and loses the key", none, sent, lost, false},
		{"only the new version calls it, and gains a key", none, lost, sent, false},
		{"only the new version calls it, as saved", none, sent, sent, true},
		{"one more call, which loses the key", sent, paidWithKeys("b", yes, yes), paidWithKeys("b", yes, no), false},
		{"one more call, as saved", sent, paidWithKeys("b", yes, yes), paidWithKeys("b", yes, yes), true},
		{"saved before keys were recorded", none, fromBeforeKeys(sent), lost, true},
		{"one more call, saved before keys were recorded", fromBeforeKeys(sent), fromBeforeKeys(paidWithKeys("b", yes, no)), paidWithKeys("b", yes, no), true},
	} {
		a := c.a
		if c.name == "one more call, saved before keys were recorded" {
			a = sent
		}
		res := savedReport(t, c.a, c.saved).Match(Compare(a, c.by, nil), nil)
		if res.AsExpected != c.same {
			t.Errorf("%s: as expected %v, unexpected %v, unmet %v", c.name, res.AsExpected, res.Unexpected, res.Unmet)
		}
	}
}

func TestMoveToAnotherResourceSaysWhichHadAnIdempotencyKey(t *testing.T) {
	a := &Side{Name: "a", Calls: []record.Call{paid(1, "/v1/charges", record.KeySent)}}
	r := Compare(a, paidWithKeys("b", record.KeyNotSent), nil)
	got := map[string]any{}
	for _, d := range r.Calls {
		for _, item := range []map[string]any{object(d.A), object(d.B)} {
			if item != nil {
				got[item["path"].(string)] = item["idempotency_key"]
			}
		}
	}
	if len(got) != 2 || got["/v1/charges"] != record.KeySent || got["/v1/payment_intents"] != record.KeyNotSent {
		t.Fatalf("%v", got)
	}
}

func TestOldControlDoesNotHideALostIdempotencyKey(t *testing.T) {
	const yes, no = record.KeySent, record.KeyNotSent
	side := func(name, random string, keys ...string) *Side {
		s := paidWithKeys(name, keys...)
		for i := range s.Calls {
			s.Calls[i].Request = map[string]any{"amount": fmt.Sprint(100 * (i + 1)), "note": random + fmt.Sprint(i)}
		}
		return s
	}
	for _, keys := range [][]string{{yes}, {yes, no}, {yes, yes, no}} {
		a, control := side("a", "ab12", keys...), fromBeforeKeys(side("c", "ef56", keys...))
		if r := Compare(a, side("b", "cd34", keys...), control); !r.Equal {
			t.Fatalf("%v unchanged: %+v", keys, r.Calls)
		}
		lost := append([]string{no}, keys[1:]...)
		r := Compare(a, side("b", "cd34", lost...), control)
		if r.Equal || len(r.Calls) != 1 || len(r.Calls[0].Fields) != 1 || r.Calls[0].Fields[0].Path != "idempotency_key" {
			t.Fatalf("%v lost one: equal %v, %+v, noise %v", keys, r.Equal, r.Calls, r.Noise)
		}
	}
}

func TestOldRecordingAcrossVersionsDoesNotDiffer(t *testing.T) {
	side := func(name, version, key, quoted string) *Side {
		s := paidWithKeys(name, key, key)
		for i := range s.Calls {
			s.Calls[i].APIVersion = version
		}
		s.Calls[1].Status = 400
		s.Calls[1].Response = reusedKeyAnswer(quoted)
		return s
	}
	r := Compare(side("a", "1.0", "", "order-1"), side("b", "2.0", record.KeySent, "[key]"), nil)
	if out := string(jsonBytes(t, r)); !r.Equal || strings.Contains(out, "order-1") {
		t.Fatalf("%s", out)
	}
	b := side("b", "2.0", record.KeySent, "[key]")
	b.Calls[1].Request = map[string]any{"amount": "1300"}
	r = Compare(side("a", "1.0", "", "order-1"), b, nil)
	if out := string(jsonBytes(t, r)); r.Equal || strings.Contains(out, "order-1") {
		t.Fatalf("%s", out)
	}
}

func reusedKeyAnswer(quoted string) map[string]any {
	return map[string]any{"error": map[string]any{"type": "idempotency_error",
		"message": "Keys for idempotent requests can only be used with the same parameters they were first used with. Try using a key other than '" + quoted + "' if you meant to execute a different request."}}
}

func sidesSavedByTheReleaseBefore() (a, b *Side) {
	refused := paid(5, "/v1/payment_intents", record.KeySent)
	refused.Status, refused.Response = 400, reusedKeyAnswer("order-1")
	changed := paid(1, "/v1/customers", record.KeySent)
	changed.Request = map[string]any{"amount": "1300"}
	a = &Side{Name: "a", Calls: []record.Call{paid(1, "/v1/customers", record.KeySent), paid(2, "/v1/charges", record.KeySent), paid(3, "/v1/products", record.KeySent)}}
	b = &Side{Name: "b", Calls: []record.Call{changed, paid(2, "/v1/products", record.KeySent), paid(3, "/v1/products", record.KeyNotSent),
		paid(4, "/v1/payment_intents", record.KeySent), refused}}
	return a, b
}

func TestReportSavedByTheReleaseBeforeStillMatches(t *testing.T) {
	saved, err := os.ReadFile("testdata/saved_before_idempotency_keys.json")
	if err != nil {
		t.Fatal(err)
	}
	a, b := sidesSavedByTheReleaseBefore()
	r := Compare(a, b, nil)
	if res := expectations(t, string(saved)).Match(r, nil); !res.AsExpected || len(res.Expected) != 5 {
		t.Fatalf("%d expected, unexpected %v, unmet %v", len(res.Expected), res.Unexpected, res.Unmet)
	}
	b.Calls[0].IdempotencyKey = record.KeyNotSent
	if res := expectations(t, string(saved)).Match(Compare(a, b, nil), nil); res.AsExpected {
		t.Fatal("a call that was there before lost its key")
	}
	if out := string(jsonBytes(t, r)); strings.Contains(out, "order-1") {
		t.Fatalf("%s", out)
	}
}

func TestUnmetExpectationsDoNotShowAReusedKey(t *testing.T) {
	saved, err := os.ReadFile("testdata/saved_before_idempotency_keys.json")
	if err != nil {
		t.Fatal(err)
	}
	a, b := sidesSavedByTheReleaseBefore()
	b.Calls = b.Calls[:len(b.Calls)-1]
	res := expectations(t, string(saved)).Match(Compare(a, b, nil), nil)
	out := string(jsonBytes(t, res))
	if res.AsExpected || len(res.Unmet) != 1 || strings.Contains(out, "order-1") || !strings.Contains(out, "a key other than '[key]'") {
		t.Fatalf("%s", out)
	}

	a, b = paidWithKeys("a", ""), paidWithKeys("b", "")
	unchanged := Compare(a, b, nil)
	a.Calls[0].Status, a.Calls[0].Response = 400, reusedKeyAnswer("order-1")
	b.Calls[0].Status, b.Calls[0].Response = 400, map[string]any{"error": map[string]any{"type": "idempotency_error", "message": "another"}}
	before := strings.ReplaceAll(string(jsonBytes(t, Compare(a, b, nil))), "[key]", "order-1")
	if strings.Count(before, "order-1") != 2 {
		t.Fatalf("should quote the key in the call and in the field: %s", before)
	}
	res = expectations(t, before).Match(unchanged, nil)
	if out := string(jsonBytes(t, res)); len(res.Unmet) != 1 || strings.Contains(out, "order-1") || strings.Count(out, "[key]") != 2 {
		t.Fatalf("%s", out)
	}
}

func TestLostIdempotencyKeyBehindASlashTooMany(t *testing.T) {
	for _, path := range []string{"//v1/payment_intents", "///v1/payment_intents/", "/v1/payment_intents/", "//v2/core/accounts"} {
		side := func(name string, keys ...string) *Side {
			s := paidWithKeys(name, keys...)
			for i := range s.Calls {
				s.Calls[i].Path = path
			}
			return s
		}
		const yes, no = record.KeySent, record.KeyNotSent
		if r := Compare(side("a", yes, yes), side("b", yes, yes), nil); !r.Equal {
			t.Errorf("%s: %+v", path, r.Calls)
		}
		if r := Compare(side("a", yes, yes), side("b", yes, no), nil); r.Equal || len(r.Calls) != 1 {
			t.Errorf("%s: a lost key: %+v", path, r.Calls)
		}
		b := side("b", yes)
		b.Calls = append(b.Calls, paid(2, "/v1/payment_intents", no))
		if r := Compare(side("a", yes), b, nil); strings.Contains(path, "v1") && !strings.Contains(string(jsonBytes(t, r)), record.KeyNotSent) {
			t.Errorf("%s isn't the same resource as without the slash: %+v", path, r.Calls)
		}
	}
}

func TestLostIdempotencyKeyBehindARandomID(t *testing.T) {
	side := func(name, id, key string) *Side {
		return &Side{Name: name, Calls: []record.Call{paid(1, "/v1/products/"+id, key)}}
	}
	a, c := side("a", "prod_Qa81xZ03kdLp77", record.KeySent), side("c", "prod_Mw29vT64hsRb15", record.KeySent)
	if r := Compare(a, side("b", "prod_Yk50nC98gfWe42", record.KeySent), c); !r.Equal {
		t.Fatalf("only the id changed: %+v", r.Calls)
	}
	if r := Compare(a, side("b", "prod_Yk50nC98gfWe42", record.KeyNotSent), c); r.Equal {
		t.Fatal("the key was lost")
	}
}

func TestKeyQuotedByAnOldControlHidesNothing(t *testing.T) {
	refused := func(name string, notes, quoted [2]string) *Side {
		s := paidWithKeys(name, record.KeySent, record.KeySent)
		for i := range s.Calls {
			s.Calls[i].Status = 400
			s.Calls[i].Request = map[string]any{"amount": fmt.Sprint(i), "note": notes[i]}
			s.Calls[i].Response = reusedKeyAnswer(quoted[i])
		}
		return s
	}
	hidden := [2]string{"[key]", "[key]"}
	a, b := refused("a", [2]string{"2", "1"}, hidden), refused("b", [2]string{"0", "1"}, hidden)
	for _, quoted := range [][2]string{hidden, {"[key]", "order-1"}} {
		if r := Compare(a, b, refused("c", [2]string{"1", "2"}, quoted)); r.Equal {
			t.Errorf("control quoting %v: a changed note went unnoticed, noise %v", quoted, r.Noise)
		}
	}
}

func TestHandWrittenRulesCanRequireAnIdempotencyKey(t *testing.T) {
	rule := func(call, key string) string {
		return fmt.Sprintf(`{"expect":[{"section":"calls","match":{"change":"only_in_b","a":null,"b":{"service":"stripe","kind":"request",%s,"idempotency_key":%s}}}]}`, call, key)
	}
	const pay = `"method":"POST","path":"/v1/payment_intents"`
	for _, want := range []string{record.KeySent, record.KeyNotSent} {
		e := expectations(t, rule(pay, fmt.Sprintf("%q", want)))
		for _, got := range []string{record.KeySent, record.KeyNotSent} {
			if res := e.Match(Compare(paidWithKeys("a"), paidWithKeys("b", got), nil), nil); res.AsExpected != (want == got) {
				t.Errorf("requires %q, was %q: %+v", want, got, res)
			}
		}
	}
	for _, bad := range []string{rule(pay, `"order-1"`), rule(pay, `""`), rule(pay, "null"), rule(pay, "true"),
		rule(`"method":"GET","path":"/v1/payment_intents"`, `"sent"`), rule(`"method":"DELETE","path":"/v1/customers/cus_1"`, `"sent"`),
		strings.Replace(rule(pay, `"sent"`), `"stripe"`, `"paypal"`, 1)} {
		if _, err := ParseExpectations([]byte(bad)); err == nil || !strings.Contains(err.Error(), "idempotency_key") {
			t.Errorf("%s: %v", bad, err)
		}
	}
	unnamed := strings.Replace(rule(pay, `"sent"`), `"service":"stripe","kind":"request",`, "", 1)
	if _, err := ParseExpectations([]byte(unnamed)); err == nil || !strings.Contains(err.Error(), "needs service and kind") {
		t.Errorf("a rule without service and kind should say what it lacks: %v", err)
	}
}

func TestStripePathWithoutAResourceIsCompared(t *testing.T) {
	for _, path := range []string{"/v1", "/v1/", "/v2", "/", ""} {
		a, b := paidWithKeys("a", record.KeySent, ""), paidWithKeys("b", record.KeyNotSent, "")
		a.Calls[1].Path, b.Calls[1].Path = path, path
		if r := Compare(a, b, a); len(r.Calls) != 1 || len(r.Calls[0].Fields) != 1 || r.Calls[0].Fields[0].Path != keyField {
			t.Errorf("%q: %s", path, jsonBytes(t, r))
		}
		b.Calls[1].Status = 404
		if r := Compare(b, a, nil); len(r.Calls) != 2 {
			t.Errorf("%q: %s", path, jsonBytes(t, r))
		}
	}
}

func TestNewCallStatesItsKeyAgainstAnOldRecording(t *testing.T) {
	const yes, no = record.KeySent, record.KeyNotSent
	side := func(name string, keys ...string) *Side {
		s := paidWithKeys(name, keys...)
		for i := range s.Calls {
			s.Calls[i].Request = map[string]any{"amount": fmt.Sprint(100 * (i + 1))}
			s.Calls[i].Response = map[string]any{"id": fmt.Sprint(name, i)}
		}
		return s
	}
	twice := func(name string, keys ...string) *Side {
		s := side(name, keys...)
		for i := range s.Calls {
			s.Calls[i].Request = map[string]any{"amount": "100"}
		}
		return s
	}
	for _, c := range []struct {
		name            string
		base, saved, by *Side
		same            bool
	}{
		{"the added call loses its key", side("x", no), side("x", no, yes), side("x", no, no), false},
		{"the added call loses its key, the other has one", side("x", yes), side("x", yes, yes), side("x", yes, no), false},
		{"the added call gains a key", side("x", yes), side("x", yes, no), side("x", yes, yes), false},
		{"unchanged, one key", side("x", no), side("x", no, yes), side("x", no, yes), true},
		{"unchanged, both keys", side("x", yes), side("x", yes, yes), side("x", yes, yes), true},
		{"unchanged, the same request with and without a key", twice("x", no), twice("x", no, yes), twice("x", no, yes), true},
	} {
		if res := savedReport(t, c.base, c.saved).Match(Compare(fromBeforeKeys(c.base), c.by, nil), nil); res.AsExpected != c.same {
			t.Errorf("%s: unexpected %v, unmet %v", c.name, res.Unexpected, res.Unmet)
		}
	}
	r := Compare(fromBeforeKeys(side("x", yes)), side("x", no, yes), nil)
	if len(r.Calls) != 1 || object(r.Calls[0].B)[keyField] != yes {
		t.Fatalf("only the added call differs, and says its key: %+v", r.Calls)
	}
	gone := Compare(side("x", yes, no), fromBeforeKeys(side("x", yes)), nil)
	if len(gone.Calls) != 1 || object(gone.Calls[0].A)[keyField] != no {
		t.Fatalf("a call that is gone says its key too: %+v", gone.Calls)
	}
}

func TestControlKeysChangeNothingElse(t *testing.T) {
	const yes, no = record.KeySent, record.KeyNotSent
	side := func(name string, notes []string, keys ...string) *Side {
		s := paidWithKeys(name, keys...)
		for i := range s.Calls {
			s.Calls[i].Request = map[string]any{"amount": fmt.Sprint(100 * i), "note": notes[i]}
		}
		return s
	}
	for _, key := range []string{yes, no} {
		for _, notes := range [][]string{{"x", "y", "z"}, {"x", "y", "changed"}} {
			for _, controlKeys := range [][]string{{yes, no, yes}, {no, yes, no}, {no, no, yes}} {
				a, b := side("a", []string{"x", "y", "z"}, key, key, key), side("b", notes, key, key, key)
				control := side("c", []string{"other", "y", "z"}, controlKeys...)
				got := string(jsonBytes(t, Compare(a, b, control)))
				if want := string(jsonBytes(t, Compare(fromBeforeKeys(a), fromBeforeKeys(b), fromBeforeKeys(control)))); got != want {
					t.Fatalf("%s, control %v:\n%s\nwithout any keys:\n%s", key, controlKeys, got, want)
				}
			}
		}
	}
}

func TestSavedKeyStillMatchesWhereTheRecordingIsOld(t *testing.T) {
	const yes, no = record.KeySent, record.KeyNotSent
	gone, added := paidWithKeys("a", yes), paidWithKeys("b", yes)
	none := paidWithKeys("none")
	for _, c := range []struct {
		name                       string
		savedA, savedB, nowA, nowB *Side
		stated                     any
		same                       bool
	}{
		{"a gone call, its recording is old", gone, none, fromBeforeKeys(gone), none, nil, true},
		{"a new call, its recording is old", none, added, none, fromBeforeKeys(added), nil, true},
		{"a new call that keeps its key, the base is old", paidWithKeys("a", yes), paidWithKeys("b", yes, yes), fromBeforeKeys(gone), paidWithKeys("b", yes, yes), yes, true},
		{"a new call that lost its key, the base is old", paidWithKeys("a", yes), paidWithKeys("b", yes, yes), fromBeforeKeys(gone), paidWithKeys("b", no, no), no, false},
	} {
		now := Compare(c.nowA, c.nowB, nil)
		if len(now.Calls) != 1 {
			t.Fatalf("%s: %+v", c.name, now.Calls)
		}
		item := object(now.Calls[0].A)
		if item == nil {
			item = object(now.Calls[0].B)
		}
		if item[keyField] != c.stated {
			t.Errorf("%s: states %v, want %v", c.name, item[keyField], c.stated)
		}
		if res := savedReport(t, c.savedA, c.savedB).Match(now, nil); res.AsExpected != c.same {
			t.Errorf("%s: unexpected %v, unmet %v", c.name, res.Unexpected, res.Unmet)
		}
	}
}

func TestReusedIdempotencyKeyIsNotShownOnAnyPath(t *testing.T) {
	side := func(name, quoted string) *Side {
		s := paidWithKeys(name, "")
		s.Calls[0].Path, s.Calls[0].Status, s.Calls[0].Response = "/charges", 400, reusedKeyAnswer(quoted)
		return s
	}
	for _, control := range []*Side{nil, side("c", "order-1"), side("c", "[key]")} {
		if r := Compare(side("a", "order-1"), side("b", "[key]"), control); !r.Equal {
			t.Fatalf("%s", jsonBytes(t, r))
		}
	}
	added := Compare(paidWithKeys("a"), side("b", "order-1"), nil)
	now := string(jsonBytes(t, added))
	if strings.Contains(now, "order-1") {
		t.Fatalf("%s", now)
	}
	if res := expectations(t, strings.ReplaceAll(now, "[key]", "order-1")).Match(added, nil); !res.AsExpected {
		t.Fatalf("saved before keys were hidden: %+v", res)
	}
}

func TestControlKeysDoNotHideAChangedAmount(t *testing.T) {
	const yes, no = record.KeySent, record.KeyNotSent
	paying := func(name string, amounts []int, keys ...string) *Side {
		s := paidWithKeys(name, keys...)
		for i := range s.Calls {
			s.Calls[i].Request = map[string]any{"amount": fmt.Sprint(amounts[i])}
			s.Calls[i].Response = map[string]any{"object": "x"}
		}
		return s
	}
	a, b := paying("a", []int{200, 100, 100}, yes, no, no), paying("b", []int{100, 100, 100}, yes, no, no)
	for _, control := range [][]string{{yes, no, no}, {no, yes, no}, {no, no, yes}, {no, no, no}, {"", "", ""}} {
		if r := Compare(a, b, paying("c", []int{200, 100, 100}, control...)); r.Equal || len(r.Noise) > 0 {
			t.Fatalf("control %v hides the amount: %s", control, jsonBytes(t, r))
		}
	}
}

func TestKeysOnlyEverAddDifferences(t *testing.T) {
	r := rand.New(rand.NewSource(121))
	resources := []string{"/v1/payment_intents", "/v1/payment_intents", "/v1/refunds"}
	key := func(old bool) string {
		if old {
			return ""
		}
		return []string{record.KeySent, record.KeyNotSent}[r.Intn(2)]
	}
	different, mixed := 0, 0
	for round := range 4000 {
		var sides [3]*Side
		n, oldSide := 1+r.Intn(5), r.Intn(9)
		follow := r.Intn(2) == 0
		for s, name := range []string{"a", "b", "c"} {
			sides[s] = &Side{Name: name}
			for i := range n {
				c := paid(i+1, resources[r.Intn(len(resources))], key(s == oldSide))
				c.Request = map[string]any{"amount": fmt.Sprint(100 * (1 + r.Intn(2)))}
				c.Response = map[string]any{"object": "x"}
				if s > 0 && r.Intn(4) > 0 {
					first := sides[0].Calls[i]
					c.Path, c.Request = first.Path, first.Request
				}
				if s == 1 && follow {
					c.IdempotencyKey = sides[0].Calls[i].IdempotencyKey
				}
				sides[s].Calls = append(sides[s].Calls, c)
			}
		}
		with := Compare(sides[0], sides[1], sides[2])
		without := Compare(fromBeforeKeys(sides[0]), fromBeforeKeys(sides[1]), fromBeforeKeys(sides[2]))
		if !slices.Equal(with.Noise, without.Noise) || !slices.Equal(with.Warnings, without.Warnings) {
			t.Fatalf("round %d: keys change what is noise: %v, without keys %v\n%s", round, with.Noise, without.Noise, jsonBytes(t, sides))
		}
		if with.Equal && !without.Equal || follow && with.Equal != without.Equal {
			t.Fatalf("round %d: same with keys %v, without keys %v\n%s", round, with.Equal, without.Equal, jsonBytes(t, sides))
		}
		if !without.Equal {
			different++
		}
		sent, notSent := false, false
		for _, c := range sides[0].Calls {
			if c.Path == resources[0] {
				sent, notSent = sent || c.IdempotencyKey == record.KeySent, notSent || c.IdempotencyKey == record.KeyNotSent
			}
		}
		if follow && sent && notSent && !without.Equal {
			mixed++
		}
	}
	if different < 1000 || mixed < 200 {
		t.Fatalf("%d different, %d of them on a resource called with and without a key on both sides: these rounds show too little", different, mixed)
	}
}

func TestKeysDoNotCountInWhichControlCallIsTheSame(t *testing.T) {
	numbered := func(name string, n, from int) *Side {
		s := paidWithKeys(name, record.KeySent, record.KeyNotSent)
		request := map[string]any{}
		for i := range n {
			request[fmt.Sprintf("n%d", i)] = from + i
		}
		s.Calls[1].Request, s.Calls[1].Response = request, nil
		return s
	}
	const most = 14
	learned := 0
	for n := 1; n <= most; n++ {
		a, b, c := numbered("a", n, 0), numbered("b", n, 100), numbered("c", n, 200)
		with, without := Compare(a, b, c), Compare(fromBeforeKeys(a), fromBeforeKeys(b), fromBeforeKeys(c))
		if !slices.Equal(with.Noise, without.Noise) || !slices.Equal(with.Warnings, without.Warnings) || with.Equal != without.Equal {
			t.Fatalf("%d numbers: noise %v and equal %v, without keys %v and %v", n, with.Noise, with.Equal, without.Noise, without.Equal)
		}
		if len(with.Noise) > 0 {
			learned++
		}
	}
	if learned == 0 || learned == most {
		t.Fatalf("noise was learned from %d of %d calls: none of them is on the border of being the same call", learned, most)
	}
}

func TestRemovedCallStatesItsKeyWhereNoiseIsMasked(t *testing.T) {
	const yes, no = record.KeySent, record.KeyNotSent
	side := func(name, key, description string) *Side {
		s := paidWithKeys(name, yes, key)
		s.Calls[1].Request = map[string]any{"amount": "200", "description": description}
		return s
	}
	old := fromBeforeKeys(paidWithKeys("b", yes))
	before := Compare(side("a", yes, "x"), old, side("c", yes, "z"))
	if len(before.Calls) != 1 || object(before.Calls[0].A)[keyField] != yes || object(object(before.Calls[0].A)["request"])["description"] != noiseValue {
		t.Fatalf("the removed call: %s", jsonBytes(t, before))
	}
	saved := expectations(t, string(jsonBytes(t, before)))
	if !saved.Match(before, nil).AsExpected || saved.Match(Compare(side("a", no, "x"), old, side("c", no, "z")), nil).AsExpected {
		t.Fatal("the removed call lost its key and is still as expected")
	}
}

func TestUnmetExpectationsHideAReusedKeyInTheLinesOfAChange(t *testing.T) {
	const quoted = "order-1-secret"
	side := func(name string, answer map[string]any) *Side {
		s := paidWithKeys(name, record.KeySent)
		s.Calls[0].Path, s.Calls[0].Status, s.Calls[0].Response = "/v1/products/x\ny", 400, answer
		return s
	}
	message := "Keys for idempotent requests can only be used for the same endpoint they were first used for ('POST /v1/customers' vs 'POST /v1/products/x\ny'). Try using a key other than '[key]' if you meant to execute a different request."
	reused := side("a", map[string]any{"error": map[string]any{"type": "idempotency_error", "message": message}})
	missing := side("b", map[string]any{"error": map[string]any{"type": "idempotency_error", "message": "No such product"}})
	report := string(jsonBytes(t, Compare(reused, missing, nil)))
	if !strings.Contains(report, `"text":`) {
		t.Fatalf("no line diff: %s", report)
	}
	unmet := expectations(t, strings.ReplaceAll(report, "[key]", quoted)).Match(Compare(reused, reused, nil), nil)
	if shown := string(jsonBytes(t, unmet)); len(unmet.Unmet) != 1 || strings.Contains(shown, quoted) || strings.Count(shown, "[key]") < 2 {
		t.Fatalf("%s", shown)
	}
}

func TestLostIdempotencyKeyBesideCallsOfOtherKinds(t *testing.T) {
	const yes, no = record.KeySent, record.KeyNotSent
	side := func(name string, keys ...string) *Side {
		s := paidWithKeys(name, keys...)
		for i := range s.Calls {
			s.Calls[i].Request = map[string]any{"amount": fmt.Sprint(100 * (i + 1))}
		}
		others := []record.Call{
			{Service: "app", Kind: "response", Method: "POST", Path: "/pay", Status: 200},
			{Service: "blocked", Kind: record.Request, Method: "GET", Host: "api.example.com", Path: "/rates"},
		}
		s.Calls = append(others, s.Calls...)
		return s
	}
	a, b := side("a", yes, no, no), side("b", no, no, no)
	for _, control := range []*Side{nil, side("c", no, no, yes)} {
		r := Compare(a, b, control)
		if len(r.Calls) != 1 || len(r.Calls[0].Fields) != 1 || r.Calls[0].Fields[0].Path != keyField || r.Calls[0].Fields[0].A != yes ||
			object(object(r.Calls[0].A)["request"])["amount"] != "100" {
			t.Fatalf("%s", jsonBytes(t, r))
		}
	}
	if SidesEqual(a, b) || !SidesEqual(a, side("b", yes, no, no)) {
		t.Fatal("the quick check must see the lost key, and nothing else")
	}
}

func TestTheSameRequestSentBothWaysStatesNoKeyAgainstAnOldRecording(t *testing.T) {
	const yes, no = record.KeySent, record.KeyNotSent
	for _, keys := range [][]string{{no, yes}, {yes, no}, {yes, no, yes}, {no, yes, no}, {yes, yes, no}, {no, yes, yes}, {yes, yes}, {no, no, no}} {
		var want any
		if !slices.Contains(keys, yes) {
			want = no
		} else if !slices.Contains(keys, no) {
			want = yes
		}
		old, now := paidWithKeys("x", ""), paidWithKeys("y", keys...)
		for change, r := range map[string]*Report{"only_in_b": Compare(old, now, nil), "only_in_a": Compare(now, old, nil)} {
			if len(r.Calls) != len(keys)-1 {
				t.Fatalf("%v: %s", keys, jsonBytes(t, r))
			}
			for _, d := range r.Calls {
				item := object(d.B)
				if change == "only_in_a" {
					item = object(d.A)
				}
				if d.Change != change || item[keyField] != want {
					t.Fatalf("%v, %s: want key %v: %s", keys, change, want, jsonBytes(t, d))
				}
			}
		}
	}
}
