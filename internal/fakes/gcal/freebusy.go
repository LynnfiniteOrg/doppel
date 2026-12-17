package gcal

import (
	"encoding/json"
	"slices"
	"strings"
	"time"
)

func (f *Fake) freeBusy(who caller, q map[string][]string, raw []byte) reply {
	if !who.can(freeBusyScopes) {
		return insufficient()
	}
	if rep := checkParams(q); rep != nil {
		return *rep
	}
	var body struct {
		TimeMin              string `json:"timeMin"`
		TimeMax              string `json:"timeMax"`
		TimeZone             string `json:"timeZone"`
		GroupExpansionMax    int    `json:"groupExpansionMax"`
		CalendarExpansionMax int    `json:"calendarExpansionMax"`
		Items                []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		return apiError(400, "parseError", "Parse Error")
	}
	if body.TimeMin == "" {
		return apiError(400, "required", "Missing timeMin parameter.")
	}
	if body.TimeMax == "" {
		return apiError(400, "required", "Missing timeMax parameter.")
	}
	from, err1 := time.Parse(time.RFC3339, body.TimeMin)
	to, err2 := time.Parse(time.RFC3339, body.TimeMax)
	if err1 != nil || err2 != nil {
		return badRequest("Bad Request: timeMin and timeMax are RFC 3339 times with an offset.")
	}
	if !to.After(from) {
		return apiError(400, "timeRangeEmpty", "The specified time range is empty.")
	}
	if to.Sub(from) > 2*366*24*time.Hour {
		return apiError(400, "timeRangeTooLong", "The requested time range is too long.")
	}
	if len(body.Items) > 50 {
		return apiError(400, "tooManyCalendarsRequested", "Too many calendars requested.")
	}
	out := time.UTC
	if body.TimeZone != "" {
		l, err := time.LoadLocation(body.TimeZone)
		if err != nil {
			return invalid("Invalid time zone definition.")
		}
		out = l
	}
	format := func(t time.Time) string {
		if out == time.UTC {
			return t.UTC().Format("2006-01-02T15:04:05Z")
		}
		return t.In(out).Format(time.RFC3339)
	}
	calendars := map[string]any{}
	for _, item := range body.Items {
		id := item.ID
		if id == "primary" {
			id = who.Email
		}
		c := f.calendarFor(who, id)
		if c == nil {
			calendars[item.ID] = map[string]any{"errors": []any{map[string]any{"domain": "global", "reason": "notFound"}}, "busy": []any{}}
			continue
		}
		busy := []any{}
		for _, iv := range f.busy(c, from, to) {
			busy = append(busy, map[string]any{"start": format(iv[0]), "end": format(iv[1])})
		}
		calendars[item.ID] = map[string]any{"busy": busy}
	}
	return jsonReply(200, map[string]any{"kind": "calendar#freeBusy", "timeMin": stamp(from), "timeMax": stamp(to), "calendars": calendars})
}

func (f *Fake) busy(c *calendar, from, to time.Time) [][2]time.Time {
	var ivs [][2]time.Time
	consider := func(e *event) {
		if !blocks(c, e) {
			return
		}
		s, en := f.startOf(c, e)
		if !en.After(from) || !s.Before(to) {
			return
		}
		ivs = append(ivs, [2]time.Time{maxTime(s, from), minTime(en, to)})
	}
	for _, e := range c.Events {
		switch {
		case str(e.R, "status") == "cancelled" || e.R["recurringEventId"] != nil:
		case e.R["recurrence"] != nil:
			for _, inst := range f.instancesOf(c, e, from, to, 0) {
				consider(inst)
			}
		default:
			consider(e)
		}
	}
	slices.SortFunc(ivs, func(a, b [2]time.Time) int { return a[0].Compare(b[0]) })
	var merged [][2]time.Time
	for _, iv := range ivs {
		if n := len(merged); n > 0 && !iv[0].After(merged[n-1][1]) {
			merged[n-1][1] = maxTime(merged[n-1][1], iv[1])
			continue
		}
		merged = append(merged, iv)
	}
	return merged
}

func blocks(c *calendar, e *event) bool {
	if str(e.R, "status") == "cancelled" || str(e.R, "transparency") == "transparent" || str(e.R, "eventType") == "workingLocation" {
		return false
	}
	if as, ok := e.R["attendees"].([]any); ok {
		for _, a := range as {
			at, _ := a.(map[string]any)
			if strings.EqualFold(str(at, "email"), c.Owner) && str(at, "responseStatus") == "declined" {
				return false
			}
		}
	}
	return true
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
