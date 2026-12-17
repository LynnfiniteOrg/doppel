package gcal

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

var eventFields = []string{"kind", "etag", "id", "status", "htmlLink", "created", "updated", "summary", "description", "location",
	"colorId", "creator", "organizer", "start", "end", "endTimeUnspecified", "recurrence", "recurringEventId", "originalStartTime",
	"transparency", "visibility", "iCalUID", "sequence", "attendees", "attendeesOmitted", "extendedProperties", "hangoutLink",
	"conferenceData", "anyoneCanAddSelf", "guestsCanInviteOthers", "guestsCanModify", "guestsCanSeeOtherGuests", "privateCopy",
	"locked", "reminders", "source", "attachments", "eventType", "workingLocationProperties", "outOfOfficeProperties",
	"focusTimeProperties", "birthdayProperties"}

var computed = []string{"kind", "etag", "htmlLink", "created", "updated", "creator", "hangoutLink", "privateCopy", "locked"}

var eventIDChars = regexp.MustCompile(`^[a-v0-9]+$`)

func validEventID(id string) bool {
	return len(id) >= 5 && len(id) <= 1024 && eventIDChars.MatchString(id)
}

func (e *event) etag() string { return fmt.Sprintf("\"%d\"", e.Change) }

func (e *event) view() map[string]any {
	out := make(map[string]any, len(e.R)+1)
	for k, v := range e.R {
		out[k] = v
	}
	out["etag"] = e.etag()
	return out
}

func (f *Fake) zoneOf(c *calendar) *time.Location {
	if l, err := time.LoadLocation(c.TimeZone); err == nil {
		return l
	}
	return time.UTC
}

func (f *Fake) times(c *calendar, r map[string]any) (moment, moment, *reply) {
	start, err := parseMoment(r["start"], "start", f.zoneOf(c))
	if err != nil {
		rep := apiError(400, "required", err.Error())
		if !strings.HasPrefix(err.Error(), "Missing") {
			rep = invalid(err.Error())
		}
		return moment{}, moment{}, &rep
	}
	end, err := parseMoment(r["end"], "end", f.zoneOf(c))
	if err != nil {
		rep := apiError(400, "required", err.Error())
		if !strings.HasPrefix(err.Error(), "Missing") {
			rep = invalid(err.Error())
		}
		return moment{}, moment{}, &rep
	}
	if start.allDay != end.allDay {
		rep := invalid("Start and end times must either both be date or both be dateTime.")
		return moment{}, moment{}, &rep
	}
	if end.t.Before(start.t) || (start.allDay && !end.t.After(start.t)) {
		rep := apiError(400, "timeRangeEmpty", "The specified time range is empty.")
		return moment{}, moment{}, &rep
	}
	return start, end, nil
}

func (f *Fake) prepare(c *calendar, r map[string]any, q url.Values, who caller, previous map[string]any) *reply {
	for k := range r {
		if !slices.Contains(eventFields, k) {
			rep := badRequest(fmt.Sprintf("doppel's fake Google Calendar does not support the event field %q", k))
			return &rep
		}
	}
	start, end, rep := f.times(c, r)
	if rep != nil {
		return rep
	}
	r["start"], r["end"] = start.resource(), end.resource()
	if rec, ok := r["recurrence"]; ok && rec != nil {
		lines, ok := rec.([]any)
		if !ok {
			rep := invalid("Invalid recurrence rule.")
			return &rep
		}
		if len(lines) == 0 {
			delete(r, "recurrence")
		} else if _, err := parseRecurrence(lines, start); err != nil {
			rep := invalid(err.Error())
			return &rep
		}
	}
	switch s := str(r, "status"); s {
	case "":
		r["status"] = "confirmed"
	case "confirmed", "tentative", "cancelled":
	default:
		rep := invalid("Invalid value for status: " + s)
		return &rep
	}
	if t := str(r, "transparency"); t != "" && t != "opaque" && t != "transparent" {
		rep := invalid("Invalid value for transparency: " + t)
		return &rep
	}
	if v := str(r, "visibility"); v != "" && !slices.Contains([]string{"default", "public", "private", "confidential"}, v) {
		rep := invalid("Invalid value for visibility: " + v)
		return &rep
	}
	if rep := f.prepareAttendees(c, r); rep != nil {
		return rep
	}
	if rep := prepareReminders(r); rep != nil {
		return rep
	}
	if rep := f.prepareConference(r, q, previous); rep != nil {
		return rep
	}
	for _, k := range computed {
		delete(r, k)
	}
	if str(r, "eventType") == "" {
		r["eventType"] = "default"
	}
	return nil
}

