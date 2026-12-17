package diff

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"strings"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/record"
	"github.com/LynnfiniteOrg/doppel/internal/state"
)

func n(s string) json.Number { return json.Number(s) }

func slots(statuses ...string) state.Table {
	t := state.Table{Name: "slots", Key: []string{"id"}}
	for i, s := range statuses {
		t.Rows = append(t.Rows, state.Row{"id": n(string(rune('1' + i))), "status": s})
	}
	return t
}

func TestComputeChanges(t *testing.T) {
	base := []state.Table{slots("open", "open"), {Name: "log", Rows: []state.Row{{"m": "a"}}}}
	fork := []state.Table{
		{Name: "slots", Key: []string{"id"}, Rows: []state.Row{{"id": n("1"), "status": "booked"}, {"id": n("3"), "status": "open"}}},
		{Name: "log", Rows: []state.Row{{"m": "a"}, {"m": "a"}}},
	}
	c := Compute(base, fork)
	if c.Count() != 4 {
		t.Fatalf("want 4 changes (update, insert, delete, duplicate log row), got %d: %+v", c.Count(), c)
	}
	kinds := map[string]int{}
	for _, tc := range c {
		for _, ch := range tc.Changes {
			kinds[ch.Kind]++
		}
	}
	if kinds["update"] != 1 || kinds["insert"] != 2 || kinds["delete"] != 1 {
		t.Fatalf("kinds = %v", kinds)
	}
}

func TestSameChangesAreEqual(t *testing.T) {
	base := []state.Table{slots("open")}
	fork := []state.Table{slots("booked")}
	r := Compare(&Side{Name: "a", Changes: Compute(base, fork)}, &Side{Name: "b", Changes: Compute(base, fork)}, nil)
	if !r.Equal {
		t.Fatalf("want equal: %+v", r)
	}
}

func TestRowChangeShows(t *testing.T) {
	base := []state.Table{slots("open", "open")}
	a := Compute(base, []state.Table{slots("open", "open")})
	b := Compute(base, []state.Table{slots("open", "booked")})
	r := Compare(&Side{Name: "a", Changes: a}, &Side{Name: "b", Changes: b}, nil)
	if r.Equal || len(r.Database) != 1 {
		t.Fatalf("want one row diff: %+v", r.Database)
	}
	d := r.Database[0]
	if d.Table != "slots" || d.A != nil || d.B.Kind != "update" || d.B.Columns["status"].To != "booked" || d.Key["id"] != n("2") {
		t.Fatalf("unexpected diff: %+v %+v", d, d.B)
	}
}

func call(service, kind, method, path string, req, resp any) record.Call {
	return record.Call{Service: service, Kind: kind, Method: method, Path: path, Request: req, Status: 200, Response: resp}
}

func TestMissingCallAndEmail(t *testing.T) {
	common := []record.Call{
		call("stripe", record.Request, "POST", "/v1/payment_intents", map[string]any{"amount": "500"}, map[string]any{"id": "pi_1"}),
	}
	a := append(append([]record.Call{}, common...),
		call("stripe", record.Request, "POST", "/v1/refunds", map[string]any{"payment_intent": "pi_1"}, map[string]any{"id": "re_1"}),
		call("mail", record.Request, "POST", "/emails", map[string]any{"to": "x@example.com", "subject": "Refund"}, map[string]any{"id": "e1"}),
	)
	r := Compare(&Side{Name: "a", Calls: a}, &Side{Name: "b", Calls: common}, nil)
	if len(r.Calls) != 1 || r.Calls[0].Change != "only_in_a" || len(r.Emails) != 1 || r.Emails[0].Change != "only_in_a" {
		t.Fatalf("calls %+v emails %+v", r.Calls, r.Emails)
	}
	if to := r.Emails[0].A.(map[string]any)["to"].([]any)[0]; to != "x@example.com" {
		t.Fatalf("email to = %v", to)
	}
}

func TestChangedResponsePairs(t *testing.T) {
	a := []record.Call{call("app", record.Response, "GET", "/slots", nil, map[string]any{"count": n("3")})}
	b := []record.Call{call("app", record.Response, "GET", "/slots", nil, map[string]any{"count": n("2")})}
	r := Compare(&Side{Name: "a", Calls: a}, &Side{Name: "b", Calls: b}, nil)
	if len(r.Responses) != 1 || r.Responses[0].Change != "changed" || len(r.Responses[0].Fields) != 1 || r.Responses[0].Fields[0].Path != "response.count" {
		t.Fatalf("responses %+v", r.Responses)
	}
}

func TestControlNoise(t *testing.T) {
	base := []state.Table{{Name: "posts", Key: []string{"id"}}}
	post := func(id, created, title string) state.Table {
		return state.Table{Name: "posts", Key: []string{"id"}, Rows: []state.Row{{"id": id, "created": created, "title": title}}}
	}
	resp := func(id, title string) []record.Call {
		return []record.Call{call("app", record.Response, "POST", "/posts", map[string]any{"title": title}, map[string]any{"id": id, "title": title})}
	}
	a := &Side{Name: "a", Changes: Compute(base, []state.Table{post("x1", "10:00", "hi")}), Calls: resp("x1", "hi")}
	c := &Side{Name: "c", Changes: Compute(base, []state.Table{post("y2", "10:01", "hi")}), Calls: resp("y2", "hi")}
	same := &Side{Name: "b", Changes: Compute(base, []state.Table{post("z3", "10:02", "hi")}), Calls: resp("z3", "hi")}
	if r := Compare(a, same, c); !r.Equal {
		t.Fatalf("same code should be equal with a control: %+v", r)
	}
	if r := Compare(a, same, nil); r.Equal {
		t.Fatal("without a control the random ids should differ")
	}
	changed := &Side{Name: "b", Changes: Compute(base, []state.Table{post("z3", "10:02", "HI")}), Calls: resp("z3", "HI")}
	r := Compare(a, changed, c)
	if r.Equal || len(r.Database) != 1 || r.Database[0].A.Row["title"] != "hi" || r.Database[0].B.Row["title"] != "HI" || len(r.Responses) != 1 {
		t.Fatalf("title change should show: db %+v responses %+v", r.Database, r.Responses)
	}
	want := map[string]bool{"database.posts.created": true, "database.posts.id": true, "responses: POST /posts response.id": true}
	for _, p := range r.Noise {
		if !want[p] {
			t.Fatalf("unexpected noise %q in %v", p, r.Noise)
		}
		delete(want, p)
	}
	if len(want) != 0 {
		t.Fatalf("missing noise %v", want)
	}
}

