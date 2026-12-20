package diff

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

func newsletter(n int, subject string) []record.Call {
	html := "<p>" + strings.Repeat("news ", 2000) + "</p>"
	out := make([]record.Call, n)
	for i := range out {
		out[i] = record.Call{Service: "mail", Kind: record.Request, Method: "POST", Path: "/emails", Status: 200,
			Request: map[string]any{"from": "news@example.com", "to": []any{fmt.Sprintf("member%05d@example.com", i)}, "subject": subject, "html": html,
				"headers": map[string]any{"List-Unsubscribe": fmt.Sprintf("<https://example.com/unsubscribe/%d>", i)}},
			Response: map[string]any{"id": fmt.Sprintf("email_%05d", i)}}
	}
	return out
}

func BenchmarkNewsletterDiff(b *testing.B) {
	for _, n := range []int{1000, 5000} {
		a, same, changed := newsletter(n, "Issue 1"), newsletter(n, "Issue 1"), newsletter(n, "Issue 2")
		b.Run(fmt.Sprintf("%d/equal", n), func(b *testing.B) {
			for range b.N {
				Compare(&Side{Name: "a", Calls: a}, &Side{Name: "b", Calls: same}, nil)
			}
		})
		b.Run(fmt.Sprintf("%d/changed", n), func(b *testing.B) {
			for range b.N {
				Compare(&Side{Name: "a", Calls: a}, &Side{Name: "b", Calls: changed}, nil)
			}
		})
		b.Run(fmt.Sprintf("%d/control", n), func(b *testing.B) {
			for range b.N {
				Compare(&Side{Name: "a", Calls: a}, &Side{Name: "b", Calls: changed}, &Side{Name: "c", Calls: same})
			}
		})
	}
}

func BenchmarkControlResponseList(b *testing.B) {
	for _, noisy := range []bool{false, true} {
		b.Run(fmt.Sprintf("500/per_item_noise=%t", noisy), func(b *testing.B) {
			side := func(name, stamp string, changed bool) *Side {
				items := make([]any, 500)
				for i := range items {
					item := map[string]any{"id": n(fmt.Sprint(i)), "status": "paid", "amount": n("500")}
					if noisy {
						item["updated_at"] = stamp
					}
					if changed && i == len(items)/2 {
						item["amount"] = n("550")
					}
					items[i] = item
				}
				body := map[string]any{"orders": items, "generated_at": stamp}
				return &Side{Name: name, Calls: []record.Call{call("app", record.Response, "GET", "/orders", nil, body)}}
			}
			a := side("a", "2026-01-05T09:00:01Z", false)
			branch := side("b", "2026-01-05T09:00:02Z", true)
			control := side("c", "2026-01-05T09:00:03Z", false)
			b.ReportAllocs()
			for b.Loop() {
				r := Compare(a, branch, control)
				if len(r.Responses) != 1 || len(r.Responses[0].Fields) != 1 || r.Responses[0].Fields[0].Path != "response.orders[250].amount" {
					b.Fatal("expected only the changed amount")
				}
			}
		})
	}
}

func TestLargeSectionDiffsQuickly(t *testing.T) {
	for _, n := range []int{1000, 5000} {
		a, same, changed := newsletter(n, "Issue 1"), newsletter(n, "Issue 1"), newsletter(n, "Issue 2")
		start := time.Now()
		if r := Compare(&Side{Name: "a", Calls: a}, &Side{Name: "b", Calls: same}, nil); !r.Equal {
			t.Fatalf("%d emails: the same newsletter must give an empty diff", n)
		}
		r := Compare(&Side{Name: "a", Calls: a}, &Side{Name: "b", Calls: changed}, &Side{Name: "c", Calls: same})
		if len(r.Emails) != n || r.Emails[0].Change != "changed" || r.Emails[0].Fields[0].Path != "subject" {
			t.Fatalf("%d emails: every subject change must show, as one changed email each: %d", n, len(r.Emails))
		}
		took := time.Since(start)
		t.Logf("%d emails: %v", n, took)
		if took > 20*time.Second {
			t.Fatalf("%d emails took %v", n, took)
		}
	}
}

func repeatedOrders(name, stamp string, count int, edited bool) *Side {
	s := &Side{Name: name, Calls: make([]record.Call, count)}
	for i := range s.Calls {
		amount := n("500")
		if edited && i == count/2 {
			amount = n("550")
		}
		s.Calls[i] = call("app", record.Response, "POST", "/orders",
			map[string]any{"customer_id": n(fmt.Sprint(i))},
			map[string]any{"amount": amount, "created_at": stamp, "status": "paid"})
	}
	return s
}

func BenchmarkControlRepeatedOrders(b *testing.B) {
	const count = 200
	a := repeatedOrders("a", "2026-01-05T09:00:01Z", count, false)
	branch := repeatedOrders("b", "2026-01-05T09:00:02Z", count, true)
	control := repeatedOrders("c", "2026-01-05T09:00:03Z", count, false)
	b.ReportAllocs()
	for b.Loop() {
		r := Compare(a, branch, control)
		if len(r.Responses) != 1 || len(r.Responses[0].Fields) != 1 || r.Responses[0].Fields[0].Path != "response.amount" {
			b.Fatal("expected only the changed amount")
		}
	}
}
