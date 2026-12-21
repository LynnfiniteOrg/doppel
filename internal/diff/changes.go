package diff

import (
	"encoding/json"
	"fmt"
	"hash/maphash"
	"maps"
	"slices"
	"strconv"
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

func isSimpleJSONInt(s string) bool {
	if len(s) == 0 {
		return false
	}
	i := 0
	if s[0] == '-' {
		if len(s) == 1 {
			return false
		}
		i = 1
	}
	if s[i] == '0' {
		return i+1 == len(s)
	}
	if s[i] < '1' || s[i] > '9' {
		return false
	}
	for i++; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func canonical(v any) string {
	switch v := v.(type) {
	case nil:
		return "null"
	case bool:
		if v {
			return "true"
		}
		return "false"
	case int:
		return strconv.Itoa(v)
	case int64:
		return strconv.FormatInt(v, 10)
	case string:
		if plainASCII(v) {
			return `"` + v + `"`
		}
	case json.Number:
		if isSimpleJSONInt(string(v)) {
			return string(v)
		}
	case map[string]any, state.Row, []any:
		var stack [256]byte
		if buf, ok := appendCanonical(stack[:0], v); ok {
			return string(buf)
		}
	}
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprintf("%#v", v)
	}
	return string(b)
}

func appendCanonical(dst []byte, v any) ([]byte, bool) {
	switch v := v.(type) {
	case nil:
		return append(dst, "null"...), true
	case bool:
		if v {
			return append(dst, "true"...), true
		}
		return append(dst, "false"...), true
	case int:
		return strconv.AppendInt(dst, int64(v), 10), true
	case int64:
		return strconv.AppendInt(dst, v, 10), true
	case string:
		if plainASCII(v) {
			dst = append(dst, '"')
			dst = append(dst, v...)
			return append(dst, '"'), true
		}
		b, err := json.Marshal(v)
		if err != nil {
			return nil, false
		}
		return append(dst, b...), true
	case json.Number:
		if isSimpleJSONInt(string(v)) {
			return append(dst, v...), true
		}
		b, err := json.Marshal(v)
		if err != nil {
			return nil, false
		}
		return append(dst, b...), true
	case []any:
		if v == nil {
			return append(dst, "null"...), true
		}
		dst = append(dst, '[')
		for i, elem := range v {
			if i > 0 {
				dst = append(dst, ',')
			}
			var ok bool
			dst, ok = appendCanonical(dst, elem)
			if !ok {
				return nil, false
			}
		}
		return append(dst, ']'), true
	case map[string]any:
		return appendCanonicalMap(dst, v)
	case state.Row:
		return appendCanonicalMap(dst, map[string]any(v))
	default:
		b, err := json.Marshal(v)
		if err != nil {
			return nil, false
		}
		return append(dst, b...), true
	}
}

func appendCanonicalMap(dst []byte, m map[string]any) ([]byte, bool) {
	if m == nil {
		return append(dst, "null"...), true
	}
	if len(m) == 0 {
		return append(dst, "{}"...), true
	}
	var stackKeys [16]string
	var keys []string
	if len(m) <= len(stackKeys) {
		keys = stackKeys[:0]
	} else {
		keys = make([]string, 0, len(m))
	}
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	dst = append(dst, '{')
	for i, k := range keys {
		if i > 0 {
			dst = append(dst, ',')
		}
		if plainASCII(k) {
			dst = append(dst, '"')
			dst = append(dst, k...)
			dst = append(dst, '"')
		} else {
			kb, err := json.Marshal(k)
			if err != nil {
				return nil, false
			}
			dst = append(dst, kb...)
		}
		dst = append(dst, ':')
		var ok bool
		dst, ok = appendCanonical(dst, m[k])
		if !ok {
			return nil, false
		}
	}
	return append(dst, '}'), true
}

func equalCanonical(a, b any) bool {
	if identicalValue(a, b) {
		return true
	}
	switch av := a.(type) {
	case nil:
		switch bv := b.(type) {
		case bool, int, int64:
			return false
		case string:
			if utf8.ValidString(bv) {
				return false
			}
		case json.Number:
			if isSimpleJSONInt(string(bv)) {
				return false
			}
		}
	case bool:
		switch bv := b.(type) {
		case nil, bool, int, int64:
			return false
		case string:
			if utf8.ValidString(bv) {
				return false
			}
		case json.Number:
			if isSimpleJSONInt(string(bv)) {
				return false
			}
		}
	case string:
		if utf8.ValidString(av) {
			switch bv := b.(type) {
			case nil, bool, int, int64:
				return false
			case string:
				if utf8.ValidString(bv) {
					return false
				}
			case json.Number:
				if isSimpleJSONInt(string(bv)) {
					return false
				}
			}
		}
	case int:
		switch bv := b.(type) {
		case nil, bool:
			return false
		case int64:
			return int64(av) == bv
		case string:
			if utf8.ValidString(bv) {
				return false
			}
		case json.Number:
			if isSimpleJSONInt(string(bv)) {
				var buf [24]byte
				return string(strconv.AppendInt(buf[:0], int64(av), 10)) == string(bv)
			}
		}
	case int64:
		switch bv := b.(type) {
		case nil, bool:
			return false
		case int:
			return av == int64(bv)
		case int64:
			return av == bv
		case string:
			if utf8.ValidString(bv) {
				return false
			}
		case json.Number:
			if isSimpleJSONInt(string(bv)) {
				var buf [24]byte
				return string(strconv.AppendInt(buf[:0], av, 10)) == string(bv)
			}
		}
	case json.Number:
		if isSimpleJSONInt(string(av)) {
			switch bv := b.(type) {
			case nil, bool:
				return false
			case string:
				if utf8.ValidString(bv) {
					return false
				}
			case json.Number:
				if isSimpleJSONInt(string(bv)) {
					return false
				}
			case int:
				var buf [24]byte
				return string(strconv.AppendInt(buf[:0], int64(bv), 10)) == string(av)
			case int64:
				var buf [24]byte
				return string(strconv.AppendInt(buf[:0], bv, 10)) == string(av)
			}
		}
	}
	return canonical(a) == canonical(b)
}

var canonicalHashSeed = maphash.MakeSeed()

func mix64(x uint64) uint64 {
	x ^= x >> 30
	x *= 0xbf58476d1ce4e5b9
	x ^= x >> 27
	x *= 0x94d049bb133111eb
	return x ^ (x >> 31)
}

func hashTagString(tag byte, s string) uint64 {
	return mix64(maphash.String(canonicalHashSeed, s) ^ uint64(tag)*0x9e3779b97f4a7c15)
}

func hashTagBytes(tag byte, b []byte) uint64 {
	return mix64(maphash.Bytes(canonicalHashSeed, b) ^ uint64(tag)*0x9e3779b97f4a7c15)
}

func normalizeInvalidUTF8(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 8)
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			b.WriteString("\ufffd")
			i++
			continue
		}
		b.WriteString(s[i : i+size])
		i += size
	}
	return b.String()
}