func TestNoisyPathSegment(t *testing.T) {
	mk := func(id string) []record.Call {
		return []record.Call{call("app", record.Response, "GET", "/posts/"+id+"/comments", nil, map[string]any{"n": n("1")})}
	}
	r := Compare(&Side{Name: "a", Calls: mk("post7a1x")}, &Side{Name: "b", Calls: []record.Call{call("app", record.Response, "GET", "/posts/post9c3z/likes", nil, map[string]any{"n": n("1")})}}, &Side{Name: "c", Calls: mk("post8b2y")})

	if len(r.Responses) != 2 || r.Responses[0].A.(map[string]any)["path"] != "/posts/<noise>/comments" || r.Responses[1].B.(map[string]any)["path"] != "/posts/post9c3z/likes" {
		t.Fatalf("responses %+v", r.Responses)
	}
}

func TestNoiseStaysOnItsEndpoint(t *testing.T) {
	mk := func(slug string, comment string, profile string, order string) []record.Call {
		return []record.Call{
			call("app", record.Response, "POST", "/articles/"+slug+"/comments", nil, map[string]any{"id": comment}),
			call("app", record.Response, "POST", "/profiles/"+profile+"/follow", nil, map[string]any{"ok": true}),
			call("app", record.Response, "GET", "/orders/1", nil, map[string]any{"id": order}),
		}
	}
	a := &Side{Name: "a", Calls: mk("slug-a1b2", "cmt1a2b3", "alice", "o1")}
	c := &Side{Name: "c", Calls: mk("slug-c3d4", "cmt4c5d6", "alice", "o1")}
	b := &Side{Name: "b", Calls: mk("slug-e5f6", "cmt7e8f9", "bob", "o2")}
	r := Compare(a, b, c)

	if r.Equal || len(r.Responses) != 3 || r.Responses[1].Change != "changed" || r.Responses[1].Fields[0].Path != "response.id" {
		t.Fatalf("the follow and the order differences must show: %+v", r.Responses)
	}
}

func TestControlWithDifferentCountsIgnoresNothing(t *testing.T) {
	base := []state.Table{slots("open", "open")}
	a := &Side{Name: "a", Changes: Compute(base, []state.Table{slots("booked", "open")})}
	b := &Side{Name: "b", Changes: Compute(base, []state.Table{slots("open", "booked")})}
	c := &Side{Name: "c", Changes: Compute(base, []state.Table{slots("open", "open")})}
	r := Compare(a, b, c)
	if r.Equal || len(r.Database) != 2 || len(r.Noise) != 0 || len(r.Warnings) == 0 {
		t.Fatalf("want both row differences, no noise and a warning: %+v", r)
	}
}

func TestFailedMailIsACall(t *testing.T) {
	a := []record.Call{{Service: "mail", Kind: record.Request, Method: "POST", Path: "/emails", Status: 422, Request: map[string]any{"to": "x"}}}
	r := Compare(&Side{Name: "a", Calls: a}, &Side{Name: "b"}, nil)
	if len(r.Calls) != 1 || len(r.Emails) != 0 {
		t.Fatalf("calls %+v emails %+v", r.Calls, r.Emails)
	}
}

func TestSMTPMessageIsAnEmail(t *testing.T) {
	smtp := func(text string) record.Call {
		return record.Call{Service: "mail", Kind: record.Request, Method: "SMTP", Path: "DATA", Status: 250,
			Request: map[string]any{"to": []any{"x@example.com"}, "subject": "Refund", "text": text}, Response: map[string]any{"id": "e1"}}
	}
	refused := record.Call{Service: "mail", Kind: record.Request, Method: "SMTP", Path: "RCPT", Status: 503, Request: "TO:<x@example.com>"}
	r := Compare(&Side{Name: "a", Calls: []record.Call{smtp("We refunded you"), refused}}, &Side{Name: "b", Calls: []record.Call{smtp("We refunded you $5")}}, nil)
	if len(r.Emails) != 1 || r.Emails[0].Change != "changed" || r.Emails[0].Fields[0].Path != "text" || len(r.Calls) != 1 || r.Calls[0].Change != "only_in_a" {
		t.Fatalf("emails %+v calls %+v", r.Emails, r.Calls)
	}
	resend := email("Refund", "We refunded you")
	if r := Compare(&Side{Name: "a", Calls: []record.Call{smtp("We refunded you")}}, &Side{Name: "b", Calls: []record.Call{resend}}, nil); !r.Equal {
		t.Fatalf("the same email through SMTP and Resend must compare equal: %+v", r.Emails)
	}
}

func email(subject, text string) record.Call {
	return record.Call{Service: "mail", Kind: record.Request, Method: "POST", Path: "/emails", Status: 200,
		Request: map[string]any{"to": "x@example.com", "subject": subject, "text": text}}
}

func TestEmailNoiseStaysOnItsEmail(t *testing.T) {
	a := &Side{Name: "a", Calls: []record.Call{email("Welcome", "token t1"), email("Receipt", "You paid $50")}}
	c := &Side{Name: "c", Calls: []record.Call{email("Welcome", "token t2"), email("Receipt", "You paid $50")}}
	b := &Side{Name: "b", Calls: []record.Call{email("Welcome", "token t3"), email("Receipt", "You paid $5000")}}
	r := Compare(a, b, c)
	if r.Equal || len(r.Emails) != 1 || r.Emails[0].Fields[0].Path != "text" {
		t.Fatalf("the receipt change must show: %+v", r.Emails)
	}
}

func TestWildcardDoesNotLeakOntoExactPath(t *testing.T) {
	mk := func(id, featured string) []record.Call {
		return []record.Call{
			call("app", record.Response, "GET", "/posts/"+id, nil, map[string]any{"id": id}),
			call("app", record.Response, "GET", "/posts/featured", nil, map[string]any{"id": featured}),
		}
	}
	r := Compare(&Side{Name: "a", Calls: mk("rec1a2b3", "p1")}, &Side{Name: "b", Calls: mk("rec7c8d9", "p2")}, &Side{Name: "c", Calls: mk("rec4e5f6", "p1")})
	if r.Equal || len(r.Responses) != 1 || r.Responses[0].A.(map[string]any)["path"] != "/posts/featured" {
		t.Fatalf("the featured post change must show: %+v", r.Responses)
	}
}

