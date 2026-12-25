package gcal

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/googleauth"
)

func listed(out map[string]any) string {
	var s []string
	for _, it := range out["items"].([]any) {
		e := it.(map[string]any)
		start, _ := e["start"].(map[string]any)
		at, ok := start["dateTime"].(string)
		if !ok {
			at, _ = start["date"].(string)
		}
		mark := ""
		if e["status"] == "cancelled" {
			mark = "!"
		}
		if e["recurrence"] != nil {
			mark += "series "
		}
		s = append(s, fmt.Sprint(mark, e["summary"], "@", strings.TrimSuffix(at, ":00Z")))
	}
	return strings.Join(s, ", ")
}

func (g *rig) get(path string) map[string]any {
	g.t.Helper()
	status, out := g.do("GET", path, "", nil)
	if status != 200 {
		g.t.Fatalf("GET %s: %d %v", path, status, out)
	}
	return out
}

func (g *rig) list(q string) string { g.t.Helper(); return listed(g.get(cal + "/events?" + q)) }

func (g *rig) single(q string) string {
	g.t.Helper()
	return g.list("singleEvents=true&orderBy=startTime&" + q)
}

func (g *rig) patch(id, body string) map[string]any {
	g.t.Helper()
	status, out := g.do("PATCH", cal+"/events/"+id, body, nil)
	if status != 200 {
		g.t.Fatalf("PATCH %s %s: %d %v", id, body, status, out)
	}
	return out
}

func (g *rig) cancel(id string) {
	g.t.Helper()
	if status, out := g.do("DELETE", cal+"/events/"+id, "", nil); status != 204 {
		g.t.Fatalf("DELETE %s: %d %v", id, status, out)
	}
}

func (g *rig) busy(from, to string) string {
	g.t.Helper()
	status, out := g.do("POST", "/calendar/v3/freeBusy", `{"timeMin":"`+from+`","timeMax":"`+to+`","items":[{"id":"primary"}]}`, nil)
	if status != 200 {
		g.t.Fatalf("freeBusy: %d %v", status, out)
	}
	var s []string
	for _, b := range out["calendars"].(map[string]any)["primary"].(map[string]any)["busy"].([]any) {
		iv := b.(map[string]any)
		s = append(s, strings.TrimSuffix(iv["start"].(string), ":00Z")+"/"+strings.TrimSuffix(iv["end"].(string), ":00Z"))
	}
	return strings.Join(s, ", ")
}

func same(t *testing.T, what, got, want string) {
	t.Helper()
	if got != want {
		t.Errorf("%s:\n got %s\nwant %s", what, got, want)
	}
}

func day(d string) string {
	t, _ := time.Parse("2006-01-02", d)
	return "timeMin=" + d + "T00:00:00Z&timeMax=" + t.AddDate(0, 0, 1).Format("2006-01-02") + "T00:00:00Z"
}

func timed(start, end string) string {
	return `{"start":{"dateTime":"` + start + `","timeZone":"UTC"},"end":{"dateTime":"` + end + `","timeZone":"UTC"}}`
}

const weekly = `{"id":"meet1","summary":"w","start":{"dateTime":"2026-01-12T10:00:00","timeZone":"UTC"},"end":{"dateTime":"2026-01-12T11:00:00","timeZone":"UTC"},"recurrence":["RRULE:FREQ=WEEKLY;COUNT=4"]}`