func hashStringCanonical(s string) uint64 {
	if !utf8.ValidString(s) {
		s = normalizeInvalidUTF8(s)
	}
	return hashTagString('S', s)
}

func hashCanonical(v any) uint64 {
	switch v := v.(type) {
	case nil:
		return hashTagString('N', "null")
	case bool:
		if v {
			return hashTagString('B', "true")
		}
		return hashTagString('B', "false")
	case int:
		var buf [24]byte
		return hashTagBytes('#', strconv.AppendInt(buf[:0], int64(v), 10))
	case int64:
		var buf [24]byte
		return hashTagBytes('#', strconv.AppendInt(buf[:0], v, 10))
	case string:
		return hashStringCanonical(v)
	case json.Number:
		if isSimpleJSONInt(string(v)) {
			return hashTagString('#', string(v))
		}
		b, err := json.Marshal(v)
		if err == nil {
			return hashTagBytes('#', b)
		}
		s := fmt.Sprintf("%#v", v)
		if u, uerr := strconv.Unquote(s); uerr == nil {
			return hashStringCanonical(u)
		}
		return hashTagString('?', s)
	case float64:
		b, err := json.Marshal(v)
		if err == nil {
			return hashTagBytes('#', b)
		}
		return hashTagString('?', fmt.Sprintf("%#v", v))
	case []any:
		if v == nil {
			return hashTagString('N', "null")
		}
		h := uint64(len(v))*0x517cc1b727220a95 ^ 0x243f6a8885a308d3
		for _, elem := range v {
			h = mix64(h*0x9e3779b97f4a7c15 ^ hashCanonical(elem))
		}
		return h
	case map[string]any:
		return hashCanonicalMap(v)
	case state.Row:
		return hashCanonicalMap(map[string]any(v))
	default:
		c := canonical(v)
		if jsonNumber(c) {
			return hashTagString('#', c)
		}
		if len(c) >= 2 && c[0] == '"' && c[len(c)-1] == '"' {
			var s string
			if err := json.Unmarshal([]byte(c), &s); err == nil {
				return hashStringCanonical(s)
			}
		}
		return hashTagString('?', c)
	}
}

func hashCanonicalMap(m map[string]any) uint64 {
	if m == nil {
		return hashTagString('N', "null")
	}
	if len(m) == 0 {
		return hashTagString('{', "")
	}
	var sum uint64
	for k, val := range m {
		kh := hashStringCanonical(k)
		vh := hashCanonical(val)
		sum += mix64(kh ^ mix64(vh))
	}
	return mix64(sum ^ uint64(len(m))*0x517cc1b727220a95 ^ 0x13198a2e03707344)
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
