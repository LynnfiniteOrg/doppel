package diff

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/files"
	"github.com/LynnfiniteOrg/doppel/internal/record"
	"github.com/LynnfiniteOrg/doppel/internal/state"
)

func syntheticHTMLPage(pageIdx int, nonce, stamp string, edited bool) string {
	var b strings.Builder
	b.Grow(70 * 1024)
	fmt.Fprintf(&b, "<!DOCTYPE html>\n<html lang=\"en\">\n<head>\n")
	fmt.Fprintf(&b, "  <meta charset=\"utf-8\">\n")
	fmt.Fprintf(&b, "  <title>Ghost Blog Page %d</title>\n", pageIdx)
	fmt.Fprintf(&b, "  <meta name=\"csrf-token\" content=\"%s\">\n", nonce)
	fmt.Fprintf(&b, "  <meta name=\"generated-at\" content=\"%s\">\n", stamp)
	b.WriteString("</head>\n<body>\n<header><nav><a href=\"/\">Home</a> <a href=\"/about/\">About</a></nav></header>\n<main>\n")
	for sec := range 45 {
		fmt.Fprintf(&b, "<article class=\"post-card\" data-page=\"%d\" data-sec=\"%d\">\n", pageIdx, sec)
		fmt.Fprintf(&b, "  <h2>Section %d on Page %d</h2>\n", sec, pageIdx)
		for p := range 6 {
			if edited && sec == 22 && p == 3 {
				fmt.Fprintf(&b, "  <p class=\"lead\">UPDATED paragraph %d in section %d of page %d with revised copy for release verification.</p>\n", p, sec, pageIdx)
			} else {
				fmt.Fprintf(&b, "  <p>Standard paragraph %d in section %d of page %d describing editorial workflows, publishing pipelines, and cached assets.</p>\n", p, sec, pageIdx)
			}
		}
		fmt.Fprintf(&b, "  <footer><time datetime=\"%s\">Published</time> <a href=\"/p/%d-%d/\">Read more</a></footer>\n", stamp, pageIdx, sec)
		b.WriteString("</article>\n")
	}
	b.WriteString("</main>\n<footer><p>Copyright Example Publishing</p></footer>\n</body>\n</html>\n")
	return b.String()
}

func makeBenchTree(b *testing.B, contents map[string]string) *files.Tree {
	b.Helper()
	dir := b.TempDir()
	for p, c := range contents {
		full := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			b.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(c), 0o644); err != nil {
			b.Fatal(err)
		}
	}
	tr, err := files.Scan(dir)
	if err != nil {
		b.Fatal(err)
	}
	return tr
}

func makeControlCallsSide(name string, count int, stamp, noncePrefix string, edited bool) *Side {
	calls := make([]record.Call, 0, count)
	endpoints := []string{"/api/orders", "/api/posts", "/api/users", "/api/comments", "/api/invoices"}
	for i := range count {
		ep := endpoints[i%len(endpoints)]
		amount := json.Number(fmt.Sprintf("%d", 100+(i%50)*10))
		status := "ok"
		if edited && (i == count/4 || i == count/2 || i == 3*count/4) {
			amount = json.Number(fmt.Sprintf("%d", 999+i))
			status = "updated"
		}
		resp := map[string]any{
			"id":         fmt.Sprintf("item-%05d", i),
			"seq":        json.Number(fmt.Sprintf("%d", i)),
			"amount":     amount,
			"status":     status,
			"category":   ep[5:],
			"tags":       []any{"v1", ep[5:], fmt.Sprintf("bucket-%d", i%10)},
			"updated_at": stamp,
		}
		if i%3 != 0 {
			resp["request_id"] = fmt.Sprintf("%s-%06x", noncePrefix, i*7919)
		}
		calls = append(calls, record.Call{
			Service: "app",
			Kind:    record.Response,
			Method:  "POST",
			Path:    ep,
			Status:  200,
			Request: map[string]any{
				"actor":  fmt.Sprintf("user-%04d", i%80),
				"index":  json.Number(fmt.Sprintf("%d", i)),
				"action": "sync",
			},
			Response: resp,
		})
	}
	return &Side{Name: name, Calls: calls}
}

