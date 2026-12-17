package gcal

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/googleauth"
)

func (f *Fake) control(r *http.Request, raw []byte) reply {
	rest := strings.TrimPrefix(r.URL.EscapedPath(), ControlPrefix)
	parts := strings.Split(strings.TrimSuffix(rest, "/"), "/")
	for i, p := range parts {
		if u, err := url.PathUnescape(p); err == nil {
			parts[i] = u
		}
	}
	if len(parts) < 3 || parts[0] != "calendars" {
		return apiError(404, "notFound", "doppel's fake Google Calendar has no control endpoint "+r.URL.Path)
	}
	c := f.data.Calendars[parts[1]]
	if c == nil && f.isUser(parts[1]) {
		c = f.primary(parts[1])
	}
	if c == nil {
		return notFound()
	}
	if len(parts) == 3 && parts[2] == "invalidate-sync" && r.Method == "POST" {
		c.SyncFloor = f.data.Counter + 1
		return jsonReply(200, map[string]any{"calendarId": c.ID, "syncTokensInvalidated": true})
	}
	if parts[2] != "events" || len(parts) > 4 {
		return apiError(404, "notFound", "doppel's fake Google Calendar has no control endpoint "+r.URL.Path)
	}
	owner := caller{googleauth.Identity{Email: c.Owner, Sub: c.Owner, User: true, Scopes: []string{"https://www.googleapis.com/auth/calendar"}}}
	return f.events(owner, r, r.URL.Query(), raw, c.ID, parts[3:])
}

func (f *Fake) isUser(email string) bool {
	for _, u := range f.users {
		if strings.EqualFold(u.Email, email) {
			return true
		}
	}
	return false
}
