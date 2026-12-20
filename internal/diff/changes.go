package diff

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/LynnfiniteOrg/doppel/internal/state"
)

type Change struct {
	Kind   string    `json:"kind"`
	Before state.Row `json:"before,omitempty"`
	After  state.Row `json:"after,omitempty"`
}

type TableChanges struct {
	Key     []string
	Changes map[string]Change
}

type Changes map[string]*TableChanges

func canonical(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprintf("%#v", v)
	}
	return string(b)
}

func rowKey(key []string, row state.Row) string {
	if len(key) == 1 {
		if s, ok := row[key[0]].(string); ok && plainASCII(s) {
			return `["` + s + `"]`
		}
	}
	values := make([]any, len(key))
	for i, k := range key {
		values[i] = row[k]
	}
	return canonical(values)
}

func plainASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x20 || c >= 0x7f || c == '"' || c == '\\' || c == '<' || c == '>' || c == '&' {
			return false
		}
	}
	return true
}

func keyed(t state.Table, key []string) map[string]state.Row {
	out := make(map[string]state.Row, len(t.Rows))
	seen := map[string]int{}
	for _, row := range t.Rows {
		var k string
		if len(key) > 0 {
			k = rowKey(key, row)
		} else {
			c := canonical(row)
			seen[c]++
			k = fmt.Sprintf("%s#%d", c, seen[c])
		}
		out[k] = row
	}
	return out
}

func equalRow(a, b state.Row) bool {
	if (a == nil) != (b == nil) || len(a) != len(b) {
		return false
	}
	for k, v := range a {
		w, ok := b[k]
		if !ok {
			return canonical(a) == canonical(b)
		}
		switch v := v.(type) {
		case nil:
			if w == nil {
				continue
			}
		case string:
			if w, ok := w.(string); ok {
				if v == w {
					continue
				}
				if utf8.ValidString(v) && utf8.ValidString(w) {
					return false
				}
			}
		case bool:
			if w, ok := w.(bool); ok {
				if v != w {
					return false
				}
				continue
			}
		case json.Number:
			if w, ok := w.(json.Number); ok && v == w {
				continue
			}
		}

		return canonical(a) == canonical(b)
	}
	return true
}

func stringKeyChanges(key []string, before, after []state.Row) (map[string]Change, bool) {
	if len(key) != 1 {
		return nil, false
	}
	k := key[0]
	unmatched := make(map[string]state.Row, max(len(before), len(after)))
	for _, row := range before {
		v, ok := row[k].(string)
		if !ok || !utf8.ValidString(v) {
			return nil, false
		}
		unmatched[v] = row
	}
	changes := map[string]Change{}
	for i := len(after) - 1; i >= 0; i-- {
		row := after[i]
		v, ok := row[k].(string)
		if !ok || !utf8.ValidString(v) {
			return nil, false
		}
		old, found := unmatched[v]
		switch {
		case !found:
			changes[rowKey(key, row)] = Change{Kind: "insert", After: row}
		case old == nil:
			continue
		case !equalRow(old, row):
			changes[rowKey(key, row)] = Change{Kind: "update", Before: old, After: row}
		}
		unmatched[v] = nil
	}
	for _, row := range unmatched {
		if row != nil {
			changes[rowKey(key, row)] = Change{Kind: "delete", Before: row}
		}
	}
	return changes, true
}

func Compute(base, fork []state.Table) Changes {
	baseBy := map[string]state.Table{}
	forkBy := map[string]state.Table{}
	for _, t := range base {
		baseBy[t.Name] = t
	}
	for _, t := range fork {
		forkBy[t.Name] = t
	}
	out := Changes{}
	for _, name := range unionKeys(baseBy, forkBy) {
		b, inBase := baseBy[name]
		f, inFork := forkBy[name]
		key := f.Key
		if !inFork {
			key = b.Key
		}
		if inBase && inFork && canonical(b.Key) != canonical(f.Key) {
			key = nil
		}
		if changes, ok := stringKeyChanges(key, b.Rows, f.Rows); ok {
			if len(changes) > 0 || !inBase || !inFork {
				out[name] = &TableChanges{Key: key, Changes: changes}
			}
			continue
		}
		before := keyed(b, key)
		after := keyed(f, key)
		tc := &TableChanges{Key: key, Changes: map[string]Change{}}
		for k, row := range after {
			old, ok := before[k]
			switch {
			case !ok:
				tc.Changes[k] = Change{Kind: "insert", After: row}
			case !equalRow(old, row):
				tc.Changes[k] = Change{Kind: "update", Before: old, After: row}
			}
		}
		for k, row := range before {
			if _, ok := after[k]; !ok {
				tc.Changes[k] = Change{Kind: "delete", Before: row}
			}
		}
		if len(tc.Changes) > 0 || !inBase || !inFork {
			out[name] = tc
		}
	}
	return out
}

func (c Changes) Count() int {
	n := 0
	for _, t := range c {
		n += len(t.Changes)
	}
	return n
}

func sortedKeys[V any](m map[string]V) []string { return slices.Sorted(maps.Keys(m)) }

func unionKeys[V any](ms ...map[string]V) []string {
	set := map[string]bool{}
	for _, m := range ms {
		for k := range m {
			set[k] = true
		}
	}
	return sortedKeys(set)
}

func decodeJSON(s string, v any) error {
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	return dec.Decode(v)
}
