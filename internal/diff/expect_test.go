package diff

import (
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/record"
	"github.com/LynnfiniteOrg/doppel/internal/state"
)

func expectations(t *testing.T, data string) *Expectations {
	t.Helper()
	e, err := ParseExpectations([]byte(data))
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestSavedExpectationsAreExact(t *testing.T) {
	data, err := os.ReadFile("../cli/testdata/refund.json")
	if err != nil {
		t.Fatal(err)
	}
	e := expectations(t, string(data))
	var r Report
	if err := expectDecode(data, &r); err != nil {
		t.Fatal(err)
	}
	if result := e.Match(&r, nil); !result.AsExpected || len(result.Expected) != 3 {
		t.Fatalf("%+v", result)
	}
	r.Calls[0].A.(map[string]any)["request"].(map[string]any)["payment_intent"] = "another-payment"
	result := e.Match(&r, nil)
	if result.AsExpected || len(result.Unexpected) != 1 || len(result.Unmet) != 1 || len(result.Expected) != 2 {
		t.Fatalf("%+v", result)
	}

	if r.Equal || len(r.Calls) != 2 {
		t.Fatal("matching modified original diff")
	}
}

func TestIndexedRulesPreserveScenarioOrderAmbiguityAndOwnership(t *testing.T) {
	price := &ChangeView{Kind: "update", Columns: map[string]FromTo{"price": {From: 10, To: 11}}}
	const hash = "0000000000000000000000000000000000000000000000000000000000000000"
	r := &Report{
		Database: []RowDiff{
			{Table: "products", Key: map[string]any{"id": n("9007199254740992"), "region": "uk"}, B: price},
			{Table: "products", Key: map[string]any{"id": n("9007199254740993"), "region": "uk"}, B: price},
		},
		Files: []FileDiff{{Path: "rate", B: &FileView{Change: "added", Size: 4, SHA256: hash}}},
	}
	const match = `"section":"database","match":{"table":"products","key":{"region":"uk","id":9007199254740993},"column":"price","a":null,"b":{"from":10,"to":11}}`
	e := expectations(t, `{"expect":[
		{"id":"ambiguous",`+match+`},
		{"id":"scoped","scenario":"second",`+match+`},
		{"id":"duplicate","scenario":"second",`+match+`},
		{"id":"files","count":2,"section":"files","match":{"path":"rate","a":null,"b":{"change":"added","size":4,"sha256":"`+hash+`"}}}
	]}`)
	result, parts := e.MatchScenarios([]ScenarioReport{{Name: "first", Report: r}, {Name: "second", Report: r}})
	if len(result.Expected) != 3 || result.Expected[0].Expectation != "scoped" ||
		result.Expected[1].Scenario != "first" || result.Expected[2].Scenario != "second" ||
		len(parts[0].Unexpected) != 2 || len(parts[1].Unexpected) != 1 ||
		canonical(parts[1].Unexpected[0].Difference["key"]) != `{"id":9007199254740992,"region":"uk"}` {
		t.Fatalf("wrong matches or order: %+v", result)
	}
	if len(result.Unmet) != 2 || !strings.Contains(result.Unmet[0].Reason, "ambiguous") ||
		!strings.Contains(result.Unmet[1].Reason, "scoped") {
		t.Fatalf("wrong unmet reasons: %+v", result.Unmet)
	}
}

func TestDatabaseExpectationsStayOnOneRowAndColumn(t *testing.T) {
	e := expectations(t, `{"expect":[{"id":"slot","section":"database","match":{"table":"slots","key":{"id":1},"column":"status","a":null,"b":{"from":"open","to":"booked"}}}]}`)
	status := FromTo{From: "open", To: "booked"}
	r := &Report{Database: []RowDiff{
		{Table: "slots", Key: map[string]any{"id": n("1")}, B: &ChangeView{Kind: "update", Columns: map[string]FromTo{"status": status, "price": {From: 10, To: 20}}}},
		{Table: "slots", Key: map[string]any{"id": n("2")}, B: &ChangeView{Kind: "update", Columns: map[string]FromTo{"status": status}}},
	}}
	res := e.Match(r, nil)
	if len(res.Expected) != 1 || len(res.Unexpected) != 2 || len(res.Unmet) != 0 {
		t.Fatalf("%+v", res)
	}
	for _, f := range res.Unexpected {
		if canonical(f.Difference["key"]) == `{"id":1}` && f.Difference["column"] == "status" {
			t.Fatal("approved column remained unexpected")
		}
	}

	r.Database[0].Key["tenant"] = "another"
	if res := e.Match(r, nil); len(res.Expected) != 0 || len(res.Unmet) != 1 {
		t.Fatalf("%+v", res)
	}
}

func TestHandwrittenExpectations(t *testing.T) {
	for _, tc := range []struct {
		name, rule string
		report     Report
		scenario   *Finding
	}{
		{"insert", `{"section":"database","match":{"table":"users","key":{"id":3},"a":null,"b":{"kind":"insert","row":{"id":3,"name":"new"}}}}`, Report{Database: []RowDiff{{Table: "users", Key: map[string]any{"id": 3}, B: &ChangeView{Kind: "insert", Row: map[string]any{"id": 3, "name": "new"}}}}}, nil},
		{"setup", `{"section":"setup","match":{"table":"users","a":null,"b":{"columns_added":["name"]}}}`, Report{Setup: []SetupDiff{{Table: "users", B: &SetupSummary{ColumnsAdded: []string{"name"}}}}}, nil},
		{"call", `{"section":"calls","match":{"change":"only_in_a","a":{"service":"stripe","kind":"request","method":"POST","path":"/v1/refunds","request":{"payment_intent":"pi_1"}},"b":null}}`, Report{Calls: []ItemDiff{{Change: "only_in_a", A: map[string]any{"service": "stripe", "kind": "request", "method": "POST", "path": "/v1/refunds", "request": map[string]any{"payment_intent": "pi_1"}, "status": 200}}}}, nil},
		{"email", `{"section":"emails","match":{"change":"only_in_b","a":null,"b":{"to":["a@example.test"],"subject":"Hello"}}}`, Report{Emails: []ItemDiff{{Change: "only_in_b", B: map[string]any{"to": []string{"a@example.test"}, "subject": "Hello", "text": "body"}}}}, nil},
		{"response", `{"section":"responses","match":{"change":"changed","a":{"method":"GET","path":"/users/1"},"b":{"method":"GET","path":"/users/1"},"fields":[{"path":"response.name","a":"old","b":"new"}]}}`, Report{Responses: []ItemDiff{{Change: "changed", A: map[string]any{"method": "GET", "path": "/users/1"}, B: map[string]any{"method": "GET", "path": "/users/1"}, Fields: []Field{{Path: "response.name", A: "old", B: "new"}}}}}, nil},
		{"blocked", `{"section":"blocked","match":{"change":"only_in_b","a":null,"b":{"method":"CONNECT","host":"example.test:443"}}}`, Report{Blocked: []ItemDiff{{Change: "only_in_b", B: map[string]any{"method": "CONNECT", "host": "example.test:443"}}}}, nil},
		{"scenario", `{"section":"scenario","match":{"a":{"ok":true,"exit_code":0},"b":{"ok":false,"exit_code":3}}}`, Report{}, ScenarioDifference(true, 0, false, 3)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := expectations(t, `{"expect":[`+tc.rule+`]}`)
			res := e.Match(&tc.report, tc.scenario)
			if !res.AsExpected || len(res.Expected) != 1 {
				t.Fatalf("%+v", res)
			}
			if res := e.Match(&Report{}, nil); res.AsExpected || len(res.Unmet) != 1 {
				t.Fatalf("missing change: %+v", res)
			}
		})
	}
}