func TestMovedInstance(t *testing.T) {
	g := newRig(t, t.TempDir())
	const id = "meet1"
	g.insert(weekly)
	first := id + "_20260112T100000Z"
	moved := g.patch(first, timed("2026-01-14T15:00:00Z", "2026-01-14T17:00:00Z"))
	const original = `{"dateTime":"2026-01-12T10:00:00Z","timeZone":"UTC"}`
	same(t, "originalStartTime", show(moved["originalStartTime"]), original)

	same(t, "the new day", g.single(day("2026-01-14")), "w@2026-01-14T15:00")
	same(t, "the old day", g.single(day("2026-01-12")), "")
	same(t, "busy on the new day", g.busy("2026-01-14T00:00:00Z", "2026-01-15T00:00:00Z"), "2026-01-14T15:00/2026-01-14T17:00")
	same(t, "busy on the old day", g.busy("2026-01-12T00:00:00Z", "2026-01-13T00:00:00Z"), "")
	same(t, "a range ending inside the new length", g.busy("2026-01-14T16:00:00Z", "2026-01-14T16:30:00Z"), "2026-01-14T16:00/2026-01-14T16:30")
	same(t, "the bounds are exclusive", g.single("timeMin=2026-01-14T17:00:00Z&timeMax=2026-01-15T00:00:00Z")+g.single("timeMin=2026-01-14T00:00:00Z&timeMax=2026-01-14T15:00:00Z"), "")
	same(t, "the series", g.single(""), "w@2026-01-14T15:00, w@2026-01-19T10:00, w@2026-01-26T10:00, w@2026-02-02T10:00")
	same(t, "unexpanded", g.list(""), "series w@2026-01-12T10:00, w@2026-01-14T15:00")
	same(t, "unexpanded on the new day", g.list(day("2026-01-14")), "w@2026-01-14T15:00")
	same(t, "instances on the new day", listed(g.get(cal+"/events/"+id+"/instances?"+day("2026-01-14"))), "w@2026-01-14T15:00")
	same(t, "instances on the old day", listed(g.get(cal+"/events/"+id+"/instances?"+day("2026-01-12"))), "")
	same(t, "instances by original start", listed(g.get(cal+"/events/"+id+"/instances?originalStart=2026-01-12T10:00:00Z")), "w@2026-01-14T15:00")
	same(t, "get", show(g.get(cal + "/events/" + first)["start"]), `{"dateTime":"2026-01-14T15:00:00Z","timeZone":"UTC"}`)

	again := g.patch(first, timed("2027-06-01T10:00:00Z", "2027-06-01T10:15:00Z"))
	same(t, "originalStartTime after a second move", show(again["originalStartTime"]), original)
	same(t, "the day it was on in between", g.single(day("2026-01-14"))+g.busy("2026-01-14T00:00:00Z", "2026-01-15T00:00:00Z"), "")
	same(t, "after the series", g.single(day("2027-06-01")), "w@2027-06-01T10:00")
	g.patch(first, timed("2029-06-01T10:00:00Z", "2029-06-01T10:15:00Z"))
	same(t, "years ahead without timeMax", g.single("timeMin=2026-02-01T00:00:00Z"), "w@2026-02-02T10:00, w@2029-06-01T10:00")
	same(t, "instances years ahead without timeMax", listed(g.get(cal+"/events/meet1/instances?timeMin=2026-02-03T00:00:00Z")), "w@2029-06-01T10:00")
	g.patch(first, timed("2027-06-01T10:00:00Z", "2027-06-01T10:15:00Z"))
	same(t, "busy after the series", g.busy("2027-06-01T00:00:00Z", "2027-06-02T00:00:00Z"), "2027-06-01T10:00/2027-06-01T10:15")
	g.patch(first, timed("2025-12-01T10:00:00Z", "2025-12-01T11:00:00Z"))
	same(t, "before the series", g.single(day("2025-12-01")), "w@2025-12-01T10:00")
	same(t, "busy before the series", g.busy("2025-12-01T00:00:00Z", "2025-12-02T00:00:00Z"), "2025-12-01T10:00/2025-12-01T11:00")

	g.patch(first, timed("2026-01-19T10:00:00Z", "2026-01-19T11:00:00Z"))
	same(t, "two at once", g.single(day("2026-01-19")), "w@2026-01-19T10:00, w@2026-01-19T10:00")
	same(t, "busy once", g.busy("2026-01-19T00:00:00Z", "2026-01-20T00:00:00Z"), "2026-01-19T10:00/2026-01-19T11:00")

	g.patch(id, `{"location":"Room 4","recurrence":["RRULE:FREQ=WEEKLY;COUNT=2"]}`)
	same(t, "after a change to the series", g.single(""), "w@2026-01-19T10:00, w@2026-01-19T10:00")
	g.cancel(id)
	same(t, "after the series is deleted", g.single("")+g.list("")+g.busy("2026-01-01T00:00:00Z", "2026-03-01T00:00:00Z"), "")
	same(t, "get a deleted series' instance", fmt.Sprint(g.get(cal + "/events/" + id + "_20260119T100000Z")["status"]), "cancelled")
}

