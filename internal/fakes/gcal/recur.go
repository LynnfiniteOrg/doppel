package gcal

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata"
)

type moment struct {
	allDay bool
	t      time.Time
	loc    *time.Location
	date   string
	zone   string
}

func parseMoment(v any, field string, calZone *time.Location) (moment, error) {
	m, ok := v.(map[string]any)
	if !ok {
		return moment{}, fmt.Errorf("Missing %s time.", field)
	}
	date, _ := m["date"].(string)
	dt, _ := m["dateTime"].(string)
	zone, _ := m["timeZone"].(string)
	var loc *time.Location
	if zone != "" {
		l, err := time.LoadLocation(zone)
		if err != nil {
			return moment{}, fmt.Errorf("Invalid time zone definition for %s time.", field)
		}
		loc = l
	}
	switch {
	case date != "" && dt != "":
		return moment{}, fmt.Errorf("Invalid %s time: both date and dateTime are set.", field)
	case date != "":
		d, err := time.ParseInLocation("2006-01-02", date, calZone)
		if err != nil {
			return moment{}, fmt.Errorf("Invalid %s time.", field)
		}
		return moment{allDay: true, t: d, loc: calZone, date: date, zone: zone}, nil
	case dt != "":
		t, err := time.Parse(time.RFC3339, dt)
		if err != nil {
			if loc == nil {
				return moment{}, fmt.Errorf("Missing time zone definition for %s time.", field)
			}
			t, err = time.ParseInLocation("2006-01-02T15:04:05", dt, loc)
			if err != nil {
				return moment{}, fmt.Errorf("Invalid %s time.", field)
			}
		}
		if loc == nil {
			loc = t.Location()
		}
		return moment{t: t.In(loc), loc: loc, zone: zone}, nil
	}
	return moment{}, fmt.Errorf("Missing %s time.", field)
}

func (m moment) resource() map[string]any {
	if m.allDay {
		return map[string]any{"date": m.t.Format("2006-01-02")}
	}
	out := map[string]any{"dateTime": m.t.Format(time.RFC3339)}
	if m.zone != "" {
		out["timeZone"] = m.zone
	}
	return out
}

func (m moment) at(y int, mo time.Month, d int) moment {
	if m.allDay {
		t := time.Date(y, mo, d, 0, 0, 0, 0, m.loc)
		return moment{allDay: true, t: t, loc: m.loc, date: t.Format("2006-01-02"), zone: m.zone}
	}
	h, mi, s := m.t.Clock()
	return moment{t: time.Date(y, mo, d, h, mi, s, m.t.Nanosecond(), m.loc), loc: m.loc, zone: m.zone}
}

func (m moment) instanceSuffix() string {
	if m.allDay {
		return m.t.Format("20060102")
	}
	return m.t.UTC().Format("20060102T150405Z")
}

type rule struct {
	freq       string
	interval   int
	count      int
	until      *time.Time
	untilDate  string
	byDay      []weekday
	byMonthDay []int
	byMonth    []time.Month
	wkst       time.Weekday
	exdates    map[string]bool
}

type weekday struct {
	n   int
	day time.Weekday
}

var weekdays = map[string]time.Weekday{"SU": time.Sunday, "MO": time.Monday, "TU": time.Tuesday, "WE": time.Wednesday,
	"TH": time.Thursday, "FR": time.Friday, "SA": time.Saturday}

func errRule(format string, a ...any) error {
	return fmt.Errorf("doppel's fake Google Calendar does not expand this recurrence: "+format, a...)
}

func parseRecurrence(lines []any, start moment) (*rule, error) {
	var r *rule
	ex := map[string]bool{}
	for _, l := range lines {
		line, _ := l.(string)
		name, value, ok := strings.Cut(line, ":")
		if !ok {
			return nil, fmt.Errorf("Invalid recurrence rule.")
		}
		prop, params, _ := strings.Cut(name, ";")
		switch strings.ToUpper(prop) {
		case "RRULE":
			if r != nil {
				return nil, errRule("more than one RRULE")
			}
			var err error
			if r, err = parseRRule(value, start); err != nil {
				return nil, err
			}
		case "EXDATE":
			if err := parseExdates(params, value, start, ex); err != nil {
				return nil, err
			}
		case "RDATE", "EXRULE":
			return nil, errRule("%s", strings.ToUpper(prop))
		default:
			return nil, fmt.Errorf("Invalid recurrence rule.")
		}
	}
	if r == nil {
		return nil, errRule("no RRULE")
	}
	r.exdates = ex
	return r, nil
}

