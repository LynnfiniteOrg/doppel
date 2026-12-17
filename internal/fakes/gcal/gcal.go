package gcal

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/fake"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/googleauth"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/webhook"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

const (
	service       = "gcal"
	APIPrefix     = "/calendar/v3/"
	ControlPrefix = "/_doppel/gcal/"
)

var (
	readScopes = []string{"https://www.googleapis.com/auth/calendar", "https://www.googleapis.com/auth/calendar.readonly",
		"https://www.googleapis.com/auth/calendar.events", "https://www.googleapis.com/auth/calendar.events.readonly",
		"https://www.googleapis.com/auth/calendar.events.owned", "https://www.googleapis.com/auth/calendar.events.owned.readonly",
		"https://www.googleapis.com/auth/calendar.app.created"}
	eventWriteScopes = []string{"https://www.googleapis.com/auth/calendar", "https://www.googleapis.com/auth/calendar.events",
		"https://www.googleapis.com/auth/calendar.events.owned", "https://www.googleapis.com/auth/calendar.app.created"}
	calendarWriteScopes = []string{"https://www.googleapis.com/auth/calendar", "https://www.googleapis.com/auth/calendar.app.created"}
	freeBusyScopes      = append(slices.Clone(readScopes), "https://www.googleapis.com/auth/calendar.freebusy", "https://www.googleapis.com/auth/calendar.events.freebusy")
	cloudPlatform       = "https://www.googleapis.com/auth/cloud-platform"
)

type Fake struct {
	mu       sync.Mutex
	file     string
	clock    func() time.Time
	rec      *record.Recorder
	act      *record.Activity
	hooks    *webhook.Queue
	auth     *googleauth.Auth
	data     *store
	zone     string
	users    []googleauth.User
	recorded chan struct{}

	appMu   sync.Mutex
	appBase string
	client  *http.Client
}

type store struct {
	Counter   int64                `json:"counter"`
	Calendars map[string]*calendar `json:"calendars"`
	Lists     map[string][]string  `json:"calendar_lists"`
	Channels  []*channel           `json:"channels,omitempty"`
}

type calendar struct {
	ID          string            `json:"id"`
	Summary     string            `json:"summary"`
	Description string            `json:"description,omitempty"`
	Location    string            `json:"location,omitempty"`
	TimeZone    string            `json:"timeZone"`
	Owner       string            `json:"owner"`
	Primary     bool              `json:"primary,omitempty"`
	Change      int64             `json:"change"`
	SyncFloor   int64             `json:"sync_floor,omitempty"`
	Events      map[string]*event `json:"events"`
}

type event struct {
	R       map[string]any `json:"resource"`
	Change  int64          `json:"change"`
	Created int64          `json:"created"`
}

func (s *store) next() int64 { s.Counter++; return s.Counter }

func New(file string, clock func() time.Time, rec *record.Recorder, act *record.Activity, hooks *webhook.Queue, auth *googleauth.Auth, zone string) (*Fake, error) {
	f := &Fake{file: file, clock: clock, rec: rec, act: act, hooks: hooks, auth: auth, zone: zone,
		data:   &store{Calendars: map[string]*calendar{}, Lists: map[string][]string{}},
		client: &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	b, err := os.ReadFile(file)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return nil, err
	default:
		if err := json.Unmarshal(b, f.data); err != nil {
			return nil, fmt.Errorf("gcal fake state: %w", err)
		}
		if f.data.Lists == nil {
			f.data.Lists = map[string][]string{}
		}
		for _, c := range f.data.Calendars {
			if c.Events == nil {
				c.Events = map[string]*event{}
			}
		}
	}
	return f, nil
}

func (f *Fake) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	b, err := json.MarshalIndent(f.data, "", "  ")
	if err != nil {
		return err
	}
	return errors.Join(os.WriteFile(f.file, append(b, '\n'), 0o644), writeBlobs(filepath.Dir(f.file), f.data), f.auth.Close())
}