func TestItemExpectationsStayOnOneThing(t *testing.T) {
	refund := func(pi string) map[string]any {
		return map[string]any{"service": "stripe", "kind": "request", "method": "POST", "path": "/v1/refunds", "status": n("200"), "request": map[string]any{"payment_intent": pi}}
	}
	email := func(text string) map[string]any {
		return map[string]any{"to": []any{"sam@example.test"}, "subject": "hello", "text": text}
	}
	slots := func(limit string) map[string]any {
		return map[string]any{"method": "GET", "path": "/slots", "status": n("200"), "query": map[string]any{"limit": []any{limit}}}
	}
	blocked := func(path string) map[string]any {
		return map[string]any{"method": "POST", "host": "api.example.test:80", "path": path, "status": n("403")}
	}
	for _, tc := range []struct {
		section      string
		one, two     map[string]any
		loose, exact string
	}{
		{"calls", refund("pi_1"), refund("pi_2"),
			`{"service":"stripe","kind":"request","method":"POST","path":"/v1/refunds"}`,
			`{"service":"stripe","kind":"request","method":"POST","path":"/v1/refunds","request":{"payment_intent":"pi_1"}}`},
		{"emails", email("one"), email("two"),
			`{"to":["sam@example.test"],"subject":"hello"}`,
			`{"to":["sam@example.test"],"subject":"hello","text":"one"}`},
		{"responses", slots("5"), slots("10"),
			`{"method":"GET","path":"/slots"}`,
			`{"method":"GET","path":"/slots","query":{"limit":["5"]}}`},
		{"blocked", blocked("/events"), blocked("/users"),
			`{"method":"POST","host":"api.example.test:80"}`,
			`{"method":"POST","host":"api.example.test:80","path":"/events"}`},
	} {
		t.Run(tc.section, func(t *testing.T) {
			items := []ItemDiff{{Change: "only_in_a", A: tc.one}, {Change: "only_in_a", A: tc.two}}
			r := &Report{}
			switch tc.section {
			case "calls":
				r.Calls = items
			case "emails":
				r.Emails = items
			case "responses":
				r.Responses = items
			case "blocked":
				r.Blocked = items
			}
			rule := func(side string) string {
				return `{"expect":[{"section":"` + tc.section + `","match":{"change":"only_in_a","a":` + side + `,"b":null}}]}`
			}
			res := expectations(t, rule(tc.loose)).Match(r, nil)
			if len(res.Expected) != 0 || len(res.Unexpected) != 2 || len(res.Unmet) != 1 || !strings.Contains(res.Unmet[0].Reason, "ambiguous") {
				t.Fatalf("a rule fitting two different items approved one of them: %+v", res)
			}
			res = expectations(t, rule(tc.exact)).Match(r, nil)
			if len(res.Expected) != 1 || len(res.Unexpected) != 1 || len(res.Unmet) != 0 || canonical(res.Unexpected[0].Difference["a"]) != canonical(jsonObject(tc.two)) {
				t.Fatalf("the rule for one item covered the other: %+v", res)
			}
		})
	}
}

