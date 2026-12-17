package diff

import (
	"slices"

	"github.com/LynnfiniteOrg/doppel/internal/state"
)

type SetupSummary struct {
	TableAdded     bool     `json:"table_added,omitempty"`
	TableRemoved   bool     `json:"table_removed,omitempty"`
	ColumnsAdded   []string `json:"columns_added,omitempty"`
	ColumnsRemoved []string `json:"columns_removed,omitempty"`
	Inserted       int      `json:"inserted,omitempty"`
	Updated        int      `json:"updated,omitempty"`
	Deleted        int      `json:"deleted,omitempty"`
}

type SetupDiff struct {
	Table string        `json:"table"`
	A     *SetupSummary `json:"a"`
	B     *SetupSummary `json:"b"`
}

func SummarizeSetup(before, after []state.Table) map[string]SetupSummary {
	out := map[string]SetupSummary{}
	cols := func(tables []state.Table) map[string][]string {
		m := map[string][]string{}
		for _, t := range tables {
			m[t.Name] = t.Columns
		}
		return m
	}
	bc, ac := cols(before), cols(after)
	for name, ch := range Compute(before, after) {
		s := out[name]
		for _, c := range ch.Changes {
			switch c.Kind {
			case "insert":
				s.Inserted++
			case "update":

				for col, v := range c.Before {
					if w, ok := c.After[col]; ok && canonical(v) != canonical(w) {
						s.Updated++
						break
					}
				}
			case "delete":
				s.Deleted++
			}
		}
		out[name] = s
	}
	for name, a := range ac {
		b, ok := bc[name]
		s := out[name]
		if !ok {
			s.TableAdded = true
		} else {
			s.ColumnsAdded = missing(a, b)
			s.ColumnsRemoved = missing(b, a)
		}
		out[name] = s
	}
	for name := range bc {
		if _, ok := ac[name]; !ok {
			s := out[name]
			s.TableRemoved = true
			out[name] = s
		}
	}
	for name, s := range out {
		if !s.TableAdded && !s.TableRemoved && len(s.ColumnsAdded)+len(s.ColumnsRemoved)+s.Inserted+s.Updated+s.Deleted == 0 {
			delete(out, name)
		}
	}
	return out
}

func missing(x, y []string) []string {
	var out []string
	for _, n := range x {
		if !slices.Contains(y, n) {
			out = append(out, n)
		}
	}
	return out
}

func (r *Report) compareSetup(a, b *Side) {
	for _, name := range unionKeys(a.Setup, b.Setup) {
		sa, inA := a.Setup[name]
		sb, inB := b.Setup[name]
		if inA && inB && canonical(sa) == canonical(sb) {
			continue
		}
		d := SetupDiff{Table: name}
		if inA {
			d.A = &sa
		}
		if inB {
			d.B = &sb
		}
		r.Setup = append(r.Setup, d)
	}
}