func BenchmarkPerfControlCalls(b *testing.B) {
	for _, count := range []int{500, 1500} {
		a := makeControlCallsSide("a", count, "2026-01-05T09:00:01Z", "reqA", false)
		branch := makeControlCallsSide("b", count, "2026-01-05T09:00:02Z", "reqB", true)
		control := makeControlCallsSide("c", count, "2026-01-05T09:00:03Z", "reqC", false)
		b.Run(fmt.Sprintf("%d", count), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				r := Compare(a, branch, control)
				if len(r.Responses) != 3 {
					b.Fatalf("got %d response diffs, want 3", len(r.Responses))
				}
			}
		})
	}
}

func BenchmarkPerfGhostBrowse(b *testing.B) {
	const pages = 14
	makeRespSide := func(name, nonce, stamp string, editSome bool) *Side {
		calls := make([]record.Call, pages)
		for i := range pages {
			edited := editSome && i%3 == 0
			html := syntheticHTMLPage(i, fmt.Sprintf("%s-%04x", nonce, i+1), stamp, edited)
			calls[i] = record.Call{
				Service:  "app",
				Kind:     record.Response,
				Method:   "GET",
				Path:     fmt.Sprintf("/page/%d/", i),
				Status:   200,
				Headers:  map[string]any{"content-type": "text/html; charset=utf-8"},
				Response: map[string]any{"html": html, "etag": fmt.Sprintf("W/\"%s-%d\"", nonce, i)},
			}
		}
		return &Side{Name: name, Calls: calls}
	}

	b.Run("responses_no_control", func(b *testing.B) {
		a := makeRespSide("a", "fixed", "2026-01-05T09:00:00Z", false)
		branch := makeRespSide("b", "fixed", "2026-01-05T09:00:00Z", true)
		b.ReportAllocs()
		for b.Loop() {
			r := Compare(a, branch, nil)
			if len(r.Responses) != 5 {
				b.Fatalf("got %d response diffs, want 5", len(r.Responses))
			}
		}
	})

	b.Run("responses_control", func(b *testing.B) {
		a := makeRespSide("a", "nonceA", "2026-01-05T09:00:01Z", false)
		branch := makeRespSide("b", "nonceB", "2026-01-05T09:00:02Z", true)
		control := makeRespSide("c", "nonceC", "2026-01-05T09:00:03Z", false)
		b.ReportAllocs()
		for b.Loop() {
			r := Compare(a, branch, control)
			if len(r.Responses) != 5 {
				b.Fatalf("got %d response diffs, want 5", len(r.Responses))
			}
		}
	})

	b.Run("files_control", func(b *testing.B) {
		baseMap := map[string]string{"static/style.css": "body { margin: 0; }\n"}
		aMap := map[string]string{"static/style.css": "body { margin: 0; }\n"}
		bMap := map[string]string{"static/style.css": "body { margin: 0; }\n"}
		cMap := map[string]string{"static/style.css": "body { margin: 0; }\n"}
		for i := range 12 {
			p := fmt.Sprintf("pages/page-%02d.html", i)
			aMap[p] = syntheticHTMLPage(i, fmt.Sprintf("tokA%04x", i+1), "2026-01-05T09:00:01Z", false)
			bMap[p] = syntheticHTMLPage(i, fmt.Sprintf("tokB%04x", i+1), "2026-01-05T09:00:02Z", i%3 == 0)
			cMap[p] = syntheticHTMLPage(i, fmt.Sprintf("tokC%04x", i+1), "2026-01-05T09:00:03Z", false)
		}
		base := makeBenchTree(b, baseMap)
		ta, tb, tc := makeBenchTree(b, aMap), makeBenchTree(b, bMap), makeBenchTree(b, cMap)
		a := &Side{Name: "a", BaseFiles: base, Files: ta}
		branch := &Side{Name: "b", BaseFiles: base, Files: tb}
		control := &Side{Name: "c", BaseFiles: base, Files: tc}
		b.ReportAllocs()
		for b.Loop() {
			r := Compare(a, branch, control)
			if len(r.Files) != 4 {
				b.Fatalf("got %d file diffs, want 4", len(r.Files))
			}
		}
	})
}