func TestMovedInstanceInAnotherCalendar(t *testing.T) {
	g := newRig(t, t.TempDir())
	const events = "/_doppel/gcal/calendars/ada@example.com/events"
	noAuth := map[string]string{"Authorization": ""}
	if status, out := g.do("POST", events, weekly, noAuth); status != 200 {
		t.Fatal(status, out)
	}
	g.do("PATCH", events+"/meet1_20260112T100000Z", timed("2026-01-14T10:00:00Z", "2026-01-14T11:00:00Z"), noAuth)
	_, out := g.do("POST", "/calendar/v3/freeBusy", `{"timeMin":"2026-01-14T00:00:00Z","timeMax":"2026-01-15T00:00:00Z","items":[{"id":"ada@example.com"}]}`, nil)
	same(t, "busy", show(out["calendars"]), `{"ada@example.com":{"busy":[{"end":"2026-01-14T11:00:00Z","start":"2026-01-14T10:00:00Z"}]}}`)
}

func TestMovedOverTheClockChange(t *testing.T) {
	g := newRig(t, t.TempDir())
	g.insert(`{"id":"sumer1","summary":"s","start":{"dateTime":"2026-03-23T09:00:00","timeZone":"Europe/London"},"end":{"dateTime":"2026-03-23T10:00:00","timeZone":"Europe/London"},"recurrence":["RRULE:FREQ=WEEKLY;COUNT=3"]}`)
	out := g.patch("sumer1_20260323T090000Z", `{"start":{"dateTime":"2026-03-31T09:00:00","timeZone":"Europe/London"},"end":{"dateTime":"2026-03-31T10:00:00","timeZone":"Europe/London"}}`)
	same(t, "originalStartTime", show(out["originalStartTime"]), `{"dateTime":"2026-03-23T09:00:00Z","timeZone":"Europe/London"}`)
	same(t, "in summer time", g.busy("2026-03-31T00:00:00Z", "2026-04-01T00:00:00Z"), "2026-03-31T08:00/2026-03-31T09:00")
	g.patch("sumer1_20260330T080000Z", `{"start":{"dateTime":"2026-03-28T09:00:00","timeZone":"Europe/London"},"end":{"dateTime":"2026-03-28T10:00:00","timeZone":"Europe/London"}}`)
	same(t, "in winter time", g.busy("2026-03-28T00:00:00Z", "2026-03-29T00:00:00Z"), "2026-03-28T09:00/2026-03-28T10:00")
	same(t, "all", g.single(""), "s@2026-03-28T09:00, s@2026-03-31T09:00:00+01:00, s@2026-04-06T09:00:00+01:00")
}

func TestMovedAllDayInstance(t *testing.T) {
	g := newRig(t, t.TempDir())
	g.insert(`{"id":"allda1","summary":"d","start":{"date":"2026-03-27"},"end":{"date":"2026-03-28"},"recurrence":["RRULE:FREQ=DAILY;COUNT=4"]}`)
	out := g.patch("allda1_20260327", `{"start":{"date":"2026-04-10"},"end":{"date":"2026-04-12"}}`)
	same(t, "originalStartTime", show(out["originalStartTime"]), `{"date":"2026-03-27"}`)
	same(t, "the second new day", g.single("timeMin=2026-04-11T12:00:00Z&timeMax=2026-04-11T13:00:00Z"), "d@2026-04-10")
	same(t, "the old day", g.single("timeMin=2026-03-27T12:00:00Z&timeMax=2026-03-27T13:00:00Z"), "")
	same(t, "the short day's end", g.single("timeMin=2026-03-29T23:00:00Z&timeMax=2026-03-30T12:00:00Z"), "d@2026-03-30")
	g.patch("allda1_20260328", timed("2026-03-28T09:00:00Z", "2026-03-28T10:00:00Z"))
	same(t, "all day to an hour", g.busy("2026-03-28T00:00:00Z", "2026-03-29T00:00:00Z"), "2026-03-28T09:00/2026-03-28T10:00")
}

