package gcal

import (
	"bytes"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/googleauth"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/webhook"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

var clock = time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC)

const project = "booking-demo"

type rig struct {
	t     *testing.T
	dir   string
	f     *Fake
	srv   *httptest.Server
	rec   *record.Recorder
	calls string
	act   *record.Activity
	hooks *webhook.Queue
	token string
	at    *time.Time
}

func newRig(t *testing.T, dir string) *rig {
	t.Helper()
	calls := filepath.Join(t.TempDir(), "calls.jsonl")
	rec, err := record.Create(calls)
	if err != nil {
		t.Fatal(err)
	}
	act := record.NewActivity()
	hooks := webhook.New(act, record.NewGate())
	at := clock
	now := func() time.Time { return at }
	auth, err := googleauth.Open(dir, now)
	if err != nil {
		t.Fatal(err)
	}
	auth.AddServiceAccount(project, "http://doppel-fake-gcal/token")
	users := []googleauth.User{{Email: "ada@example.com", Name: "Ada Lovelace"}, {Email: "bob@example.com", Name: "Bob"}}
	auth.EnableUserSignIn(users)
	os.MkdirAll(filepath.Join(dir, "gcal"), 0o755)
	f, err := New(filepath.Join(dir, "gcal", stateName), now, rec, act, hooks, auth, "Europe/London")
	if err != nil {
		t.Fatal(err)
	}
	f.users = users
	g := &rig{t: t, dir: dir, f: f, srv: httptest.NewServer(f), rec: rec, calls: calls, act: act, hooks: hooks, at: &at}
	t.Cleanup(g.close)
	g.token = g.serviceAccountToken("https://www.googleapis.com/auth/calendar")
	return g
}

func (g *rig) close() {
	if g.srv == nil {
		return
	}
	g.srv.Close()
	g.hooks.Close()
	if err := g.f.Close(); err != nil {
		g.t.Fatal(err)
	}
	g.rec.Close()
	g.srv = nil
}