func (f *Fake) prepareAttendees(c *calendar, r map[string]any) *reply {
	raw, ok := r["attendees"]
	if !ok || raw == nil {
		return nil
	}
	list, ok := raw.([]any)
	if !ok {
		rep := invalid("Invalid attendees.")
		return &rep
	}
	organizer := c.ID
	if o, ok := r["organizer"].(map[string]any); ok && str(o, "email") != "" {
		organizer = str(o, "email")
	}
	for _, a := range list {
		at, ok := a.(map[string]any)
		if !ok || strings.TrimSpace(str(at, "email")) == "" {
			rep := apiError(400, "required", "Missing attendee email.")
			return &rep
		}
		if !strings.Contains(str(at, "email"), "@") {
			rep := invalid("Invalid attendee email.")
			return &rep
		}
		switch s := str(at, "responseStatus"); s {
		case "":
			at["responseStatus"] = "needsAction"
			if strings.EqualFold(str(at, "email"), organizer) {
				at["responseStatus"] = "accepted"
			}
		case "needsAction", "declined", "tentative", "accepted":
		default:
			rep := invalid("Invalid attendee response status: " + s)
			return &rep
		}
		if strings.EqualFold(str(at, "email"), organizer) {
			at["organizer"] = true
		}
		if strings.EqualFold(str(at, "email"), c.Owner) {
			at["self"] = true
		}
	}
	return nil
}

func prepareReminders(r map[string]any) *reply {
	raw, ok := r["reminders"]
	if !ok || raw == nil {
		r["reminders"] = map[string]any{"useDefault": true}
		return nil
	}
	rem, ok := raw.(map[string]any)
	if !ok {
		rep := invalid("Invalid reminders.")
		return &rep
	}
	overrides, _ := rem["overrides"].([]any)
	if rem["useDefault"] == true && len(overrides) > 0 {
		rep := apiError(400, "cannotUseDefaultRemindersAndSpecifyOverride", "Cannot specify both default reminders and overrides at the same time.")
		return &rep
	}
	if len(overrides) > 5 {
		rep := invalid("Too many reminders.")
		return &rep
	}
	for _, o := range overrides {
		ov, _ := o.(map[string]any)
		m := str(ov, "method")
		minutes, _ := ov["minutes"].(float64)
		if (m != "email" && m != "popup") || minutes < 0 || minutes > 40320 || minutes != float64(int(minutes)) {
			rep := invalid("Invalid reminder: a reminder has method email or popup and between 0 and 40320 minutes.")
			return &rep
		}
	}
	if _, ok := rem["useDefault"]; !ok {
		rem["useDefault"] = false
	}
	return nil
}

func (f *Fake) prepareConference(r map[string]any, q url.Values, previous map[string]any) *reply {
	version := q.Get("conferenceDataVersion")
	if version != "" && version != "0" && version != "1" {
		rep := invalid("Invalid conferenceDataVersion.")
		return &rep
	}
	if version != "1" {
		if old, ok := previous["conferenceData"]; ok {
			r["conferenceData"] = old
		} else {
			delete(r, "conferenceData")
		}
		return nil
	}
	cd, ok := r["conferenceData"].(map[string]any)
	if !ok {
		delete(r, "conferenceData")
		return nil
	}
	req, ok := cd["createRequest"].(map[string]any)
	if !ok {
		if cd["entryPoints"] != nil || cd["conferenceId"] != nil {
			return nil
		}
		rep := invalid("Invalid conference data.")
		return &rep
	}
	if str(req, "requestId") == "" {
		rep := apiError(400, "required", "Missing conference request id.")
		return &rep
	}
	key, _ := req["conferenceSolutionKey"].(map[string]any)
	if t := str(key, "type"); t != "hangoutsMeet" {
		rep := invalid(fmt.Sprintf("Invalid conference type value. (doppel's fake Google Calendar creates Google Meet conferences, type hangoutsMeet, not %q)", t))
		return &rep
	}
	if s, _ := req["status"].(map[string]any); str(s, "statusCode") == "success" {
		return nil
	}
	code := meetCode(f.data.next())
	link := "https://meet.google.com/" + code
	r["conferenceData"] = map[string]any{
		"createRequest": map[string]any{"requestId": str(req, "requestId"), "conferenceSolutionKey": map[string]any{"type": "hangoutsMeet"}, "status": map[string]any{"statusCode": "success"}},
		"entryPoints":   []any{map[string]any{"entryPointType": "video", "uri": link, "label": "meet.google.com/" + code}},
		"conferenceSolution": map[string]any{"key": map[string]any{"type": "hangoutsMeet"}, "name": "Google Meet",
			"iconUri": "https://fonts.gstatic.com/s/i/productlogos/meet_2020q4/v6/web-512dp/logo_meet_2020q4_color_2x_web_512dp.png"},
		"conferenceId": code,
	}
	return nil
}

