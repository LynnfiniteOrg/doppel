package diff

import (
	"slices"
	"strings"
)

func valuesMatch(keys []string, columns []string, x, y map[string]Change) bool {
	values := func(rows map[string]Change) []string {
		out := make([]string, len(keys))
		for i, k := range keys {
			row := make([]any, len(columns))
			for j, col := range columns {
				row[j] = rows[k].After[col]
			}
			out[i] = canonical(row)
		}
		slices.Sort(out)
		return out
	}
	return slices.Equal(values(x), values(y))
}

func savedDuring(overlaps []window, keys []string, col string, rows map[string]Change) bool {
	return !slices.ContainsFunc(keys, func(k string) bool {
		t, ok := timeValue(rows[k].After[col])
		return !ok || !covers(overlaps, t, t)
	})
}

func reorderedColumns(a, b, c *TableChanges, overlaps []window) (rows, columns map[string]bool) {
	if a == nil || b == nil || c == nil {
		return nil, nil
	}
	rows, columns = map[string]bool{}, map[string]bool{}
	for k, x := range a.Changes {
		y, ok := c.Changes[k]
		if !ok || x.Kind != y.Kind {
			continue
		}
		for col, v := range x.After {
			if !equalCanonical(v, y.After[col]) {
				rows[k], columns[col] = true, true
			}
		}
	}
	keys := sortedKeys(rows)
	for col := range columns {
		if !valuesMatch(keys, []string{col}, a.Changes, c.Changes) || savedDuring(overlaps, keys, col, a.Changes) {
			delete(columns, col)
		}
	}
	names := sortedKeys(columns)
	if !valuesMatch(keys, names, a.Changes, c.Changes) {
		for _, col := range names {
			if valuesMatch(keys, []string{col}, a.Changes, b.Changes) {
				delete(columns, col)
			}
		}
	} else if valuesMatch(keys, names, a.Changes, b.Changes) {
		return nil, nil
	}
	return rows, columns
}

func forgetReordered(entries []*entry, a, b, c *TableChanges, overlaps []window) {
	rows, columns := reorderedColumns(a, b, c, overlaps)
	if len(columns) == 0 {
		return
	}
	for _, x := range entries {
		if _, key, _ := strings.Cut(x.key, "|"); !rows[key] {
			continue
		}
		for leaf := range x.noise {
			_, col, _ := strings.Cut(leaf, ".")
			for name := range columns {
				if under(col, name) {
					delete(x.noise, leaf)
					delete(x.strNoise, leaf)
				}
			}
		}
	}
}

func under(leaf, prefix string) bool {
	rest, ok := strings.CutPrefix(leaf, prefix)
	return ok && (rest == "" || rest[0] == '.' || rest[0] == '[')
}

func listsInNewOrder(av, cv any, prefix string) []string {
	var out []string
	switch a := av.(type) {
	case map[string]any:
		c, _ := cv.(map[string]any)
		for _, k := range sortedKeys(a) {
			p := k
			if prefix != "" {
				p = prefix + "." + k
			}
			out = append(out, listsInNewOrder(a[k], c[k], p)...)
		}
	case []any:
		c, _ := cv.([]any)
		if len(a) != len(c) || identicalValue(a, c) {
			return nil
		}
		if x, y := listContent(a), listContent(c); x != nil && y != nil && !slices.Equal(x, y) && sameContent(x, y) {
			return []string{prefix}
		}
		for i := range a {
			out = append(out, listsInNewOrder(a[i], c[i], prefix+bracketKey(i))...)
		}
	}
	return out
}

func listAt(v any, at, path string) any {
	if at == path {
		return v
	}
	switch v := v.(type) {
	case map[string]any:
		for k, inner := range v {
			p := k
			if at != "" {
				p = at + "." + k
			}
			if under(path, p) {
				return listAt(inner, p, path)
			}
		}
	case []any:
		for i, inner := range v {
			if p := at + bracketKey(i); under(path, p) {
				return listAt(inner, p, path)
			}
		}
	}
	return nil
}

func listContent(list []any) []string {
	out := make([]string, len(list))
	for i, v := range list {
		if _, ok := v.(map[string]any); !ok {
			return nil
		}
		values := map[string]any{}
		for leaf, v := range listElement(v).leaves {
			if _, isTime := timeValue(v); !isTime && !isIDField(leaf) {
				values[leaf] = v
			}
		}
		out[i] = canonical(values)
	}
	return out
}

func sameContent(x, y []string) bool {
	return slices.Equal(slices.Sorted(slices.Values(x)), slices.Sorted(slices.Values(y)))
}

func (r *Report) checkReorderedLists() {
	for _, m := range r.matches {
		if m.section != "responses" || len(m.x.reordered) == 0 {
			continue
		}
		changed := false
		for _, prefix := range m.x.reordered {
			x, _ := listAt(m.x.value, "", prefix).([]any)
			y, _ := listAt(m.y.value, "", prefix).([]any)
			if !sameContent(listContent(x), listContent(y)) {
				changed = true
				for leaf := range m.x.noise {
					if under(leaf, prefix) {
						delete(m.x.noise, leaf)
						delete(m.x.strNoise, leaf)
					}
				}
			}
		}
		if changed {
			fields := reportedFields(m.x, m.y)
			r.Responses = append(r.Responses, ItemDiff{Change: "changed", A: omitItem(maskedValue(m.x, m.x), fields, "a"), B: omitItem(maskedValue(m.y, m.x), fields, "b"), Fields: fields})
		}
	}
}
