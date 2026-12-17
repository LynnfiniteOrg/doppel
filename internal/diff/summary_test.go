package diff

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/LynnfiniteOrg/doppel/internal/fakes"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/fake"
	"github.com/LynnfiniteOrg/doppel/internal/record"
	"github.com/LynnfiniteOrg/doppel/internal/state"
)

func TestSummaryEmptyAndDeterministic(t *testing.T) {
	base := []state.Table{{Name: "users", Key: []string{"id"}, Rows: []state.Row{{"id": json.Number("1"), "name": "Sam"}}}}
	a := &Side{Name: "a", Changes: Compute(base, base)}
	b := &Side{Name: "b", Changes: Compute(base, base)}
	r := Compare(a, b, nil)
	if !r.Equal || r.Summary == nil {
		t.Fatalf("expected non-nil empty summary: %+v", r)
	}
	if r.Summary.Total != 0 || len(r.Summary.Top) != 0 || r.Summary.Omitted != 0 {
		t.Fatalf("unexpected empty summary: %+v", r.Summary)
	}
	raw, err := json.Marshal(r.Summary)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"top":[]`) {
		t.Fatalf("expected non-null empty top slice in JSON: %s", raw)
	}
}

func TestSummaryRankingAndGrouping(t *testing.T) {
	base := []state.Table{
		{Name: "slots", Key: []string{"id"}, Rows: []state.Row{
			{"id": json.Number("1"), "status": "open"},
			{"id": json.Number("2"), "status": "open"},
			{"id": json.Number("3"), "status": "open"},
		}},
	}
	aTables := []state.Table{
		{Name: "slots", Key: []string{"id"}, Rows: []state.Row{
			{"id": json.Number("1"), "status": "open"},
			{"id": json.Number("2"), "status": "open"},
			{"id": json.Number("3"), "status": "open"},
		}},
	}
	bTables := []state.Table{
		{Name: "slots", Key: []string{"id"}, Rows: []state.Row{
			{"id": json.Number("1"), "status": "booked"},
			{"id": json.Number("2"), "status": "booked"},
			{"id": json.Number("3"), "status": "booked"},
		}},
	}
	a := &Side{
		Name:    "a",
		Changes: Compute(base, aTables),
		Calls: []record.Call{
			{Service: "stripe", Kind: record.Request, Method: "POST", Path: "/v1/refunds", Status: 200},
			{Service: "mail", Kind: record.Request, Method: "POST", Path: "/emails", Status: 200, Request: map[string]any{"to": []any{"sam@example.com"}, "subject": "Refund issued"}},
			{Service: "app", Kind: record.Response, Method: "POST", Path: "/bookings", Status: 200, Response: map[string]any{"ok": true}},
			{Service: "app", Kind: record.Response, Method: "GET", Path: "/robots.txt", Status: 200, Response: "Allow: /"},
		},
	}
	b := &Side{
		Name:    "b",
		Changes: Compute(base, bTables),
		Calls: []record.Call{
			{Service: "blocked", Kind: record.Request, Method: "CONNECT", Host: "evil.test:443", Status: 502},
			{Service: "app", Kind: record.Response, Method: "POST", Path: "/bookings", Status: 500, Response: map[string]any{"error": "boom"}},
			{Service: "app", Kind: record.Response, Method: "GET", Path: "/robots.txt", Status: 200, Response: "Disallow: /"},
		},
	}
	r := Compare(a, b, nil)
	s := r.Summary
	if s == nil || s.Total != 8 || s.Counts.Blocked != 1 || s.Counts.Calls != 1 || s.Counts.Emails != 1 || s.Counts.Responses != 2 || s.Counts.Database != 3 {
		t.Fatalf("unexpected summary counts: %+v", s)
	}
	if len(s.Top) != 6 || s.Omitted != 0 {
		t.Fatalf("expected 6 grouped items, got %d (omitted=%d): %+v", len(s.Top), s.Omitted, s.Top)
	}
	if s.Top[0].Section != "blocked" || s.Top[0].Priority != "critical" || s.Top[0].Rank != 1 {
		t.Fatalf("expected blocked call ranked first: %+v", s.Top)
	}
	if s.Top[1].Section != "responses" || s.Top[1].Priority != "critical" || s.Top[1].Kind != "status_changed" {
		t.Fatalf("expected response status change ranked second: %+v", s.Top)
	}
	if s.Top[2].Section != "calls" || s.Top[2].Priority != "high" || !strings.Contains(s.Top[2].Text, "/v1/refunds") {
		t.Fatalf("expected missing call ranked third: %+v", s.Top)
	}
	if s.Top[3].Section != "emails" || s.Top[3].Priority != "high" {
		t.Fatalf("expected missing email ranked fourth: %+v", s.Top)
	}
	if s.Top[4].Section != "database" || s.Top[4].Count != 3 || !strings.Contains(s.Top[4].Text, "3 rows in slots differ (status)") {
		t.Fatalf("expected 3-row database group fifth: %+v", s.Top[4])
	}
	if s.Top[5].Section != "responses" || s.Top[5].Priority != "medium" {
		t.Fatalf("expected medium response body change sixth: %+v", s.Top[5])
	}

	bBytes, _ := json.Marshal(s)
	s2 := r.BuildSummary()
	bBytes2, _ := json.Marshal(s2)
	if string(bBytes) != string(bBytes2) {
		t.Fatalf("summary not deterministic:\n%s\nvs\n%s", bBytes, bBytes2)
	}
}

func TestSummaryMaxItemsAndOmitted(t *testing.T) {
	r := &Report{A: "a", B: "b", Files: make([]FileDiff, 14)}
	for i := range r.Files {
		r.Files[i] = FileDiff{
			Path: fmt.Sprintf("file-%02d.txt", i),
			B:    &FileView{Change: "added", Size: 1, SHA256: strings.Repeat("a", 64)},
		}
	}
	s := r.BuildSummary()
	if s.Total != 14 || len(s.Top) != SummaryMaxItems || s.Omitted != 4 {
		t.Fatalf("expected 10 top items and 4 omitted, got %+v", s)
	}
	for i, it := range s.Top {
		if it.Rank != i+1 {
			t.Fatalf("rank mismatch at %d: %+v", i, it)
		}
	}
}

func TestSummaryCheckAndSavedExpectRoundTrip(t *testing.T) {
	r1 := &Report{
		A: "a", B: "b",
		Calls: []ItemDiff{{Change: "only_in_a", A: map[string]any{"service": "stripe", "kind": "request", "method": "POST", "path": "/v1/refunds", "status": 200}}},
	}
	r1.Summary = r1.BuildSummary()
	outcome := ScenarioDifference(true, 0, false, 3)

	single := SummarizeScenario("default", r1, outcome, "")
	if single.Total != 2 || single.Counts.Scenario != 1 || single.Counts.Calls != 1 {
		t.Fatalf("single scenario summary: %+v", single)
	}
	if single.Top[0].Section != "scenario" || single.Top[0].Kind != "exit_changed" || single.Top[0].Scenario != "" {
		t.Fatalf("single scenario top item: %+v", single.Top[0])
	}

	multi := SummarizeCheck([]ScenarioSummaryInput{
		{Name: "default", Report: r1, Outcome: outcome},
		{Name: "timeout", ErrorCode: "scenario_timeout"},
	})
	if multi.Total != 3 || multi.Counts.Scenario != 2 || multi.Counts.Calls != 1 {
		t.Fatalf("multi scenario summary: %+v", multi)
	}
	if multi.Top[0].Kind != "failed" || multi.Top[0].Scenario != "timeout" || multi.Top[0].Text != "scenario failed: scenario_timeout" {
		t.Fatalf("expected failed scenario first: %+v", multi.Top[0])
	}
	if multi.Top[1].Kind != "exit_changed" || multi.Top[1].Scenario != "default" {
		t.Fatalf("expected exit_changed second: %+v", multi.Top[1])
	}
	if multi.Top[2].Section != "calls" || multi.Top[2].Scenario != "default" {
		t.Fatalf("expected calls item tagged with scenario: %+v", multi.Top[2])
	}

	raw, err := json.Marshal(r1)
	if err != nil {
		t.Fatal(err)
	}
	var decoded Report
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Summary == nil || decoded.Summary.Total != 1 {
		t.Fatalf("round-trip decoded summary: %+v", decoded.Summary)
	}
	e, err := ParseExpectations(raw)
	if err != nil {
		t.Fatal(err)
	}
	res := e.Match(&decoded, nil)
	if !res.AsExpected || len(res.Expected) != 1 {
		t.Fatalf("expected saved report with summary to approve finding: %+v", res)
	}
}

func TestSummaryExtraSectionRoundTrip(t *testing.T) {
	sec := fake.Section{Name: "alerts", Title: "Alerts", Key: []string{"channel"}, Label: []string{"channel", "msg"}, Required: []string{"channel"}}
	remove, err := fakes.Register(fake.Kind{
		Name:   "testalerts",
		Config: func() fake.Config { return testAlertConfig{} },
		Vars:   func(fake.Config) []string { return nil },
		Start:  func(fake.Config, *fake.Host) (fake.Instance, error) { return nil, nil },
		Entries: func(c record.Call) (string, []map[string]any, bool) {
			if c.Service == "testalerts" {
				return "alerts", []map[string]any{{"channel": "#ops", "msg": "hi"}}, true
			}
			return "", nil, false
		},
		Sections: []fake.Section{sec},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer remove()

	r := Compare(
		&Side{Name: "a", Calls: []record.Call{{Service: "testalerts", Kind: record.Request, Method: "POST", Path: "/send", Status: 200}}},
		&Side{Name: "b"},
		nil,
	)
	if r.Summary == nil || r.Summary.Counts.Extra["alerts"] != 1 || len(r.Summary.Top) != 1 {
		t.Fatalf("expected extra section in summary: %+v", r.Summary)
	}
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var decoded Report
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Summary == nil || decoded.Summary.Counts.Extra["alerts"] != 1 || len(decoded.Extra["alerts"]) != 1 {
		t.Fatalf("extra section round-trip mismatch: %+v", decoded)
	}
}

type testAlertConfig struct{}

func (testAlertConfig) Check([]string) error { return nil }

func TestSummaryEdgeCasesRound1Fixes(t *testing.T) {
	statusOnly := ScenarioDifference(true, 0, false, 0)
	sOut := SummarizeScenario("crash", nil, statusOnly, "")
	if len(sOut.Top) != 1 || sOut.Top[0].Kind != "outcome_changed" || !strings.Contains(sOut.Top[0].Text, "ok true -> false") {
		t.Fatalf("unexpected ok-only scenario summary: %+v", sOut.Top)
	}

	rFiles := (&Report{
		A: "a", B: "b",
		Files: []FileDiff{
			{Path: "edited-on-branch.txt", B: &FileView{Change: "changed", Size: 10, SHA256: "b"}},
			{Path: "edited-on-base.txt", A: &FileView{Change: "changed", Size: 10, SHA256: "a"}},
			{Path: "added-on-branch.txt", B: &FileView{Change: "added", Size: 10, SHA256: "c"}},
			{Path: "added-on-base.txt", A: &FileView{Change: "added", Size: 10, SHA256: "d"}},
		},
	}).BuildSummary()
	fileTexts := map[string]SummaryItem{}
	for _, it := range rFiles.Top {
		fileTexts[it.Target] = it
	}
	if fileTexts["edited-on-branch.txt"].Kind != "changed" || !strings.Contains(fileTexts["edited-on-branch.txt"].Text, "branch changed file") {
		t.Fatalf("expected branch changed file, got %+v", fileTexts["edited-on-branch.txt"])
	}
	if fileTexts["edited-on-base.txt"].Kind != "changed" || !strings.Contains(fileTexts["edited-on-base.txt"].Text, "branch did not change file") {
		t.Fatalf("expected branch did not change file, got %+v", fileTexts["edited-on-base.txt"])
	}
	if fileTexts["added-on-branch.txt"].Kind != "added" || fileTexts["added-on-base.txt"].Kind != "missing" {
		t.Fatalf("expected added/missing file kinds, got %+v", fileTexts)
	}

	rEmails := (&Report{
		A: "a", B: "b",
		Emails: []ItemDiff{
			{Change: "only_in_b", B: map[string]any{"subject": "Hi", "to": []any{"a@x.com", "b@x.com"}}},
			{Change: "only_in_b", B: map[string]any{"subject": "Hi", "to": []any{"a@x.com", "c@x.com"}}},
		},
	}).BuildSummary()
	if len(rEmails.Top) != 2 {
		t.Fatalf("distinct multi-recipient emails must not merge: %+v", rEmails.Top)
	}

	rDB := (&Report{
		A: "a", B: "b",
		Database: []RowDiff{
			{
				Table:  "orders",
				A:      &ChangeView{Kind: "update", Columns: map[string]FromTo{"status": {From: "new", To: "pending"}, "note": {From: "a", To: "same"}}},
				B:      &ChangeView{Kind: "update", Columns: map[string]FromTo{"status": {From: "new", To: "paid"}, "note": {From: "a", To: "same"}}},
				Fields: []Field{{Path: "after.status", A: "pending", B: "paid"}},
			},
		},
	}).BuildSummary()
	if !strings.Contains(rDB.Top[0].Text, "(status)") || strings.Contains(rDB.Top[0].Text, "note") {
		t.Fatalf("expected only changed column status in db summary, got %+v", rDB.Top[0].Text)
	}

	rRefs := (&Report{
		A: "a", B: "b",
		Database: []RowDiff{
			{Table: "orders", A: &ChangeView{Kind: "update"}, B: &ChangeView{Kind: "update"}, Fields: []Field{{Path: "after.status"}}, References: []Field{{Path: "after.user_id"}}},
			{Table: "orders", A: &ChangeView{Kind: "update"}, B: &ChangeView{Kind: "update"}, Fields: []Field{{Path: "after.status"}}, References: []Field{{Path: "after.user_id"}}},
		},
	}).BuildSummary()
	if !strings.Contains(rRefs.Top[0].Text, "2 ref mismatches") {
		t.Fatalf("expected plural ref mismatches in db summary, got %q", rRefs.Top[0].Text)
	}

	longPrefix := strings.Repeat("a", 50)
	sec := fake.Section{Name: "alerts", Title: "Alerts", Key: []string{"id"}, Label: []string{"channel"}, Required: []string{"channel"}}
	remove, err := fakes.Register(fake.Kind{
		Name:   "testlongalerts",
		Config: func() fake.Config { return testAlertConfig{} },
		Vars:   func(fake.Config) []string { return nil },
		Start:  func(fake.Config, *fake.Host) (fake.Instance, error) { return nil, nil },
		Entries: func(c record.Call) (string, []map[string]any, bool) {
			if c.Service == "testlongalerts" {
				return "alerts", []map[string]any{{"id": c.Path, "channel": c.Method}}, true
			}
			return "", nil, false
		},
		Sections: []fake.Section{sec},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer remove()
	rExtra := Compare(
		&Side{Name: "a"},
		&Side{Name: "b", Calls: []record.Call{
			{Service: "testlongalerts", Kind: record.Request, Method: longPrefix + "1", Path: "/1", Status: 200},
			{Service: "testlongalerts", Kind: record.Request, Method: longPrefix + "2", Path: "/2", Status: 200},
		}},
		nil,
	).BuildSummary()
	if len(rExtra.Top) != 2 {
		t.Fatalf("distinct long extra targets must not collapse: %+v", rExtra.Top)
	}

	rBlocked := (&Report{
		A: "a", B: "b",
		Blocked: []ItemDiff{{Change: "only_in_b", B: map[string]any{}}},
	}).BuildSummary()
	if strings.Contains(rBlocked.Top[0].Text, "<nil>") {
		t.Fatalf("blocked summary leaked <nil>: %q", rBlocked.Top[0].Text)
	}

	utf8Str := strings.Repeat("é", 49)
	trunc := compactSummaryValue(utf8Str)
	if !utf8.ValidString(trunc) {
		t.Fatalf("compactSummaryValue split UTF-8 rune: %q", trunc)
	}
}