func makeGhostNewsletterSide(name string, count int, tokenPrefix, stamp string, edited bool) *Side {
	calls := make([]record.Call, count)
	bodyPrefix := "<html><body><h1>Weekly Digest</h1><p>" + strings.Repeat("Editorial summary text for readers. ", 40) + "</p>"
	for i := range count {
		subject := "Weekly Digest #42"
		if edited && i%100 == 0 {
			subject = "Weekly Digest #42 (Updated)"
		}
		tok := fmt.Sprintf("%s%06x", tokenPrefix, i*31337+17)
		html := fmt.Sprintf("%s<p>Sent %s</p><a href=\"https://example.com/u/%s\">Unsubscribe</a></body></html>", bodyPrefix, stamp, tok)
		calls[i] = record.Call{
			Service: "mail",
			Kind:    record.Request,
			Method:  "POST",
			Path:    "/emails",
			Status:  200,
			Request: map[string]any{
				"from":    "news@example.com",
				"to":      []any{fmt.Sprintf("member%04d@example.com", i)},
				"subject": subject,
				"html":    html,
				"headers": map[string]any{
					"X-Message-ID":     fmt.Sprintf("msg-%s-%04d", tokenPrefix, i),
					"List-Unsubscribe": fmt.Sprintf("<https://example.com/u/%s>", tok),
				},
			},
			Response: map[string]any{"id": fmt.Sprintf("em_%s_%04d", tokenPrefix, i)},
		}
	}
	return &Side{Name: name, Calls: calls}
}

func BenchmarkPerfGhostNewsletterControl(b *testing.B) {
	a := makeGhostNewsletterSide("a", 400, "a1b2", "2026-01-05T09:00:01Z", false)
	branch := makeGhostNewsletterSide("b", 400, "c3d4", "2026-01-05T09:00:02Z", true)
	control := makeGhostNewsletterSide("c", 400, "e5f6", "2026-01-05T09:00:03Z", false)
	b.ReportAllocs()
	for b.Loop() {
		r := Compare(a, branch, control)
		if len(r.Emails) != 4 {
			b.Fatalf("got %d email diffs, want 4", len(r.Emails))
		}
	}
}

func makeDBChangesSide(name string, rows int, stamp, tokPrefix string, mutateEvery int, extraRows int) *Side {
	baseRows := make([]state.Row, rows)
	forkRows := make([]state.Row, 0, rows+extraRows)
	for i := range rows {
		id := fmt.Sprintf("row-%05d", i)
		baseRows[i] = state.Row{
			"id":         id,
			"status":     "draft",
			"amount":     json.Number(fmt.Sprintf("%d", 100+i)),
			"updated_at": "2026-01-01T00:00:00Z",
			"token":      "orig",
		}
		amount := json.Number(fmt.Sprintf("%d", 200+i))
		if mutateEvery > 0 && i%mutateEvery == 0 {
			amount = json.Number(fmt.Sprintf("%d", 9000+i))
		}
		forkRows = append(forkRows, state.Row{
			"id":         id,
			"status":     "published",
			"amount":     amount,
			"updated_at": stamp,
			"token":      fmt.Sprintf("%s-%05x", tokPrefix, i*17+3),
		})
	}
	for i := range extraRows {
		id := fmt.Sprintf("extra-%s-%04d", name, i)
		forkRows = append(forkRows, state.Row{
			"id":         id,
			"status":     "inserted",
			"amount":     json.Number(fmt.Sprintf("%d", 50+i)),
			"updated_at": stamp,
			"token":      fmt.Sprintf("%s-x-%04x", tokPrefix, i+1),
		})
	}
	base := []state.Table{{Name: "orders", Key: []string{"id"}, Rows: baseRows}}
	fork := []state.Table{{Name: "orders", Key: []string{"id"}, Rows: forkRows}}
	return &Side{Name: name, Changes: Compute(base, fork)}
}

func BenchmarkPerfDatabaseDiff(b *testing.B) {
	b.Run("no_control_2000_changed_rows", func(b *testing.B) {
		a := makeDBChangesSide("a", 2000, "2026-01-05T09:00:00Z", "tok", 0, 50)
		branch := makeDBChangesSide("b", 2000, "2026-01-05T09:00:00Z", "tok", 1, 50)
		b.ReportAllocs()
		for b.Loop() {
			r := Compare(a, branch, nil)
			if len(r.Database) != 2100 {
				b.Fatalf("got %d db diffs, want 2100", len(r.Database))
			}
		}
	})

	b.Run("control_1000_noisy_rows", func(b *testing.B) {
		a := makeDBChangesSide("a", 1000, "2026-01-05T09:00:01Z", "tokA", 0, 0)
		branch := makeDBChangesSide("b", 1000, "2026-01-05T09:00:02Z", "tokB", 20, 0)
		control := makeDBChangesSide("c", 1000, "2026-01-05T09:00:03Z", "tokC", 0, 0)
		b.ReportAllocs()
		for b.Loop() {
			r := Compare(a, branch, control)
			if len(r.Database) != 50 {
				b.Fatalf("got %d db diffs, want 50", len(r.Database))
			}
		}
	})
}