func TestSetupExpectationsStayOnOneTable(t *testing.T) {
	r := &Report{Setup: []SetupDiff{
		{Table: "users", B: &SetupSummary{ColumnsAdded: []string{"plan"}, Updated: 3}},
		{Table: "posts", B: &SetupSummary{TableAdded: true}},
	}}
	rule := func(summary string) string {
		return `{"expect":[{"section":"setup","match":{"table":"users","a":null,"b":` + summary + `}}]}`
	}
	res := expectations(t, rule(`{"columns_added":["plan"],"updated":3}`)).Match(r, nil)
	if len(res.Expected) != 1 || len(res.Unexpected) != 1 || res.Unexpected[0].Difference["table"] != "posts" {
		t.Fatalf("the users migration rule covered posts: %+v", res)
	}
	if res := expectations(t, rule(`{"columns_added":["plan"]}`)).Match(r, nil); len(res.Expected) != 0 || len(res.Unmet) != 1 {
		t.Fatalf("a summary without the 3 updated rows approved them: %+v", res)
	}
}

func TestChangedFieldDoesNotHideAnotherField(t *testing.T) {
	r := &Report{Responses: []ItemDiff{{Change: "changed", A: map[string]any{"method": "GET", "path": "/users/1"}, B: map[string]any{"method": "GET", "path": "/users/1"}, Fields: []Field{{Path: "response.name", A: "old", B: "new"}, {Path: "response.role", A: "user", B: "admin"}}}}}
	e := expectations(t, `{"expect":[{"section":"responses","match":{"change":"changed","a":{"method":"GET","path":"/users/1"},"b":{"method":"GET","path":"/users/1"},"fields":[{"path":"response.name","a":"old","b":"new"}]}}]}`)
	res := e.Match(r, nil)
	if len(res.Expected) != 1 || len(res.Unexpected) != 1 || len(res.Unmet) != 0 {
		t.Fatalf("%+v", res)
	}
}

func TestCountsAndAmbiguousMatches(t *testing.T) {
	mail := func(to string) ItemDiff {
		return ItemDiff{Change: "only_in_a", A: map[string]any{"to": []string{"sam@example.test"}, "subject": "hello", "text": to}}
	}
	rule := `{"section":"emails","match":{"change":"only_in_a","a":{"to":["sam@example.test"],"subject":"hello"},"b":null}`
	r := &Report{Emails: []ItemDiff{mail("one"), mail("two")}}
	res := expectations(t, `{"expect":[`+rule+`}]}`).Match(r, nil)
	if len(res.Expected) != 0 || len(res.Unexpected) != 2 || !strings.Contains(res.Unmet[0].Reason, "ambiguous") {
		t.Fatalf("%+v", res)
	}
	res = expectations(t, `{"expect":[`+rule+`,"count":2}]}`).Match(r, nil)
	if !res.AsExpected || len(res.Expected) != 2 {
		t.Fatalf("%+v", res)
	}
	r.Emails[1] = mail("one")
	res = expectations(t, `{"expect":[`+rule+`}]}`).Match(r, nil)
	if len(res.Expected) != 1 || len(res.Unexpected) != 1 || len(res.Unmet) != 0 {
		t.Fatalf("%+v", res)
	}
	res = expectations(t, `{"expect":[`+rule+`,"count":3}]}`).Match(r, nil)
	if len(res.Expected) != 2 || res.Unmet[0].Remaining != 1 {
		t.Fatalf("%+v", res)
	}
}

func TestSavedCheckIncludesScenarioAndAdditionalRules(t *testing.T) {
	data := `{"changed":true,"base":{"ok":true,"exit_code":0},"branch":{"ok":false,"exit_code":7},"diff":{"equal":true},"expect":[{"id":"missing","section":"setup","match":{"table":"x","a":null,"b":{"table_added":true}}}]}`
	e := expectations(t, data)
	res := e.Match(&Report{}, ScenarioDifference(true, 0, false, 7))
	if len(res.Expected) != 1 || len(res.Unmet) != 1 || res.Unmet[0].Expectation != "missing" {
		t.Fatalf("%+v", res)
	}
}

func TestSavedCheckControlMetadata(t *testing.T) {
	for _, control := range []string{`null`, `{"fork":"c","run":1,"ok":false,"exit_code":7}`} {
		data := `{"base":{"ok":true,"exit_code":0},"branch":{"ok":true,"exit_code":0},"control":` + control + `,"control_mode":"auto","control_changed_outcome":true,"diff":{"equal":true,"noise":["database.users.id"]}}`
		r := expectations(t, data).Match(&Report{Equal: true}, nil)
		if !r.AsExpected || len(r.Expected) != 0 || len(r.Unmet) != 0 {
			t.Fatalf("control metadata and noise are not expected changes: %+v", r)
		}
	}
}