func meetCode(n int64) string {
	letters := make([]byte, 10)
	for i := 9; i >= 0; i-- {
		letters[i] = byte('a' + n%26)
		n /= 26
	}
	s := string(letters)
	return s[:3] + "-" + s[3:7] + "-" + s[7:]
}

func (f *Fake) finish(c *calendar, id string, r map[string]any, created bool) {
	now := stamp(f.now())
	r["kind"] = "calendar#event"
	r["id"] = id
	if created || str(r, "created") == "" {
		r["created"] = now
	}
	r["updated"] = now
	r["htmlLink"] = "https://www.google.com/calendar/event?eid=" + base64.RawURLEncoding.EncodeToString([]byte(id+" "+c.ID))
	if str(r, "iCalUID") == "" {
		r["iCalUID"] = id + "@google.com"
	}
	if _, ok := r["organizer"].(map[string]any); !ok {
		r["organizer"] = map[string]any{"email": c.ID, "self": true}
	}
	if _, ok := r["creator"].(map[string]any); !ok {
		r["creator"] = map[string]any{"email": c.Owner, "self": true}
	}
	if _, ok := r["sequence"]; !ok {
		r["sequence"] = 0
	}
	delete(r, "hangoutLink")
	if cd, ok := r["conferenceData"].(map[string]any); ok {
		eps, _ := cd["entryPoints"].([]any)
		for _, ep := range eps {
			p, _ := ep.(map[string]any)
			if str(p, "entryPointType") == "video" && strings.HasPrefix(str(p, "uri"), "https://meet.google.com/") {
				r["hangoutLink"] = str(p, "uri")
			}
		}
	}
}

func (f *Fake) newEventID() string { return fmt.Sprintf("doppel%016d", f.data.next()) }

func (f *Fake) events(who caller, r *http.Request, q url.Values, raw []byte, calID string, rest []string) reply {
	c := f.calendarFor(who, calID)
	if c == nil {
		return notFound()
	}
	write := r.Method != "GET"
	if len(rest) == 1 && rest[0] == "watch" {
		write = false
	}
	if write && !who.can(eventWriteScopes) || !write && !who.can(readScopes) {
		return insufficient()
	}
	switch {
	case len(rest) == 0 && r.Method == "GET":
		return f.list(c, q)
	case len(rest) == 0 && r.Method == "POST":
		return f.insert(c, q, raw, who, false)
	case len(rest) == 1 && rest[0] == "import" && r.Method == "POST":
		return f.insert(c, q, raw, who, true)
	case len(rest) == 1 && rest[0] == "quickAdd":
		return unsupported("events.quickAdd (natural-language events)")
	case len(rest) == 1 && rest[0] == "watch" && r.Method == "POST":
		return f.watch(q, raw, "events:"+c.ID, "https://www.googleapis.com/calendar/v3/calendars/"+url.PathEscape(c.ID)+"/events?alt=json")
	case len(rest) == 2 && rest[1] == "instances" && r.Method == "GET":
		return f.instances(c, q, rest[0])
	case len(rest) == 2 && rest[1] == "move" && r.Method == "POST":
		return f.move(who, c, q, rest[0])
	case len(rest) == 1:
		switch r.Method {
		case "GET":
			return f.get(c, r, q, rest[0])
		case "PUT", "PATCH":
			return f.change(c, r, q, raw, rest[0], who)
		case "DELETE":
			return f.remove(c, r, q, rest[0])
		}
	}
	return unsupported(r.Method + " " + r.URL.Path)
}