func BenchmarkPerfExpectationsAndSummary(b *testing.B) {
	const numScenarios = 8
	reports := make([]ScenarioReport, numScenarios)
	summaryInputs := make([]ScenarioSummaryInput, numScenarios)
	for s := range numScenarios {
		a := makeDBChangesSide(fmt.Sprintf("a%d", s), 60, "2026-01-05T09:00:00Z", "tok", 0, 5)
		br := makeDBChangesSide(fmt.Sprintf("b%d", s), 60, "2026-01-05T09:00:00Z", "tok", 3, 5)
		a.Calls = makeControlCallsSide("a", 40, "2026-01-05T09:00:00Z", "req", false).Calls
		br.Calls = makeControlCallsSide("b", 40, "2026-01-05T09:00:00Z", "req", true).Calls
		rep := Compare(a, br, nil)
		name := fmt.Sprintf("scenario-%d", s)
		reports[s] = ScenarioReport{Name: name, Report: rep}
		summaryInputs[s] = ScenarioSummaryInput{Name: name, Report: rep}
	}

	savedJSON, err := json.Marshal(reports[0].Report)
	if err != nil {
		b.Fatal(err)
	}
	savedExpect, err := ParseExpectations(savedJSON)
	if err != nil {
		b.Fatal(err)
	}

	b.Run("SummarizeCheck", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			sum := SummarizeCheck(summaryInputs)
			if sum == nil || sum.Total == 0 {
				b.Fatal("expected non-empty summary")
			}
		}
	})

	b.Run("ExpectationsMatchSingleSaved", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			res := savedExpect.Match(reports[0].Report, nil)
			if !res.AsExpected {
				b.Fatalf("expected saved report to match: unmet=%d unexpected=%d", len(res.Unmet), len(res.Unexpected))
			}
		}
	})

	b.Run("ExpectationsMatchMultiScenario", func(b *testing.B) {
		multiExpect := &Expectations{}
		for _, sr := range reports {
			multiExpect.addSaved(sr.Name, sr.Report.Findings())
		}
		b.ReportAllocs()
		for b.Loop() {
			res, each := multiExpect.MatchScenarios(reports)
			if !res.AsExpected || len(each) != numScenarios {
				b.Fatalf("expected multi-scenario match: unmet=%d unexpected=%d", len(res.Unmet), len(res.Unexpected))
			}
		}
	})
}

func TestCanonicalEqualAndHashInvariants(t *testing.T) {
	refCanonical := func(v any) string {
		b, err := json.Marshal(v)
		if err != nil {
			return fmt.Sprintf("%#v", v)
		}
		return string(b)
	}
	values := []any{
		nil,
		true,
		false,
		0,
		1,
		-1,
		int64(0),
		int64(1),
		int64(9007199254740993),
		int32(1),
		uint8(1),
		uint64(9007199254740993),
		float32(1.5),
		float64(1.5),
		float64(0),
		float64(1),
		math.Copysign(0, -1),
		"",
		"plain",
		"+Inf",
		"0",
		"1",
		"<p>hello & \"world\"</p>\n\t\r\x00\x08\x0c\x1f",
		"é\u2028\u2029",
		"\ufffd",
		"\ufffd\ufffd",
		string([]byte{0xff}),
		string([]byte{0xfe}),
		string([]byte{0xff, 0xfe}),
		json.Number(""),
		json.Number("0"),
		json.Number("-0"),
		json.Number("1"),
		json.Number("1.0"),
		json.Number("01"),
		json.Number("9007199254740993"),
		json.Number("+Inf"),
		[]any(nil),
		[]any{},
		[]any{1, "a", nil},
		[]any{json.Number("1"), "a", nil},
		map[string]any(nil),
		map[string]any{},
		state.Row(nil),
		state.Row{},
		map[string]any{"a": 1, "b": "x"},
		state.Row{"b": "x", "a": json.Number("1")},
		map[string]any{string([]byte{0xff}): "v"},
		map[string]any{"\ufffd": "v"},
	}
	for _, v := range values {
		if got, want := canonical(v), refCanonical(v); got != want {
			t.Fatalf("canonical(%#v) = %q, want %q", v, got, want)
		}
	}
	for _, a := range values {
		ca := refCanonical(a)
		ha := hashCanonical(a)
		for _, b := range values {
			cb := refCanonical(b)
			wantEq := ca == cb
			if gotEq := equalCanonical(a, b); gotEq != wantEq {
				t.Fatalf("equalCanonical(%#v, %#v) = %v, want %v (canon %q vs %q)", a, b, gotEq, wantEq, ca, cb)
			}
			if wantEq && ha != hashCanonical(b) {
				t.Fatalf("hashCanonical mismatch for equal canonical values %#v and %#v (%q)", a, b, ca)
			}
		}
	}
}