func TestSavedFieldApprovalSurvivesAnotherField(t *testing.T) {
	user := func(name, role string) map[string]any {
		return map[string]any{"method": "GET", "path": "/users/1", "status": 200, "response": map[string]any{"name": name, "role": role}}
	}
	saved := jsonBytes(t, &Report{Responses: []ItemDiff{{Change: "changed", A: user("old", "user"), B: user("new", "user"),
		Fields: []Field{{Path: "response.name", A: "old", B: "new"}}}}})
	e := expectations(t, string(saved))
	now := &Report{Responses: []ItemDiff{{Change: "changed", A: user("old", "user"), B: user("new", "admin"),
		Fields: []Field{{Path: "response.name", A: "old", B: "new"}, {Path: "response.role", A: "user", B: "admin"}}}}}
	res := e.Match(now, nil)
	if len(res.Expected) != 1 || len(res.Unmet) != 0 || len(res.Unexpected) != 1 {
		t.Fatalf("want the name approved and only the role unexpected: %+v", res)
	}
	if fields, _ := res.Unexpected[0].Difference["fields"].([]any); len(fields) != 1 || object(fields[0])["path"] != "response.role" {
		t.Fatalf("unexpected finding: %+v", res.Unexpected[0])
	}

	now.Responses[0].B = user("newer", "user")
	now.Responses[0].Fields = []Field{{Path: "response.name", A: "old", B: "newer"}}
	if res := e.Match(now, nil); len(res.Expected) != 0 || len(res.Unmet) != 1 || len(res.Unexpected) != 1 {
		t.Fatalf("a different value must not be approved: %+v", res)
	}
}

func TestWholeRowRulesListEveryChange(t *testing.T) {
	keyless := &Report{Database: []RowDiff{{Table: "log", B: &ChangeView{Kind: "update", Row: map[string]any{"m": "x", "n": n("2")},
		Columns: map[string]FromTo{"m": {From: "w", To: "x"}, "n": {From: n("1"), To: n("2")}}}}}}
	one := `{"expect":[{"section":"database","match":{"table":"log","a":null,"b":{"kind":"update","row":{"m":"x","n":2},"columns":{"m":{"from":"w","to":"x"}}}}}]}`
	if res := expectations(t, one).Match(keyless, nil); res.AsExpected || len(res.Unexpected) != 1 {
		t.Fatalf("a rule naming one of two changed columns hid the other: %+v", res)
	}
	both := `{"expect":[{"section":"database","match":{"table":"log","a":null,"b":{"kind":"update","row":{"m":"x","n":2},"columns":{"m":{"from":"w","to":"x"},"n":{"from":1,"to":2}}}}}]}`
	if res := expectations(t, both).Match(keyless, nil); !res.AsExpected {
		t.Fatalf("every changed column named: %+v", res)
	}
	if _, err := ParseExpectations([]byte(`{"expect":[{"section":"database","match":{"table":"log","a":null,"b":{"kind":"update","row":{"m":"x"}}}}]}`)); err == nil {
		t.Error("an update rule without columns was accepted")
	}
	inserts := &Report{Database: []RowDiff{{Table: "users", Key: map[string]any{"id": n("3")},
		A:      &ChangeView{Kind: "insert", Row: map[string]any{"id": n("3"), "plan": "free"}},
		B:      &ChangeView{Kind: "insert", Row: map[string]any{"id": n("3"), "plan": "pro", "role": "admin"}},
		Fields: []Field{{Path: "after.plan", A: "free", B: "pro"}, {Path: "after.role", B: "admin"}}}}}
	side := `"a":{"kind":"insert","row":{"id":3,"plan":"free"}},"b":{"kind":"insert","row":{"id":3,"plan":"pro","role":"admin"}}`
	if _, err := ParseExpectations([]byte(`{"expect":[{"section":"database","match":{"table":"users","key":{"id":3},` + side + `}}]}`)); err == nil {
		t.Error("a rule for a row both forks changed was accepted without fields")
	}
	partial := `{"expect":[{"section":"database","match":{"table":"users","key":{"id":3},` + side + `,"fields":[{"path":"after.plan","a":"free","b":"pro"}]}}]}`
	if res := expectations(t, partial).Match(inserts, nil); res.AsExpected {
		t.Fatalf("a rule listing one of two differing fields hid the other: %+v", res)
	}
	all := `{"expect":[{"section":"database","match":{"table":"users","key":{"id":3},` + side + `,"fields":[{"path":"after.plan","a":"free","b":"pro"},{"path":"after.role","a":null,"b":"admin"}]}}]}`
	if res := expectations(t, all).Match(inserts, nil); !res.AsExpected {
		t.Fatalf("every differing field listed: %+v", res)
	}
}

func TestRowRulesAreExact(t *testing.T) {
	booking := map[string]any{"id": n("7"), "user_id": n("1"), "amount": n("999999"), "status": "booked"}
	for _, kind := range []string{"insert", "delete"} {
		t.Run(kind, func(t *testing.T) {
			r := &Report{Database: []RowDiff{{Table: "bookings", Key: map[string]any{"id": n("7")}, B: &ChangeView{Kind: kind, Row: booking}}}}
			rule := func(row string) string {
				return `{"expect":[{"section":"database","match":{"table":"bookings","key":{"id":7},"a":null,"b":{"kind":"` + kind + `"` + row + `}}}]}`
			}
			if _, err := ParseExpectations([]byte(rule(""))); err == nil {
				t.Error("a rule without the row was accepted")
			}
			if res := expectations(t, rule(`,"row":{"id":7,"status":"booked"}`)).Match(r, nil); res.AsExpected {
				t.Fatalf("a rule without the amount covered it: %+v", res)
			}
			if res := expectations(t, rule(`,"row":{"id":7,"user_id":1,"amount":999999,"status":"booked"}`)).Match(r, nil); !res.AsExpected {
				t.Fatalf("the complete row: %+v", res)
			}
		})
	}
	prefs := &Report{Database: []RowDiff{{Table: "prefs", Key: map[string]any{"id": n("1")},
		B: &ChangeView{Kind: "update", Columns: map[string]FromTo{"data": {From: map[string]any{"a": n("1")}, To: map[string]any{"a": n("2"), "admin": true}}}}}}}
	rule := func(to string) string {
		return `{"expect":[{"section":"database","match":{"table":"prefs","key":{"id":1},"column":"data","a":null,"b":{"from":{"a":1},"to":` + to + `}}}]}`
	}
	if res := expectations(t, rule(`{"a":2}`)).Match(prefs, nil); res.AsExpected {
		t.Fatalf("part of an object value hid admin:true: %+v", res)
	}
	if res := expectations(t, rule(`{"a":2,"admin":true}`)).Match(prefs, nil); !res.AsExpected {
		t.Fatalf("the whole object value: %+v", res)
	}
}

