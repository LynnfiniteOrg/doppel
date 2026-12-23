package gcal

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/googleauth"
)

// BenchmarkEndlessDailySeries reads a daily meeting that never ends, with some of its instances
// moved, over ranges up to ten years.
func BenchmarkEndlessDailySeries(b *testing.B) {
	now := func() time.Time { return clock }
	auth, err := googleauth.Open(b.TempDir(), now)
	if err != nil {
		b.Fatal(err)
	}
	defer auth.Close()
	f, err := New(filepath.Join(b.TempDir(), stateName), now, nil, nil, nil, auth, "Europe/London")
	if err != nil {
		b.Fatal(err)
	}
	who := caller{googleauth.Identity{Email: "ada@example.com", Scopes: []string{"https://www.googleapis.com/auth/calendar"}}}
	c := f.primary(who.Email)
	send := func(method, path, body string, rest ...string) {
		r, _ := http.NewRequest(method, "http://x"+path, nil)
		if rep := f.events(who, r, r.URL.Query(), []byte(body), c.ID, rest); rep.status != 200 {
			b.Fatalf("%s %s: %d %s", method, path, rep.status, rep.body)
		}
	}
	send("POST", "/", `{"id":"endless1","start":{"dateTime":"2026-01-05T10:00:00","timeZone":"Europe/London"},"end":{"dateTime":"2026-01-05T10:30:00","timeZone":"Europe/London"},"recurrence":["RRULE:FREQ=DAILY"]}`)
	for i := range 20 {
		day := time.Date(2026, 1, 6+10*i, 10, 0, 0, 0, f.zoneOf(c))
		at := func(h int) string { return time.Date(2026, 1, 6+10*i, h, 0, 0, 0, f.zoneOf(c)).Format(time.RFC3339) }
		send("PATCH", "/", fmt.Sprintf(`{"start":{"dateTime":%q},"end":{"dateTime":%q}}`, at(15), at(16)), "endless1_"+day.UTC().Format("20060102T150405Z"))
	}
	for name, q := range map[string]string{
		"week":      "singleEvents=true&orderBy=startTime&timeMin=2030-01-01T00:00:00Z&timeMax=2030-01-08T00:00:00Z",
		"no end":    "singleEvents=true&orderBy=startTime",
		"ten years": "singleEvents=true&orderBy=startTime&timeMin=2026-01-01T00:00:00Z&timeMax=2036-01-01T00:00:00Z",
	} {
		b.Run("list "+name, func(b *testing.B) {
			v, _ := url.ParseQuery(q)
			for b.Loop() {
				io.Discard.Write(f.list(c, v).body)
			}
		})
	}
	b.Run("free-busy two years", func(b *testing.B) {
		for b.Loop() {
			f.busy(c, clock, clock.Add(horizon))
		}
	})
	b.Run("get one instance", func(b *testing.B) {
		r, _ := http.NewRequest("GET", "http://x/", nil)
		for b.Loop() {
			if rep := f.get(c, r, nil, "endless1_20300107T100000Z"); rep.status != 200 {
				b.Fatal(rep.status)
			}
		}
	})
}
