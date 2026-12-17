package diff

import (
	"encoding/json"
	"strings"
	"testing"
)

func fileReport(files ...FileDiff) *Report {
	return &Report{A: "base", B: "branch", Setup: []SetupDiff{}, Database: []RowDiff{}, Files: files, Calls: []ItemDiff{}, Emails: []ItemDiff{},
		Responses: []ItemDiff{}, Blocked: []ItemDiff{}, Noise: []string{}, Warnings: []string{}}
}

func added(size int64, content string) *FileView {
	return &FileView{Change: "added", Size: size, SHA256: sha(content)}
}

var receiptDiff = FileDiff{Path: "receipts/b1.txt", A: added(9, "Amount: 1"), B: added(10, "Amount: 10"),
	Text: "--- a/receipts/b1.txt\n+++ b/receipts/b1.txt\n@@ -1 +1 @@\n-Amount: 1\n+Amount: 10\n"}

var termsDiff = FileDiff{Path: "terms.txt", B: &FileView{Change: "removed", Size: 6, SHA256: sha("Terms\n")},
	Text: "--- a/terms.txt\n+++ /dev/null\n@@ -1 +0,0 @@\n-Terms\n"}

func TestSavedFileExpectationsRoundTrip(t *testing.T) {
	r := fileReport(receiptDiff, termsDiff)
	diffJSON := jsonBytes(t, r)
	checkJSON := jsonBytes(t, map[string]any{"changed": true, "snapshot": "base", "snapshot_built": false, "kept": false, "duration_ms": 1,
		"forks": []string{"x", "y"}, "base": map[string]any{"ok": true, "exit_code": 0}, "branch": map[string]any{"ok": true, "exit_code": 0}, "diff": r})
	for name, saved := range map[string][]byte{"diff": diffJSON, "check": checkJSON} {
		e := expectations(t, string(saved))
		res := e.Match(r, nil)
		if !res.AsExpected || len(res.Expected) != 2 || res.Expected[0].Section != "files" || res.Expected[0].Expectation != "saved:files:1" {
			t.Fatalf("%s: the saved files should approve themselves: %+v", name, res)
		}

		r.Expectations = res
		again, err := json.Marshal(r)
		r.Expectations = nil
		if err != nil {
			t.Fatal(err)
		}
		if res := expectations(t, string(again)).Match(r, nil); !res.AsExpected || len(res.Expected) != 2 {
			t.Fatalf("%s: a saved report with expectations: %+v", name, res)
		}
	}
}

func TestFileExpectationsStayOnOneFile(t *testing.T) {
	saved := jsonBytes(t, fileReport(receiptDiff))
	e := expectations(t, string(saved))
	res := e.Match(fileReport(receiptDiff, termsDiff), nil)
	if res.AsExpected || len(res.Expected) != 1 || len(res.Unexpected) != 1 || res.Unexpected[0].Difference["path"] != "terms.txt" {
		t.Fatalf("another file must stay unexpected: %+v", res)
	}
	other := receiptDiff
	other.B = added(11, "Amount: 100")
	res = e.Match(fileReport(other), nil)
	if res.AsExpected || len(res.Expected) != 0 || len(res.Unmet) != 1 || len(res.Unexpected) != 1 {
		t.Fatalf("other content at the same path must not be approved: %+v", res)
	}
	moved := receiptDiff
	moved.Path = "receipts/b2.txt"
	if res := e.Match(fileReport(moved), nil); res.AsExpected || len(res.Unmet) != 1 || len(res.Unexpected) != 1 {
		t.Fatalf("the same content at another path must not be approved: %+v", res)
	}
}

func TestHandwrittenFileExpectations(t *testing.T) {
	side := func(v *FileView) string {
		b, _ := json.Marshal(v)
		return string(b)
	}
	rule := func(path, extra string) string {
		return `{"expect":[{"id":"receipt","section":"files","match":{"path":"` + path + `","a":` + side(receiptDiff.A) + `,"b":` + side(receiptDiff.B) + extra + `}}]}`
	}
	r := fileReport(receiptDiff, termsDiff)
	res := expectations(t, rule("receipts/b1.txt", "")).Match(r, nil)
	if len(res.Expected) != 1 || res.Expected[0].Expectation != "receipt" || len(res.Unexpected) != 1 || res.Unexpected[0].Difference["path"] != "terms.txt" {
		t.Fatalf("a rule names one file and its contents: %+v", res)
	}
	text, _ := json.Marshal(receiptDiff.Text)
	if res := expectations(t, rule("receipts/b1.txt", `,"text":`+string(text))).Match(r, nil); len(res.Expected) != 1 {
		t.Fatalf("the exact text matches too: %+v", res)
	}
	for _, miss := range []string{rule("receipts/b2.txt", ""), rule("receipts/b1.txt", `,"text":"--- a/x\n"`),
		strings.Replace(rule("receipts/b1.txt", ""), receiptDiff.B.SHA256, sha("other"), 1)} {
		if res := expectations(t, miss).Match(r, nil); len(res.Expected) != 0 || len(res.Unmet) != 1 || res.Unmet[0].Reason != "no matching difference" {
			t.Fatalf("%s: %+v", miss, res)
		}
	}

	removed := `{"expect":[{"section":"files","match":{"path":"terms.txt","a":null,"b":` + side(termsDiff.B) + `}}]}`
	if res := expectations(t, removed).Match(r, nil); len(res.Expected) != 1 || res.Expected[0].Difference["path"] != "terms.txt" {
		t.Fatalf("%+v", res)
	}
}