func TestNoisyColumnThatDiffersStaysAFinding(t *testing.T) {
	booking := func(status string, updated any) []state.Table {
		return []state.Table{{Name: "bookings", Key: []string{"id"}, Rows: []state.Row{{"id": n("1"), "status": status, "updated_at": updated}}}}
	}
	base := booking("open", "2026-01-01T00:00:00Z")
	a := &Side{Name: "a", Changes: Compute(base, booking("booked", "2026-01-02T00:00:00Z"))}
	c := &Side{Name: "c", Changes: Compute(base, booking("booked", "2026-01-03T00:00:00Z"))}
	b := &Side{Name: "b", Changes: Compute(base, booking("cancelled", n("5")))}
	r := Compare(a, b, c)
	if len(r.Database) != 1 || len(r.Database[0].Fields) != 2 {
		t.Fatalf("want one row differing in status and updated_at: %+v", r.Database)
	}
	e := expectations(t, `{"expect":[{"section":"database","match":{"table":"bookings","key":{"id":1},"column":"status",
		"a":{"from":"open","to":"booked"},"b":{"from":"open","to":"cancelled"},"fields":[{"path":"after.status","a":"booked","b":"cancelled"}]}}]}`)
	res := e.Match(r, nil)
	if len(res.Expected) != 1 || len(res.Unexpected) != 1 || res.Unexpected[0].Difference["column"] != "updated_at" {
		t.Fatalf("the updated_at difference must stay unexpected: %+v", res)
	}

	masked := expectations(t, `{"expect":[{"section":"database","match":{"table":"bookings","key":{"id":1},"column":"updated_at",
		"a":{"from":"2026-01-01T00:00:00Z","to":"<noise>"},"b":{"from":"2026-01-01T00:00:00Z","to":"<noise>"}}}]}`)
	if res := masked.Match(r, nil); len(res.Expected) != 0 || len(res.Unmet) != 1 {
		t.Fatalf("masked views approved an unexplained value: %+v", res)
	}

	b = &Side{Name: "b", Changes: Compute(base, booking("cancelled", "2026-01-04T00:00:00Z"))}
	if res := e.Match(Compare(a, b, c), nil); !res.AsExpected {
		t.Fatalf("noise became a finding: %+v", res)
	}
}

func TestSavedReportWithExpectationsRoundTrips(t *testing.T) {
	data, err := os.ReadFile("../cli/testdata/refund.json")
	if err != nil {
		t.Fatal(err)
	}
	var r Report
	if err := expectDecode(data, &r); err != nil {
		t.Fatal(err)
	}

	earlier := expectations(t, `{"expect":[{"section":"calls","match":{"change":"only_in_a","a":{"service":"stripe","kind":"request","method":"POST","path":"/v1/refunds"},"b":null}}]}`)
	r.Expectations = earlier.Match(&r, nil)
	if len(r.Expectations.Unexpected) != 2 {
		t.Fatalf("setup: %+v", r.Expectations)
	}
	diffJSON := jsonBytes(t, &r)
	checkJSON := jsonBytes(t, map[string]any{"changed": true, "snapshot": "base", "snapshot_built": false, "kept": false, "duration_ms": 1,
		"forks": []string{"x", "y"}, "base": map[string]any{"ok": true, "exit_code": 0}, "branch": map[string]any{"ok": true, "exit_code": 0},
		"diff": &r, "expectations": r.Expectations})
	for name, saved := range map[string][]byte{"diff": diffJSON, "check": checkJSON} {
		res := expectations(t, string(saved)).Match(&r, nil)
		if !res.AsExpected || len(res.Expected) != 3 {
			t.Errorf("%s: a saved report with expectations should approve all 3 differences: %+v", name, res)
		}
	}
}

func TestSavedReportsWithStalenessParse(t *testing.T) {
	stale := `"stale":true,"stale_inputs":[{"kind":"file","name":"src/seed.ts","change":"changed"}]`
	for name, data := range map[string]string{
		"diff": `{"equal":true,` + stale + `,"warnings":["snapshot base is stale"],"notes":["two versions"]}`,
		"check": `{"changed":false,"snapshot":"base","snapshot_built":true,"snapshot_rebuilt_reason":"src/seed.ts changed",` + stale +
			`,"warnings":["w"],"base":{"ok":true,"exit_code":0},"branch":{"ok":true,"exit_code":0},"diff":{"equal":true,"stale":"unknown"},"forks":[],"kept":false,"duration_ms":1}`,
	} {
		e, err := ParseExpectations([]byte(data))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if res := e.Match(&Report{}, nil); !res.AsExpected || len(res.Expected) != 0 {
			t.Errorf("%s: staleness must not become an expectation: %+v", name, res)
		}
	}
}

