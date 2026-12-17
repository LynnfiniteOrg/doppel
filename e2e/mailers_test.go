package e2e

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/fakes"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

func TestMailProviders(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		provider   string
		emails     int
		deliveries int
		stored     string
	}{
		{"mailgun", 5, 5, "http://doppel-fake-mailgun"},
		{"sendgrid", 5, -1, ""},
		{"postmark", 5, -1, ""},
		{"ses", 5, -1, ""},
	} {
		t.Run(c.provider, func(t *testing.T) {
			b := backend{"sqlite", "doppel." + c.provider + ".json"}
			e := &env{t: t, b: b, app: fixtureApp(t, "mailers", "", "", ""), store: filepath.Join(t.TempDir(), "store")}
			e.snapshot("base")
			a := e.run(e.fork("base", "a").Name, "")
			other := e.run(e.fork("base", "b").Name, "")
			for _, r := range []runOut{a, other} {
				if r.Calls[c.provider] == 0 {
					t.Fatalf("fork %s: no %s calls: %v", r.Fork, c.provider, r.Calls)
				}
				lines := strings.Split(strings.TrimSpace(r.Output), "\n")
				last := lines[len(lines)-1]
				var out struct {
					Deliveries []map[string]any `json:"deliveries"`
				}
				if err := json.Unmarshal([]byte(strings.TrimPrefix(last, "POST /deliveries ")), &out); err != nil {
					t.Fatalf("fork %s output:\n%s", r.Fork, r.Output)
				}
				if n := emailCount(t, r); n != c.emails {
					t.Fatalf("fork %s: %d emails, want %d", r.Fork, n, c.emails)
				}
				if c.deliveries >= 0 && len(out.Deliveries) != c.deliveries {
					t.Fatalf("fork %s: %d deliveries, want %d:\n%s", r.Fork, len(out.Deliveries), c.deliveries, r.Output)
				}
				if c.stored == "" {
					continue
				}
				settings := map[string]any{}
				for _, table := range e.dump(filepath.Join(e.store, "forks", r.Fork, "state")) {
					if table.Name == "settings" {
						for _, row := range table.Rows {
							settings[row["key"].(string)] = row["value"]
						}
					}
				}
				next, _ := settings["events_next"].(string)
				if settings["mail_api_url"] != c.stored || !strings.HasPrefix(next, c.stored+"/v3/") {
					t.Fatalf("fork %s settings: %v", r.Fork, settings)
				}
			}
			if d := e.diff(a.Fork, other.Fork); !d.Equal || len(d.Database) != 0 {
				t.Fatalf("the same code must give an empty diff: %+v", d)
			}
			changed := fixtureApp(t, "mailers", "mailers/server.mjs", "subject: `Welcome, ${body.name}`", "subject: `Hi, ${body.name}`")
			cr := e.run(e.fork("base", "c").Name, changed)
			d := e.diff(a.Fork, cr.Fork)
			if d.Equal || len(d.Emails) == 0 {
				t.Fatalf("a changed subject must show in emails: %+v", d)
			}
			for _, em := range d.Emails {
				fields, _ := json.Marshal(em["fields"])
				if em["change"] != "changed" || !strings.Contains(string(fields), `"subject"`) {
					t.Fatalf("emails entry: %+v", em)
				}
			}
			if len(d.Emails) != 2 {
				t.Fatalf("want the two welcome emails changed: %+v", d.Emails)
			}
			report, _ := e.doppel("diff", a.Fork, cr.Fork)
			if !strings.Contains(string(report), "Hi, Ada") || !strings.Contains(string(report), "Welcome, Ada") {
				t.Fatalf("the diff lacks the subjects:\n%s", report)
			}
		})
	}
}

func emailCount(t *testing.T, r runOut) int {
	t.Helper()
	calls, err := record.Load(filepath.Join(r.Dir, "calls.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, c := range calls {
		if section, items, ok := fakes.Entries(c); ok && section == "emails" {
			n += len(items)
		}
	}
	return n
}
