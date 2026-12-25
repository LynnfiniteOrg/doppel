package credential

import (
	"bytes"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"maps"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

func Render[T any](w io.Writer, v T, prepare func(T), render func(io.Writer, T)) {
	h := &hider{ids: map[string]*spelling{}}
	h.walk(reflect.ValueOf(&v).Elem(), h.collect)
	if len(h.found) == 0 {
		render(w, v)
		return
	}
	h.group()
	hidden := h.walk(reflect.ValueOf(&v).Elem(), h.replace).Interface().(T)
	if prepare != nil {
		prepare(hidden)
	}
	var out bytes.Buffer
	render(&out, hidden)
	io.WriteString(w, h.label(out.String()))
}

var mark = regexp.MustCompile("\uE000(password|session|token|secret) ([0-9]+)\uE001")

var anyLabel = regexp.MustCompile(`\[((?:password|session|token|secret) [0-9]+)[\],]`)

type found struct {
	raw, kind string
	exact     bool
}

type credential struct {
	kind   string
	number int
	seen   []string
}

type spelling struct {
	of *credential
	id int
}

type hider struct {
	found     []found
	ids       map[string]*spelling
	spellings []string
	awkward   []string
	elsewhere map[string]bool
	lengths   []int
}

func (h *hider) collect(path []string, inList bool, s string) string {
	for _, sp := range inValue(path, inList, s) {
		h.found = append(h.found, found{sp.raw(s), sp.kind, sp.end-sp.start == len(s)})
	}
	return s
}

var encodings = []func(string) string{
	url.QueryEscape,
	url.PathEscape,
	func(s string) string { return strings.ReplaceAll(url.QueryEscape(s), "+", "%20") },
	func(s string) string { return url.QueryEscape(url.QueryEscape(s)) },
	func(s string) string { return lowerHex.ReplaceAllStringFunc(url.QueryEscape(s), strings.ToLower) },
	html.EscapeString,
	func(s string) string { b, _ := json.Marshal(s); return string(b[1 : len(b)-1]) },
	func(s string) string {
		return strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s)
	},
}

var lowerHex = regexp.MustCompile(`%[0-9A-F]{2}`)