func TestGeneralizeAndIsIDFieldMatchRegex(t *testing.T) {
	idxRe := regexp.MustCompile(`\[\d+\]`)
	idRe := regexp.MustCompile(`(^|[._])(id|[A-Za-z]+_id|[a-z]+Id)$`)
	paths := []string{
		"",
		"id",
		"Id",
		"user_id",
		"User_id",
		"USER_id",
		"userId",
		"UserId",
		"a.id",
		"a_id",
		"a.user_id",
		"a.userId",
		"a.UserId",
		"a.1_id",
		"a.foo1Id",
		"a.bar_baz_id",
		"a._id",
		"a..id",
		"a.order_ids",
		"response.orders[0].amount",
		"response.orders[12][345].id",
		"response.orders[].id",
		"response.orders[abc].id",
		"response.orders[12a].id",
		"[0][1][2]",
		"no_brackets",
		"unclosed[123",
	}
	for _, p := range paths {
		if got, want := generalize(p), idxRe.ReplaceAllString(p, "[*]"); got != want {
			t.Fatalf("generalize(%q) = %q, want %q", p, got, want)
		}
		if got, want := isIDField(p), idRe.MatchString(p); got != want {
			t.Fatalf("isIDField(%q) = %v, want %v", p, got, want)
		}
	}
}

func TestFastJSONObjectMatchesMarshalDecode(t *testing.T) {
	refJSONObject := func(v any) map[string]any {
		b, _ := json.Marshal(v)
		var m map[string]any
		_ = expectDecode(b, &m)
		return m
	}
	samples := []any{
		SetupDiff{Table: "users", A: &SetupSummary{TableAdded: true, Inserted: 3, ColumnsAdded: []string{"id"}}},
		RowDiff{
			Table: "orders",
			Key:   map[string]any{"id": "o1", "n": 42},
			A:     &ChangeView{Kind: "update", Columns: map[string]FromTo{"amount": {From: json.Number("100"), To: json.Number("200")}}},
			B:     &ChangeView{Kind: "update", Columns: map[string]FromTo{"amount": {From: json.Number("100"), To: json.Number("300")}}},
			Fields: []Field{
				{Path: "after.amount", A: json.Number("200"), B: json.Number("300")},
				{Path: "after.html", Text: "--- a\n+++ b\n", Omitted: &Omitted{A: OmittedValue{Bytes: 2000, SHA256: strings.Repeat("a", 64)}, B: OmittedValue{Bytes: 2005, SHA256: strings.Repeat("b", 64)}}},
			},
		},
		FileDiff{
			Path: "pages/index.html",
			A:    &FileView{Change: "added", Size: 1234, SHA256: strings.Repeat("1", 64), Metadata: map[string]string{"k": "v"}},
			B:    &FileView{Change: "added", Size: 1240, SHA256: strings.Repeat("2", 64), ETag: "e1"},
			Text: "--- a\n+++ b\n",
		},
		ItemDiff{
			Change: "changed",
			A:      map[string]any{"method": "POST", "status": 200, "body": map[string]any{"n": int64(7), "tags": []any{"x", nil, true}}},
			B:      map[string]any{"method": "POST", "status": 201, "body": map[string]any{"n": int64(8), "tags": []any{"x", nil, false}}},
			Fields: []Field{{Path: "status", A: 200, B: 201}},
		},
		ItemDiff{Change: "only_in_a", A: map[string]any{"bad": string([]byte{0xff})}},
		map[string]any{"table": "t", "key": map[string]any{"id": 1}, "column": "c", "a": FromTo{From: 1, To: 2}, "b": nil},
	}
	for i, s := range samples {
		got := jsonObject(s)
		want := refJSONObject(s)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("sample %d: jsonObject mismatch\ngot:  %#v\nwant: %#v", i, got, want)
		}
	}
}

