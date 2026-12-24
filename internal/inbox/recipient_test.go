package inbox

import (
	"context"
	"reflect"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

func TestEmailIndexPreservesRecipientFilters(t *testing.T) {
	in := New(testExtract)
	f := Filter{Kind: KindEmail, To: "Example User <User@Example.test>"}
	compare := func(f Filter) {
		t.Helper()
		items, total := in.List(f)
		want := []Entry{}
		for _, e := range in.entries {
			if e.Index > f.After && matches(e, f) {
				want = append(want, e)
			}
		}
		if total != len(in.entries) || !reflect.DeepEqual(items, want) {
			t.Fatalf("filter %+v got %+v (%d), want %+v (%d)", f, items, total, want, len(in.entries))
		}
	}
	compare(f)
	in.RecordCall(record.Call{Service: "mail", Request: map[string]any{
		"to":   []any{"user@example.test", "USER@EXAMPLE.TEST"},
		"cc":   "One <user@example.test>, Two <other@example.test>",
		"bcc":  []string{"USER@example.test", "audit@example.test"},
		"text": "first", "subject": "Reminder",
	}})
	compare(f)
	in.RecordCall(record.Call{Service: "sms", Request: map[string]any{"To": "user@example.test"}})
	in.RecordCall(record.Call{Service: "mail", Request: map[string]any{"to": "other@example.test", "bcc": "USER@example.test", "subject": "Another reminder", "text": "second"}})
	in.RecordCall(record.Call{Service: "mail", Request: map[string]any{"to": "not an address"}})
	for _, to := range []string{f.To, "user@example.test", "other@example.test", "audit@example.test", "unknown@example.test", "not an address", "  "} {
		for _, after := range []int{0, 1, 2, 3, 6} {
			compare(Filter{Kind: KindEmail, To: to, After: after})
			compare(Filter{Kind: KindEmail, To: to, After: after, Service: "mail", Subject: "Reminder", Text: "second"})
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	items, total, matched := in.Wait(ctx, f, 2)
	if !matched || total != 4 || len(items) != 2 || items[0].Index != 1 || items[1].Index != 3 {
		t.Fatalf("duplicate match or out of order: %+v, %d, %v", items, total, matched)
	}
}

func TestEmailFilterSkipsPeopleNotSentTo(t *testing.T) {
	in := New(testExtract)
	in.RecordCall(record.Call{Service: "mail", Request: map[string]any{
		"to": []any{"ann@example.test", "Bob <Bob@example.test>"}, "bcc": []any{"audit@example.test"}, "not_sent_to": []any{"bob@example.test"}, "subject": "Hi",
	}})
	for to, want := range map[string]int{"ann@example.test": 1, "audit@example.test": 1, "bob@example.test": 0} {
		for _, f := range []Filter{{Kind: KindEmail, To: to}, {To: to}} {
			if items, _ := in.List(f); len(items) != want {
				t.Fatalf("filter %+v: %+v, want %d", f, items, want)
			}
		}
	}
}