var writeParams = []string{"conferenceDataVersion", "maxAttendees", "sendNotifications", "sendUpdates", "supportsAttachments", "alwaysIncludeEmail"}

func checkSendUpdates(q url.Values) *reply {
	if s := q.Get("sendUpdates"); s != "" && s != "all" && s != "externalOnly" && s != "none" {
		rep := invalid("Invalid value for sendUpdates: " + s)
		return &rep
	}
	return nil
}

func (f *Fake) insert(c *calendar, q url.Values, raw []byte, who caller, imported bool) reply {
	if rep := checkParams(q, writeParams...); rep != nil {
		return *rep
	}
	if rep := checkSendUpdates(q); rep != nil {
		return *rep
	}
	body, rep := decodeObject(raw)
	if rep != nil {
		return *rep
	}
	id := str(body, "id")
	switch {
	case id == "":
		id = f.newEventID()
	case !validEventID(id):
		return invalid("Invalid resource id value.")
	}
	if imported {
		uid := str(body, "iCalUID")
		if uid == "" {
			return apiError(400, "required", "Missing iCalUID.")
		}
		for eid, e := range c.Events {
			if str(e.R, "iCalUID") == uid && str(e.R, "status") != "cancelled" {
				id = eid
			}
		}
	} else if e := c.Events[id]; e != nil {
		return apiError(409, "duplicate", "The requested identifier already exists.")
	}
	if !imported {
		delete(body, "organizer")
	}
	delete(body, "recurringEventId")
	delete(body, "originalStartTime")
	var previous map[string]any
	if old := c.Events[id]; old != nil {
		previous = old.R
	}
	if rep := f.prepare(c, body, q, who, previous); rep != nil {
		return *rep
	}
	created := c.Events[id] == nil
	if !created {
		body["sequence"] = intOf(c.Events[id].R["sequence"]) + 1
		body["created"] = c.Events[id].R["created"]
	}
	f.finish(c, id, body, created)
	e := &event{R: body, Change: f.data.next()}
	if created {
		e.Created = e.Change
	} else {
		e.Created = c.Events[id].Created
	}
	c.Events[id] = e
	f.notifyEvents(c.ID)
	return jsonReply(200, e.view())
}

func intOf(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case json.Number:
		i, _ := n.Int64()
		return int(i)
	}
	return 0
}

func (f *Fake) lookup(c *calendar, id string) (e *event, materialized bool) {
	if e := c.Events[id]; e != nil {
		return e, false
	}
	master, suffix, ok := strings.Cut(id, "_")
	if !ok {
		return nil, false
	}
	m := c.Events[master]
	if m == nil || m.R["recurrence"] == nil || str(m.R, "status") == "cancelled" {
		return nil, false
	}
	for _, inst := range f.instancesOf(c, m, time.Time{}, time.Time{}, 0) {
		if str(inst.R, "id") == master+"_"+suffix {
			return inst, true
		}
	}
	return nil, false
}

func (f *Fake) get(c *calendar, r *http.Request, q url.Values, id string) reply {
	if rep := checkParams(q, "maxAttendees", "timeZone", "alwaysIncludeEmail"); rep != nil {
		return *rep
	}
	e, _ := f.lookup(c, id)
	if e == nil {
		return notFound()
	}
	if m := r.Header.Get("If-None-Match"); m != "" && m == e.etag() {
		return reply{status: 304}
	}
	return jsonReply(200, e.view())
}

