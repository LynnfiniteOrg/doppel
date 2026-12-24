package gcal

import (
	"maps"
	"slices"
	"strings"
	"time"
)

type span struct {
	*event
	start, end time.Time
}

func (s span) overlaps(from, to time.Time) bool {
	return (from.IsZero() || s.end.After(from)) && (to.IsZero() || s.start.Before(to))
}

func cancelledItself(e *event) bool { return str(e.R, "status") == "cancelled" }

func (c *calendar) cancelled(e *event) bool {
	master := c.Events[str(e.R, "recurringEventId")]
	return cancelledItself(e) || master != nil && cancelledItself(master)
}

func (f *Fake) spanOf(c *calendar, e *event) span {
	s, en := f.startOf(c, e)
	return span{e, s, en}
}

type series struct {
	id         string
	master     *event
	rule       *rule
	start, end moment
}

func (c *calendar) seriesOf(m *event) (*series, bool) {
	start, end, rep := c.times(m.R)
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

func slotLimit(suffix string) (time.Time, bool) {
	for _, layout := range []string{"20060102T150405Z", "20060102"} {
		if t, err := time.Parse(layout, suffix); err == nil {
			return t.Add(48 * time.Hour), true
		}
	}
	return time.Time{}, false
}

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

func (s *series) occurs(from, to time.Time) bool {
	found := false
	s.rule.walk(s.start, to, func(slot moment) bool {
		found = span{nil, slot.t, s.endOf(slot).t}.overlaps(from, to)
		return !found
	})
	return found
}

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

func (c *calendar) cancelledMeetings() []*event {
	var out []*event
	for id, exceptions := range c.exceptions() {
		var last time.Time
		for suffix, x := range exceptions {
			if limit, ok := slotLimit(suffix); ok && cancelledItself(x) {
				last = maxTime(last, limit)
			}
		}
		master := c.Events[id]
		if last.IsZero() || master == nil || cancelledItself(master) {
			continue
		}
		if s, ok := c.seriesOf(master); ok {
			s.rule.walk(s.start, last, func(slot moment) bool {
				if x := exceptions[slot.instanceSuffix()]; x != nil && cancelledItself(x) {
					out = append(out, s.at(slot).event)
				}
				return true
			})
		}
	}
	return out
}

func (c *calendar) changedInstances(series string) []*event {
	exceptions := c.exceptions()[series]
	var out []*event
	for _, suffix := range slices.Sorted(maps.Keys(exceptions)) {
		if x := exceptions[suffix]; !cancelledItself(x) {
			out = append(out, x)
		}
	}
	return out
}

func (c *calendar) effective(e *event) *event {
	if cancelledItself(e) || !c.cancelled(e) {
		return e
	}
	r := maps.Clone(e.R)
	r["status"] = "cancelled"
	return &event{R: r, Change: e.Change, Created: e.Created}
}

const horizon = 2 * 365 * 24 * time.Hour

func (f *Fake) instancesOf(c *calendar, m *event, exceptions map[string]*event, from, to time.Time) []span {
	s, ok := c.seriesOf(m)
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
				if sp := f.spanOf(c, c.effective(x)); sp.overlaps(from, to) {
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