func (g *rig) serviceAccountToken(scope string) string {
	b64 := base64.RawURLEncoding
	h, _ := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT"})
	c, _ := json.Marshal(map[string]any{"iss": googleauth.ClientEmail(project), "scope": scope, "aud": "https://oauth2.googleapis.com/token",
		"iat": clock.Unix(), "exp": clock.Unix() + 3600})
	input := b64.EncodeToString(h) + "." + b64.EncodeToString(c)
	sum := sha256.Sum256([]byte(input))
	sig, _ := rsa.SignPKCS1v15(nil, googleauth.PrivateKey, crypto.SHA256, sum[:])
	form := url.Values{"grant_type": {googleauth.GrantJWTBearer}, "assertion": {input + "." + b64.EncodeToString(sig)}}
	status, out := g.do("POST", "/token", form.Encode(), map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Authorization": ""})
	if status != 200 {
		g.t.Fatalf("token: %d %v", status, out)
	}
	return out["access_token"].(string)
}

func (g *rig) do(method, path, body string, header map[string]string) (int, map[string]any) {
	g.t.Helper()
	req, _ := http.NewRequest(method, g.srv.URL+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if g.token != "" {
		req.Header.Set("Authorization", "Bearer "+g.token)
	}
	for k, v := range header {
		if v == "" {
			req.Header.Del(k)
		} else {
			req.Header.Set(k, v)
		}
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		g.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	if len(raw) > 0 && strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") {
		if err := json.Unmarshal(raw, &out); err != nil {
			g.t.Fatalf("%s %s: %s", method, path, raw)
		}
	}
	if out == nil {
		out = map[string]any{}
	}
	if loc := resp.Header.Get("Location"); loc != "" {
		out["location"] = loc
	}
	if et := resp.Header.Get("Etag"); et != "" {
		out["_etag"] = et
	}
	g.act.WaitIdle(10 * time.Second)
	return resp.StatusCode, out
}

func reason(out map[string]any) string {
	e, _ := out["error"].(map[string]any)
	errs, _ := e["errors"].([]any)
	if len(errs) == 0 {
		return ""
	}
	return errs[0].(map[string]any)["reason"].(string)
}

const cal = "/calendar/v3/calendars/primary"

func show(v any) string { b, _ := json.Marshal(v); return string(b) }

func (g *rig) insert(body string, query ...string) map[string]any {
	g.t.Helper()
	q := ""
	if len(query) > 0 {
		q = "?" + query[0]
	}
	status, out := g.do("POST", cal+"/events"+q, body, nil)
	if status != 200 {
		g.t.Fatalf("insert %s: %d %v", body, status, out)
	}
	return out
}

func TestEvents(t *testing.T) {
	g := newRig(t, t.TempDir())
	e := g.insert(`{"summary":"Booking: Ada","start":{"dateTime":"2026-01-06T10:00:00Z"},"end":{"dateTime":"2026-01-06T10:30:00Z"},
		"attendees":[{"email":"ada@example.com"},{"email":"booking-demo@example.com","responseStatus":"accepted"}],
		"conferenceData":{"createRequest":{"requestId":"req-1","conferenceSolutionKey":{"type":"hangoutsMeet"}}},
		"reminders":{"useDefault":false,"overrides":[{"method":"email","minutes":60}]}}`, "conferenceDataVersion=1&sendUpdates=all")
	id := e["id"].(string)
	sa := googleauth.ClientEmail(project)
	if id != "doppel0000000000000002" || e["status"] != "confirmed" || e["kind"] != "calendar#event" || e["iCalUID"] != id+"@google.com" ||
		show(e["organizer"]) != `{"email":"`+sa+`","self":true}` || e["created"] != "2026-01-05T09:00:00.000Z" || e["etag"] == nil {
		t.Fatalf("inserted %v", e)
	}
	if e["hangoutLink"] != "https://meet.google.com/aaa-aaaa-aad" || !strings.Contains(show(e["conferenceData"]), `"statusCode":"success"`) {
		t.Fatalf("meet %v %v", e["hangoutLink"], e["conferenceData"])
	}
	if show(e["attendees"]) != `[{"email":"ada@example.com","responseStatus":"needsAction"},{"email":"booking-demo@example.com","responseStatus":"accepted"}]` {
		t.Fatalf("attendees %v", e["attendees"])
	}
	if plain := g.insert(`{"start":{"date":"2026-01-07"},"end":{"date":"2026-01-08"},"conferenceData":{"createRequest":{"requestId":"r"}}}`); plain["conferenceData"] != nil || plain["hangoutLink"] != nil {
		t.Fatalf("conference without the version: %v", plain)
	}
	etag := e["etag"].(string)
	if status, _ := g.do("GET", cal+"/events/"+id, "", map[string]string{"If-None-Match": etag}); status != 304 {
		t.Fatalf("If-None-Match: %d", status)
	}
	if status, out := g.do("PATCH", cal+"/events/"+id, `{"summary":"x"}`, map[string]string{"If-Match": `"1"`}); status != 412 || reason(out) != "conditionNotMet" {
		t.Fatalf("If-Match: %d %v", status, out)
	}
	status, p := g.do("PATCH", cal+"/events/"+id, `{"summary":"Booking: Ada (moved)","start":{"dateTime":"2026-01-06T11:00:00Z"},"end":{"dateTime":"2026-01-06T11:30:00Z"},"description":null}`, map[string]string{"If-Match": etag})
	if status != 200 || p["summary"] != "Booking: Ada (moved)" || p["sequence"] != float64(1) || p["hangoutLink"] != e["hangoutLink"] || p["etag"] == etag {
		t.Fatalf("patch: %d %v", status, p)
	}
	status, u := g.do("PUT", cal+"/events/"+id, `{"summary":"Replaced","start":{"dateTime":"2026-01-06T12:00:00+01:00"},"end":{"dateTime":"2026-01-06T12:30:00+01:00"}}`, nil)
	if status != 200 || u["attendees"] != nil || u["sequence"] != float64(2) || u["created"] != e["created"] {
		t.Fatalf("update: %d %v", status, u)
	}
	for name, tc := range map[string]struct {
		body, reason string
	}{
		"no start":        {`{"end":{"dateTime":"2026-01-06T12:00:00Z"}}`, "required"},
		"end first":       {`{"start":{"dateTime":"2026-01-06T12:00:00Z"},"end":{"dateTime":"2026-01-06T11:00:00Z"}}`, "timeRangeEmpty"},
		"no offset":       {`{"start":{"dateTime":"2026-01-06T12:00:00"},"end":{"dateTime":"2026-01-06T13:00:00"}}`, "required"},
		"mixed":           {`{"start":{"date":"2026-01-06"},"end":{"dateTime":"2026-01-06T13:00:00Z"}}`, "invalid"},
		"unknown field":   {`{"start":{"date":"2026-01-06"},"end":{"date":"2026-01-07"},"colour":"red"}`, "badRequest"},
		"bad reminder":    {`{"start":{"date":"2026-01-06"},"end":{"date":"2026-01-07"},"reminders":{"useDefault":true,"overrides":[{"method":"popup","minutes":5}]}}`, "cannotUseDefaultRemindersAndSpecifyOverride"},
		"attendee":        {`{"start":{"date":"2026-01-06"},"end":{"date":"2026-01-07"},"attendees":[{"displayName":"x"}]}`, "required"},
		"duplicate id":    {`{"id":"` + id + `","start":{"date":"2026-01-06"},"end":{"date":"2026-01-07"}}`, "duplicate"},
		"bad id":          {`{"id":"UPPER","start":{"date":"2026-01-06"},"end":{"date":"2026-01-07"}}`, "invalid"},
		"hourly rule":     {`{"start":{"date":"2026-01-06"},"end":{"date":"2026-01-07"},"recurrence":["RRULE:FREQ=HOURLY"]}`, "invalid"},
		"setpos rule":     {`{"start":{"date":"2026-01-06"},"end":{"date":"2026-01-07"},"recurrence":["RRULE:FREQ=MONTHLY;BYDAY=MO;BYSETPOS=1"]}`, "invalid"},
		"bad zone":        {`{"start":{"dateTime":"2026-01-06T12:00:00","timeZone":"Mars/Olympus"},"end":{"dateTime":"2026-01-06T13:00:00","timeZone":"Mars/Olympus"}}`, "invalid"},
		"not Meet":        {`{"start":{"date":"2026-01-06"},"end":{"date":"2026-01-07"},"conferenceData":{"createRequest":{"requestId":"r","conferenceSolutionKey":{"type":"addOn"}}}}`, "invalid"},
		"unknown sendUpd": {`{"start":{"date":"2026-01-06"},"end":{"date":"2026-01-07"}}`, ""},
	} {
		q := "?conferenceDataVersion=1"
		if name == "unknown sendUpd" {
			q = "?sendUpdates=everyone"
			tc.reason = "invalid"
		}
		status, out := g.do("POST", cal+"/events"+q, tc.body, nil)
		if status < 400 || reason(out) != tc.reason {
			t.Errorf("%s: %d %v", name, status, out)
		}
	}
	if status, out := g.do("POST", cal+"/events", `{"start":{"date":"2026-01-06"},"end":{"date":"2026-01-07"},"recurrence":["RRULE:FREQ=WEEKLY;BYSETPOS=1"]}`, nil); status != 400 || !strings.Contains(show(out), "does not expand this recurrence: BYSETPOS") {
		t.Errorf("an unexpandable rule names what: %v", out)
	}
	if status, _ := g.do("DELETE", cal+"/events/"+id, "", nil); status != 204 {
		t.Fatalf("delete %d", status)
	}
	if status, out := g.do("GET", cal+"/events/"+id, "", nil); status != 200 || out["status"] != "cancelled" {
		t.Fatalf("a deleted event: %d %v", status, out)
	}
	if status, out := g.do("DELETE", cal+"/events/"+id, "", nil); status != 410 || reason(out) != "deleted" {
		t.Fatalf("deleted twice: %d %v", status, out)
	}
	if status, out := g.do("GET", cal+"/events/nope1", "", nil); status != 404 || reason(out) != "notFound" {
		t.Fatalf("unknown: %d %v", status, out)
	}
	if status, out := g.do("POST", cal+"/events/quickAdd?text=Lunch", "", nil); status != 501 || !strings.Contains(show(out), "quickAdd") {
		t.Fatalf("quickAdd: %d %v", status, out)
	}
	if status, out := g.do("GET", cal+"/events?fields=items(id)", "", nil); status != 501 {
		t.Fatalf("fields: %d %v", status, out)
	}
	m := g.insert(`{"summary":"To move","start":{"date":"2026-02-01"},"end":{"date":"2026-02-02"}}`)
	status, other := g.do("POST", "/calendar/v3/calendars", `{"summary":"Team"}`, nil)
	if status != 200 || !strings.HasSuffix(other["id"].(string), "@group.calendar.google.com") || other["timeZone"] != "Europe/London" {
		t.Fatalf("calendar insert: %d %v", status, other)
	}
	if status, moved := g.do("POST", cal+"/events/"+m["id"].(string)+"/move?destination="+url.QueryEscape(other["id"].(string)), "", nil); status != 200 || show(moved["organizer"]) != `{"email":"`+other["id"].(string)+`","self":true}` {
		t.Fatalf("move: %d %v", status, moved)
	}
	imp := `{"iCalUID":"ext-1@example.org","summary":"Imported","organizer":{"email":"x@example.org"},"start":{"date":"2026-03-01"},"end":{"date":"2026-03-02"}}`
	_, i1 := g.do("POST", cal+"/events/import", imp, nil)
	_, i2 := g.do("POST", cal+"/events/import", strings.Replace(imp, "Imported", "Imported again", 1), nil)
	if i1["id"] != i2["id"] || i2["summary"] != "Imported again" || show(i1["organizer"]) != `{"email":"x@example.org"}` {
		t.Fatalf("import: %v %v", i1, i2)
	}
}

func ids(out map[string]any) string {
	var s []string
	for _, it := range out["items"].([]any) {
		e := it.(map[string]any)
		start := e["start"].(map[string]any)
		v := start["dateTime"]
		if v == nil {
			v = start["date"]
		}
		s = append(s, fmt.Sprint(e["summary"], "@", v))
	}
	return strings.Join(s, " ")
}

func TestListAndSync(t *testing.T) {
	g := newRig(t, t.TempDir())
	g.insert(`{"summary":"b","start":{"dateTime":"2026-01-06T10:00:00Z"},"end":{"dateTime":"2026-01-06T11:00:00Z"},"location":"Room 4"}`)
	a := g.insert(`{"summary":"a","start":{"dateTime":"2026-01-05T10:00:00Z"},"end":{"dateTime":"2026-01-05T11:00:00Z"}}`)
	g.insert(`{"summary":"c","start":{"date":"2026-01-08"},"end":{"date":"2026-01-09"},"extendedProperties":{"private":{"booking":"42"}}}`)
	_, out := g.do("GET", cal+"/events?singleEvents=true&orderBy=startTime&timeMin=2026-01-05T10:30:00Z&timeMax=2026-01-08T00:00:00Z", "", nil)
	if ids(out) != "a@2026-01-05T10:00:00Z b@2026-01-06T10:00:00Z" || out["timeZone"] != "Europe/London" || out["nextSyncToken"] == nil {
		t.Fatalf("range: %s %v", ids(out), out)
	}
	if _, out = g.do("GET", cal+"/events", "", nil); ids(out) != "b@2026-01-06T10:00:00Z a@2026-01-05T10:00:00Z c@2026-01-08" {
		t.Fatalf("default order: %s", ids(out))
	}
	if _, out = g.do("GET", cal+"/events?q=room+4", "", nil); ids(out) != "b@2026-01-06T10:00:00Z" {
		t.Fatalf("q: %s", ids(out))
	}
	if _, out = g.do("GET", cal+"/events?privateExtendedProperty=booking%3D42", "", nil); ids(out) != "c@2026-01-08" {
		t.Fatalf("extended property: %s", ids(out))
	}
	if status, out := g.do("GET", cal+"/events?orderBy=startTime", "", nil); status != 400 || reason(out) != "badRequest" {
		t.Fatalf("orderBy without singleEvents: %d %v", status, out)
	}
	if status, _ := g.do("GET", cal+"/events?timeMin=2026-01-05T10:00:00", "", nil); status != 400 {
		t.Fatal("timeMin without an offset")
	}
	_, p1 := g.do("GET", cal+"/events?maxResults=2", "", nil)
	_, p2 := g.do("GET", cal+"/events?maxResults=2&pageToken="+url.QueryEscape(p1["nextPageToken"].(string)), "", nil)
	if ids(p1) != "b@2026-01-06T10:00:00Z a@2026-01-05T10:00:00Z" || p1["nextSyncToken"] != nil || ids(p2) != "c@2026-01-08" || p2["nextSyncToken"] == nil {
		t.Fatalf("pages: %v / %v", p1, p2)
	}
	tok := p2["nextSyncToken"].(string)
	if _, out = g.do("GET", cal+"/events?syncToken="+url.QueryEscape(tok), "", nil); len(out["items"].([]any)) != 0 {
		t.Fatalf("nothing changed: %v", out)
	}
	g.do("PATCH", cal+"/events/"+a["id"].(string), `{"summary":"a2"}`, nil)
	g.do("DELETE", cal+"/events/"+a["id"].(string), "", nil)
	d := g.insert(`{"summary":"d","start":{"date":"2026-01-10"},"end":{"date":"2026-01-11"}}`)
	_, out = g.do("GET", cal+"/events?syncToken="+url.QueryEscape(tok), "", nil)
	items := out["items"].([]any)
	if len(items) != 2 || items[0].(map[string]any)["status"] != "cancelled" || items[1].(map[string]any)["id"] != d["id"] {
		t.Fatalf("changes since: %v", out)
	}
	if status, _ := g.do("GET", cal+"/events?syncToken="+url.QueryEscape(tok)+"&timeMin=2026-01-01T00:00:00Z", "", nil); status != 400 {
		t.Fatal("sync token with timeMin")
	}
	if status, out := g.do("GET", cal+"/events?syncToken=bogus", "", nil); status != 410 || reason(out) != "fullSyncRequired" {
		t.Fatalf("a bad token: %d %v", status, out)
	}
	if status, _ := g.do("POST", "/_doppel/gcal/calendars/"+googleauth.ClientEmail(project)+"/invalidate-sync", "", map[string]string{"Authorization": ""}); status != 200 {
		t.Fatal("invalidate-sync")
	}
	if status, out := g.do("GET", cal+"/events?syncToken="+url.QueryEscape(tok), "", nil); status != 410 || reason(out) != "fullSyncRequired" {
		t.Fatalf("an invalidated token: %d %v", status, out)
	}
	if _, out = g.do("GET", cal+"/events?showDeleted=true&q=a2", "", nil); ids(out) != "a2@2026-01-05T10:00:00Z" {
		t.Fatalf("showDeleted: %s", ids(out))
	}
}

func TestRecurrence(t *testing.T) {
	g := newRig(t, t.TempDir())
	list := func(q string) string {
		t.Helper()
		status, out := g.do("GET", cal+"/events?singleEvents=true&orderBy=startTime&"+q, "", nil)
		if status != 200 {
			t.Fatalf("%s: %d %v", q, status, out)
		}
		return ids(out)
	}
	w := g.insert(`{"summary":"standup","start":{"dateTime":"2026-03-23T09:00:00","timeZone":"Europe/London"},"end":{"dateTime":"2026-03-23T09:15:00","timeZone":"Europe/London"},
		"recurrence":["RRULE:FREQ=WEEKLY;BYDAY=MO,WE;COUNT=4","EXDATE;TZID=Europe/London:20260325T090000"]}`)
	if got := list("q=standup"); got != "standup@2026-03-23T09:00:00Z standup@2026-03-30T09:00:00+01:00 standup@2026-04-01T09:00:00+01:00" {
		t.Fatalf("weekly: %s", got)
	}
	g.insert(`{"summary":"payday","start":{"date":"2026-01-30"},"end":{"date":"2026-01-31"},"recurrence":["RRULE:FREQ=MONTHLY;BYDAY=-1FR;UNTIL=20260430"]}`)
	if got := list("q=payday"); got != "payday@2026-01-30 payday@2026-02-27 payday@2026-03-27 payday@2026-04-24" {
		t.Fatalf("last Friday: %s", got)
	}
	g.insert(`{"summary":"rent","start":{"date":"2026-01-31"},"end":{"date":"2026-02-01"},"recurrence":["RRULE:FREQ=MONTHLY;COUNT=3"]}`)
	if got := list("q=rent"); got != "rent@2026-01-31 rent@2026-03-31 rent@2026-05-31" {
		t.Fatalf("the 31st skips short months: %s", got)
	}
	g.insert(`{"summary":"gym","start":{"dateTime":"2026-01-05T07:00:00Z"},"end":{"dateTime":"2026-01-05T08:00:00Z"},"recurrence":["RRULE:FREQ=DAILY;INTERVAL=2;UNTIL=20260111T070000Z"]}`)
	if got := list("q=gym"); got != "gym@2026-01-05T07:00:00Z gym@2026-01-07T07:00:00Z gym@2026-01-09T07:00:00Z gym@2026-01-11T07:00:00Z" {
		t.Fatalf("every other day: %s", got)
	}
	g.insert(`{"summary":"anniversary","start":{"date":"2026-06-15"},"end":{"date":"2026-06-16"},"recurrence":["RRULE:FREQ=YEARLY"]}`)
	if got := list("q=anniversary&timeMax=2029-01-01T00:00:00Z"); got != "anniversary@2026-06-15 anniversary@2027-06-15 anniversary@2028-06-15" {
		t.Fatalf("yearly: %s", got)
	}
	if _, out := g.do("GET", cal+"/events?q=standup", "", nil); len(out["items"].([]any)) != 1 || out["items"].([]any)[0].(map[string]any)["recurrence"] == nil {
		t.Fatalf("series: %v", out)
	}
	id := w["id"].(string)
	_, inst := g.do("GET", cal+"/events/"+id+"/instances", "", nil)
	first := inst["items"].([]any)[1].(map[string]any)
	if first["id"] != id+"_20260330T080000Z" || first["recurringEventId"] != id || show(first["originalStartTime"]) != `{"dateTime":"2026-03-30T09:00:00+01:00","timeZone":"Europe/London"}` {
		t.Fatalf("instance: %v", first)
	}
	if status, out := g.do("PATCH", cal+"/events/"+id+"_20260330T080000Z", `{"summary":"standup (long)","end":{"dateTime":"2026-03-30T10:00:00+01:00","timeZone":"Europe/London"}}`, nil); status != 200 || out["recurringEventId"] != id {
		t.Fatalf("exception: %d %v", status, out)
	}
	if status, _ := g.do("DELETE", cal+"/events/"+id+"_20260401T080000Z", "", nil); status != 204 {
		t.Fatal("delete instance")
	}
	if got := list("q=standup"); got != "standup@2026-03-23T09:00:00Z standup (long)@2026-03-30T09:00:00+01:00" {
		t.Fatalf("with exceptions: %s", got)
	}
	if status, _ := g.do("GET", cal+"/events/"+id+"_20260324T090000Z", "", nil); status != 404 {
		t.Fatal("an instance that isn't one")
	}
}

func TestFreeBusy(t *testing.T) {
	g := newRig(t, t.TempDir())
	g.insert(`{"start":{"dateTime":"2026-01-06T09:00:00Z"},"end":{"dateTime":"2026-01-06T10:00:00Z"}}`)
	g.insert(`{"start":{"dateTime":"2026-01-06T09:30:00Z"},"end":{"dateTime":"2026-01-06T11:00:00Z"}}`)
	g.insert(`{"start":{"dateTime":"2026-01-06T12:00:00Z"},"end":{"dateTime":"2026-01-06T13:00:00Z"},"transparency":"transparent"}`)
	sa := googleauth.ClientEmail(project)
	g.insert(`{"start":{"dateTime":"2026-01-06T14:00:00Z"},"end":{"dateTime":"2026-01-06T15:00:00Z"},"attendees":[{"email":"` + sa + `","responseStatus":"declined"}]}`)
	g.insert(`{"start":{"dateTime":"2026-01-05T16:00:00Z"},"end":{"dateTime":"2026-01-05T17:00:00Z"},"recurrence":["RRULE:FREQ=DAILY;COUNT=3"]}`)
	status, out := g.do("POST", "/calendar/v3/freeBusy", `{"timeMin":"2026-01-06T00:00:00Z","timeMax":"2026-01-07T16:30:00Z","items":[{"id":"primary"},{"id":"nobody@example.com"}]}`, nil)
	want := `{"calendars":{"nobody@example.com":{"busy":[],"errors":[{"domain":"global","reason":"notFound"}]},"primary":{"busy":[{"end":"2026-01-06T11:00:00Z","start":"2026-01-06T09:00:00Z"},{"end":"2026-01-06T17:00:00Z","start":"2026-01-06T16:00:00Z"},{"end":"2026-01-07T16:30:00Z","start":"2026-01-07T16:00:00Z"}]}},"kind":"calendar#freeBusy","timeMax":"2026-01-07T16:30:00.000Z","timeMin":"2026-01-06T00:00:00.000Z"}`
	if status != 200 || show(out) != want {
		t.Fatalf("%d %s", status, show(out))
	}
	_, out = g.do("POST", "/calendar/v3/freeBusy", `{"timeMin":"2026-01-06T00:00:00Z","timeMax":"2026-01-06T10:00:00Z","timeZone":"Europe/Paris","items":[{"id":"primary"}]}`, nil)
	if !strings.Contains(show(out), `"start":"2026-01-06T10:00:00+01:00"`) {
		t.Fatalf("in a zone: %s", show(out))
	}
	if status, out := g.do("POST", "/calendar/v3/freeBusy", `{"timeMax":"2026-01-06T10:00:00Z","items":[]}`, nil); status != 400 || reason(out) != "required" {
		t.Fatalf("no timeMin: %d %v", status, out)
	}
}

type app struct {
	mu  sync.Mutex
	srv *httptest.Server
	got []http.Header
}

func newApp(t *testing.T) *app {
	a := &app{}
	a.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		h := r.Header.Clone()
		h.Set("X-Path", r.URL.RequestURI())
		a.got = append(a.got, h)
		a.mu.Unlock()
		w.WriteHeader(200)
	}))
	t.Cleanup(a.srv.Close)
	return a
}