func TestControlWithDifferentChangesIgnoresNothing(t *testing.T) {
	base := []state.Table{{Name: "slots", Key: []string{"id"}, Rows: []state.Row{
		{"id": n("1"), "status": "open", "price": n("5")}, {"id": n("2"), "status": "open", "price": n("5")},
	}}}
	row := func(id, status, price string) state.Row {
		return state.Row{"id": n(id), "status": status, "price": n(price)}
	}
	tbl := func(rows ...state.Row) []state.Table {
		return []state.Table{{Name: "slots", Key: []string{"id"}, Rows: rows}}
	}
	for name, c := range map[string][]state.Table{
		"insert instead of update": tbl(row("1", "open", "5"), row("2", "open", "5"), row("3", "open", "5")),
		"another column":           tbl(row("1", "open", "9"), row("2", "open", "5")),
	} {
		a := &Side{Name: "a", Changes: Compute(base, tbl(row("1", "booked", "5"), row("2", "open", "5")))}
		b := &Side{Name: "b", Changes: Compute(base, tbl(row("1", "cancelled", "5"), row("2", "open", "5")))}
		if r := Compare(a, b, &Side{Name: "c", Changes: Compute(base, c)}); r.Equal || len(r.Noise) != 0 {
			t.Fatalf("%s: want a difference and no noise: %+v", name, r)
		}
	}
}

func intent(booking, amount string) record.Call {
	return call("stripe", record.Request, "POST", "/v1/payment_intents", map[string]any{"amount": amount, "metadata": map[string]any{"booking": booking}}, map[string]any{"amount": amount})
}

func TestNoiseInOneRowDoesNotHideAnother(t *testing.T) {
	base := []state.Table{{Name: "jobs", Key: []string{"id"}}}
	jobs := func(token, amount string) []state.Table {
		return []state.Table{{Name: "jobs", Key: []string{"id"}, Rows: []state.Row{
			{"id": n("1"), "payload": map[string]any{"token": token}},
			{"id": n("2"), "payload": map[string]any{"amount": n(amount)}},
		}}}
	}
	a := &Side{Name: "a", Changes: Compute(base, jobs("t1", "500"))}
	c := &Side{Name: "c", Changes: Compute(base, jobs("t2", "500"))}
	b := &Side{Name: "b", Changes: Compute(base, jobs("t3", "50000"))}
	r := Compare(a, b, c)
	if r.Equal || len(r.Database) != 1 || r.Database[0].Key["id"] != n("2") {
		t.Fatalf("job 2's amount must show: %+v", r)
	}
	if same := Compare(a, &Side{Name: "b", Changes: Compute(base, jobs("t3", "500"))}, c); !same.Equal {
		t.Fatalf("only the token differs, which is noise: %+v", same)
	}
}

func TestUnwrittenColumnsAreNotNoise(t *testing.T) {
	row := func(id, status, price string) state.Row {
		return state.Row{"id": n(id), "status": status, "price": n(price)}
	}
	tbl := func(rows ...state.Row) []state.Table {
		return []state.Table{{Name: "slots", Key: []string{"id"}, Rows: rows}}
	}
	base := tbl(row("1", "open", "5"), row("2", "open", "9"))
	a := &Side{Name: "a", Changes: Compute(base, tbl(row("1", "booked", "5"), row("2", "open", "9")))}
	c := &Side{Name: "c", Changes: Compute(base, tbl(row("1", "open", "5"), row("2", "booked", "9")))}
	b := &Side{Name: "b", Changes: Compute(base, tbl(row("1", "booked", "7"), row("2", "open", "9")))}
	r := Compare(a, b, c)
	if r.Equal {
		t.Fatalf("b's price change must show: %+v", r)
	}
	for _, name := range r.Noise {
		if name == "database.slots.price" {
			t.Fatalf("price was never written, so it can't be noise: %v", r.Noise)
		}
	}
}

func TestRowViewShowsOnlyColumnsTheForkChanged(t *testing.T) {
	tbl := func(status, updated string) []state.Table {
		return []state.Table{{Name: "bookings", Key: []string{"id"}, Rows: []state.Row{{"id": n("1"), "status": status, "updated_at": updated}}}}
	}
	base := tbl("open", "2026-01-01T00:00:00Z")
	a := &Side{Name: "a", Changes: Compute(base, tbl("booked", "2026-01-02T00:00:00Z"))}
	c := &Side{Name: "c", Changes: Compute(base, tbl("booked", "2026-01-03T00:00:00Z"))}
	for _, tc := range []struct {
		updated string
		want    []string
	}{
		{"2026-01-01T00:00:00Z", []string{"status"}},
		{"2026-01-04T00:00:00Z", []string{"status", "updated_at"}},
	} {
		b := &Side{Name: "b", Changes: Compute(base, tbl("cancelled", tc.updated))}
		r := Compare(a, b, c)
		if len(r.Database) != 1 || r.Database[0].B == nil {
			t.Fatalf("want one row with a b view: %+v", r.Database)
		}
		d := r.Database[0]
		if len(d.Fields) != 1 || d.Fields[0].Path != "after.status" {
			t.Fatalf("fields = %v, want [after.status]", d.Fields)
		}
		if got := sortedKeys(d.B.Columns); fmt.Sprint(got) != fmt.Sprint(tc.want) {
			t.Fatalf("b updated_at %s: b columns = %v, want %v", tc.updated, d.B.Columns, tc.want)
		}
		if ft, ok := d.B.Columns["updated_at"]; ok && ft.To != noiseValue {
			t.Fatalf("b's noisy time must stay masked: %+v", ft)
		}
	}
}

func postsAndComment(p1, p2, target string) []state.Table {
	return []state.Table{
		{Name: "posts", Key: []string{"id"}, Rows: []state.Row{{"id": p1, "title": "first"}, {"id": p2, "title": "second"}}},
		{Name: "comments", Key: []string{"id"}, Rows: []state.Row{{"id": "cm" + target + "x", "post": target, "text": "nice"}}},
	}
}

func TestEmailAttachmentsAndScheduleAreCompared(t *testing.T) {
	send := func(extra map[string]any) []record.Call {
		body := map[string]any{"to": "x@example.com", "subject": "Invite", "text": "See you"}
		for k, v := range extra {
			body[k] = v
		}
		return []record.Call{{Service: "mail", Kind: record.Request, Method: "POST", Path: "/emails", Status: 200, Request: body}}
	}
	a := &Side{Name: "a", Calls: send(nil)}
	b := &Side{Name: "b", Calls: send(map[string]any{"scheduled_at": "2027-06-01T00:00:00Z", "attachments": []any{map[string]any{"filename": "invoice.pdf"}}})}
	if r := Compare(a, b, nil); r.Equal || len(r.Emails) != 1 {
		t.Fatalf("the attachment and schedule must show: %+v", r)
	}
}