func decoded(s string) string {
	if v, err := url.PathUnescape(s); err == nil {
		s = v
	}
	s = html.UnescapeString(s)
	for strings.Contains(s, `\`) {
		var v string
		if json.Unmarshal([]byte(`"`+s+`"`), &v) != nil || v == s {
			break
		}
		s = v
	}
	return s
}

func (h *hider) group() {
	add := func(raw string, c *credential) {
		if h.ids[raw] == nil {
			h.ids[raw] = &spelling{of: c, id: len(h.spellings)}
			h.spellings = append(h.spellings, raw)
		}
	}
	for _, exact := range []bool{true, false} {
		var fresh []string
		for _, f := range h.found {
			if f.exact != exact || h.ids[f.raw] != nil {
				continue
			}
			c, plain := &credential{kind: f.kind}, f.raw
			if !exact {
				plain = decoded(f.raw)
				if known := h.ids[plain]; known != nil {
					c = known.of
				}
			}
			add(f.raw, c)
			add(plain, c)
			fresh = append(fresh, plain)
		}
		for _, raw := range fresh {
			for _, encode := range encodings {
				add(encode(raw), h.ids[raw].of)
			}
		}
	}
	h.elsewhere = map[string]bool{}
	for _, raw := range h.spellings {
		if strings.ContainsAny(raw, unquotedEnd+trailing+"/@") {
			h.awkward = append(h.awkward, raw)
		}
		if distinctive(raw) {
			h.elsewhere[raw] = true
			h.lengths = append(h.lengths, len(raw))
		}
	}
	slices.Sort(h.lengths)
	h.lengths = slices.Compact(h.lengths)
	slices.Reverse(h.lengths)
}

func (h *hider) replace(path []string, inList bool, s string) string {
	spans := inValue(path, inList, s)
	for i, sp := range spans {
		for _, raw := range h.awkward {
			if sp.value == "" && len(raw) > spans[i].end-sp.start && strings.HasPrefix(s[sp.start:], raw) && endsWhole(s, sp.start+len(raw)) {
				spans[i].end = sp.start + len(raw)
			}
		}
	}
	for i := 0; len(h.lengths) > 0 && i < len(s); i++ {
		if !startsWhole(s, i) {
			continue
		}
		for _, n := range h.lengths {
			if i+n <= len(s) && h.elsewhere[s[i:i+n]] && endsWhole(s, i+n) {
				spans = append(spans, span{start: i, end: i + n, kind: h.ids[s[i:i+n]].of.kind})
				break
			}
		}
	}
	if len(spans) == 0 {
		return s
	}
	var out strings.Builder
	at := 0
	for _, sp := range clean(s, spans) {
		raw := sp.raw(s)
		if h.ids[raw] == nil {
			h.ids[raw] = &spelling{of: &credential{kind: sp.kind}, id: len(h.spellings)}
			h.spellings = append(h.spellings, raw)
		}
		out.WriteString(s[at:sp.start])
		fmt.Fprintf(&out, "\uE000%s %d\uE001", h.ids[raw].of.kind, h.ids[raw].id)
		at = sp.end
	}
	out.WriteString(s[at:])
	return out.String()
}

func (h *hider) label(out string) string {
	taken := map[string]bool{}
	for _, m := range anyLabel.FindAllStringSubmatch(strings.ReplaceAll(out, `\`, ""), -1) {
		taken[m[1]] = true
	}
	last := map[string]int{}
	return mark.ReplaceAllStringFunc(out, func(m string) string {
		var id int
		var kind string
		fmt.Sscanf(strings.Trim(m, "\uE000\uE001"), "%s %d", &kind, &id)
		if id >= len(h.spellings) {
			return m
		}
		raw := h.spellings[id]
		c := h.ids[raw].of
		if c.number == 0 {
			for c.number = last[c.kind] + 1; taken[fmt.Sprint(c.kind, " ", c.number)]; {
				c.number++
			}
			last[c.kind] = c.number
		}
		n := slices.Index(c.seen, raw)
		if n < 0 {
			n, c.seen = len(c.seen), append(c.seen, raw)
		}
		if n == 0 {
			return fmt.Sprintf("[%s %d]", c.kind, c.number)
		}
		return fmt.Sprintf("[%s %d, spelling %d]", c.kind, c.number, n+1)
	})
}

func Cut(s string, limit int, characters bool) string {
	keep, size, marks := -1, 0, mark.FindAllStringIndex(s, -1)
	for i := 0; i < len(s); {
		if len(marks) > 0 && marks[0][0] == i {
			i = marks[0][1]
			marks = marks[1:]
			continue
		}
		if size == limit-3 {
			keep = i
		}
		n := 1
		if characters {
			_, n = utf8.DecodeRuneInString(s[i:])
		}
		i += n
		if size++; size > limit {
			return s[:keep] + "..."
		}
	}
	return s
}

var localFields = map[string]bool{"dir": true, "code_dir": true, "fork": true, "forks": true, "snapshot": true}

type visit func(path []string, inList bool, s string) string

func (h *hider) walk(v reflect.Value, f visit) reflect.Value {
	return (&walker{f, map[pointer]reflect.Value{}}).copy(v, nil, false)
}

type walker struct {
	visit visit
	done  map[pointer]reflect.Value
}

type omitting interface{ WithMarkers() any }

func LeftOut(bytes, sha256 any) string {
	return fmt.Sprintf("<omitted: %v bytes, sha256 %v>", bytes, sha256)
}

func withMarkers(path []string, field map[string]any) map[string]any {
	omitted, _ := field["omitted"].(map[string]any)
	name, _ := field["path"].(string)
	if omitted == nil || kindOf(append(slices.Clip(path), splitName(name)...), false) == "" {
		return field
	}
	field = maps.Clone(field)
	delete(field, "omitted")
	for _, side := range []string{"a", "b"} {
		if v, ok := omitted[side].(map[string]any); ok {
			field[side] = LeftOut(v["bytes"], v["sha256"])
		}
	}
	return field
}

type pointer struct {
	of reflect.Type
	at uintptr
}

var plainString = reflect.TypeFor[string]()

func (w *walker) copy(v reflect.Value, path []string, inList bool) reflect.Value {
	out := reflect.New(v.Type()).Elem()
	out.Set(v)
	switch v.Kind() {
	case reflect.String:
		if v.Type() == plainString {
			out.SetString(w.visit(path, inList, v.String()))
		}
	case reflect.Pointer:
		if v.IsNil() {
			break
		}
		at := pointer{v.Type(), v.Pointer()}
		if seen, ok := w.done[at]; ok {
			return seen
		}
		p := reflect.New(v.Type().Elem())
		w.done[at] = p
		p.Elem().Set(w.copy(v.Elem(), path, inList))
		return p
	case reflect.Interface:
		if !v.IsNil() {
			out.Set(w.copy(v.Elem(), path, inList))
		}
	case reflect.Slice:
		if v.IsNil() {
			break
		}
		out.Set(reflect.MakeSlice(v.Type(), v.Len(), v.Len()))
		for i := range v.Len() {
			out.Index(i).Set(w.copy(v.Index(i), path, true))
		}
	case reflect.Map:
		if v.IsNil() || v.Type().Key().Kind() != reflect.String {
			break
		}
		if field, ok := v.Interface().(map[string]any); ok {
			v = reflect.ValueOf(withMarkers(path, field))
		}
		keys := v.MapKeys()
		slices.SortFunc(keys, func(a, b reflect.Value) int { return strings.Compare(a.String(), b.String()) })
		at := func(name string) reflect.Value { return v.MapIndex(reflect.ValueOf(name).Convert(v.Type().Key())) }
		out.Set(reflect.MakeMapWithSize(v.Type(), v.Len()))
		file := isFile(at("a")) || isFile(at("b"))
		sibling := func(name string) (string, bool) {
			if file && name == "path" {
				return "", false
			}
			return stringIn(at(name))
		}
		for _, k := range keys {
			child := w.copy(v.MapIndex(k), childPath(path, k.String(), sibling), false)
			key := reflect.ValueOf(w.visit(nil, false, k.String())).Convert(k.Type())
			out.SetMapIndex(key, child)
		}
	case reflect.Struct:
		if f, ok := v.Interface().(omitting); ok {
			if name, _ := stringIn(v.FieldByName("Path")); kindOf(append(slices.Clip(path), splitName(name)...), false) != "" {
				v = reflect.ValueOf(f.WithMarkers())
				out.Set(v)
			}
		}
		t := v.Type()
		file := isFile(v.FieldByName("A")) || isFile(v.FieldByName("B"))
		sibling := func(name string) (string, bool) {
			if file && name == "path" {
				return "", false
			}
			for i := range t.NumField() {
				if t.Field(i).IsExported() && fieldName(t.Field(i)) == name {
					return stringIn(v.Field(i))
				}
			}
			return "", false
		}
		for i := range t.NumField() {
			field := t.Field(i)
			switch name := fieldName(field); {
			case !field.IsExported() || localFields[name]:
			case field.Anonymous:
				out.Field(i).Set(w.copy(v.Field(i), path, false))
			default:
				out.Field(i).Set(w.copy(v.Field(i), childPath(path, name, sibling), false))
			}
		}
	}
	return out
}

func isFile(v reflect.Value) bool {
	for v.IsValid() && (v.Kind() == reflect.Interface || v.Kind() == reflect.Pointer) {
		v = v.Elem()
	}
	switch {
	case !v.IsValid():
	case v.Kind() == reflect.Struct:
		return v.FieldByName("SHA256").IsValid()
	case v.Kind() == reflect.Map && v.Type().Key() == plainString:
		return v.MapIndex(reflect.ValueOf("sha256")).IsValid()
	}
	return false
}

func stringIn(v reflect.Value) (string, bool) {
	if v.IsValid() && v.Kind() == reflect.Interface {
		v = v.Elem()
	}
	if !v.IsValid() || v.Kind() != reflect.String {
		return "", false
	}
	return v.String(), true
}

func fieldName(f reflect.StructField) string {
	if tag, _, _ := strings.Cut(f.Tag.Get("json"), ","); tag != "" && tag != "-" {
		return tag
	}
	return strings.ToLower(f.Name)
}

func childPath(path []string, name string, sibling func(string) (string, bool)) []string {
	path = slices.Clip(path)
	if table, ok := sibling("table"); ok {
		path = append(path, table)
	}
	switch name {
	case "a", "b", "text":
		if column, ok := sibling("column"); ok && name != "text" {
			return append(path, column)
		}
		_, call := sibling("method")
		if field, ok := sibling("path"); ok && !call {
			for _, part := range splitName(field) {
				if !passThrough[part] {
					path = append(path, part)
				}
			}
			return path
		}
	case "value":
		for _, key := range []string{"name", "key"} {
			if n, ok := sibling(key); ok {
				return append(path, n)
			}
		}
	}
	if passThrough[name] {
		return path
	}
	return append(path, name)
}