func TestPushNotifications(t *testing.T) {
	g := newRig(t, t.TempDir())
	ap := newApp(t)
	g.f.SetApp(ap.srv.URL, nil)
	if status, out := g.do("POST", cal+"/events/watch", `{"id":"ch-1","type":"web_hook","address":"http://app.example.com/hooks"}`, nil); status != 400 || reason(out) != "push.webhookUrlNotHttps" {
		t.Fatalf("http address: %d %v", status, out)
	}
	status, ch := g.do("POST", cal+"/events/watch", `{"id":"ch-1","type":"web_hook","address":"https://app.example.com/hooks/gcal?x=1","token":"secret-1"}`, nil)
	if status != 200 || ch["kind"] != "api#channel" || ch["expiration"] != "1768208400000" || ch["token"] != "secret-1" {
		t.Fatalf("watch: %d %v", status, ch)
	}
	if status, out := g.do("POST", cal+"/events/watch", `{"id":"ch-1","type":"web_hook","address":"https://app.example.com/x"}`, nil); status != 400 || reason(out) != "channelIdNotUnique" {
		t.Fatalf("a reused channel id: %d %v", status, out)
	}
	g.insert(`{"start":{"date":"2026-01-06"},"end":{"date":"2026-01-07"}}`)
	g.do("POST", "/_doppel/gcal/calendars/ada@example.com/events", `{"summary":"Dentist","start":{"date":"2026-01-06"},"end":{"date":"2026-01-07"}}`, map[string]string{"Authorization": ""})
	g.do("POST", "/_doppel/gcal/calendars/"+url.PathEscape(googleauth.ClientEmail(project))+"/events", `{"summary":"Blocked by the owner","start":{"date":"2026-01-07"},"end":{"date":"2026-01-08"}}`, map[string]string{"Authorization": ""})
	if status, _ := g.do("POST", "/calendar/v3/channels/stop", `{"id":"ch-1","resourceId":"`+ch["resourceId"].(string)+`"}`, nil); status != 204 {
		t.Fatal("stop")
	}
	g.insert(`{"start":{"date":"2026-01-09"},"end":{"date":"2026-01-10"}}`)
	var got []string
	for _, h := range ap.got {
		got = append(got, h.Get("X-Path")+" "+h.Get("X-Goog-Resource-State")+" "+h.Get("X-Goog-Message-Number")+" "+h.Get("X-Goog-Channel-Id")+" "+h.Get("X-Goog-Channel-Token"))
	}
	if strings.Join(got, "\n") != "/hooks/gcal?x=1 sync 1 ch-1 secret-1\n/hooks/gcal?x=1 exists 2 ch-1 secret-1\n/hooks/gcal?x=1 exists 3 ch-1 secret-1" {
		t.Fatalf("notifications:\n%s", strings.Join(got, "\n"))
	}
	h := ap.got[0]
	if h.Get("X-Goog-Resource-Id") != ch["resourceId"] || h.Get("X-Goog-Channel-Expiration") != "Mon, 12 Jan 2026 09:00:00 GMT" ||
		!strings.HasSuffix(h.Get("X-Goog-Resource-Uri"), "/calendar/v3/calendars/"+url.PathEscape(googleauth.ClientEmail(project))+"/events?alt=json") {
		t.Fatalf("headers %v", h)
	}
	if status, _ := g.do("POST", "/calendar/v3/channels/stop", `{"id":"ch-1","resourceId":"`+ch["resourceId"].(string)+`"}`, nil); status != 404 {
		t.Fatal("stop twice")
	}
	_, out := g.do("GET", "/calendar/v3/calendars/ada@example.com/events", "", nil)
	if ids(out) != "Dentist@2026-01-06" {
		t.Fatalf("Ada's calendar: %s", ids(out))
	}
}