func TestCancelledInstance(t *testing.T) {
	g := newRig(t, t.TempDir())
	g.insert(weekly)
	g.cancel("meet1_20260112T100000Z")
	g.patch("meet1_20260119T100000Z", timed("2026-01-21T10:00:00Z", "2026-01-21T11:00:00Z"))
	g.cancel("meet1_20260119T100000Z")

	same(t, "expanded", g.single(""), "w@2026-01-26T10:00, w@2026-02-02T10:00")
	same(t, "expanded with showDeleted", g.single("showDeleted=true"), "!w@2026-01-12T10:00, !w@2026-01-21T10:00, w@2026-01-26T10:00, w@2026-02-02T10:00")
	same(t, "expanded with showDeleted on the new day", g.single("showDeleted=true&"+day("2026-01-21")), "!w@2026-01-21T10:00")
	same(t, "expanded with showDeleted on the old day", g.single("showDeleted=true&"+day("2026-01-19")), "")
	same(t, "unexpanded", g.list(""), "series w@2026-01-12T10:00, !w@2026-01-12T10:00, !w@2026-01-21T10:00")
	same(t, "instances", listed(g.get(cal+"/events/meet1/instances")), "w@2026-01-26T10:00, w@2026-02-02T10:00")
	same(t, "instances with showDeleted", listed(g.get(cal+"/events/meet1/instances?showDeleted=true&timeMax=2026-01-27T00:00:00Z")), "!w@2026-01-12T10:00, !w@2026-01-21T10:00, w@2026-01-26T10:00")
	same(t, "busy", g.busy("2026-01-12T00:00:00Z", "2026-01-26T00:00:00Z"), "")
	same(t, "get", fmt.Sprint(g.get(cal + "/events/meet1_20260112T100000Z")["status"]), "cancelled")

	g.patch("meet1_20260112T100000Z", `{"status":"confirmed"}`)
	same(t, "restored", g.busy("2026-01-12T00:00:00Z", "2026-01-13T00:00:00Z"), "2026-01-12T10:00/2026-01-12T11:00")

	g.patch("meet1", `{"status":"cancelled"}`)
	same(t, "a deleted series", g.single("")+g.list(""), "")
	same(t, "a deleted series with showDeleted", g.list("showDeleted=true"), "!series w@2026-01-12T10:00, !w@2026-01-12T10:00, !w@2026-01-21T10:00")
	same(t, "a deleted series expanded with showDeleted", g.single("showDeleted=true"), "!w@2026-01-12T10:00, !w@2026-01-21T10:00, !w@2026-01-26T10:00, !w@2026-02-02T10:00")
}

func TestCancelledAndRestoredSeries(t *testing.T) {
	g := newRig(t, t.TempDir())
	g.insert(weekly)
	const moved = "meet1_20260112T100000Z"
	g.patch(moved, timed("2026-01-14T10:00:00Z", "2026-01-14T11:00:00Z"))
	g.cancel("meet1_20260119T100000Z")
	token := g.get(cal + "/events")["nextSyncToken"].(string)
	sync := func() string {
		out := g.get(cal + "/events?syncToken=" + url.QueryEscape(token))
		token = out["nextSyncToken"].(string)
		return listed(out)
	}
	g.patch("meet1", `{"status":"cancelled"}`)
	same(t, "the moved meeting while the series is cancelled", fmt.Sprint(g.get(cal + "/events/" + moved)["status"]), "cancelled")
	same(t, "busy while cancelled", g.busy("2026-01-12T00:00:00Z", "2026-03-01T00:00:00Z"), "")
	same(t, "lists while cancelled", g.list("")+g.single(""), "")
	same(t, "expanded with showDeleted", g.single("showDeleted=true"), "!w@2026-01-14T10:00, !w@2026-01-19T10:00, !w@2026-01-26T10:00, !w@2026-02-02T10:00")
	same(t, "sync after cancelling", sync(), "!series w@2026-01-12T10:00, !w@2026-01-14T10:00")
	same(t, "a change while cancelled", fmt.Sprint(g.patch(moved, `{"summary":"m"}`)["status"]), "cancelled")
	if status, out := g.do("DELETE", cal+"/events/"+moved, "", nil); status != 410 {
		t.Errorf("deleting a moved meeting of a cancelled series: %d %v", status, out)
	}
	sync()

	g.patch("meet1", `{"status":"confirmed"}`)
	same(t, "restored", g.single(""), "m@2026-01-14T10:00, w@2026-01-26T10:00, w@2026-02-02T10:00")
	same(t, "busy after restoring", g.busy("2026-01-12T00:00:00Z", "2026-01-26T00:00:00Z"), "2026-01-14T10:00/2026-01-14T11:00")
	same(t, "sync after restoring", sync(), "series w@2026-01-12T10:00, m@2026-01-14T10:00")
}