func parseRRule(value string, start moment) (*rule, error) {
	r := &rule{interval: 1, wkst: time.Monday}
	for _, part := range strings.Split(value, ";") {
		k, v, ok := strings.Cut(part, "=")
		if !ok {
			return nil, fmt.Errorf("Invalid recurrence rule.")
		}
		switch strings.ToUpper(k) {
		case "FREQ":
			r.freq = strings.ToUpper(v)
			if !slices.Contains([]string{"DAILY", "WEEKLY", "MONTHLY", "YEARLY"}, r.freq) {
				return nil, errRule("FREQ=%s", v)
			}
		case "INTERVAL":
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 {
				return nil, fmt.Errorf("Invalid recurrence rule.")
			}
			r.interval = n
		case "COUNT":
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 {
				return nil, fmt.Errorf("Invalid recurrence rule.")
			}
			r.count = n
		case "UNTIL":
			if len(v) == 8 {
				d, err := time.Parse("20060102", v)
				if err != nil {
					return nil, fmt.Errorf("Invalid recurrence rule.")
				}
				r.untilDate = d.Format("2006-01-02")
				end := time.Date(d.Year(), d.Month(), d.Day(), 23, 59, 59, 0, start.loc)
				r.until = &end
				continue
			}
			t, err := time.Parse("20060102T150405Z", v)
			if err != nil {
				if t, err = time.ParseInLocation("20060102T150405", v, start.loc); err != nil {
					return nil, fmt.Errorf("Invalid recurrence rule.")
				}
			}
			r.until = &t
		case "BYDAY":
			for _, d := range strings.Split(v, ",") {
				d = strings.ToUpper(d)
				if len(d) < 2 {
					return nil, fmt.Errorf("Invalid recurrence rule.")
				}
				day, ok := weekdays[d[len(d)-2:]]
				if !ok {
					return nil, fmt.Errorf("Invalid recurrence rule.")
				}
				n := 0
				if d[:len(d)-2] != "" {
					var err error
					if n, err = strconv.Atoi(strings.TrimPrefix(d[:len(d)-2], "+")); err != nil || n == 0 || n < -5 || n > 5 {
						return nil, errRule("BYDAY=%s", d)
					}
				}
				r.byDay = append(r.byDay, weekday{n, day})
			}
		case "BYMONTHDAY":
			for _, d := range strings.Split(v, ",") {
				n, err := strconv.Atoi(d)
				if err != nil || n == 0 || n < -31 || n > 31 {
					return nil, fmt.Errorf("Invalid recurrence rule.")
				}
				r.byMonthDay = append(r.byMonthDay, n)
			}
		case "BYMONTH":
			for _, m := range strings.Split(v, ",") {
				n, err := strconv.Atoi(m)
				if err != nil || n < 1 || n > 12 {
					return nil, fmt.Errorf("Invalid recurrence rule.")
				}
				r.byMonth = append(r.byMonth, time.Month(n))
			}
		case "WKST":
			day, ok := weekdays[strings.ToUpper(v)]
			if !ok {
				return nil, fmt.Errorf("Invalid recurrence rule.")
			}
			r.wkst = day
		default:
			return nil, errRule("%s", strings.ToUpper(k))
		}
	}
	if r.freq == "" {
		return nil, fmt.Errorf("Invalid recurrence rule.")
	}
	if r.count > 0 && r.until != nil {
		return nil, fmt.Errorf("Invalid recurrence rule.")
	}
	ordinal := slices.ContainsFunc(r.byDay, func(w weekday) bool { return w.n != 0 })
	switch r.freq {
	case "DAILY":
		if ordinal || len(r.byMonthDay) > 0 {
			return nil, errRule("FREQ=DAILY with BYMONTHDAY or ordinal BYDAY")
		}
	case "WEEKLY":
		if ordinal || len(r.byMonthDay) > 0 || len(r.byMonth) > 0 {
			return nil, errRule("FREQ=WEEKLY with BYMONTHDAY, BYMONTH or ordinal BYDAY")
		}
	case "MONTHLY":
		if len(r.byDay) > 0 && len(r.byMonthDay) > 0 {
			return nil, errRule("FREQ=MONTHLY with both BYDAY and BYMONTHDAY")
		}
		if len(r.byMonth) > 0 {
			return nil, errRule("FREQ=MONTHLY with BYMONTH")
		}
	case "YEARLY":
		if len(r.byDay) > 0 && len(r.byMonthDay) > 0 {
			return nil, errRule("FREQ=YEARLY with both BYDAY and BYMONTHDAY")
		}
		if len(r.byDay) > 0 && (len(r.byMonth) == 0 || !ordinal) {
			return nil, errRule("FREQ=YEARLY with BYDAY but without BYMONTH and an ordinal")
		}
	}
	return r, nil
}

