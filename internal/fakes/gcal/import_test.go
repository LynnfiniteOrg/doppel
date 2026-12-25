package gcal

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func (g *rig) importEvent(body string) map[string]any {
	g.t.Helper()
	status, out := g.do("POST", cal+"/events/import", body, nil)
	if status != 200 {
		g.t.Fatalf("import %s: %d %v", body, status, out)
	}
	return out
}

func TestImportUpdatesTheSeriesNotItsMeetings(t *testing.T) {
	g := newRig(t, t.TempDir())
	daily := func(title string) string {
		return `{"iCalUID":"u@example.org","summary":"` + title + `","start":{"dateTime":"2026-01-12T10:00:00","timeZone":"UTC"},"end":{"dateTime":"2026-01-12T11:00:00","timeZone":"UTC"},"recurrence":["RRULE:FREQ=DAILY;COUNT=12"]}`
	}
	id := g.importEvent(daily("first"))["id"].(string)
	var want []string
	for day := 12; day < 22; day++ {
		g.patch(fmt.Sprintf("%s_202601%dT100000Z", id, day), fmt.Sprintf(`{"summary":"day %d"}`, day))
		want = append(want, fmt.Sprintf("day %d@2026-01-%dT10:00", day, day))
	}
	g.cancel(id + "_20260122T100000Z")
	for i := range 20 {
		title := fmt.Sprintf("import %d", i)
		if out := g.importEvent(daily(title)); out["id"] != id || out["sequence"] != float64(i+1) || out["recurrence"] == nil {
			t.Fatalf("%s went to %v", title, out)
		}
		same(t, title, g.single(""), strings.Join(append(want[:10:10], title+"@2026-01-23T10:00"), ", "))
	}
	g.patch(id, `{"iCalUID":"other@example.org"}`)
	renamed := g.importEvent(daily("new"))["id"].(string)
	if strings.HasPrefix(renamed, id) {
		t.Fatalf("a meeting of a series that has another iCalUID now is not updated: %v", renamed)
	}
	g.cancel(renamed)
	if out := g.importEvent(daily("newer")); out["id"] == renamed || strings.HasPrefix(out["id"].(string), id) || out["sequence"] != float64(0) {
		t.Fatalf("a deleted series is not updated: %v", out)
	}
}

func TestImportUpdatesTheOldestOfSeveralEvents(t *testing.T) {
	dir := t.TempDir()
	g := newRig(t, dir)
	event := func(id, title string) string {
		return `{` + id + `"iCalUID":"u@example.org","summary":"` + title + `","start":{"date":"2026-01-12"},"end":{"date":"2026-01-13"}}`
	}
	g.insert(`{"id":"0ther","summary":"other","start":{"date":"2026-01-12"},"end":{"date":"2026-01-13"}}`)
	ids := []string{"gone1", "mmmm1", "aaaa1", "uuuu1", "bbbb1", "vvvv1", "cccc1", "nnnn1"}
	for _, id := range ids {
		g.insert(event(`"id":"`+id+`",`, id))
	}
	g.cancel(ids[0])
	oldest := ids[1]
	g.patch(oldest, `{"description":"changed last"}`)
	for i := range 20 {
		if i == 10 {
			g.close()
			g = newRig(t, dir)
		}
		title := fmt.Sprintf("import %d", i)
		if out := g.importEvent(event("", title)); out["id"] != oldest || out["summary"] != title {
			t.Fatalf("%s went to %v, not to %s", title, out["id"], oldest)
		}
	}
	for _, id := range ids[2:] {
		if got := g.get(cal + "/events/" + id)["summary"]; got != id {
			t.Errorf("%s became %v", id, got)
		}
	}
	for _, e := range g.f.data.Calendars[g.get(cal)["id"].(string)].Events {
		e.Created = 0
	}
	for range 20 {
		if out := g.importEvent(event("", "same age")); out["id"] != "aaaa1" {
			t.Fatalf("events of the same age go by id: %v", out["id"])
		}
	}
}