func TestUserSignIn(t *testing.T) {
	g := newRig(t, t.TempDir())
	q := url.Values{"client_id": {ClientID}, "redirect_uri": {"https://app.example.com/cb"}, "response_type": {"code"},
		"scope": {"https://www.googleapis.com/auth/calendar.readonly email"}, "access_type": {"offline"}, "login_hint": {"bob@example.com"}}
	status, out := g.do("GET", "/o/oauth2/v2/auth?"+q.Encode(), "", map[string]string{"Authorization": ""})
	if status != 302 {
		t.Fatalf("authorize: %d %v", status, out)
	}
	loc, _ := url.Parse(out["location"].(string))
	form := url.Values{"grant_type": {"authorization_code"}, "code": {loc.Query().Get("code")}, "redirect_uri": {"https://app.example.com/cb"},
		"client_id": {ClientID}, "client_secret": {ClientSecret}}
	_, tokens := g.do("POST", "/token", form.Encode(), map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Authorization": ""})
	user := tokens["access_token"].(string)
	status, list := g.do("GET", "/calendar/v3/users/me/calendarList", "", map[string]string{"Authorization": "Bearer " + user})
	items, _ := list["items"].([]any)
	if status != 200 || len(items) != 1 || items[0].(map[string]any)["id"] != "bob@example.com" || items[0].(map[string]any)["primary"] != true {
		t.Fatalf("calendar list: %d %v", status, list)
	}
	if status, out := g.do("POST", cal+"/events", `{"start":{"date":"2026-01-06"},"end":{"date":"2026-01-07"}}`, map[string]string{"Authorization": "Bearer " + user}); status != 403 || reason(out) != "insufficientPermissions" {
		t.Fatalf("read-only scope writing: %d %v", status, out)
	}
	refresh := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {tokens["refresh_token"].(string)}, "client_id": {ClientID}}
	if status, out := g.do("POST", "/token", refresh.Encode(), map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Authorization": ""}); status != 200 || out["access_token"] == nil {
		t.Fatalf("refresh: %d %v", status, out)
	}
	if status, out := g.do("GET", cal, "", map[string]string{"Authorization": ""}); status != 401 || reason(out) != "required" {
		t.Fatalf("no token: %d %v", status, out)
	}
	if status, out := g.do("GET", cal, "", map[string]string{"Authorization": "Bearer ya29.made-up"}); status != 401 || reason(out) != "authError" {
		t.Fatalf("a made-up token: %d %v", status, out)
	}
	if status, out := g.do("GET", "/drive/v3/files", "", nil); status != 404 || !strings.Contains(show(out), "does not serve GET") {
		t.Fatalf("another Google API: %d %v", status, out)
	}
}