func (f *Fake) SetApp(base string, transport http.RoundTripper) {
	f.appMu.Lock()
	f.appBase = strings.TrimSuffix(base, "/")
	f.client.Transport = transport
	f.appMu.Unlock()
}

func (f *Fake) now() time.Time { return f.clock().UTC() }

func stamp(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }

type reply struct {
	status      int
	header      http.Header
	body        []byte
	contentType string
	request     any
	response    any
	stray       bool
}

func jsonReply(status int, v any) reply {
	b, _ := json.Marshal(v)
	return reply{status: status, body: b, contentType: "application/json; charset=UTF-8"}
}

func apiError(status int, reason, message string) reply {
	return jsonReply(status, map[string]any{"error": map[string]any{
		"errors": []any{map[string]any{"domain": "global", "reason": reason, "message": message}},
		"code":   status, "message": message}})
}

func notFound() reply { return apiError(404, "notFound", "Not Found") }

func badRequest(message string) reply { return apiError(400, "badRequest", message) }

func invalid(message string) reply { return apiError(400, "invalid", message) }

func required(field string) reply { return apiError(400, "required", "Missing "+field+".") }

func unsupported(what string) reply {
	return apiError(501, "notImplemented", "doppel's fake Google Calendar does not implement "+what)
}

func (f *Fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	host := fake.RequestHost(r)
	direct := !isGoogleHost(host) && strings.HasPrefix(r.URL.Path, ControlPrefix) || googleauth.Direct(r)
	if direct {
		defer fake.Direct(f.act, f.hooks)()
	}
	f.act.Begin()
	defer f.act.End()
	recorded := make(chan struct{})
	defer close(recorded)
	raw, _ := io.ReadAll(io.LimitReader(r.Body, 8<<20))
	rep := f.route(r, raw, host, recorded)
	for k, v := range rep.header {
		w.Header()[k] = v
	}
	if rep.contentType != "" && len(rep.body) > 0 {
		w.Header().Set("Content-Type", rep.contentType)
	}
	w.WriteHeader(rep.status)
	if r.Method != http.MethodHead {
		w.Write(rep.body)
	}
	call := record.Call{Service: service, Kind: record.Request, Method: r.Method, Path: r.URL.Path, Status: rep.status,
		Request: rep.request, Response: rep.response}
	if q := recordedQuery(r.URL.Query()); len(q) > 0 {
		call.Query = record.Form(q)
	}
	if call.Request == nil && len(raw) > 0 {
		call.Request = record.Body(r.Header.Get("Content-Type"), raw)
	}
	if call.Response == nil && len(rep.body) > 0 {
		call.Response = record.Body(rep.contentType, rep.body)
	}
	if loc := rep.header.Get("Location"); loc != "" && call.Response == nil {
		call.Response = map[string]any{"location": loc}
	}
	if rep.stray {
		f.rec.AddStray(call)
	} else {
		f.rec.Add(call)
	}
}

func recordedQuery(q url.Values) url.Values {
	out := url.Values{}
	for k, v := range q {
		switch k {
		case "access_token", "key", "token", "code", "id_token":
			out[k] = []string{"[redacted]"}
		default:
			out[k] = v
		}
	}
	return out
}

func isGoogleHost(host string) bool {
	return host == "www.googleapis.com" || host == "calendar.googleapis.com" || host == googleauth.TokenHost ||
		host == googleauth.AccountsHost || host == googleauth.UserinfoHost
}