func TestLargePageWithTokenIsCheap(t *testing.T) {
	page := func(csrf, footer string) []record.Call {
		var b strings.Builder
		b.WriteString(`<html><head><meta name="csrf-token" content="` + csrf + `"></head><body>`)
		for i := 0; i < 4000; i++ {
			fmt.Fprintf(&b, `<p class="row">Item %d costs %d</p>`, i, i*3)
		}
		b.WriteString(`<input name="authenticity_token" value="` + csrf + `">` + footer + `</body></html>`)
		return []record.Call{{Service: "app", Kind: record.Response, Method: "GET", Path: "/", Status: 200, Response: b.String()}}
	}
	start := time.Now()
	a := &Side{Name: "a", Calls: page("Ab3dEf9h-Jk2", "ok")}
	c := &Side{Name: "c", Calls: page("Zx8_Cv7bNm1q", "ok")}
	if r := Compare(a, &Side{Name: "b", Calls: page("Qw4ErTy6uI0p", "ok")}, c); !r.Equal {
		t.Fatalf("only the token differs: %+v", r.Warnings)
	}
	if r := Compare(a, &Side{Name: "b", Calls: page("Qw4ErTy6uI0p", "changed")}, c); r.Equal {
		t.Fatal("a changed footer must show")
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("took %s", d)
	}
}

func blocked(method, host, path string) record.Call {
	return record.Call{Service: "blocked", Kind: record.Request, Method: method, Host: host, Path: path, Status: 403}
}

func TestBlockedCalls(t *testing.T) {
	common := []record.Call{call("stripe", record.Request, "POST", "/v1/refunds", nil, map[string]any{"id": "re_1"})}
	b := append(append([]record.Call{}, common...), blocked("CONNECT", "api.vendor.test:443", ""), blocked("GET", "plain.vendor.test:80", "/v1/x"))
	r := Compare(&Side{Name: "a", Calls: common}, &Side{Name: "b", Calls: b}, nil)
	if r.Equal || len(r.Calls) != 0 || len(r.Blocked) != 2 || r.Blocked[0].Change != "only_in_b" || r.Blocked[1].Change != "only_in_b" {
		t.Fatalf("calls %+v blocked %+v", r.Calls, r.Blocked)
	}
	connect := r.Blocked[0].B.(map[string]any)
	if connect["host"] != "api.vendor.test:443" || connect["method"] != "CONNECT" || connect["path"] != nil {
		t.Fatalf("blocked CONNECT shown as %+v", connect)
	}
	if r := Compare(&Side{Name: "a", Calls: b}, &Side{Name: "b", Calls: b}, nil); !r.Equal {
		t.Fatalf("the same blocked calls should be equal: %+v", r.Blocked)
	}

	a := []record.Call{blocked("CONNECT", "one.test:443", "")}
	c := []record.Call{blocked("CONNECT", "two.test:443", "")}
	other := []record.Call{blocked("CONNECT", "three.test:443", "")}
	r = Compare(&Side{Name: "a", Calls: a}, &Side{Name: "b", Calls: other}, &Side{Name: "c", Calls: c})
	if r.Equal || len(r.Blocked) != 2 || len(r.Noise) != 0 {
		t.Fatalf("a different host must show: blocked %+v noise %v", r.Blocked, r.Noise)
	}
}

func rid(r *rand.Rand) string {
	const cs = "abcdefghijklmnopqrstuvwxyz0123456789"
	b := make([]byte, 12)
	for i := range b {
		b[i] = cs[r.Intn(len(cs))]
	}
	return string(b)
}

func bigPage(seed int64, rows int, numbered bool) []record.Call {
	r := rand.New(rand.NewSource(seed))
	var b strings.Builder
	b.WriteString("<html><body><table>")
	for i := 0; i < rows; i++ {
		if numbered {
			fmt.Fprintf(&b, `<tr><td>Row %d</td><td><a href="/items/%s">open</a></td></tr>`, i, rid(r))
		} else {
			fmt.Fprintf(&b, `<tr><td>Same</td><td><a href="/items/%s">open</a></td></tr>`, rid(r))
		}
	}
	b.WriteString("</table></body></html>")
	return []record.Call{{Service: "app", Kind: record.Response, Method: "GET", Path: "/", Status: 200, Response: b.String()}}
}

func TestControlManyRowTokens(t *testing.T) {
	for _, numbered := range []bool{true, false} {
		t.Run(fmt.Sprint(numbered), func(t *testing.T) {
			a := &Side{Name: "a", Calls: bigPage(1, 30000, numbered)}
			c := &Side{Name: "c", Calls: bigPage(2, 30000, numbered)}
			b := &Side{Name: "b", Calls: bigPage(3, 30000, numbered)}
			start := time.Now()
			if r := Compare(a, b, c); !r.Equal {
				t.Fatalf("per-row tokens should be noise: %v", r.Warnings)
			}
			if elapsed := time.Since(start); elapsed > 5*time.Second {
				t.Fatalf("2 MB comparison took %s", elapsed)
			}
			b.Calls[0].Response = strings.Replace(b.Calls[0].Response.(string), ">open<", ">closed<", 1)
			if Compare(a, b, c).Equal {
				t.Fatal("changed row text must show")
			}
		})
	}
}

func TestControlPluralIntegerReferences(t *testing.T) {
	for _, names := range [][2]string{{"categories", "category"}, {"movies", "movie"}} {
		t.Run(names[0], func(t *testing.T) {
			resource, entity := names[0], names[1]
			base := []state.Table{{Name: resource, Key: []string{"id"}}, {Name: "articles", Key: []string{"id"}}}
			side := func(name, id, ref string) *Side {
				return &Side{Name: name,
					Changes: Compute(base, []state.Table{
						{Name: resource, Key: []string{"id"}, Rows: []state.Row{{"id": n(id), "name": "News"}}},
						{Name: "articles", Key: []string{"id"}, Rows: []state.Row{{"id": n("1"), entity + "_id": n(ref), "title": "Hello"}}},
					}),
					Calls: []record.Call{call("app", record.Response, "GET", "/feed", nil, map[string]any{entity: map[string]any{"id": n(id), "link": "/" + resource + "/" + ref}})},
				}
			}
			a, c := side("a", "5", "5"), side("c", "9", "9")
			if !Compare(a, side("b", "7", "7"), c).Equal {
				t.Fatal("consistent plural reference should match")
			}
			wrong := side("b", "7", "8")
			if Compare(a, wrong, c).Equal {
				t.Fatal("wrong plural reference must show")
			}

			a.Calls, c.Calls, wrong.Calls = nil, nil, nil
			same := side("b", "7", "7")
			same.Calls = nil
			if !Compare(a, same, c).Equal {
				t.Fatal("consistent table reference should match")
			}
			if Compare(a, wrong, c).Equal {
				t.Fatal("wrong table reference must show without response evidence")
			}

		})
	}
}