func TestRuleKeysAreCaseSensitive(t *testing.T) {
	for _, rule := range []string{
		`{"Section":"setup","match":{"table":"x","a":null,"b":{"table_added":true}}}`,
		`{"section":"setup","Match":{"table":"x","a":null,"b":{"table_added":true}}}`,
		`{"section":"setup","match":{"table":"x","a":null,"b":{"table_added":true}},"COUNT":2}`,
	} {
		if _, err := ParseExpectations([]byte(`{"expect":[` + rule + `]}`)); err == nil {
			t.Errorf("accepted %s", rule)
		}
	}
}

func TestRuleOrderDoesNotChangeTheVerdict(t *testing.T) {
	refund := func(pi string) ItemDiff {
		return ItemDiff{Change: "only_in_a", A: map[string]any{"service": "stripe", "kind": "request", "method": "POST", "path": "/v1/refunds", "request": map[string]any{"payment_intent": pi}}}
	}
	r := &Report{Calls: []ItemDiff{refund("pi_1"), refund("pi_2")}}
	one := `{"id":"one","section":"calls","match":{"change":"only_in_a","a":{"service":"stripe","kind":"request","method":"POST","path":"/v1/refunds","request":{"payment_intent":"pi_1"}},"b":null}}`
	loose := `{"id":"loose","section":"calls","match":{"change":"only_in_a","a":{"service":"stripe","kind":"request","method":"POST","path":"/v1/refunds"},"b":null}}`
	for _, order := range [][]string{{one, loose}, {loose, one}} {
		res := expectations(t, `{"expect":[`+order[0]+`,`+order[1]+`]}`).Match(r, nil)
		if res.AsExpected || len(res.Expected) != 1 || res.Expected[0].Expectation != "one" || len(res.Unexpected) != 1 ||
			len(res.Unmet) != 1 || res.Unmet[0].Expectation != "loose" || !strings.Contains(res.Unmet[0].Reason, "ambiguous") {
			t.Fatalf("order %v: %+v", order, res)
		}
	}
}

func TestUnmetSaysWhatWasExpected(t *testing.T) {
	r := &Report{Emails: []ItemDiff{{Change: "only_in_a", A: map[string]any{"to": []any{"sam@example.test"}, "subject": "Refund issued", "text": "x"}}}}
	saved := jsonBytes(t, r)
	file := strings.TrimSuffix(string(saved), "}") + `,"expect":[{"id":"again","section":"emails","match":{"change":"only_in_a","a":{"to":["sam@example.test"],"subject":"Refund issued"},"b":null}}]}`
	res := expectations(t, file).Match(r, nil)
	if len(res.Expected) != 1 || len(res.Unmet) != 1 {
		t.Fatalf("%+v", res)
	}
	u := res.Unmet[0]
	if u.Expectation != "again" || u.Section != "emails" || object(u.Match["a"])["subject"] != "Refund issued" || !strings.Contains(u.Reason, "saved:emails:1") {
		t.Fatalf("unmet entry: %+v", u)
	}

	res = expectations(t, string(saved)).Match(&Report{}, nil)
	if len(res.Unmet) != 1 || res.Unmet[0].Section != "emails" || res.Unmet[0].Match["change"] != "only_in_a" || res.Unmet[0].Reason != "no matching difference" {
		t.Fatalf("saved unmet entry: %+v", res.Unmet)
	}
}

func TestSavedScenarioUnmetInDiff(t *testing.T) {
	e := expectations(t, `{"changed":true,"base":{"ok":true,"exit_code":0},"branch":{"ok":false,"exit_code":7},"diff":{"equal":true}}`)
	if res := e.Match(&Report{}, nil); res.AsExpected || len(res.Unmet) != 1 || res.Unmet[0].Section != "scenario" {
		t.Fatalf("%+v", res)
	}
	if res := e.Match(&Report{}, ScenarioDifference(true, 0, false, 7)); !res.AsExpected {
		t.Fatalf("check sees the scenario change: %+v", res)
	}
}

func TestDatabaseRuleCount(t *testing.T) {
	row := RowDiff{Table: "log", B: &ChangeView{Kind: "insert", Row: map[string]any{"m": "booked"}}}
	r := &Report{Database: []RowDiff{row, row}}
	rule := `{"section":"database","match":{"table":"log","a":null,"b":{"kind":"insert","row":{"m":"booked"}}}`
	if res := expectations(t, `{"expect":[`+rule+`}]}`).Match(r, nil); len(res.Expected) != 1 || len(res.Unexpected) != 1 || len(res.Unmet) != 0 {
		t.Fatalf("count 1 approved both rows: %+v", res)
	}
	if res := expectations(t, `{"expect":[`+rule+`,"count":2}]}`).Match(r, nil); !res.AsExpected || len(res.Expected) != 2 {
		t.Fatalf("count 2: %+v", res)
	}
	if res := expectations(t, `{"expect":[`+rule+`,"count":3}]}`).Match(r, nil); len(res.Unmet) != 1 || res.Unmet[0].Remaining != 1 {
		t.Fatalf("count 3: %+v", res)
	}
}