func TestOffsetWithoutATimeZoneIsKept(t *testing.T) {
	local := time.Local
	t.Cleanup(func() { time.Local = local })
	timed := func(id, start, end, zone, endZone string) string {
		return `{"id":"` + id + `","summary":"` + id + `","start":{"dateTime":"` + start + `"` + zone + `},"end":{"dateTime":"` + end + `"` + endZone + `},"recurrence":["RRULE:FREQ=WEEKLY;COUNT=3"]}`
	}
	for _, name := range []string{"UTC", "Europe/Paris", "America/New_York", "Asia/Kolkata"} {
		zone, err := time.LoadLocation(name)
		if err != nil {
			t.Fatal(err)
		}
		time.Local = zone
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			g := newRig(t, dir)
			for _, tc := range []struct{ id, start, end, zone, endZone, want string }{
				{"spring", "2026-03-22T10:00:00+01:00", "2026-03-22T11:00:00+01:00", "", "",
					"20260322T090000Z 10:00:00+01:00/11:00:00+01:00 20260329T090000Z 10:00:00+01:00/11:00:00+01:00 20260405T090000Z 10:00:00+01:00/11:00:00+01:00"},
				{"autumn", "2026-10-18T10:00:00+02:00", "2026-10-18T11:00:00+02:00", "", "",
					"20261018T080000Z 10:00:00+02:00/11:00:00+02:00 20261025T080000Z 10:00:00+02:00/11:00:00+02:00 20261101T080000Z 10:00:00+02:00/11:00:00+02:00"},
				{"boston", "2026-03-01T10:00:00-05:00", "2026-03-01T11:00:00-05:00", "", "",
					"20260301T150000Z 10:00:00-05:00/11:00:00-05:00 20260308T150000Z 10:00:00-05:00/11:00:00-05:00 20260315T150000Z 10:00:00-05:00/11:00:00-05:00"},
				{"india", "2026-03-22T10:00:00+05:30", "2026-03-22T11:00:00+05:30", "", "",
					"20260322T043000Z 10:00:00+05:30/11:00:00+05:30 20260329T043000Z 10:00:00+05:30/11:00:00+05:30 20260405T043000Z 10:00:00+05:30/11:00:00+05:30"},
				{"named", "2026-03-22T10:00:00+01:00", "2026-03-22T11:00:00+01:00", `,"timeZone":"Europe/Paris"`, `,"timeZone":"Europe/Paris"`,
					"20260322T090000Z 10:00:00+01:00/11:00:00+01:00 20260329T080000Z 10:00:00+02:00/11:00:00+02:00 20260405T080000Z 10:00:00+02:00/11:00:00+02:00"},
				{"tripend", "2026-03-22T10:00:00", "2026-03-22T11:00:00+01:00", `,"timeZone":"Europe/Paris"`, "",
					"20260322T090000Z 10:00:00+01:00/11:00:00+01:00 20260329T080000Z 10:00:00+02:00/10:00:00+01:00 20260405T080000Z 10:00:00+02:00/10:00:00+01:00"},
			} {
				g.insert(timed(tc.id, tc.start, tc.end, tc.zone, tc.endZone))
				read := func() string {
					var got []string
					for _, it := range g.get(cal + "/events/" + tc.id + "/instances")["items"].([]any) {
						e := it.(map[string]any)
						clock := func(k string) string { return str(e[k].(map[string]any), "dateTime")[11:] }
						got = append(got, strings.TrimPrefix(e["id"].(string), tc.id+"_")+" "+clock("start")+"/"+clock("end"))
					}
					return strings.Join(got, " ")
				}
				same(t, tc.id, read(), tc.want)
			}
			single := g.insert(`{"id":"single","summary":"s","start":{"dateTime":"2026-07-01T10:00:00+02:00"},"end":{"dateTime":"2026-07-01T09:00:00Z"}}`)
			same(t, "single", show(single["start"])+show(single["end"]), `{"dateTime":"2026-07-01T10:00:00+02:00"}{"dateTime":"2026-07-01T09:00:00Z"}`)
			g.close()
			if _, err := Calendars(filepath.Join(dir, "gcal")); err != nil {
				t.Fatal(err)
			}
		})
	}
}
