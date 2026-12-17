package mailgun_test

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/diff"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/mailgun"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

func newsletter(t *testing.T, n int, subject string) []record.Call {
	t.Helper()
	dir := t.TempDir()
	rec, err := record.Create(filepath.Join(dir, "calls.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	f, err := mailgun.New(filepath.Join(dir, "mailgun.json"), func() time.Time { return time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC) }, rec, record.NewActivity())
	if err != nil {
		t.Fatal(err)
	}
	form := url.Values{"from": {"news@mg.example.com"}, "subject": {subject}, "html": {"<p>" + strings.Repeat("news ", 2000) + "%recipient.name%</p>"}}
	vars := map[string]any{}
	for i := 0; i < n; i++ {
		addr := fmt.Sprintf("member%d@example.com", i)
		form.Add("to", addr)
		vars[addr] = map[string]any{"name": fmt.Sprintf("Member %d", i)}
	}
	b, _ := json.Marshal(vars)
	form.Set("recipient-variables", string(b))
	r := httptest.NewRequest("POST", "http://fake/v3/mg.example.com/messages", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.SetBasicAuth("api", "key")
	w := httptest.NewRecorder()
	f.ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	f.Close()
	rec.Close()
	calls, err := record.Load(filepath.Join(dir, "calls.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	return calls
}

func TestLargeBatchDiff(t *testing.T) {
	big := newsletter(t, 1000, "Issue 1")
	if _, items, ok := mailgun.Kind.Entries(big[0]); len(big) != 1 || !ok || len(items) != 1000 {
		t.Fatalf("calls %d, entries %d", len(big), len(items))
	}
	a, b := newsletter(t, 200, "Issue 1"), newsletter(t, 200, "Issue 2")
	start := time.Now()
	same := diff.Compare(&diff.Side{Name: "a", Calls: a}, &diff.Side{Name: "b", Calls: a}, nil)
	equal := time.Since(start)
	start = time.Now()
	changed := diff.Compare(&diff.Side{Name: "a", Calls: a}, &diff.Side{Name: "b", Calls: b}, nil)
	t.Logf("200-recipient diff: equal in %v, every subject changed in %v", equal, time.Since(start))
	if !same.Equal || len(changed.Emails) != 200 || changed.Emails[0].Change != "changed" {
		t.Fatalf("equal %v, changed entries %d", same.Equal, len(changed.Emails))
	}
}