func TestJSONEncodedNumericNoise(t *testing.T) {
	base := []state.Table{{Name: "auxiliary._logs", Key: []string{"id"}}}
	side := func(name, data string) *Side {
		return &Side{Name: name, Changes: Compute(base, []state.Table{{
			Name: "auxiliary._logs", Key: []string{"id"},
			Rows: []state.Row{{"id": n("1"), "data": data}},
		}})}
	}
	for _, nums := range [][3]string{
		{"105.78716", "105.12316", "106.983136"},
		{"105.78716", "106.983136", "9.2"},
		{"0.123", "0.456", "12"},
		{"-105.5", "-105.6", "2e+3"},
		{"1.2e-10", "1.3e-10", "-9E+20"},
	} {
		t.Run(strings.Join(nums[:], "/"), func(t *testing.T) {
			data := func(num string) string {
				return `{"status":200,"nested":{"execTime":` + num + `,"amount":500},"message":"ok"}`
			}
			a, c := side("a", data(nums[0])), side("c", data(nums[1]))
			b := side("b", data(nums[2]))
			if r := Compare(a, b, c); !r.Equal || len(r.Noise) == 0 || len(r.Warnings) != 0 {
				t.Fatalf("varying whole JSON number should be noise: %+v", r)
			}
			if r := Compare(a, b, nil); r.Equal {
				t.Fatal("numbers must differ without a control")
			}
			if r := Compare(a, b, side("c", data(nums[0]))); r.Equal {
				t.Fatal("an unchanged control must not teach numeric noise")
			}
			for name, changed := range map[string]string{
				"preceding field": strings.Replace(data(nums[2]), `"status":200`, `"status":400`, 1),
				"following field": strings.Replace(data(nums[2]), `"amount":500`, `"amount":501`, 1),
				"string field":    strings.Replace(data(nums[2]), `"ok"`, `"failed"`, 1),
				"missing field":   strings.Replace(data(nums[2]), `,"amount":500`, ``, 1),
				"added field":     strings.Replace(data(nums[2]), `"amount":500`, `"amount":500,"extra":true`, 1),
				"boolean":         data("true"), "null": data("null"), "quoted": data(`"42"`),
				"injected fields": data(`42,"amount":501,"other":12`),
				"invalid number":  data("01"),
			} {
				t.Run(name, func(t *testing.T) {
					if r := Compare(a, side("b", changed), c); r.Equal || len(r.Database) != 1 {
						t.Fatalf("semantic change must remain visible: %+v", r)
					}
				})
			}
		})
	}
}

func TestJSONNumericNoiseRetainsQuotedContext(t *testing.T) {
	for _, prefix := range []string{"", "note:", `escaped\"quote:`, `backslash\\:`} {
		t.Run(prefix, func(t *testing.T) {
			value := func(token string) string {
				return `{"token":"` + prefix + token + `","status":200,"number":105.5}`
			}
			tpl := newTemplate(value("123456"), value("789012"))
			if tpl == nil || tpl.captures(value("abc123")) == nil {
				t.Fatal("quoted numeric tokens must retain bounded string noise")
			}
			if tpl.captures(strings.Replace(value("abc123"), "200", "400", 1)) != nil {
				t.Fatal("stable adjacent number must remain literal")
			}
		})
	}
}

func TestScalarJSONNumericNoise(t *testing.T) {
	tpl := newTemplate("105.78716", "105.12316")
	if tpl == nil || tpl.captures("106.983136") == nil || tpl.captures("-2E+3") == nil {
		t.Fatal("standalone JSON numbers need a whole-number template")
	}
	for _, changed := range []string{`{"status":"failed"}`, `"106.983136"`, "true", "null", "abc123", "01"} {
		if tpl.captures(changed) != nil {
			t.Fatalf("standalone numeric noise must reject %q", changed)
		}
	}
}

func TestCompareLeavesSidesUnchanged(t *testing.T) {
	base := []state.Table{{Name: "posts", Key: []string{"id"}}}
	side := func(name, id, title, token string) *Side {
		posts := []state.Table{{Name: "posts", Key: []string{"id"}, Rows: []state.Row{{"id": id, "title": title}}}}
		calls := []record.Call{
			call("app", record.Response, "POST", "/posts", map[string]any{"title": title}, map[string]any{"id": id, "title": title}),
			call("app", record.Response, "GET", "/posts/"+id, nil, map[string]any{"id": id, "title": title}),
			email("Welcome", "token "+token+" for post "+id),
		}
		return &Side{Name: name, Changes: Compute(base, posts), Calls: calls}
	}
	fresh := func() (a, b, c *Side) {
		return side("a", "pa1aaaa", "hi", "t1"), side("b", "pb1bbbb", "HI", "t3"), side("c", "pc1cccc", "hi", "t2")
	}
	asJSON := func(r *Report) string {
		data := jsonBytes(t, r)
		return string(data)
	}
	a, b, c := fresh()
	plain, controlled := asJSON(Compare(a, b, nil)), asJSON(Compare(a, b, c))
	if again := asJSON(Compare(a, b, nil)); again != plain {
		t.Fatalf("comparing again without the control gave\n%s\nnot\n%s", again, plain)
	}
	fa, fb, fc := fresh()
	if want := asJSON(Compare(fa, fb, fc)); controlled != want {
		t.Fatalf("with the control after comparing without it:\n%s\nfresh sides:\n%s", controlled, want)
	}
	if r := Compare(a, b, c); r.Equal || len(r.Noise) == 0 {
		t.Fatalf("the fixture should have noise and a real change: %+v", r)
	}
}