func (f *Fake) change(c *calendar, r *http.Request, q url.Values, raw []byte, id string, who caller) reply {
	if rep := checkParams(q, writeParams...); rep != nil {
		return *rep
	}
	if rep := checkSendUpdates(q); rep != nil {
		return *rep
	}
	e, materialized := f.lookup(c, id)
	if e == nil {
		return notFound()
	}
	if m := r.Header.Get("If-Match"); m != "" && m != e.etag() {
		return apiError(412, "conditionNotMet", "Precondition Failed")
	}
	body, rep := decodeObject(raw)
	if rep != nil {
		return *rep
	}
	next := map[string]any{}
	if r.Method == "PATCH" {
		for k, v := range e.R {
			next[k] = v
		}
		for k, v := range body {
			if v == nil {
				delete(next, k)
			} else {
				next[k] = v
			}
		}
	} else {
		for k, v := range body {
			next[k] = v
		}
		for _, k := range []string{"created", "iCalUID", "organizer", "creator", "recurringEventId", "originalStartTime"} {
			if v, ok := e.R[k]; ok {
				next[k] = v
			}
		}
	}
	if e.R["recurringEventId"] != nil {
		next["recurringEventId"], next["originalStartTime"] = e.R["recurringEventId"], e.R["originalStartTime"]
		delete(next, "recurrence")
	}
	if r.Method == "PATCH" {
		delete(next, "etag")
	}
	if rep := f.prepare(c, next, q, who, e.R); rep != nil {
		return *rep
	}
	if created, ok := e.R["created"]; ok {
		next["created"] = created
	}
	next["sequence"] = intOf(e.R["sequence"]) + 1
	if materialized {
		next["sequence"] = intOf(e.R["sequence"])
	}
	f.finish(c, id, next, false)
	ne := &event{R: next, Change: f.data.next(), Created: e.Created}
	if materialized {
		ne.Created = ne.Change
	}
	c.Events[id] = ne
	f.notifyEvents(c.ID)
	return jsonReply(200, ne.view())
}

func (f *Fake) cancel(c *calendar, e *event) {
	e.R["status"] = "cancelled"
	e.R["updated"] = stamp(f.now())
	e.Change = f.data.next()
	id := str(e.R, "id")
	for _, x := range c.Events {
		if str(x.R, "recurringEventId") == id && str(x.R, "status") != "cancelled" {
			f.cancel(c, x)
		}
	}
}

func (f *Fake) remove(c *calendar, r *http.Request, q url.Values, id string) reply {
	if rep := checkParams(q, "sendNotifications", "sendUpdates"); rep != nil {
		return *rep
	}
	if rep := checkSendUpdates(q); rep != nil {
		return *rep
	}
	e, materialized := f.lookup(c, id)
	if e == nil {
		return notFound()
	}
	if str(e.R, "status") == "cancelled" {
		return apiError(410, "deleted", "Resource has been deleted")
	}
	if m := r.Header.Get("If-Match"); m != "" && m != e.etag() {
		return apiError(412, "conditionNotMet", "Precondition Failed")
	}
	if materialized {
		e.Created = f.data.Counter + 1
		c.Events[id] = e
	}
	f.cancel(c, e)
	f.notifyEvents(c.ID)
	return reply{status: 204}
}

func (f *Fake) move(who caller, c *calendar, q url.Values, id string) reply {
	if rep := checkParams(q, "destination", "sendNotifications", "sendUpdates"); rep != nil {
		return *rep
	}
	dest := q.Get("destination")
	if dest == "" {
		return apiError(400, "required", "Missing destination calendar.")
	}
	if dest == "primary" {
		dest = who.Email
	}
	d := f.calendarFor(who, dest)
	if d == nil {
		return notFound()
	}
	e := c.Events[id]
	if e == nil || str(e.R, "status") == "cancelled" {
		return notFound()
	}
	if e.R["recurringEventId"] != nil {
		return apiError(400, "cannotChangeOrganizerOfInstance", "Cannot change the organizer of an instance.")
	}
	if d.Events[id] != nil && str(d.Events[id].R, "status") != "cancelled" {
		return apiError(409, "duplicate", "The requested identifier already exists.")
	}
	moved := map[string]any{}
	for k, v := range e.R {
		moved[k] = v
	}
	moved["organizer"] = map[string]any{"email": d.ID, "self": true}
	f.finish(d, id, moved, false)
	ne := &event{R: moved, Change: f.data.next(), Created: e.Created}
	d.Events[id] = ne
	f.cancel(c, e)
	f.notifyEvents(c.ID)
	f.notifyEvents(d.ID)
	return jsonReply(200, ne.view())
}

