package diff

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func refundReport(t *testing.T) *Report {
	t.Helper()
	data, err := os.ReadFile("../cli/testdata/refund.json")
	if err != nil {
		t.Fatal(err)
	}
	var r Report
	if err := expectDecode(data, &r); err != nil {
		t.Fatal(err)
	}
	return &r
}

func savedChecks(t *testing.T, reports map[string]*Report, extra string) string {
	t.Helper()
	var entries []map[string]any
	for _, name := range []string{"default", "double-booking"} {
		r, ok := reports[name]
		if !ok {
			continue
		}
		entries = append(entries, map[string]any{"name": name, "changed": !r.Equal, "base": map[string]any{"ok": true, "exit_code": 0},
			"branch": map[string]any{"ok": true, "exit_code": 0}, "control": nil, "control_changed_outcome": false, "diff": r,
			"forks": []string{"check-1-" + name + "-base"}, "kept": false, "error": nil, "duration_ms": 12})
	}
	data := jsonBytes(t, map[string]any{"changed": true, "snapshot": "base", "snapshot_built": false, "stale": "fresh", "control_mode": "off",
		"scenarios": entries, "forks": []string{}, "kept": false, "duration_ms": 30})
	if extra != "" {
		return strings.TrimSuffix(string(data), "}") + "," + extra + "}"
	}
	return string(data)
}

func TestSavedChecksApproveEachScenario(t *testing.T) {
	refund := refundReport(t)
	same := &Report{Equal: true}
	e := expectations(t, savedChecks(t, map[string]*Report{"default": refund, "double-booking": same}, ""))
	overall, each := e.MatchScenarios([]ScenarioReport{{Name: "default", Report: refund}, {Name: "double-booking", Report: same}})
	if !overall.AsExpected || len(overall.Expected) != 3 || !each[0].AsExpected || len(each[0].Expected) != 3 || !each[1].AsExpected {
		t.Fatalf("the same check should be as expected: %+v %+v", overall, each)
	}
	for _, f := range overall.Expected {
		if f.Scenario != "default" || !strings.HasPrefix(f.Expectation, "saved:default:") {
			t.Fatalf("an entry of several scenarios names its scenario: %+v", f)
		}
	}
	for _, f := range each[0].Expected {
		if f.Scenario != "" {
			t.Fatalf("a scenario's own share needs no names: %+v", f)
		}
	}

	overall, each = e.MatchScenarios([]ScenarioReport{{Name: "default", Report: same}, {Name: "double-booking", Report: refund}})
	if overall.AsExpected || len(overall.Unexpected) != 3 || len(overall.Unmet) != 3 || len(each[1].Unexpected) != 3 || len(each[0].Unmet) != 3 {
		t.Fatalf("approvals moved between scenarios: %+v %+v", overall, each)
	}
	for _, u := range overall.Unmet {
		if u.Scenario != "default" || u.Reason != "no matching difference" {
			t.Fatalf("%+v", u)
		}
	}

	if res := e.Match(refund, nil); res.AsExpected || len(res.Unmet) != 3 || res.Unmet[0].Reason != `scenario "default" was not compared` {
		t.Fatalf("%+v", res)
	}
}