func TestControlUnicodeStringsKeepStableText(t *testing.T) {
	base := []state.Table{{Name: "receipts", Key: []string{"id"}}}
	surfaces := map[string]func(name, text string) *Side{
		"response": func(name, text string) *Side {
			return &Side{Name: name, Calls: []record.Call{call("app", record.Response, "GET", "/receipt", nil, map[string]any{"text": text})}}
		},
		"email": func(name, text string) *Side {
			return &Side{Name: name, Calls: []record.Call{email("Receipt", text)}}
		},
		"database": func(name, text string) *Side {
			return &Side{Name: name, Changes: Compute(base, []state.Table{{Name: "receipts", Key: []string{"id"},
				Rows: []state.Row{{"id": n("1"), "text": text}}}})}
		},
	}
	for surface, side := range surfaces {
		t.Run(surface, func(t *testing.T) {
			a, c := side("a", "✅\n支払い完了\n時刻：一\n"), side("c", "✅\n支払い完了\n時刻：二\n")
			if r := Compare(a, side("b", "✅\n支払い完了\n時刻：三\n"), c); !r.Equal {
				t.Fatalf("only the varying text differs, which is noise: %+v", r)
			}
			for _, changed := range []string{
				"❌\n支払い失敗\n時刻：三\n",
				"✅\n支払い失敗\n時刻：三\n",
				"✅\n支払い完了\n別の項目：三\n",
				"✅\n支払い完了\n時刻：三\n追加\n",
			} {
				if r := Compare(a, side("b", changed), c); r.Equal {
					t.Fatalf("stable Unicode text must stay compared: %q", changed)
				}
			}

			a, c = side("a", "\xff\xfe支払い ref_a1b2c3"), side("c", "\xff\xfe支払い ref_d4e5f6")
			if r := Compare(a, side("b", "\xff\xfe支払い ref_g7h8i9"), c); !r.Equal {
				t.Fatalf("only the reference differs, which is noise: %+v", r)
			}
			if r := Compare(a, side("b", "\xfe\xff支払い ref_g7h8i9"), c); r.Equal {
				t.Fatal("changed bytes must show")
			}
		})
	}
}

type outcome struct {
	b     *Side
	equal bool
}

func withCalls(calls ...record.Call) *Side { return &Side{Calls: calls} }

func respond(method, path string, body any) record.Call {
	return call("app", record.Response, method, path, nil, body)
}