func TestFilesOfACancelledSeries(t *testing.T) {
	for name, stop := range map[string]func(*rig){
		"PATCH": func(g *rig) { g.patch("meet1", `{"status":"cancelled"}`) },
		"PUT": func(g *rig) {
			g.do("PUT", cal+"/events/meet1", strings.Replace(weekly, "{", `{"status":"cancelled",`, 1), nil)
		},
		"DELETE": func(g *rig) { g.cancel("meet1") },
	} {
		t.Run(name, func(t *testing.T) {
			const moved = "meet1_20260112T100000Z"
			file := "gcal://" + googleauth.ClientEmail(project) + "/" + moved
			dir := t.TempDir()
			files := func() string {
				got, err := Calendars(filepath.Join(dir, "gcal"))
				if err != nil {
					t.Fatal(err)
				}
				_, live := got[file]
				return fmt.Sprint(len(got), live)
			}
			g := newRig(t, dir)
			g.insert(weekly)
			g.patch(moved, timed("2026-01-14T10:00:00Z", "2026-01-14T11:00:00Z"))
			stop(g)
			if status, out := g.do("GET", cal+"/events/"+moved+"/instances", "", nil); status != 404 {
				t.Errorf("instances of the moved meeting: %d %v", status, out)
			}
			same(t, "instances of the moved meeting with showDeleted", listed(g.get(cal+"/events/"+moved+"/instances?showDeleted=true")), "!w@2026-01-14T10:00")
			g.close()
			same(t, "files", files(), "1 false")

			g = newRig(t, dir)
			g.patch("meet1", `{"status":"confirmed"}`)
			g.close()
			want := "3 true"
			if name == "DELETE" {
				want = "3 false"
			}
			same(t, "files after restoring the series", files(), want)
		})
	}
}