func (f *Fake) instancesOf(c *calendar, m *event, from, to time.Time, limit int, withCancelled ...bool) []*event {
	start, end, rep := f.times(c, m.R)
	if rep != nil {
		return nil
	}
	lines, _ := m.R["recurrence"].([]any)
	rl, err := parseRecurrence(lines, start)
	if err != nil {
		return nil
	}
	id := str(m.R, "id")
	var out []*event
	dur := end.t.Sub(start.t)
	for _, s := range rl.expand(start, dur, from, to, limit) {
		iid := id + "_" + s.instanceSuffix()
		if x := c.Events[iid]; x != nil {
			if str(x.R, "status") != "cancelled" || (len(withCancelled) > 0 && withCancelled[0]) {
				out = append(out, x)
			}
			continue
		}
		inst := map[string]any{}
		for k, v := range m.R {
			if k != "recurrence" {
				inst[k] = v
			}
		}
		e := s
		if start.allDay {
			e = s.at(s.t.Year(), s.t.Month(), s.t.Day()+int(dur.Hours()/24+0.5))
		} else {
			e = moment{t: s.t.Add(dur), loc: end.loc, zone: end.zone}
			e.t = e.t.In(end.loc)
		}
		inst["id"] = iid
		inst["start"], inst["end"] = s.resource(), e.resource()
		inst["recurringEventId"] = id
		inst["originalStartTime"] = s.resource()
		out = append(out, &event{R: inst, Change: m.Change, Created: m.Created})
	}
	return out
}

func (f *Fake) startOf(c *calendar, e *event) (time.Time, time.Time) {
	s, en, rep := f.times(c, e.R)
	if rep != nil {
		return time.Time{}, time.Time{}
	}
	return s.t, en.t
}

var listParams = []string{"alwaysIncludeEmail", "eventTypes", "iCalUID", "maxAttendees", "maxResults", "orderBy", "pageToken",
	"privateExtendedProperty", "q", "sharedExtendedProperty", "showDeleted", "showHiddenInvitations", "singleEvents", "syncToken",
	"timeMax", "timeMin", "timeZone", "updatedMin"}

func syncToken(n int64) string {
	return base64.StdEncoding.EncodeToString([]byte("doppel-sync:" + strconv.FormatInt(n, 10)))
}

func parseSyncToken(s string) (int64, bool) {
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return 0, false
	}
	n, ok := strings.CutPrefix(string(b), "doppel-sync:")
	if !ok {
		return 0, false
	}
	v, err := strconv.ParseInt(n, 10, 64)
	return v, err == nil
}

func pageToken(offset int) string {
	return base64.StdEncoding.EncodeToString([]byte("doppel-page:" + strconv.Itoa(offset)))
}

func parsePageToken(s string) (int, bool) {
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return 0, false
	}
	n, ok := strings.CutPrefix(string(b), "doppel-page:")
	if !ok {
		return 0, false
	}
	v, err := strconv.Atoi(n)
	return v, err == nil && v >= 0
}

func boundParam(q url.Values, name string) (time.Time, *reply) {
	v := q.Get(name)
	if v == "" {
		return time.Time{}, nil
	}
	t, err := time.Parse(time.RFC3339, v)
	if err != nil {
		rep := badRequest("Bad Request")
		rep = apiError(400, "badRequest", fmt.Sprintf("Bad Request: %s %q is not an RFC 3339 time with an offset.", name, v))
		return time.Time{}, &rep
	}
	return t, nil
}

func boolParam(q url.Values, name string) bool { return q.Get(name) == "true" }

func syncFull() reply {
	return apiError(410, "fullSyncRequired", "Sync token is no longer valid, a full sync is required.")
}

const horizon = 2 * 365 * 24 * time.Hour