func TestControlNoiseCases(t *testing.T) {
	users := func(hash string) *Side {
		base := []state.Table{{Name: "users", Key: []string{"id"}}}
		return &Side{Changes: Compute(base, []state.Table{{Name: "users", Key: []string{"id"}, Rows: []state.Row{{"id": n("1"), "password": hash}}}})}
	}
	login := func(token string) *Side { return withCalls(respond("POST", "/login", map[string]any{"token": token})) }
	jwt := "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9."
	link := func(url string) *Side { return withCalls(respond("GET", "/pay", map[string]any{"url": url})) }
	signIn := func(tok, expiry string) *Side {
		return withCalls(email("Sign in", "Sign in: https://app/l/"+tok+"\nThis link expires in "+expiry+".\nOr paste: https://app/l/"+tok))
	}
	session := func(id, role string) *Side {
		base := []state.Table{{Name: "sessions", Key: []string{"k"}}}
		return &Side{Changes: Compute(base, []state.Table{{Name: "sessions", Key: []string{"k"}, Rows: []state.Row{{"k": n("1"),
			"data": `{"id":"` + id + `","user":"ann","role":"` + role + `"}`}}}})}
	}
	receipt := func(text string) *Side { return withCalls(email("Receipt", text)) }
	booking := func(texts ...string) *Side {
		var calls []record.Call
		for _, text := range texts {
			calls = append(calls, email("Your booking", text))
		}
		return withCalls(calls...)
	}
	order := func(subject string) *Side { return withCalls(email(subject, "Thanks")) }
	post := func(id string) *Side { return withCalls(respond("GET", "/posts/"+id, map[string]any{"id": id})) }
	version := func(v string) *Side { return withCalls(respond("GET", "/"+v+"/things", map[string]any{"n": n("1")})) }
	records := func(id string) *Side {
		return withCalls(respond("POST", "/api/records", map[string]any{"id": id}), respond("PATCH", "/api/records/"+id, map[string]any{"id": id, "ok": true}))
	}
	tokens := func(a, b, c, d string) *Side {
		base := []state.Table{{Name: "tokens", Key: []string{"id"}}}
		return &Side{Changes: Compute(base, []state.Table{{Name: "tokens", Key: []string{"id"}, Rows: []state.Row{{"id": a, "secret": b}, {"id": c, "secret": d}}}})}
	}
	bookingLink := func(booking, linked string) *Side {
		return withCalls(respond("POST", "/bookings", map[string]any{"id": booking}), email("Booking confirmed", "See https://booking.example/bookings/"+linked+" for details."))
	}
	articles := func(articleID, commentOn string) *Side {
		base := []state.Table{{Name: "articles", Key: []string{"id"}}, {Name: "comments", Key: []string{"cid"}}}
		return &Side{Changes: Compute(base, []state.Table{
			{Name: "articles", Key: []string{"id"}, Rows: []state.Row{{"id": n(articleID), "title": "new"}}},
			{Name: "comments", Key: []string{"cid"}, Rows: []state.Row{{"cid": n("1"), "article_id": n(commentOn), "body": "hi"}}},
		})}
	}
	comments := func(p1, p2, target string) *Side {
		base := []state.Table{{Name: "posts", Key: []string{"id"}, Rows: []state.Row{{"id": "seeded01", "title": "old"}}}, {Name: "comments", Key: []string{"id"}}}
		tables := postsAndComment(p1, p2, target)
		tables[0].Rows = append(tables[0].Rows, state.Row{"id": "seeded01", "title": "old"})
		return &Side{Changes: Compute(base, tables)}
	}
	items := func(pairs ...string) *Side {
		var l []any
		for i := 0; i < len(pairs); i += 2 {
			l = append(l, map[string]any{"id": pairs[i], "title": pairs[i+1]})
		}
		return withCalls(respond("GET", "/items", map[string]any{"items": l}))
	}
	orderStatus := func(status int, body map[string]any) *Side {
		return withCalls(record.Call{Service: "app", Kind: record.Response, Method: "GET", Path: "/orders/5", Status: status, Response: body})
	}
	cust := func(id string) record.Call {
		return call("stripe", record.Request, "POST", "/v1/customers/"+id, map[string]any{"email": "x"}, nil)
	}
	refundTo := func(id, amount string) record.Call {
		return call("stripe", record.Request, "POST", "/v1/refunds/"+id, map[string]any{"amount": amount}, nil)
	}
	customer := call("stripe", record.Request, "POST", "/v1/customers", map[string]any{"email": "x"}, map[string]any{"id": "cus_1"})
	refund := func(amount string) record.Call {
		return call("stripe", record.Request, "POST", "/v1/refunds", map[string]any{"amount": amount}, map[string]any{"id": "re_1"})
	}
	serialTables := func(user, article string) *Side {
		base := []state.Table{{Name: "users", Key: []string{"id"}}, {Name: "articles", Key: []string{"id"}}}
		return &Side{Changes: Compute(base, []state.Table{
			{Name: "users", Key: []string{"id"}, Rows: []state.Row{{"id": n(user), "name": "Alice"}}},
			{Name: "articles", Key: []string{"id"}, Rows: []state.Row{{"id": n(article), "title": "Hello"}}},
		})}
	}
	integerLink := func(id, link string) *Side {
		return withCalls(respond("POST", "/bookings", map[string]any{"id": n(id), "status": "booked"}), respond("GET", "/confirmation", map[string]any{"link": "/bookings/" + link}))
	}
	feed := func(user, article string) *Side {
		return withCalls(respond("GET", "/feed", map[string]any{
			"user":    map[string]any{"id": n(user), "name": "Alice"},
			"article": map[string]any{"id": n(article), "title": "Hello"},
		}))
	}
	profile := func(id, ref string) *Side {
		base := []state.Table{{Name: "users", Key: []string{"id"}}}
		return &Side{
			Changes: Compute(base, []state.Table{{Name: "users", Key: []string{"id"}, Rows: []state.Row{{"id": n(id), "name": "Alice"}}}}),
			Calls:   []record.Call{respond("GET", "/profile", map[string]any{"user": map[string]any{"id": n(ref), "name": "Alice"}})},
		}
	}
	logLine := func(num, token, amount string) *Side {
		return withCalls(respond("GET", "/log", `{"execTime":`+num+`,"token":"`+token+`","amount":`+amount+`}`))
	}
	welcome := func(text string) *Side { return withCalls(email("Welcome", text)) }
	for _, tc := range []struct {
		name    string
		a, c    *Side
		bs      []outcome
		noNoise bool
	}{
		{name: "RandomHashesAreNoise", a: users("$2a$10$Xk2.pQ9/aB3dE5fG7hJ9kL1mN3oP5qR7sT9uV1wX3yZ5aB7cD9e"), c: users("$2a$10$Lm4nO6pQ8rS0tU2vW4xY6zA8bC0dE2fG4hI6jK8lM0nO2pQ4r.e"),
			bs: []outcome{{users("$2a$10$Zz9/yY8xX7wW6vV5uU4tT3sS2rR1qQ0pP9oO8nN7mM6lL5kK4jJ3i"), true}}},
		{name: "HashesWithSharedPunctuationAreNoise", a: users("$2a$10$yAy34oZyL1zq9B36.UTDZut6Xp874w9I3t3QEoMNxumSvyt0x1teG"), c: users("$2a$10$WFUC3L4WiTovxSWhGnQ7.ePikgqsCZq060bQCpy4AAgfZmBGezNhC"),
			bs: []outcome{{users("$2a$10$17mhze4Ei5oOa55MJeeT5u5eaxioNirJQMoXecTfXDLAh5qxFkQpG"), true}, {users("plaintext"), false}}},
		{name: "SignedTokensAreNoise", a: login(jwt + "eyJpZCI6ImtoeWpvdmExcHhvcGszZyJ9.1vJLvLTojUjEgQxtNmfxWj72QIDa6tC8LS8yj4l60-k"), c: login(jwt + "eyJpZCI6IjIxM2FlMmI0cWpzam5jYSJ9.vSXsoLmjFCQU8u_o8eWiEbjy9YoKfydpEKE2t18IIfs"),
			bs: []outcome{{login(jwt + "eyJpZCI6InUwMDZ0Zm96d3gyYTE3YiJ9.r8ikFj61Zm3CXh5RKIYpOh-BJLuI0ruv1VGOszBX-Kg"), true}, {login("eyJhbGciOiJub25lIn0." + "eyJpZCI6InUwMDZ0Zm96d3gyYTE3YiJ9."), false}}},
		{name: "BlobPrefixStopsAtPunctuation", a: login(jwt + "eyJleHAiOjE3OTQxMTg1ODcsImlkIjoiODFv-ZzJhZjk4" + ".CywHW1JxpUnadOrcngfEB1aLZqCpGDt1Ae3983CjxQE"), c: login(jwt + "eyJleHAiOjE3OTQxMTg1ODcsImlkIjoiYTdxOWNnMGJj" + ".YkTKZRX0lJet2S9dndLrk-PPkgHAFMsVxTkcCmZ6lb4"),
			bs: []outcome{{login(jwt + "eyJleHAiOjE3OTQxMTg1ODgsImlkIjoieTdxOWNnMGJj" + ".J7lmYDDZodQfv1phVcnUi5Sqn5TnbbyL5qWGt4FDT4A"), true}}},
		{name: "TokenInURLKeepsTheRestOfTheURL", a: link("https://pay.example/checkout?amount=50&session=sess1a2b3c"), c: link("https://pay.example/checkout?amount=50&session=sess4d5e6f"),
			bs: []outcome{{link("https://pay.example/checkout?amount=5000&session=sess7g8h9i"), false}, {link("https://pay.example/checkout?amount=50&session=sess7g8h9i"), true}}},
		{name: "WildcardsDontSpanText", a: signIn("Ab3xYz9Q", "30 minutes"), c: signIn("k-9Pq_2Rz", "30 minutes"),
			bs: []outcome{{signIn("Zz8-Tt7u", "30 days"), false}, {signIn("Zz8-Tt7u", "30 minutes"), true}}},
		{name: "WildcardsDontSpanJSONFields", a: session("V1StGXR8_Z5jdHi6B-myT", "member"), c: session("aB-9xY", "member"),
			bs: []outcome{{session("Qq1-Ww2Ee3", "admin"), false}}},
		{name: "TokenInsideAStringHidesOnlyTheToken", a: receipt("You paid $50. Manage your booking: https://app/m/tok1a2b3c"), c: receipt("You paid $50. Manage your booking: https://app/m/tok4d5e6f"),
			bs: []outcome{{receipt("You paid $5000. Manage your booking: https://app/m/tok7g8h9i"), false}, {receipt("You paid $50. Manage your booking: https://app/m/tok7g8h9i"), true}}},
		{name: "SameSubjectEmailsKeepTheirOwnNoise", a: booking("link t1", "You paid $50"), c: booking("link t2", "You paid $50"),
			bs: []outcome{{booking("link t3", "You paid $5000"), false}, {booking("link t3", "You paid $50"), true}}},
		{name: "RandomSubjectsPair", a: order("Order #A7K2Q9 confirmed"), c: order("Order #Z3M8P1 confirmed"),
			bs: []outcome{{order("Order #Q4W7E2 confirmed"), true}, {order("Order #Q4W7E2 cancelled"), false}}},
		{name: "WildcardIdDoesNotCoverAName", a: post("rec1a2b3"), c: post("rec4e5f6"),
			bs: []outcome{{post("featured"), false}, {post("rec7c8d9"), true}}},
		{name: "VersionsAreNotIds", a: version("v1"), c: version("v1"), bs: []outcome{{version("v2"), false}}},
		{name: "IdsLearnedFromResponses", a: records("qwrtypsdfghjklz"), c: records("ab3defgh1jklmno"), bs: []outcome{{records("mnbvcxzlkjhgfds"), true}}},
		{name: "InterchangeableRowsStillLearnNoise", a: tokens("id1aaaa", "sec1aaaa", "id2aaaa", "sec2aaaa"), c: tokens("id1cccc", "sec1cccc", "id2cccc", "sec2cccc"),
			bs: []outcome{{tokens("id1bbbb", "sec1bbbb", "id2bbbb", "sec2bbbb"), true}}},
		{name: "IdsInsideStringsMustBeConsistent", a: bookingLink("bk1a2b3c4d", "bk1a2b3c4d"), c: bookingLink("bk5e6f7g8h", "bk5e6f7g8h"),
			bs: []outcome{{bookingLink("bk9i0j1k2l", "bk9i0j1k2l"), true}, {bookingLink("bk9i0j1k2l", "us7seeded01"), false}}},
		{name: "IntegerIdsMustBeConsistent", a: articles("11", "11"), c: articles("12", "12"),
			bs: []outcome{{articles("13", "13"), true}, {articles("13", "7"), false}}},
		{name: "NoisyReferencesMustBeConsistent", a: comments("pa1aaaa", "pa2aaaa", "pa1aaaa"), c: comments("pc1cccc", "pc2cccc", "pc1cccc"),
			bs: []outcome{{comments("pb1bbbb", "pb2bbbb", "pb1bbbb"), true}, {comments("pb1bbbb", "pb2bbbb", "pb2bbbb"), false}, {comments("pb1bbbb", "pb2bbbb", "seeded01"), false}}},
		{name: "ReorderedListsLearnNothing", a: items("k3a1b2", "Apples", "m7b2c3", "Bananas"), c: items("q9c3d4", "Bananas", "x2d4e5", "Apples"),
			bs: []outcome{{items("z1e5f6", "DROP TABLE", "y5f6g7", "Hacked"), false}}},
		{name: "MissingControlCounterpartTakesNoWrongPartner", a: withCalls(intent("1", "500"), intent("2", "900")), c: withCalls(intent("2", "900")),
			bs: []outcome{{withCalls(intent("1", "50000"), intent("2", "900")), false}}},
		{name: "ReorderedSameEndpointCalls", a: withCalls(intent("1", "500"), intent("2", "900")), c: withCalls(intent("2", "900"), intent("1", "500")),
			bs: []outcome{{withCalls(intent("1", "5000"), intent("2", "900")), false}}, noNoise: true},
		{name: "ControlOrderDoesNotWidenNoise", a: withCalls(customer, refund("500")), c: withCalls(refund("500"), customer),
			bs: []outcome{{withCalls(customer, refund("400")), false}}, noNoise: true},
		{name: "ReorderedCallsWithIdsInPaths", a: withCalls(cust("cus_a1"), refundTo("re_a1", "500")), c: withCalls(refundTo("re_c1", "500"), cust("cus_c1")),
			bs: []outcome{{withCalls(cust("cus_b1"), refundTo("re_b1", "400")), false}}},
		{name: "ControlWithAnotherOutcomeTeachesNothing", a: orderStatus(200, map[string]any{"order": map[string]any{"total": n("500"), "status": "paid"}}), c: orderStatus(503, map[string]any{"error": "busy"}),
			bs: []outcome{{orderStatus(200, map[string]any{"order": map[string]any{"total": n("99999"), "status": "refunded"}}), false}}},
		{name: "ControlIndependentSerialTables", a: serialTables("5", "5"), c: serialTables("9", "10"), bs: []outcome{{serialTables("7", "8"), true}}},
		{name: "ControlIntegerLinks", a: integerLink("41", "41"), c: integerLink("42", "42"),
			bs: []outcome{{integerLink("43", "43"), true}, {integerLink("43", "44"), false}}},
		{name: "ControlIndependentNestedSerialIds", a: feed("5", "5"), c: feed("9", "10"), bs: []outcome{{feed("7", "8"), true}}},
		{name: "ControlNestedIntegerReference", a: profile("5", "5"), c: profile("9", "9"),
			bs: []outcome{{profile("7", "7"), true}, {profile("7", "8"), false}}},
		{name: "JSONEncodedNumericNoiseAlongsideToken", a: logLine("105.78716", "abc123", "500"), c: logLine("105.12316", "def456", "500"),
			bs: []outcome{{logLine("106.983136", "ghi789", "500"), true}, {logLine("106.983136", "ghi789", "501"), false}}},
		{name: "SpacedNames", a: welcome("Hello Alice Smith!"), c: welcome("Hello Bob Jones!"),
			bs: []outcome{{welcome("Hello Carol van Dyke!"), true}, {welcome("Goodbye Carol van Dyke!"), false}}},
		{name: "RequiredToken", a: welcome("token=alpha123"), c: welcome("token=bravo456"), bs: []outcome{{welcome("token="), false}}},
		{name: "RequiredBareToken", a: welcome("alpha123"), c: welcome("bravo456"), bs: []outcome{{welcome(""), false}}},
		{name: "EmptyControlToken", a: welcome("alpha123"), c: welcome(""), bs: []outcome{{welcome(""), true}}},
		{name: "EmptyAToken", a: welcome("token="), c: welcome("token=bravo456"), bs: []outcome{{welcome("token="), true}}},
		{name: "TokensInPaths", a: welcome("Visit /tmp/run-123/files"), c: welcome("Visit /tmp/run-456/files"),
			bs: []outcome{{welcome("Visit /tmp/run-789/files"), true}, {welcome("Visit /tmp/run-789/secrets"), false}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.a.Name, tc.c.Name = "a", "c"
			for i, o := range tc.bs {
				o.b.Name = "b"
				if r := Compare(tc.a, o.b, tc.c); r.Equal != o.equal || (tc.noNoise && len(r.Noise) != 0) {
					t.Fatalf("b #%d: equal=%v want %v, noise %v: %+v", i+1, r.Equal, o.equal, r.Noise, r)
				}
			}
		})
	}
}