func TestFilesOfCancelledMeetings(t *testing.T) {
	const moved, second = "meet1_20260112T100000Z", "meet1_20260119T100000Z"
	calendar := "gcal://" + googleauth.ClientEmail(project)
	entry := func(id string) string {
		series, start, _ := strings.Cut(id, "_")
		return series + "/cancelled/" + start
	}
	byDelete := func(id string) func(*rig) { return func(g *rig) { g.cancel(id) } }
	byStatus := func(id string) func(*rig) {
		return func(g *rig) { g.patch(id, `{"status":"cancelled"}`) }
	}
	restore := func(id string) func(*rig) {
		return func(g *rig) { g.patch(id, `{"status":"confirmed"}`) }
	}
	move := func(g *rig) { g.patch(moved, timed("2026-01-14T10:00:00Z", "2026-01-14T11:00:00Z")) }
	send := func(method, id, body string) func(*rig) {
		return func(g *rig) {
			if status, out := g.do(method, cal+"/events/"+id, body, nil); status != 200 {
				g.t.Errorf("%s %s: %d %v", method, id, status, out)
			}
		}
	}
	change := func(body string) func(*rig) { return send("PATCH", "meet1", body) }
	reportOf := func(t *testing.T, series string, steps ...func(*rig)) (string, map[string]string) {
		dir := t.TempDir()
		g := newRig(t, dir)
		g.insert(series)
		for _, step := range steps {
			step(g)
		}
		g.close()
		got, err := Calendars(filepath.Join(dir, "gcal"))
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		text := map[string]string{}
		for name, f := range got {
			b, err := os.ReadFile(f.Blob)
			if err != nil {
				t.Fatal(err)
			}
			if name = strings.TrimPrefix(name, calendar+"/"); name != calendar && name != "meet1" {
				names = append(names, name)
				text[name] = show(f.Metadata) + "\n" + string(b)
			}
		}
		slices.Sort(names)
		return strings.Join(names, ", "), text
	}
	report := func(t *testing.T, steps ...func(*rig)) (string, map[string]string) {
		return reportOf(t, weekly, steps...)
	}
	for _, tc := range []struct {
		name  string
		steps []func(*rig)
		want  string
	}{
		{"DELETE", []func(*rig){byDelete(second)}, entry(second)},
		{"PATCH", []func(*rig){byStatus(second)}, entry(second)},
		{"moved, then cancelled", []func(*rig){move, byDelete(moved)}, entry(moved)},
		{"brought back", []func(*rig){byDelete(second), restore(second)}, second},
		{"beside a moved one", []func(*rig){move, byDelete(second)}, entry(second) + ", " + moved},
		{"with the series deleted", []func(*rig){byDelete(second), byDelete("meet1")}, ""},
		{"with the series cancelled", []func(*rig){byStatus(second), byStatus("meet1")}, ""},
		{"on a day the series no longer has", []func(*rig){byDelete(second), change(`{"recurrence":["RRULE:FREQ=WEEKLY;COUNT=1"]}`)}, entry(second)},
		{"at a time the series no longer has", []func(*rig){byDelete(second), change(timed("2026-01-12T11:00:00Z", "2026-01-12T12:00:00Z"))}, entry(second)},
		{"on a day the series leaves out", []func(*rig){byDelete(second), change(`{"recurrence":["RRULE:FREQ=WEEKLY;COUNT=4","EXDATE:20260119T100000Z"]}`)}, entry(second)},
		{"in a series that no longer repeats", []func(*rig){byDelete(second), change(`{"recurrence":[]}`)}, entry(second)},
		{"in a series moved and moved back", []func(*rig){byDelete(second), change(timed("2026-01-12T11:00:00Z", "2026-01-12T12:00:00Z")), change(timed("2026-01-12T10:00:00Z", "2026-01-12T11:00:00Z"))}, entry(second)},
		{"in a series that becomes all-day", []func(*rig){byDelete(second), change(`{"start":{"date":"2026-01-12"},"end":{"date":"2026-01-13"}}`)}, entry(second)},
		{"in a longer series", []func(*rig){byDelete(second), change(`{"recurrence":["RRULE:FREQ=WEEKLY;COUNT=9"]}`)}, entry(second)},
		{"several", []func(*rig){byDelete(second), move, byDelete(moved)}, entry(moved) + ", " + entry(second)},
		{"an event of its own", []func(*rig){func(g *rig) {
			g.cancel(g.insert(`{"summary":"x","start":{"date":"2026-01-20"},"end":{"date":"2026-01-21"}}`)["id"].(string))
		}}, ""},
	} {
		got, _ := report(t, tc.steps...)
		same(t, tc.name, got, tc.want)
	}
	_, text := report(t, byDelete(second), change(`{"summary":"z"}`), change(timed("2026-01-12T11:00:00Z", "2026-01-12T12:00:00Z")))
	same(t, "a day the series no longer has", strings.SplitN(text[entry(second)], "\n", 2)[0], `{"kind":"event","original_start":"2026-01-19T10:00:00Z","status":"cancelled","summary":"z"}`)
	const endless = "meet1_20310113T100000Z"
	got, _ := report(t, change(`{"recurrence":["RRULE:FREQ=WEEKLY"]}`), byDelete(endless))
	same(t, "years ahead in an endless series", got, entry(endless))
	same(t, "the path", got, "meet1/cancelled/20310113T100000Z")
	_, text = report(t, byDelete(second))
	same(t, "what it says", text[entry(second)], `{"kind":"event","original_start":"2026-01-19T10:00:00Z","status":"cancelled","summary":"w"}
{
  "id": "`+second+`",
  "originalStartTime": {
    "dateTime": "2026-01-19T10:00:00Z",
    "timeZone": "UTC"
  },
  "recurringEventId": "meet1",
  "status": "cancelled",
  "summary": "w"
}
`)
	_, text = report(t, move, byDelete(moved))
	if got := text[entry(moved)]; !strings.Contains(got, `"original_start":"2026-01-12T10:00:00Z"`) || strings.Contains(got, "2026-01-14") {
		t.Errorf("a moved meeting is named by its original start: %s", got)
	}
	_, text = reportOf(t, `{"id":"allda1","summary":"d","start":{"date":"2026-01-12"},"end":{"date":"2026-01-13"},"recurrence":["RRULE:FREQ=DAILY;COUNT=3"]}`, byDelete("allda1_20260113"))
	same(t, "an all-day meeting", strings.Join(strings.Fields(text["allda1/cancelled/20260113"]), ""),
		`{"kind":"event","original_start":"2026-01-13","status":"cancelled","summary":"d"}{"id":"allda1_20260113","originalStartTime":{"date":"2026-01-13"},"recurringEventId":"allda1","status":"cancelled","summary":"d"}`)

	const winter, summer = "paris1_20260323T090000Z", "paris1_20260330T080000Z"
	_, text = reportOf(t, `{"id":"paris1","summary":"p","start":{"dateTime":"2026-03-16T10:00:00","timeZone":"Europe/Paris"},"end":{"dateTime":"2026-03-16T11:00:00","timeZone":"Europe/Paris"},"recurrence":["RRULE:FREQ=WEEKLY;COUNT=4"]}`, byDelete(winter), byDelete(summer))
	for id, start := range map[string]string{winter: "2026-03-23T10:00:00+01:00", summer: "2026-03-30T10:00:00+02:00"} {
		if got := text[entry(id)]; !strings.Contains(got, `"original_start":"`+start+`"`) || !strings.Contains(got, `"dateTime": "`+start+`"`) || !strings.Contains(got, `"timeZone": "Europe/Paris"`) {
			t.Errorf("%s starts at %s in Paris: %s", id, start, got)
		}
	}

	byPut := send("PUT", second, strings.Replace(timed("2026-01-19T10:00:00Z", "2026-01-19T11:00:00Z"), "{", `{"status":"cancelled",`, 1))
	for name, others := range map[string][]func(*rig){
		"the series' title":       {change(`{"summary":"z"}`)},
		"the series' lost title":  {change(`{"summary":null}`)},
		"the series' zone":        {change(`{"start":{"dateTime":"2026-01-12T11:00:00","timeZone":"Europe/Paris"},"end":{"dateTime":"2026-01-12T12:00:00","timeZone":"Europe/Paris"}}`)},
		"the series' length":      {change(timed("2026-01-12T10:00:00Z", "2026-01-12T12:00:00Z"))},
		"the series' other text":  {change(`{"description":"d","location":"l"}`)},
		"the meeting's title":     {send("PATCH", second, `{"summary":"z"}`)},
		"the meeting's new start": {send("PATCH", second, timed("2026-01-21T10:00:00Z", "2026-01-21T11:00:00Z"))},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, want := report(t, append(slices.Clone(others), byDelete(second))...)
			if want[entry(second)] == "" {
				t.Fatal("no entry")
			}
			for how, stop := range map[string]func(*rig){"DELETE": byDelete(second), "PATCH": byStatus(second), "PUT": byPut} {
				_, first := report(t, append([]func(*rig){stop}, others...)...)
				same(t, how+" first", show(first), show(want))
				_, last := report(t, append(slices.Clone(others), stop)...)
				same(t, how+" last", show(last), show(want))
			}
		})
	}
}