func TestCompareRowsDuplicateKeysPreserveOrder(t *testing.T) {
	makeRow := func(k, v string) *entry {
		return newEntry("insert|"+k, "insert", map[string]any{"kind": "insert", "after": map[string]any{"id": k, "v": v}})
	}
	a := []*entry{makeRow(`["k1"]`, "a1"), makeRow(`["k1"]`, "a2"), makeRow(`["k2"]`, "a3")}
	b := []*entry{makeRow(`["k1"]`, "b1"), makeRow(`["k1"]`, "b2"), makeRow(`["k1"]`, "b3")}
	r := &Report{}
	diffs := r.compareRows("t", []string{"id"}, a, b)
	if len(diffs) != 4 {
		t.Fatalf("got %d diffs, want 4", len(diffs))
	}
	if diffs[0].A.Row["v"] != "a1" || diffs[0].B.Row["v"] != "b1" {
		t.Fatalf("first pair mismatch: A=%v B=%v", diffs[0].A.Row, diffs[0].B.Row)
	}
	if diffs[1].A.Row["v"] != "a2" || diffs[1].B.Row["v"] != "b2" {
		t.Fatalf("second pair mismatch: A=%v B=%v", diffs[1].A.Row, diffs[1].B.Row)
	}
	if diffs[2].A.Row["v"] != "a3" || diffs[2].B != nil {
		t.Fatalf("third diff mismatch: A=%v B=%v", diffs[2].A, diffs[2].B)
	}
	if diffs[3].A != nil || diffs[3].B.Row["v"] != "b3" {
		t.Fatalf("fourth diff mismatch: A=%v B=%v", diffs[3].A, diffs[3].B)
	}
}

func TestParallelPathsDeterministicAndMatchNaive(t *testing.T) {
	makeMultiTable := func(name, stamp, tok string, edit bool) *Side {
		tables := []string{"orders", "invoices", "events", "audits"}
		base := make([]state.Table, len(tables))
		fork := make([]state.Table, len(tables))
		for ti, tbl := range tables {
			bRows := make([]state.Row, 30)
			fRows := make([]state.Row, 30)
			for i := range 30 {
				id := fmt.Sprintf("%s-%03d", tbl, i)
				bRows[i] = state.Row{"id": id, "val": json.Number(fmt.Sprintf("%d", i)), "updated_at": "2026-01-01T00:00:00Z", "tok": "init"}
				val := json.Number(fmt.Sprintf("%d", i+100))
				if edit && i%10 == 0 {
					val = json.Number(fmt.Sprintf("%d", i+999))
				}
				fRows[i] = state.Row{"id": id, "val": val, "updated_at": stamp, "tok": fmt.Sprintf("%s-%02d-%04x", tok, ti, i+1)}
			}
			base[ti] = state.Table{Name: tbl, Key: []string{"id"}, Rows: bRows}
			fork[ti] = state.Table{Name: tbl, Key: []string{"id"}, Rows: fRows}
		}
		return &Side{Name: name, Changes: Compute(base, fork)}
	}

	side := func() (a, b, c *Side) {
		return makeMultiTable("a", "2026-01-05T09:00:01Z", "tokA", false),
			makeMultiTable("b", "2026-01-05T09:00:02Z", "tokB", true),
			makeMultiTable("c", "2026-01-05T09:00:03Z", "tokC", false)
	}
	sameEveryTime(t, "parallel_multitable", 10, side)
	equalReports(t, "parallel_multitable", side)

	baseMap := map[string]string{}
	aMap := map[string]string{}
	bMap := map[string]string{}
	cMap := map[string]string{}
	for i := range 6 {
		p := fmt.Sprintf("pages/p%d.html", i)
		baseMap[p] = "old\n"
		aMap[p] = syntheticHTMLPage(i, fmt.Sprintf("tokA%04x", i+1), "2026-01-05T09:00:01Z", false)
		bMap[p] = syntheticHTMLPage(i, fmt.Sprintf("tokB%04x", i+1), "2026-01-05T09:00:02Z", i%2 == 0)
		cMap[p] = syntheticHTMLPage(i, fmt.Sprintf("tokC%04x", i+1), "2026-01-05T09:00:03Z", false)
	}
	baseTree := tree(t, baseMap)
	aTree, bTree, cTree := tree(t, aMap), tree(t, bMap), tree(t, cMap)
	fileSides := func() (a, b, c *Side) {
		return &Side{Name: "a", BaseFiles: baseTree, Files: aTree},
			&Side{Name: "b", BaseFiles: baseTree, Files: bTree},
			&Side{Name: "c", BaseFiles: baseTree, Files: cTree}
	}
	sameEveryTime(t, "parallel_files", 5, fileSides)
	a, b, c := fileSides()
	r := Compare(a, b, c)
	if len(r.Files) != 3 {
		t.Fatalf("got %d file diffs, want 3", len(r.Files))
	}
}
