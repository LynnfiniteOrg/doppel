package cli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/diff"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

func emailReport(aRcpts, bRcpts []any) *diff.Report {
	side := func(name string, rcpts []any, subject string) *diff.Side {
		call := func(to []any, rcpts []any, subject string) record.Call {
			return record.Call{Service: "ses", Kind: record.Request, Method: "POST", Path: "/v2/email/outbound-emails", Status: 200, Request: map[string]any{
				"Destination": map[string]any{"ToAddresses": rcpts},
				"Content":     map[string]any{"Raw": map[string]any{"Message": map[string]any{"to": to, "subject": subject, "text": "x"}}},
			}}
		}
		only := []any{name + "@example.com", "bob@example.com"}
		return &diff.Side{Name: name, Calls: []record.Call{
			call([]any{"ann@example.com", "Bob <bob@example.com>"}, rcpts, subject),
			call(only, []any{name + "@example.com", rcpts[len(rcpts)-1]}, "Only here"),
		}}
	}
	return diff.Compare(side("a", aRcpts, "Hi"), side("b", bRcpts, "Hello"), nil)
}

func renderedEmails(r *diff.Report) []byte {
	var out bytes.Buffer
	renderDiff(&out, r)
	renderMarkdown(&out, r)
	for _, f := range r.Findings() {
		out.WriteString(findingLabel(f) + "\n")
	}
	return out.Bytes()
}

func TestEmailReportsWithoutNotSentToStayTheSame(t *testing.T) {
	both := []any{"ann@example.com", "bob@example.com"}
	golden(t, "emails", renderedEmails(emailReport(both, both)))
}

func TestEmailReportsSayWhoWasNotMailed(t *testing.T) {
	both, one := []any{"ann@example.com", "bob@example.com"}, []any{"ann@example.com"}
	r := emailReport(both, one)
	out := string(renderedEmails(r))
	for _, want := range []string{
		`changed: to ["ann@example.com","Bob \u003cbob@example.com\u003e"]: "Hi" (not sent to bob@example.com)`,
		`only in b: to ["b@example.com","bob@example.com"]: "Only here" (not sent to bob@example.com)`,
		`changed email: "Hi" to ann@example.com (+1) (not sent to bob@example.com)`,
		`added in branch: to ["b@example.com","bob@example.com"]: "Only here" (not sent to bob@example.com)`,
		`<summary>Changed: to [&#34;ann@example.com&#34;,&#34;Bob \u003cbob@example.com\u003e&#34;]: &#34;Hi&#34; (not sent to bob@example.com)</summary>`,
		`<summary>Added in branch: to [&#34;b@example.com&#34;,&#34;bob@example.com&#34;]: &#34;Only here&#34; (not sent to bob@example.com)</summary>`,
		`<summary>Missing from branch: to [&#34;a@example.com&#34;,&#34;bob@example.com&#34;]: &#34;Only here&#34;</summary>`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
	if strings.Contains(out, `only in a: to ["a@example.com","bob@example.com"]: "Only here" (not`) {
		t.Errorf("a mailed bob:\n%s", out)
	}
	if out := string(renderedEmails(emailReport(one, both))); strings.Contains(out, `"Hi" (not sent`) {
		t.Errorf("the branch mails bob again:\n%s", out)
	}
	for _, missed := range []string{"bob@example.com", "eve@example.com"} {
		e, err := diff.ParseExpectations([]byte(`{"expect":[{"section":"emails","match":{"change":"only_in_b","a":null,"b":{"to":["b@example.com","bob@example.com"],"subject":"Only here","not_sent_to":["` + missed + `"]}}}]}`))
		if err != nil {
			t.Fatal(err)
		}
		if got := len(e.Match(r, nil).Expected) == 1; got != (missed == "bob@example.com") {
			t.Errorf("a rule for %s matched: %v", missed, got)
		}
	}
}