func TestSavedApprovalOfPartlyNoisyField(t *testing.T) {
	run := func(aTok, cTok, bText string) *Report {
		side := func(name, text string) *Side { return &Side{Name: name, Calls: []record.Call{email("Welcome", text)}} }
		return Compare(side("a", "Your code is "+aTok+". Welcome!"), side("b", bText), side("c", "Your code is "+cTok+". Welcome!"))
	}
	first := run("k3f9a1", "q8z2m4", "Your code is p0w7e5. Welcome back!")
	saved := jsonBytes(t, first)
	e := expectations(t, string(saved))
	if res := e.Match(run("h2j8d6", "t5r1n9", "Your code is v4c6b2. Welcome back!"), nil); !res.AsExpected {
		t.Fatalf("the same change with other noise: %+v", res)
	}
	if f := first.Emails[0].Fields; len(first.Emails) != 1 || len(f) != 1 ||
		f[0].A != "Your code is <noise>. Welcome!" || f[0].B != "Your code is <noise>. Welcome back!" {
		t.Fatalf("want the token masked and the rest exact: %+v", first.Emails)
	}
	for _, b := range []string{
		"Your code is v4c6b2. Welcome home!",
		"Your code is . Welcome back!",
		"Your code is v4 c6. Welcome back!",
		"Your code is v4c6b2. Welcome back!!",
		"Your code is <noise>. Welcome back!",
	} {
		if res := e.Match(run("h2j8d6", "t5r1n9", b), nil); res.AsExpected || len(res.Unexpected) != 1 || len(res.Unmet) != 1 {
			t.Errorf("%q: %+v", b, res)
		}
	}
}

func rejects(t *testing.T, docs ...string) {
	t.Helper()
	for _, data := range docs {
		if _, err := ParseExpectations([]byte(data)); err == nil {
			t.Errorf("accepted %s", data)
		}
	}
}

func TestParseRejects(t *testing.T) {
	docs := []string{
		`null`, `{}`, `[]`, `{"expect":null}`, `{"expect":[]} {}`, `{"error":{"message":"failed"}}`,
		`{"equal":null}`, `{"expect":[{"section":"scenario","count":0,"match":{"a":{"ok":true,"exit_code":0},"b":{"ok":false,"exit_code":1}}}]}`,
		`{"expect":[{"section":"calls","typo":true}]}`, `{"expect":[{"section":"unknown","match":{"a":1,"b":2}}]}`,
		`{"expect":[{"section":"database","match":{"table":"x","key":{"id":1},"a":null,"b":{"kind":"update","columns":{"x":{"from":1,"to":2}}}}}]}`,
		`{"expect":[{"section":"calls","match":{"change":"only_in_a","a":{"service":"s","kind":"request","method":"GET","path":"/","respnse":1},"b":null}}]}`,
		`{"expect":[{"section":"setup","match":{"table":"x","a":null,"b":{"colums_added":["x"]}}}]}`,
		`{"expect":[{"section":"responses","match":{"change":"changed","a":{"method":"GET","path":"/"},"b":{"method":"GET","path":"/"}}}]}`,
		`{"diff":null}`, `{"diff":{"equal":true},"base":null,"branch":null}`,
		`{"expect":[{"section":"scenario","match":{"a":{"exit_code":0},"b":{"exit_code":1}}}]}`,
		`{"changed":false,"base":{"ok":true,"exit_code":0},"branch":{"ok":true,"exit_code":0},"diff":{"equal":true,"expect":[{"section":"scenario","match":{"a":{"ok":true,"exit_code":0},"b":{"ok":false,"exit_code":1}}}]}}`,
	}
	for _, rule := range []string{
		`{"section":"database","match":{"table":"log","a":null,"b":{"kind":"update","row":{"m":"x"},"columns":{"m":{"form":"w","to":"x"}}}}}`,
		`{"section":"database","match":{"table":"log","a":null,"b":{"kind":"update","row":{"m":"x"},"columns":{"m":"x"}}}}`,
		`{"section":"database","match":{"table":"users","key":{"id":3},"a":{"kind":"insert","row":{"id":3}},"b":{"kind":"insert","row":{"id":3}},"fields":[{"pth":"after.plan","a":"free","b":"pro"}]}}`,
		`{"section":"database","match":{"table":"users","a":{"kind":"update","row":{"id":3},"columns":{"x":{"from":1,"to":2}}},"b":{"kind":"update","row":{"id":3},"columns":{"x":{"from":1,"to":3}}},"references":[{"path":"after.x","a":"p1","b":"p2","c":1}]}}`,
		`{"section":"database","match":{"table":"slots","key":{"id":1},"column":"status","a":null,"b":{"from":"open","too":"booked"}}}`,
		`{"section":"database","match":{"table":"users","key":{"id":3},"a":null,"b":{"kind":"insert","row":{"id":3},"columns":{"id":{"from":null,"to":3}}}}}`,
		`{"section":"database","match":{"table":"users","key":{"id":3},"a":null,"b":{"kind":"upsert","row":{"id":3}}}}`,
	} {
		docs = append(docs, `{"expect":[`+rule+`]}`)
	}
	sum := sha("x")
	good := `{"change":"added","size":1,"sha256":"` + sum + `"}`
	for _, match := range []string{
		`{"a":null,"b":` + good + `}`,
		`{"path":"","a":null,"b":` + good + `}`,
		`{"path":"x","a":null,"b":null}`,
		`{"path":"x","b":` + good + `}`,
		`{"path":"x","a":null,"b":` + good + `,"fields":[]}`,
		`{"path":"x","a":null,"b":` + good + `,"text":""}`,
		`{"path":"x","a":null,"b":"added"}`,
		`{"path":"x","a":null,"b":{"change":"added","size":1}}`,
		`{"path":"x","a":null,"b":{"change":"added","sha256":"` + sum + `"}}`,
		`{"path":"x","a":null,"b":{"change":"created","size":1,"sha256":"` + sum + `"}}`,
		`{"path":"x","a":null,"b":{"change":"added","size":"1","sha256":"` + sum + `"}}`,
		`{"path":"x","a":null,"b":{"change":"added","size":-1,"sha256":"` + sum + `"}}`,
		`{"path":"x","a":null,"b":{"change":"added","size":1.0,"sha256":"` + sum + `"}}`,
		`{"path":"x","a":null,"b":{"change":"added","size":1,"sha256":"` + strings.ToUpper(sum) + `"}}`,
		`{"path":"x","a":null,"b":{"change":"added","size":1,"sha256":"abc"}}`,
		`{"path":"x","a":null,"b":{"change":"added","size":1,"sha256":"` + sum + `","symlink":""}}`,
		`{"path":"x","a":null,"b":{"change":"added","size":1,"sha256":"` + sum + `","mode":"0644"}}`,
	} {
		docs = append(docs, `{"expect":[{"section":"files","match":`+match+`}]}`)
	}
	rejects(t, docs...)
	link := `{"change":"added","size":1,"sha256":"` + sum + `","symlink":"x"}`
	if _, err := ParseExpectations([]byte(`{"expect":[{"section":"files","match":{"path":"l","a":null,"b":` + link + `}}]}`)); err != nil {
		t.Fatalf("a link's rule: %v", err)
	}
}

