package gcal

import (
	"strings"
	"time"
)

// span is an event with the time it takes up.
type span struct {
	*event
	start, end time.Time
}

// overlaps applies timeMin and timeMax as Google defines them: exclusive bounds on the event's own
// end and start. A zero bound doesn't filter.
func (s span) overlaps(from, to time.Time) bool {
	return (from.IsZero() || s.end.After(from)) && (to.IsZero() || s.start.Before(to))
}

func cancelled(e *event) bool { return str(e.R, "status") == "cancelled" }

func (f *Fake) spanOf(c *calendar, e *event) span {
	s, en := f.startOf(c, e)
	return span{e, s, en}
}

// series is a recurring event with its rule read.
type series struct {
	id         string
	master     *event
	rule       *rule
	start, end moment
}

func (f *Fake) seriesOf(c *calendar, m *event) (*series, bool) {
	start, end, rep := f.times(c, m.R)
	if rep != nil {
		return nil, false
	}
	lines, _ := m.R["recurrence"].([]any)
	rl, err := parseRecurrence(lines, start)
	if err != nil {
		return nil, false
	}
	return &series{str(m.R, "id"), m, rl, start, end}, true
}

func (s *series) endOf(slot moment) moment {
	dur := s.end.t.Sub(s.start.t)
	if s.start.allDay {
		return slot.at(slot.t.Year(), slot.t.Month(), slot.t.Day()+int(dur.Hours()/24+0.5))
	}
	return moment{t: slot.t.Add(dur).In(s.end.loc), loc: s.end.loc, zone: s.end.zone}
}

// at is the instance the rule alone puts in a slot.
func (s *series) at(slot moment) span {
	end := s.endOf(slot)
	r := make(map[string]any, len(s.master.R)+2)
	for k, v := range s.master.R {
		if k != "recurrence" {
			r[k] = v
		}
	}
	r["id"] = s.id + "_" + slot.instanceSuffix()
	r["start"], r["end"] = slot.resource(), end.resource()
	r["recurringEventId"] = s.id
	r["originalStartTime"] = slot.resource()
	return span{&event{R: r, Change: s.master.Change, Created: s.master.Created}, slot.t, end.t}
}

// slotLimit is a time by which a walk has passed the slot an instance id names.
func slotLimit(suffix string) (time.Time, bool) {
	for _, layout := range []string{"20060102T150405Z", "20060102"} {
		if t, err := time.Parse(layout, suffix); err == nil {
			return t.Add(48 * time.Hour), true
		}
	}
	return time.Time{}, false
}

// instance is the instance the rule alone gives for an id's suffix, or nil if there is none.
func (s *series) instance(suffix string) *event {
	limit, ok := slotLimit(suffix)
	if !ok {
		return nil
	}
	var found *event
	s.rule.walk(s.start, limit, func(slot moment) bool {
		if slot.instanceSuffix() == suffix {
			found = s.at(slot).event
		}
		return found == nil
	})
	return found
}

// occurs says whether the rule puts any slot in the range, whatever became of that instance.
func (s *series) occurs(from, to time.Time) bool {
	found := false
	s.rule.walk(s.start, to, func(slot moment) bool {
		found = span{nil, slot.t, s.endOf(slot).t}.overlaps(from, to)
		return !found
	})
	return found
}

// exceptions are a calendar's changed and cancelled instances, by series id and then by the
// suffix of the instance's id, which stays its original start wherever it moves.
func (c *calendar) exceptions() map[string]map[string]*event {
	out := map[string]map[string]*event{}
	for id, e := range c.Events {
		if series := str(e.R, "recurringEventId"); series != "" {
			if out[series] == nil {
				out[series] = map[string]*event{}
			}
			out[series][strings.TrimPrefix(id, series+"_")] = e
		}
	}
	return out
}

// horizon is how far a series is expanded when the request sets no timeMax.
const horizon = 2 * 365 * 24 * time.Hour

// instancesOf is a series' instances in the range, cancelled ones included, by original start.
// The rule and its slots say which instances exist. An exception is in the range by its own time,
// so an instance can move into the range from any slot, and out of it.
func (f *Fake) instancesOf(c *calendar, m *event, exceptions map[string]*event, from, to time.Time) []span {
	s, ok := f.seriesOf(c, m)
	if !ok {
		return nil
	}
	expandTo := to
	if to.IsZero() {
		expandTo = s.start.t
		if !from.IsZero() {
			expandTo = from
		}
		expandTo = expandTo.Add(horizon)
	}
	walkTo := expandTo
	for suffix := range exceptions {
		if limit, ok := slotLimit(suffix); ok {
			walkTo = maxTime(walkTo, limit)
		}
	}
	var out []span
	s.rule.walk(s.start, walkTo, func(slot moment) bool {
		if len(exceptions) > 0 {
			if x := exceptions[slot.instanceSuffix()]; x != nil {
				if sp := f.spanOf(c, x); sp.overlaps(from, to) {
					out = append(out, sp)
				}
				return true
			}
		}
		if (span{nil, slot.t, s.endOf(slot).t}).overlaps(from, expandTo) {
			out = append(out, s.at(slot))
		}
		return true
	})
	return out
}