func parseExdates(params, value string, start moment, out map[string]bool) error {
	loc := start.loc
	allDay := start.allDay
	for _, p := range strings.Split(params, ";") {
		k, v, _ := strings.Cut(p, "=")
		switch strings.ToUpper(k) {
		case "TZID":
			l, err := time.LoadLocation(v)
			if err != nil {
				return fmt.Errorf("Invalid recurrence rule.")
			}
			loc = l
		case "VALUE":
			allDay = strings.EqualFold(v, "DATE")
		}
	}
	for _, v := range strings.Split(value, ",") {
		var t time.Time
		var err error
		switch {
		case allDay || len(v) == 8:
			t, err = time.ParseInLocation("20060102", v, start.loc)
			if err == nil && start.allDay {
				out[t.Format("20060102")] = true
				continue
			}
		case strings.HasSuffix(v, "Z"):
			t, err = time.Parse("20060102T150405Z", v)
		default:
			t, err = time.ParseInLocation("20060102T150405", v, loc)
		}
		if err != nil {
			return fmt.Errorf("Invalid recurrence rule.")
		}
		if start.allDay {
			out[t.In(start.loc).Format("20060102")] = true
		} else {
			out[t.UTC().Format("20060102T150405Z")] = true
		}
	}
	return nil
}

const maxPeriods = 7400

// walk visits the rule's slots before to (a zero to means as far as it goes) in time order, without
// the EXDATEs, until visit returns false.
func (r *rule) walk(start moment, to time.Time, visit func(moment) bool) {
	n := 0
	add := func(m moment) bool {
		if r.until != nil && m.t.After(*r.until) {
			return false
		}
		if !to.IsZero() && !m.t.Before(to) {
			return false
		}
		n++
		if r.count > 0 && n > r.count {
			return false
		}
		return len(r.exdates) > 0 && r.exdates[m.instanceSuffix()] || visit(m)
	}
	y, mo, d := start.t.Date()
	base := time.Date(y, mo, d, 0, 0, 0, 0, time.UTC)
	if !add(start) {
		return
	}
	for i := 0; i < maxPeriods; i++ {
		for _, day := range r.period(base, i, start) {
			if !day.After(base) {
				continue
			}
			if !add(start.at(day.Year(), day.Month(), day.Day())) {
				return
			}
		}
	}
}

func (r *rule) period(base time.Time, i int, start moment) []time.Time {
	var days []time.Time
	switch r.freq {
	case "DAILY":
		day := base.AddDate(0, 0, i*r.interval)
		if r.dayMatches(day) {
			days = append(days, day)
		}
	case "WEEKLY":
		offset := (int(base.Weekday()) - int(r.wkst) + 7) % 7
		weekStart := base.AddDate(0, 0, -offset+7*i*r.interval)
		want := r.byDay
		if len(want) == 0 {
			want = []weekday{{0, base.Weekday()}}
		}
		for k := 0; k < 7; k++ {
			day := weekStart.AddDate(0, 0, k)
			if slices.ContainsFunc(want, func(w weekday) bool { return w.day == day.Weekday() }) {
				days = append(days, day)
			}
		}
	case "MONTHLY":
		first := time.Date(base.Year(), base.Month(), 1, 0, 0, 0, 0, time.UTC).AddDate(0, i*r.interval, 0)
		days = r.monthDays(first, base)
	case "YEARLY":
		year := base.Year() + i*r.interval
		months := r.byMonth
		if len(months) == 0 {
			months = []time.Month{base.Month()}
		}
		for _, m := range months {
			first := time.Date(year, m, 1, 0, 0, 0, 0, time.UTC)
			if len(r.byMonthDay) == 0 && len(r.byDay) == 0 {
				if base.Day() <= daysIn(first) {
					days = append(days, first.AddDate(0, 0, base.Day()-1))
				}
				continue
			}
			days = append(days, r.monthDays(first, base)...)
		}
	}
	slices.SortFunc(days, func(a, b time.Time) int { return a.Compare(b) })
	return slices.Compact(days)
}

func daysIn(first time.Time) int { return first.AddDate(0, 1, -1).Day() }

func (r *rule) monthDays(first, base time.Time) []time.Time {
	n := daysIn(first)
	var days []time.Time
	switch {
	case len(r.byMonthDay) > 0:
		for _, d := range r.byMonthDay {
			if d < 0 {
				d = n + d + 1
			}
			if d >= 1 && d <= n {
				days = append(days, first.AddDate(0, 0, d-1))
			}
		}
	case len(r.byDay) > 0:
		for _, w := range r.byDay {
			var matches []time.Time
			for d := 0; d < n; d++ {
				day := first.AddDate(0, 0, d)
				if day.Weekday() == w.day {
					matches = append(matches, day)
				}
			}
			switch {
			case w.n == 0:
				days = append(days, matches...)
			case w.n > 0 && w.n <= len(matches):
				days = append(days, matches[w.n-1])
			case w.n < 0 && -w.n <= len(matches):
				days = append(days, matches[len(matches)+w.n])
			}
		}
	default:
		if base.Day() <= n {
			days = append(days, first.AddDate(0, 0, base.Day()-1))
		}
	}
	return days
}

func (r *rule) dayMatches(day time.Time) bool {
	if len(r.byDay) > 0 && !slices.ContainsFunc(r.byDay, func(w weekday) bool { return w.day == day.Weekday() }) {
		return false
	}
	return len(r.byMonth) == 0 || slices.Contains(r.byMonth, day.Month())
}