func jsonBytes(t testing.TB, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestReportCostRoundTripsWithExtraSections(t *testing.T) {
	secs := ExtraSections()
	if len(secs) == 0 {
		t.Skip("no extra sections")
	}
	in := Report{
		A:     "a",
		B:     "b",
		Equal: false,
		Cost: &ReportCost{
			A:              &ForkCost{CloneMethod: "copy", Pooled: true, DiskBytes: 1000, DeltaBytes: 120},
			B:              &ForkCost{CloneMethod: "copy", DiskBytes: 1100, DeltaBytes: 220},
			TotalDiskBytes: 2100,
			PeakDiskBytes:  2300,
		},
		Extra: map[string][]ItemDiff{
			secs[0].Name: {{Change: "only_in_b", B: map[string]any{"id": "1"}}},
		},
	}
	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var out Report
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	if out.Cost == nil || out.Cost.A == nil || !out.Cost.A.Pooled || out.Cost.TotalDiskBytes != 2100 || out.Cost.PeakDiskBytes != 2300 {
		t.Fatalf("round-tripped Cost = %#v, want %#v", out.Cost, in.Cost)
	}
}

func TestRecipientRulesCheckBothSidesAndFields(t *testing.T) {
	const rule = `{"expect":[
		{"section":"emails","match":{"change":"changed","a":{"to":["old@example.test"],"subject":"First"},"b":{"to":["new@example.test"],"subject":"Second"},"fields":[{"path":"subject","a":"First","b":"Second"}]}},
		{"section":"sms","match":{"change":"only_in_a","a":{"To":"5550101","Body":"one"},"b":null}}
	]}`
	email := func(old, next, subject string) ItemDiff {
		return ItemDiff{Change: "changed",
			A:      map[string]any{"to": []string{old}, "subject": "First"},
			B:      map[string]any{"to": []string{next}, "subject": subject},
			Fields: []Field{{Path: "subject", A: "First", B: subject}},
		}
	}
	sms := func(to, body string) ItemDiff {
		return ItemDiff{Change: "only_in_a", A: map[string]any{"To": to, "Body": body}}
	}
	report := &Report{
		Emails: []ItemDiff{
			email("old@example.test", "other@example.test", "Second"),
			email("other@example.test", "new@example.test", "Second"),
			email("old@example.test", "new@example.test", "Second"),
			email("old@example.test", "new@example.test", "Unapproved"),
		},
		SMS: []ItemDiff{sms("5550102", "one"), sms("5550101", "two"), sms("5550101", "one")},
	}
	res := expectations(t, rule).Match(report, nil)
	if len(res.Expected) != 2 || len(res.Unexpected) != 5 || len(res.Unmet) != 0 {
		t.Fatalf("wrong matches: %+v", res)
	}
	if canonical(res.Expected[0].Difference) != canonical(jsonObject(report.Emails[2])) ||
		canonical(res.Expected[1].Difference) != canonical(jsonObject(report.SMS[2])) {
		t.Fatalf("approved another recipient or message: %+v", res.Expected)
	}
}

func BenchmarkMatchNewsletter(b *testing.B) {
	r := &Report{}
	e := &Expectations{}
	for i := range 3000 {
		address := strconv.Itoa(i) + "@example.test"
		message := map[string]any{"to": []any{address}, "subject": "News"}
		r.Emails = append(r.Emails, ItemDiff{Change: "only_in_b", B: message})
		e.rules = append(e.rules, Expectation{ID: address, Section: "emails", Count: 1,
			Match: map[string]any{"change": "only_in_b", "a": nil, "b": message}})
	}
	for b.Loop() {
		if res := e.Match(r, nil); !res.AsExpected || len(res.Expected) != len(r.Emails) {
			b.Fatal("failed to match the newsletter")
		}
	}
}