func TestStateFilesAndEntries(t *testing.T) {
	dir := t.TempDir()
	g := newRig(t, dir)
	e := g.insert(`{"summary":"Booking: Ada","start":{"dateTime":"2026-01-06T10:00:00Z"},"end":{"dateTime":"2026-01-06T10:30:00Z"}}`)
	gone := g.insert(`{"summary":"Gone","start":{"date":"2026-01-06"},"end":{"date":"2026-01-07"}}`)
	g.do("DELETE", cal+"/events/"+gone["id"].(string), "", nil)
	g.do("GET", cal+"/events", "", nil)
	g.close()
	got, err := Calendars(filepath.Join(dir, "gcal"))
	if err != nil {
		t.Fatal(err)
	}
	sa := googleauth.ClientEmail(project)
	name := "gcal://" + sa + "/" + e["id"].(string)
	if len(got) != 2 || got["gcal://"+sa].Size == 0 || got[name].Metadata["summary"] != "Booking: Ada" {
		t.Fatalf("files %v", got)
	}
	b, _ := os.ReadFile(got[name].Blob)
	if !bytes.Contains(b, []byte(`"summary": "Booking: Ada"`)) || bytes.Contains(b, []byte(`"etag"`)) {
		t.Fatalf("rendering:\n%s", b)
	}
	calls, _ := record.Load(g.calls)
	var out, in []string
	for _, c := range calls {
		if _, _, ok := entries(c); ok {
			out = append(out, c.Method+" "+c.Path)
		} else {
			in = append(in, c.Method+" "+c.Path)
		}
	}
	if strings.Join(out, ",") != "POST /calendar/v3/calendars/primary/events,POST /calendar/v3/calendars/primary/events,DELETE /calendar/v3/calendars/primary/events/"+gone["id"].(string) ||
		strings.Join(in, ",") != "POST /token,GET /calendar/v3/calendars/primary/events" {
		t.Fatalf("out of calls %v, in calls %v", out, in)
	}
	g2 := newRig(t, dir)
	if status, out := g2.do("GET", cal+"/events/"+e["id"].(string), "", nil); status != 200 || out["summary"] != "Booking: Ada" {
		t.Fatalf("continued: %d %v", status, out)
	}
}