func TestScenarioRules(t *testing.T) {
	refund := refundReport(t)
	call := `"section":"calls","match":{"change":"only_in_a","a":{"service":"stripe","kind":"request","method":"POST","path":"/v1/refunds"},"b":null}`
	two := []ScenarioReport{{Name: "cancel", Report: refund}, {Name: "book", Report: &Report{Equal: true}}}
	for _, tc := range []struct {
		rule     string
		expected bool
		reason   string
	}{
		{`{"id":"any",` + call + `}`, true, ""},
		{`{"id":"named","scenario":"cancel",` + call + `}`, true, ""},
		{`{"id":"other","scenario":"book",` + call + `}`, false, "no matching difference"},
		{`{"id":"absent","scenario":"refund",` + call + `}`, false, `scenario "refund" was not compared`},
	} {
		e := expectations(t, `{"expect":[`+tc.rule+`]}`)
		overall, each := e.MatchScenarios(two)
		got := len(overall.Expected) == 1
		if got != tc.expected || (tc.reason != "" && (len(overall.Unmet) != 1 || overall.Unmet[0].Reason != tc.reason)) {
			t.Fatalf("%s: %+v", tc.rule, overall)
		}

		named := strings.Contains(tc.rule, `"scenario":"book"`)
		if named != (len(each[1].Unmet) == 1) || len(each[0].Unmet) != 0 {
			t.Fatalf("%s: unmet shares %+v %+v", tc.rule, each[0].Unmet, each[1].Unmet)
		}
	}

	both := []ScenarioReport{{Name: "cancel", Report: refund}, {Name: "rebook", Report: refund}}
	res, _ := expectations(t, `{"expect":[{`+call+`}]}`).MatchScenarios(both)
	if res.AsExpected || len(res.Unmet) != 1 || !strings.Contains(res.Unmet[0].Reason, "name a scenario") {
		t.Fatalf("%+v", res.Unmet)
	}
	res, _ = expectations(t, `{"expect":[{"count":2,`+call+`}]}`).MatchScenarios(both)
	if len(res.Expected) != 2 || len(res.Unmet) != 0 {
		t.Fatalf("%+v", res)
	}
	for _, bad := range []string{`{"expect":[{"scenario":"",` + call + `}]}`, `{"expect":[{"scenario":1,` + call + `}]}`} {
		if _, err := ParseExpectations([]byte(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

func TestOneScenarioMatchesAsBefore(t *testing.T) {
	refund := refundReport(t)
	e := expectations(t, `{"expect":[{"section":"calls","match":{"change":"only_in_a","a":{"service":"stripe","kind":"request","method":"POST","path":"/v1/refunds"},"b":null}}]}`)
	want, _ := json.Marshal(e.Match(refund, nil))
	overall, each := e.MatchScenarios([]ScenarioReport{{Name: "default", Report: refund}})
	got, _ := json.Marshal(overall)
	if string(got) != string(want) || each[0] != overall || strings.Contains(string(got), `"scenario"`) {
		t.Fatalf("got %s\nwant %s", got, want)
	}
}

func TestSavedChecksInvalid(t *testing.T) {
	refund := refundReport(t)
	valid := savedChecks(t, map[string]*Report{"default": refund}, "")
	if _, err := ParseExpectations([]byte(valid)); err != nil {
		t.Fatal(err)
	}
	rejects(t,
		strings.Replace(valid, `"name":"default"`, `"name":""`, 1),
		strings.Replace(valid, `"duration_ms":12`, `"duration_ms":12,"typo":1`, 1),
		strings.Replace(valid, `"exit_code":0`, `"exit_code":null`, 1),
		`{"scenarios":[]}`, `{"scenarios":[null]}`, `{"scenarios":{}}`,
		`{"scenarios":[{"name":"x","base":{"ok":true,"exit_code":0},"branch":null,"diff":null,"error":{"code":"app_exited","message":"boom"}}]}`,
	)

	dup := strings.Replace(savedChecks(t, map[string]*Report{"default": refund, "double-booking": refund}, ""), `"name":"double-booking"`, `"name":"default"`, 1)
	if _, err := ParseExpectations([]byte(dup)); err == nil || !strings.Contains(err.Error(), "duplicate expectation id") {
		t.Errorf("duplicate scenario names: %v", err)
	}

	withRule := savedChecks(t, map[string]*Report{"default": refund}, `"expect":[{"id":"extra","scenario":"default","section":"scenario","match":{"a":{"ok":true,"exit_code":0},"b":{"ok":false,"exit_code":1}}}]`)
	e := expectations(t, withRule)
	res, _ := e.MatchScenarios([]ScenarioReport{{Name: "default", Report: refund, Outcome: ScenarioDifference(true, 0, false, 1)}, {Name: "b", Report: &Report{Equal: true}}})
	if !res.AsExpected || len(res.Expected) != 4 {
		t.Fatalf("%+v", res)
	}
}