func (f *Fake) list(c *calendar, q url.Values) reply {
	if rep := checkParams(q, listParams...); rep != nil {
		return *rep
	}
	single := boolParam(q, "singleEvents")
	showDeleted := boolParam(q, "showDeleted")
	order := q.Get("orderBy")
	if order != "" && order != "startTime" && order != "updated" {
		return invalid("Invalid value for orderBy: " + order)
	}
	if order == "startTime" && !single {
		return badRequest("The requested ordering is not available for the particular query.")
	}
	if tz := q.Get("timeZone"); tz != "" {
		if _, err := time.LoadLocation(tz); err != nil {
			return invalid("Invalid time zone definition.")
		}
	}
	maxResults := 250
	if m := q.Get("maxResults"); m != "" {
		n, err := strconv.Atoi(m)
		if err != nil || n < 1 {
			return invalid("Invalid value for maxResults: " + m)
		}
		maxResults = min(n, 2500)
	}
	offset := 0
	if p := q.Get("pageToken"); p != "" {
		n, ok := parsePageToken(p)
		if !ok {
			return invalid("Invalid page token.")
		}
		offset = n
	}
	var items []*event
	if tok := q.Get("syncToken"); tok != "" {
		for _, p := range []string{"timeMin", "timeMax", "q", "orderBy", "iCalUID", "updatedMin", "privateExtendedProperty", "sharedExtendedProperty"} {
			if q.Has(p) {
				return badRequest("Sync token cannot be used with the parameter " + p + ".")
			}
		}
		if single {
			return unsupported("incremental sync of expanded instances (syncToken with singleEvents=true)")
		}
		n, ok := parseSyncToken(tok)
		if !ok || n < c.SyncFloor || n > f.data.Counter {
			return syncFull()
		}
		for _, e := range c.Events {
			if e.Change > n {
				items = append(items, e)
			}
		}
		sort.Slice(items, func(i, j int) bool { return items[i].Change < items[j].Change })
	} else {
		timeMin, rep := boundParam(q, "timeMin")
		if rep != nil {
			return *rep
		}
		timeMax, rep := boundParam(q, "timeMax")
		if rep != nil {
			return *rep
		}
		if !timeMin.IsZero() && !timeMax.IsZero() && !timeMax.After(timeMin) {
			return apiError(400, "timeRangeEmpty", "The specified time range is empty.")
		}
		var updatedMin time.Time
		if u := q.Get("updatedMin"); u != "" {
			t, err := time.Parse(time.RFC3339, u)
			if err != nil {
				return badRequest("Bad Request: updatedMin is not an RFC 3339 time.")
			}
			updatedMin = t
		}
		for _, e := range c.Events {
			if str(e.R, "status") == "cancelled" && !showDeleted {
				continue
			}
			if e.R["recurringEventId"] != nil && single {
				continue
			}
			if e.R["recurrence"] != nil && single {
				if str(e.R, "status") == "cancelled" {
					continue
				}
				to := timeMax
				if to.IsZero() {
					from := timeMin
					if from.IsZero() {
						from, _ = f.startOf(c, e)
					}
					to = from.Add(horizon)
				}
				items = append(items, f.instancesOf(c, e, timeMin, to, 0, showDeleted)...)
				continue
			}
			s, en := f.startOf(c, e)
			if e.R["recurrence"] != nil {
				if len(f.instancesOf(c, e, timeMin, timeMax, 1, true)) == 0 {
					continue
				}
			} else if (!timeMin.IsZero() && !en.After(timeMin)) || (!timeMax.IsZero() && !s.Before(timeMax)) {
				continue
			}
			items = append(items, e)
		}
		items = slices.DeleteFunc(items, func(e *event) bool {
			return !matches(e, q) || (!updatedMin.IsZero() && parseStamp(str(e.R, "updated")).Before(updatedMin))
		})
		switch order {
		case "startTime":
			sort.SliceStable(items, func(i, j int) bool {
				si, _ := f.startOf(c, items[i])
				sj, _ := f.startOf(c, items[j])
				if !si.Equal(sj) {
					return si.Before(sj)
				}
				return str(items[i].R, "id") < str(items[j].R, "id")
			})
		case "updated":
			sort.SliceStable(items, func(i, j int) bool { return items[i].Change < items[j].Change })
		default:
			sort.SliceStable(items, func(i, j int) bool {
				if items[i].Created != items[j].Created {
					return items[i].Created < items[j].Created
				}
				return str(items[i].R, "id") < str(items[j].R, "id")
			})
		}
	}
	out := map[string]any{"kind": "calendar#events", "etag": fmt.Sprintf("\"%d\"", f.data.Counter), "summary": c.Summary,
		"updated": stamp(f.now()), "timeZone": c.TimeZone, "accessRole": "owner", "defaultReminders": []any{}}
	if c.Description != "" {
		out["description"] = c.Description
	}
	if c.Primary {
		out["defaultReminders"] = []any{map[string]any{"method": "popup", "minutes": 30}}
	}
	if offset > len(items) {
		offset = len(items)
	}
	page := items[offset:]
	if len(page) > maxResults {
		page = page[:maxResults]
		out["nextPageToken"] = pageToken(offset + maxResults)
	} else {
		out["nextSyncToken"] = syncToken(f.data.Counter)
	}
	views := make([]any, 0, len(page))
	for _, e := range page {
		views = append(views, e.view())
	}
	out["items"] = views
	return jsonReply(200, out)
}