func TestMeetCode(t *testing.T) {
	if meetCode(1) != "aaa-aaaa-aab" || meetCode(26) != "aaa-aaaa-aba" {
		t.Fatal(meetCode(1), meetCode(26))
	}
}

func TestMovingClock(t *testing.T) {
	g := newRig(t, t.TempDir())
	q := url.Values{"client_id": {ClientID}, "redirect_uri": {"https://app.example.com/cb"}, "response_type": {"code"},
		"scope": {"https://www.googleapis.com/auth/calendar"}, "access_type": {"offline"}}
	_, out := g.do("GET", "/o/oauth2/v2/auth?"+q.Encode(), "", map[string]string{"Authorization": ""})
	loc, _ := url.Parse(out["location"].(string))
	form := url.Values{"grant_type": {"authorization_code"}, "code": {loc.Query().Get("code")}, "redirect_uri": {"https://app.example.com/cb"}, "client_id": {ClientID}}
	_, tokens := g.do("POST", "/token", form.Encode(), map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Authorization": ""})
	user := tokens["access_token"].(string)
	bearer := map[string]string{"Authorization": "Bearer " + user}
	status, e := g.do("POST", cal+"/events", `{"summary":"Booked","start":{"date":"2026-01-06"},"end":{"date":"2026-01-07"}}`, bearer)
	if status != 200 || e["updated"] != "2026-01-05T09:00:00.000Z" {
		t.Fatalf("insert: %d %v", status, e)
	}
	*g.at = clock.Add(3598 * time.Second)
	_, info := g.do("GET", "/tokeninfo?access_token="+url.QueryEscape(user), "", map[string]string{"Authorization": ""})
	if info["expires_in"] != "1" || info["exp"] != fmt.Sprint(clock.Unix()+3599) {
		t.Fatalf("tokeninfo a second before: %v", info)
	}
	status, p := g.do("PATCH", cal+"/events/"+e["id"].(string), `{"summary":"Booked (moved)"}`, bearer)
	if status != 200 || p["updated"] != "2026-01-05T09:59:58.000Z" || p["created"] != "2026-01-05T09:00:00.000Z" {
		t.Fatalf("patch a second before: %d %v", status, p)
	}
	*g.at = clock.Add(3599 * time.Second)
	if status, out := g.do("GET", cal+"/events/"+e["id"].(string), "", bearer); status != 401 || reason(out) != "authError" || !strings.Contains(show(out), "expired") {
		t.Fatalf("an expired token: %d %v", status, out)
	}
	refresh := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {tokens["refresh_token"].(string)}, "client_id": {ClientID}}
	_, fresh := g.do("POST", "/token", refresh.Encode(), map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Authorization": ""})
	if status, out := g.do("GET", cal+"/events/"+e["id"].(string), "", map[string]string{"Authorization": "Bearer " + fresh["access_token"].(string)}); status != 200 || out["summary"] != "Booked (moved)" {
		t.Fatalf("after the refresh: %d %v", status, out)
	}
	if status, out := g.do("GET", cal, "", nil); status != 401 || !strings.Contains(show(out), "expired") {
		t.Fatalf("the service account's old token: %d %v", status, out)
	}
	g.token = g.serviceAccountToken("https://www.googleapis.com/auth/calendar")
	if status, _ := g.do("GET", cal, "", nil); status != 200 {
		t.Fatalf("the service account's new token: %d", status)
	}
}