func (f *Fake) route(r *http.Request, raw []byte, host string, recorded chan struct{}) reply {
	path := r.URL.Path
	switch {
	case strings.HasPrefix(path, ControlPrefix) && !isGoogleHost(host):
		f.mu.Lock()
		defer f.mu.Unlock()
		f.recorded = recorded
		return f.control(r, raw)
	case strings.HasPrefix(path, APIPrefix) && (host != googleauth.TokenHost && host != googleauth.AccountsHost && host != googleauth.UserinfoHost):
		return f.api(r, raw, recorded)
	}
	if rep, ok := f.auth.Serve(r, raw); ok {
		return fromSignIn(rep)
	}
	rep := apiError(404, "notFound", fmt.Sprintf("doppel's fake Google Calendar does not serve %s %s%s: it serves the Calendar API v3 (%s) and Google sign-in only", r.Method, host, path, APIPrefix))
	rep.stray = r.Header.Get("Authorization") == "" && r.URL.Query().Get("key") == ""
	return rep
}

func fromSignIn(g googleauth.Reply) reply {
	return reply{status: g.Status, header: g.Header, body: g.Body, contentType: g.ContentType, request: g.Request, response: g.Response, stray: g.Stray}
}

type caller struct {
	googleauth.Identity
}

func (c caller) can(scopes []string) bool {
	return slices.Contains(c.Scopes, cloudPlatform) || slices.ContainsFunc(c.Scopes, func(s string) bool { return slices.Contains(scopes, s) })
}

func (f *Fake) authenticate(r *http.Request) (caller, *reply) {
	tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		tok = r.URL.Query().Get("access_token")
	}
	tok = strings.TrimSpace(tok)
	if tok == "" {
		rep := jsonReply(401, map[string]any{"error": map[string]any{
			"errors": []any{map[string]any{"domain": "global", "reason": "required", "message": "Login Required.", "locationType": "header", "location": "Authorization"}},
			"code":   401, "message": "Request is missing required authentication credential. Expected OAuth 2 access token, login cookie or other valid authentication credential. See https://developers.google.com/identity/sign-in/web/devconsole-project."}})
		rep.header = http.Header{"Www-Authenticate": {`Bearer realm="https://accounts.google.com/"`}}
		rep.stray = true
		return caller{}, &rep
	}
	id, err := f.auth.Check(tok)
	if err != nil {
		rep := jsonReply(401, map[string]any{"error": map[string]any{
			"errors": []any{map[string]any{"domain": "global", "reason": "authError", "message": "Invalid Credentials", "locationType": "header", "location": "Authorization"}},
			"code":   401, "message": "Request had invalid authentication credentials. Expected OAuth 2 access token, login cookie or other valid authentication credential. (" + err.Error() + ")"}})
		rep.header = http.Header{"Www-Authenticate": {`Bearer realm="https://accounts.google.com/", error="invalid_token"`}}
		return caller{}, &rep
	}
	return caller{id}, nil
}

func insufficient() reply {
	rep := apiError(403, "insufficientPermissions", "Insufficient Permission")
	var body map[string]any
	json.Unmarshal(rep.body, &body)
	body["error"].(map[string]any)["message"] = "Request had insufficient authentication scopes."
	return jsonReply(403, body)
}

var systemParams = []string{"alt", "prettyPrint", "key", "quotaUser", "userIp", "$.xgafv", "access_token", "callback", "upload_protocol", "uploadType", "oauth_token"}

func checkParams(q url.Values, allowed ...string) *reply {
	for k := range q {
		if slices.Contains(allowed, k) || slices.Contains(systemParams, k) {
			continue
		}
		if k == "fields" {
			rep := unsupported("partial responses (fields=" + q.Get(k) + ")")
			return &rep
		}
		rep := badRequest(fmt.Sprintf("doppel's fake Google Calendar: unknown or unsupported parameter %q", k))
		return &rep
	}
	if alt := q.Get("alt"); alt != "" && alt != "json" {
		rep := unsupported("alt=" + alt)
		return &rep
	}
	return nil
}

func segments(r *http.Request) []string {
	rest := strings.TrimPrefix(r.URL.EscapedPath(), APIPrefix)
	parts := strings.Split(strings.TrimSuffix(rest, "/"), "/")
	for i, p := range parts {
		if u, err := url.PathUnescape(p); err == nil {
			parts[i] = u
		}
	}
	return parts
}

