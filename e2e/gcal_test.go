package e2e

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/gcal"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

func calendarFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	got, err := gcal.Calendars(filepath.Join(dir, "fakes", "gcal"))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for name, f := range got {
		b, err := os.ReadFile(f.Blob)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		out[name] = string(b)
	}
	return out
}

func TestGcalFake(t *testing.T) {
	b := backend{"sqlite", "doppel.gcal.json"}
	e := &env{t: t, b: b, app: fixtureApp(t, "gcal", "", "", ""), store: filepath.Join(t.TempDir(), "store")}
	snap := e.snapshot("base")
	const calendar = "gcal://firebase-adminsdk-doppel@booking-demo.iam.gserviceaccount.com"
	seeded := calendarFiles(t, snap.Path)
	if len(seeded) != 2 || !strings.Contains(seeded[calendar+"/doppel0000000000000003"], "RRULE:FREQ=WEEKLY;BYDAY=MO,WE;COUNT=6") ||
		!strings.Contains(seeded[calendar+"/doppel0000000000000003"], `"dateTime": "2026-01-05T10:00:00Z"`) {
		t.Fatalf("the seed's office hours: %v", seeded)
	}

	a := e.run(e.fork("base", "a").Name, "")
	other := e.run(e.fork("base", "b").Name, "")
	for _, r := range []runOut{a, other} {
		if len(r.Blocked) != 0 {
			t.Fatalf("fork %s blocked %v", r.Fork, r.Blocked)
		}
		var notifications []string
		for _, c := range serviceCalls(t, filepath.Join(r.Dir, "calls.jsonl"), "gcal") {
			if c.Kind == record.Webhook {
				notifications = append(notifications, fmt.Sprint(c.Path, " ", c.Status, " ", c.Headers["X-Goog-Resource-State"], " ", c.Headers["X-Goog-Message-Number"]))
			}
		}
		if got := strings.Join(notifications, ", "); got != "/hooks/gcal 200 exists 3, /hooks/gcal 200 exists 4, /hooks/gcal 200 exists 5" {
			t.Fatalf("fork %s notifications: %s\n%s", r.Fork, got, strings.Join(serviceTrace(t, r, "gcal"), "\n"))
		}
	}
	var rows, bookings []string
	var events []string
	for _, table := range e.dump(filepath.Join(e.store, "forks", a.Fork, "state")) {
		for _, row := range table.Rows {
			switch table.Name {
			case "notifications":
				rows = append(rows, fmt.Sprint(row["state"], " ", row["number"], " ", row["verified"], " ", row["changed"]))
			case "bookings":
				bookings = append(bookings, fmt.Sprint(row["guest"], " ", row["start"], " ", row["meet"]))
				events = append(events, fmt.Sprint(row["event"]))
			}
		}
	}
	want := "sync 1 yes , exists 2 yes , exists 3 yes Booking: Ada:confirmed, exists 4 yes Booking: Carol:confirmed, exists 5 yes Dentist:confirmed"
	if got := strings.Join(rows, ", "); got != want {
		t.Fatalf("notifications the app verified:\n%s\nwant\n%s", got, want)
	}
	if got := strings.Join(bookings, ", "); !strings.HasPrefix(got, "Ada 2026-01-06T14:00:00Z https://meet.google.com/") || !strings.Contains(got, ", Carol 2026-01-06T15:00:00Z https://meet.google.com/") || len(bookings) != 2 {
		t.Fatalf("bookings: %s", got)
	}
	files := calendarFiles(t, filepath.Join(e.store, "forks", a.Fork))
	ada := files[calendar+"/"+events[0]]
	if len(files) != 5 || !strings.Contains(ada, `"summary": "Booking: Ada"`) || !strings.Contains(ada, `"email": "ada@example.com"`) || !strings.Contains(ada, `"hangoutLink": "https://meet.google.com/`) {
		t.Fatalf("fork a's calendar: %v", files)
	}
	if d := e.diff(a.Fork, other.Fork); !d.Equal || len(d.Database) != 0 || d.Files == nil || len(d.Files) != 0 {
		t.Fatalf("the same code must give an empty diff: %+v", d)
	}

	longer := fixtureApp(t, "gcal", "scheduler/server.mjs", "const SLOT_MINUTES = 30;", "const SLOT_MINUTES = 45;")
	c := e.run(e.fork("base", "c").Name, longer)
	d := e.diff(a.Fork, c.Fork)
	if d.Equal || len(d.Database) != 0 {
		t.Fatalf("the database must not differ: %+v", d)
	}
	var changed []string
	for _, f := range d.Files {
		changed = append(changed, f.Path)
		if f.A == nil || f.B == nil || f.A.Metadata["kind"] != "event" || !strings.Contains(f.Text, `-    "dateTime": "2026-01-06T1`) || !strings.Contains(f.Text, `:30:00Z"`) || !strings.Contains(f.Text, `:45:00Z"`) {
			t.Fatalf("a changed booking: %+v", f)
		}
	}
	slices.Sort(changed)
	wantChanged := []string{calendar + "/" + events[0], calendar + "/" + events[1]}
	slices.Sort(wantChanged)
	if !slices.Equal(changed, wantChanged) {
		t.Fatalf("changed files %v, want %v", changed, wantChanged)
	}
	if len(d.Calls) == 0 || !strings.Contains(mustJSON(t, d.Calls), "freeBusy") {
		t.Fatalf("Bob's freeBusy query: %v", d.Calls)
	}
}