func TestInstanceOfADeletedSeriesCannotBeWritten(t *testing.T) {
	g := newRig(t, t.TempDir())
	g.insert(weekly)
	g.cancel("meet1")
	for _, method := range []string{"PATCH", "DELETE"} {
		if status, out := g.do(method, cal+"/events/meet1_20260119T100000Z", "{}", nil); status != 404 || reason(out) != "notFound" {
			t.Errorf("%s: %d %v", method, status, out)
		}
	}
}

func TestSyncMovedAndCancelledInstances(t *testing.T) {
	g := newRig(t, t.TempDir())
	g.insert(weekly)
	gone := g.insert(`{"summary":"gone","start":{"date":"2026-01-06"},"end":{"date":"2026-01-07"}}`)
	token := g.get(cal + "/events")["nextSyncToken"].(string)
	sync := func() string {
		t.Helper()
		out := g.get(cal + "/events?syncToken=" + url.QueryEscape(token))
		token = out["nextSyncToken"].(string)
		return listed(out)
	}
	*g.at = clock.Add(time.Minute)
	since := "updatedMin=" + clock.Add(time.Minute).Format(time.RFC3339)
	g.patch("meet1_20260112T100000Z", timed("2026-01-14T10:00:00Z", "2026-01-14T11:00:00Z"))
	same(t, "sync after a move", sync(), "w@2026-01-14T10:00")
	g.patch("meet1_20260112T100000Z", timed("2026-01-15T10:00:00Z", "2026-01-15T11:00:00Z"))
	g.cancel("meet1_20260119T100000Z")
	g.cancel(gone["id"].(string))
	same(t, "sync after a second move and cancellations", sync(), "w@2026-01-15T10:00, !w@2026-01-19T10:00, !gone@2026-01-06")
	same(t, "sync with nothing new", sync(), "")

	same(t, "updatedMin", g.list(since+"&orderBy=updated"), "w@2026-01-15T10:00, !w@2026-01-19T10:00, !gone@2026-01-06")
	same(t, "updatedMin expanded", g.single(since+"&showDeleted=false"), "!gone@2026-01-06, w@2026-01-15T10:00, !w@2026-01-19T10:00")
	same(t, "updatedMin later", g.list("updatedMin="+clock.Add(time.Hour).Format(time.RFC3339)), "")

	g.patch("meet1_20260126T100000Z", `{"summary":"x"}`)
	sync()
	g.cancel("meet1")
	same(t, "sync after the series is deleted", sync(), "!series w@2026-01-12T10:00, !w@2026-01-15T10:00, !x@2026-01-26T10:00")
}