func (f *Fake) api(r *http.Request, raw []byte, recorded chan struct{}) reply {
	who, failure := f.authenticate(r)
	if failure != nil {
		return *failure
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.recorded = recorded
	p := segments(r)
	m := r.Method
	q := r.URL.Query()
	switch {
	case len(p) == 1 && p[0] == "freeBusy" && m == "POST":
		return f.freeBusy(who, q, raw)
	case len(p) == 2 && p[0] == "channels" && p[1] == "stop" && m == "POST":
		return f.stopChannel(q, raw)
	case len(p) >= 2 && p[0] == "users" && p[1] == "me":
		return f.calendarList(who, r, q, raw, p[2:])
	case len(p) == 1 && p[0] == "calendars" && m == "POST":
		return f.insertCalendar(who, q, raw)
	case len(p) >= 2 && p[0] == "calendars":
		id := p[1]
		if id == "primary" {
			id = who.Email
		}
		if len(p) == 2 {
			return f.calendarResource(who, r, q, raw, id)
		}
		if len(p) == 3 && p[2] == "clear" && m == "POST" {
			return f.clearCalendar(who, q, id)
		}
		if p[2] == "events" {
			return f.events(who, r, q, raw, id, p[3:])
		}
		if p[2] == "acl" {
			return unsupported("ACL management (" + m + " " + r.URL.Path + "); listed as a follow-up")
		}
	case len(p) >= 1 && (p[0] == "colors" || (p[0] == "users" && len(p) > 2 && p[2] == "settings")):
		return unsupported(m + " " + r.URL.Path + " (colors and settings are follow-ups)")
	}
	return unsupported(m + " " + r.URL.Path)
}

func (f *Fake) calendarFor(who caller, id string) *calendar {
	if c := f.data.Calendars[id]; c != nil {
		return c
	}
	if id == who.Email {
		return f.primary(who.Email)
	}
	return nil
}

func (f *Fake) primary(email string) *calendar {
	if c := f.data.Calendars[email]; c != nil {
		return c
	}
	c := &calendar{ID: email, Summary: email, TimeZone: f.zone, Owner: email, Primary: true, Change: f.data.next(), Events: map[string]*event{}}
	f.data.Calendars[email] = c
	f.addToList(email, email)
	return c
}

func (f *Fake) addToList(email, id string) {
	if !slices.Contains(f.data.Lists[email], id) {
		f.data.Lists[email] = append(f.data.Lists[email], id)
	}
}

func (c *calendar) etag() string { return fmt.Sprintf("\"%d\"", c.Change) }

func (c *calendar) resource() map[string]any {
	r := map[string]any{"kind": "calendar#calendar", "etag": c.etag(), "id": c.ID, "summary": c.Summary, "timeZone": c.TimeZone,
		"conferenceProperties": map[string]any{"allowedConferenceSolutionTypes": []any{"hangoutsMeet"}}}
	if c.Description != "" {
		r["description"] = c.Description
	}
	if c.Location != "" {
		r["location"] = c.Location
	}
	return r
}

func (c *calendar) listEntry(email string) map[string]any {
	r := c.resource()
	r["kind"] = "calendar#calendarListEntry"
	role := "reader"
	if c.Owner == email {
		role = "owner"
	}
	r["accessRole"] = role
	r["defaultReminders"] = []any{}
	if c.Primary && c.Owner == email {
		r["primary"] = true
		r["defaultReminders"] = []any{map[string]any{"method": "popup", "minutes": 30}}
		r["notificationSettings"] = map[string]any{"notifications": []any{
			map[string]any{"type": "eventCreation", "method": "email"}, map[string]any{"type": "eventChange", "method": "email"},
			map[string]any{"type": "eventCancellation", "method": "email"}, map[string]any{"type": "eventResponse", "method": "email"}}}
	}
	r["selected"] = true
	delete(r, "conferenceProperties")
	r["conferenceProperties"] = map[string]any{"allowedConferenceSolutionTypes": []any{"hangoutsMeet"}}
	return r
}

func decodeObject(raw []byte) (map[string]any, *reply) {
	var v map[string]any
	if len(raw) == 0 {
		v = map[string]any{}
		return v, nil
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		rep := badRequest("Parse Error")
		rep = apiError(400, "parseError", "Parse Error")
		return nil, &rep
	}
	return v, nil
}

func str(m map[string]any, k string) string { s, _ := m[k].(string); return s }

var calendarFields = []string{"summary", "description", "location", "timeZone", "kind", "etag", "id", "conferenceProperties"}

func (f *Fake) applyCalendar(c *calendar, body map[string]any, replace bool) *reply {
	for k := range body {
		if !slices.Contains(calendarFields, k) {
			rep := badRequest(fmt.Sprintf("doppel's fake Google Calendar does not support the calendar field %q", k))
			return &rep
		}
	}
	if tz := str(body, "timeZone"); tz != "" {
		if _, err := time.LoadLocation(tz); err != nil {
			rep := invalid("Invalid time zone definition for calendar.")
			return &rep
		}
	}
	if replace {
		c.Description, c.Location = "", ""
	}
	if v, ok := body["summary"].(string); ok {
		c.Summary = v
	}
	if v, ok := body["description"].(string); ok {
		c.Description = v
	}
	if v, ok := body["location"].(string); ok {
		c.Location = v
	}
	if v, ok := body["timeZone"].(string); ok && v != "" {
		c.TimeZone = v
	}
	return nil
}

func (f *Fake) insertCalendar(who caller, q url.Values, raw []byte) reply {
	if !who.can(calendarWriteScopes) {
		return insufficient()
	}
	if rep := checkParams(q); rep != nil {
		return *rep
	}
	body, rep := decodeObject(raw)
	if rep != nil {
		return *rep
	}
	if strings.TrimSpace(str(body, "summary")) == "" {
		return required("title for calendar")
	}
	c := &calendar{ID: fmt.Sprintf("c_doppel%016d@group.calendar.google.com", f.data.next()), TimeZone: f.zone, Owner: who.Email, Events: map[string]*event{}}
	if rep := f.applyCalendar(c, body, false); rep != nil {
		return *rep
	}
	c.Change = f.data.next()
	f.data.Calendars[c.ID] = c
	f.addToList(who.Email, c.ID)
	f.notifyList(who.Email)
	return jsonReply(200, c.resource())
}

func (f *Fake) calendarResource(who caller, r *http.Request, q url.Values, raw []byte, id string) reply {
	if rep := checkParams(q); rep != nil {
		return *rep
	}
	c := f.calendarFor(who, id)
	if c == nil {
		return notFound()
	}
	switch r.Method {
	case "GET":
		if !who.can(readScopes) {
			return insufficient()
		}
		return jsonReply(200, c.resource())
	case "PATCH", "PUT":
		if !who.can(calendarWriteScopes) {
			return insufficient()
		}
		body, rep := decodeObject(raw)
		if rep != nil {
			return *rep
		}
		if r.Method == "PUT" && strings.TrimSpace(str(body, "summary")) == "" {
			return required("title for calendar")
		}
		if rep := f.applyCalendar(c, body, r.Method == "PUT"); rep != nil {
			return *rep
		}
		c.Change = f.data.next()
		f.notifyList(c.Owner)
		return jsonReply(200, c.resource())
	case "DELETE":
		if !who.can(calendarWriteScopes) {
			return insufficient()
		}
		if c.Primary {
			return apiError(400, "cannotDeletePrimaryCalendar", "Cannot delete primary calendar.")
		}
		if c.Owner != who.Email {
			return apiError(403, "forbidden", "Forbidden")
		}
		delete(f.data.Calendars, c.ID)
		for email, ids := range f.data.Lists {
			f.data.Lists[email] = slices.DeleteFunc(ids, func(s string) bool { return s == c.ID })
		}
		f.notifyList(c.Owner)
		return reply{status: 204}
	}
	return unsupported(r.Method + " " + r.URL.Path)
}

func (f *Fake) clearCalendar(who caller, q url.Values, id string) reply {
	if !who.can(calendarWriteScopes) {
		return insufficient()
	}
	c := f.calendarFor(who, id)
	if c == nil {
		return notFound()
	}
	if !c.Primary {
		return apiError(400, "badRequest", "Clearing is only possible for the primary calendar.")
	}
	for _, e := range c.Events {
		if str(e.R, "status") != "cancelled" {
			f.cancel(c, e)
		}
	}
	f.notifyEvents(c.ID)
	return reply{status: 204}
}

func (f *Fake) calendarList(who caller, r *http.Request, q url.Values, raw []byte, rest []string) reply {
	if len(rest) == 0 || rest[0] != "calendarList" {
		return unsupported(r.Method + " " + r.URL.Path)
	}
	if who.Email != "" {
		f.primary(who.Email)
	}
	switch {
	case len(rest) == 1 && r.Method == "GET":
		if !who.can(readScopes) {
			return insufficient()
		}
		if rep := checkParams(q, "maxResults", "minAccessRole", "pageToken", "showDeleted", "showHidden", "syncToken"); rep != nil {
			return *rep
		}
		if q.Get("syncToken") != "" {
			return unsupported("calendarList sync tokens")
		}
		items := []any{}
		for _, id := range f.data.Lists[who.Email] {
			if c := f.data.Calendars[id]; c != nil {
				if role := q.Get("minAccessRole"); role == "owner" && c.Owner != who.Email {
					continue
				}
				items = append(items, c.listEntry(who.Email))
			}
		}
		return jsonReply(200, map[string]any{"kind": "calendar#calendarList", "etag": fmt.Sprintf("\"%d\"", f.data.Counter), "nextSyncToken": syncToken(f.data.Counter), "items": items})
	case len(rest) == 1 && r.Method == "POST":
		body, rep := decodeObject(raw)
		if rep != nil {
			return *rep
		}
		c := f.data.Calendars[str(body, "id")]
		if c == nil {
			return notFound()
		}
		f.addToList(who.Email, c.ID)
		f.notifyList(who.Email)
		return jsonReply(200, c.listEntry(who.Email))
	case len(rest) == 2 && rest[1] == "watch" && r.Method == "POST":
		if !who.can(readScopes) {
			return insufficient()
		}
		return f.watch(q, raw, "calendarList:"+who.Email, "https://www.googleapis.com/calendar/v3/users/me/calendarList?alt=json")
	case len(rest) == 2:
		id := rest[1]
		if id == "primary" {
			id = who.Email
		}
		c := f.data.Calendars[id]
		if c == nil || !slices.Contains(f.data.Lists[who.Email], id) {
			return notFound()
		}
		switch r.Method {
		case "GET":
			return jsonReply(200, c.listEntry(who.Email))
		case "DELETE":
			if c.Primary && c.Owner == who.Email {
				return apiError(400, "cannotRemovePrimaryCalendarFromList", "Cannot remove primary calendar from list.")
			}
			f.data.Lists[who.Email] = slices.DeleteFunc(f.data.Lists[who.Email], func(s string) bool { return s == id })
			f.notifyList(who.Email)
			return reply{status: 204}
		}
	}
	return unsupported(r.Method + " " + r.URL.Path)
}

func (f *Fake) sortedCalendars() []string {
	ids := make([]string, 0, len(f.data.Calendars))
	for id := range f.data.Calendars {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}