func parseStamp(s string) time.Time {
	t, _ := time.Parse(time.RFC3339, s)
	return t
}

func matches(e *event, q url.Values) bool {
	if uid := q.Get("iCalUID"); uid != "" && str(e.R, "iCalUID") != uid {
		return false
	}
	if text := strings.ToLower(q.Get("q")); text != "" {
		var hay []string
		for _, k := range []string{"summary", "description", "location"} {
			hay = append(hay, strings.ToLower(str(e.R, k)))
		}
		if o, ok := e.R["organizer"].(map[string]any); ok {
			hay = append(hay, strings.ToLower(str(o, "email")), strings.ToLower(str(o, "displayName")))
		}
		if as, ok := e.R["attendees"].([]any); ok {
			for _, a := range as {
				at, _ := a.(map[string]any)
				hay = append(hay, strings.ToLower(str(at, "email")), strings.ToLower(str(at, "displayName")))
			}
		}
		for _, word := range strings.Fields(text) {
			if !slices.ContainsFunc(hay, func(h string) bool { return strings.Contains(h, word) }) {
				return false
			}
		}
	}
	for param, kind := range map[string]string{"privateExtendedProperty": "private", "sharedExtendedProperty": "shared"} {
		for _, kv := range q[param] {
			k, v, _ := strings.Cut(kv, "=")
			props, _ := e.R["extendedProperties"].(map[string]any)
			set, _ := props[kind].(map[string]any)
			if got, ok := set[k].(string); !ok || got != v {
				return false
			}
		}
	}
	return true
}

func (f *Fake) instances(c *calendar, q url.Values, id string) reply {
	if rep := checkParams(q, "alwaysIncludeEmail", "maxAttendees", "maxResults", "originalStart", "pageToken", "showDeleted", "timeMax", "timeMin", "timeZone"); rep != nil {
		return *rep
	}
	e := c.Events[id]
	if e == nil || (str(e.R, "status") == "cancelled" && !boolParam(q, "showDeleted")) {
		return notFound()
	}
	timeMin, rep := boundParam(q, "timeMin")
	if rep != nil {
		return *rep
	}
	timeMax, rep := boundParam(q, "timeMax")
	if rep != nil {
		return *rep
	}
	var items []*event
	if e.R["recurrence"] == nil {
		items = []*event{e}
	} else {
		to := timeMax
		if to.IsZero() {
			from := timeMin
			if from.IsZero() {
				from, _ = f.startOf(c, e)
			}
			to = from.Add(horizon)
		}
		items = f.instancesOf(c, e, timeMin, to, 0, boolParam(q, "showDeleted"))
	}
	if os := q.Get("originalStart"); os != "" {
		items = slices.DeleteFunc(items, func(x *event) bool {
			o, _ := x.R["originalStartTime"].(map[string]any)
			return str(o, "dateTime") != os && str(o, "date") != os
		})
	}
	maxResults := 250
	if m := q.Get("maxResults"); m != "" {
		if n, err := strconv.Atoi(m); err == nil && n > 0 {
			maxResults = min(n, 2500)
		}
	}
	offset := 0
	if p := q.Get("pageToken"); p != "" {
		n, ok := parsePageToken(p)
		if !ok {
			return invalid("Invalid page token.")
		}
		offset = min(n, len(items))
	}
	out := map[string]any{"kind": "calendar#events", "etag": e.etag(), "summary": c.Summary, "updated": stamp(f.now()),
		"timeZone": c.TimeZone, "accessRole": "owner", "defaultReminders": []any{}}
	page := items[offset:]
	if len(page) > maxResults {
		page = page[:maxResults]
		out["nextPageToken"] = pageToken(offset + maxResults)
	}
	views := []any{}
	for _, x := range page {
		views = append(views, x.view())
	}
	out["items"] = views
	return jsonReply(200, out)
}