func TestPagesOfMovedInstances(t *testing.T) {
	g := newRig(t, t.TempDir())
	g.insert(weekly)
	g.patch("meet1_20260112T100000Z", timed("2026-01-27T10:00:00Z", "2026-01-27T11:00:00Z"))
	g.cancel("meet1_20260119T100000Z")
	for q, want := range map[string]string{
		"/events?singleEvents=true&orderBy=startTime&showDeleted=true": "!w@2026-01-19T10:00 | w@2026-01-26T10:00 | w@2026-01-27T10:00 | w@2026-02-02T10:00",
		"/events?": "series w@2026-01-12T10:00 | w@2026-01-27T10:00 | !w@2026-01-19T10:00",
		"/events/meet1/instances?timeMin=2026-01-26T00:00:00Z": "w@2026-01-27T10:00 | w@2026-01-26T10:00 | w@2026-02-02T10:00",
	} {
		var pages []string
		for page := ""; ; {
			out := g.get(cal + q + "&maxResults=1" + page)
			pages = append(pages, listed(out))
			next, ok := out["nextPageToken"].(string)
			if !ok {
				break
			}
			page = "&pageToken=" + url.QueryEscape(next)
		}
		same(t, q, strings.Join(pages, " | "), want)
	}
}

func TestExceptionsFarIntoAnEndlessSeries(t *testing.T) {
	g := newRig(t, t.TempDir())
	g.insert(`{"id":"dail1","summary":"n","start":{"dateTime":"2026-01-05T10:00:00","timeZone":"UTC"},"end":{"dateTime":"2026-01-05T11:00:00","timeZone":"UTC"},"recurrence":["RRULE:FREQ=DAILY"]}`)
	g.patch("dail1_20350601T100000Z", timed("2026-01-06T15:00:00Z", "2026-01-06T16:00:00Z"))
	same(t, "moved in from years ahead", g.single(day("2026-01-06")), "n@2026-01-06T10:00, n@2026-01-06T15:00")
	same(t, "its slot", g.single(day("2035-06-01")), "")
	g.patch("dail1_20260107T100000Z", timed("2035-06-01T12:00:00Z", "2035-06-01T13:00:00Z"))
	same(t, "moved out to years ahead", g.single(day("2035-06-01")), "n@2035-06-01T12:00")
}

func TestMovedInstanceInSavedState(t *testing.T) {
	dir := t.TempDir()
	g := newRig(t, dir)
	g.insert(weekly)
	g.patch("meet1_20260112T100000Z", timed("2026-01-14T10:00:00Z", "2026-01-14T11:00:00Z"))
	g.close()
	saved, err := Calendars(filepath.Join(dir, "gcal"))
	if err != nil || saved["gcal://"+googleauth.ClientEmail(project)+"/meet1_20260112T100000Z"].Size == 0 {
		t.Fatal(saved, err)
	}
	same(t, "reopened", newRig(t, dir).single(day("2026-01-14")), "w@2026-01-14T10:00")
}
