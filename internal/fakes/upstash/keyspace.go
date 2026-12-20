package upstash

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	typeString = "string"
	typeHash   = "hash"
	typeList   = "list"
	typeSet    = "set"
	typeZSet   = "zset"
)

type entry struct {
	typ      string
	str      string
	hash     *orderedHash
	listData []string
	listHead int
	set      map[string]struct{}
	zset     map[string]float64
	zorder   []zmember
	expireAt int64
}

func (e *entry) list() []string { return e.listData[e.listHead:] }

func (e *entry) pushLeft(values ...string) {
	if e.listHead < len(values) {
		list := e.list()
		e.listHead = max(len(list), len(values))
		e.listData = make([]string, e.listHead+len(list))
		copy(e.listData[e.listHead:], list)
	}
	for _, v := range values {
		e.listHead--
		e.listData[e.listHead] = v
	}
}

func (e *entry) pop(left bool) string {
	i := len(e.listData) - 1
	if left {
		i = e.listHead
	}
	v := e.listData[i]
	e.listData[i] = ""
	if left {
		e.listData = e.listData[1:]
	} else {
		e.listData = e.listData[:i]
	}
	return v
}

type orderedHash struct {
	keys   []string
	values map[string]string
}

func newHash() *orderedHash { return &orderedHash{values: map[string]string{}} }

func (h *orderedHash) get(f string) (string, bool) { v, ok := h.values[f]; return v, ok }

func (h *orderedHash) set(f, v string) bool {
	_, ok := h.values[f]
	if !ok {
		h.keys = append(h.keys, f)
	}
	h.values[f] = v
	return !ok
}

func (h *orderedHash) del(f string) bool {
	if _, ok := h.values[f]; !ok {
		return false
	}
	delete(h.values, f)
	h.keys = slices.DeleteFunc(h.keys, func(k string) bool { return k == f })
	return true
}

func (h *orderedHash) len() int { return len(h.keys) }

type database struct {
	keys    map[string]*entry
	scripts map[string]bool
}

func newDatabase() *database {
	return &database{keys: map[string]*entry{}, scripts: map[string]bool{}}
}

func (d *database) lookup(key string, now int64) *entry {
	e := d.keys[key]
	if e != nil && e.expireAt != 0 && e.expireAt <= now {
		delete(d.keys, key)
		return nil
	}
	return e
}

func (d *database) sortedKeys(now int64) []string {
	out := make([]string, 0, len(d.keys))
	for k := range d.keys {
		if d.lookup(k, now) != nil {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out
}

func (e *entry) empty() bool {
	switch e.typ {
	case typeHash:
		return e.hash.len() == 0
	case typeList:
		return len(e.list()) == 0
	case typeSet:
		return len(e.set) == 0
	case typeZSet:
		return len(e.zset) == 0
	}
	return false
}

type zmember struct {
	member string
	score  float64
}

func (e *entry) setScore(member string, score float64) {
	e.zset[member] = score
	e.zorder = nil
}

func (e *entry) removeMember(member string) {
	delete(e.zset, member)
	e.zorder = nil
}

func compareMembers(a, b zmember) int {
	if a.score < b.score {
		return -1
	}
	if a.score > b.score {
		return 1
	}
	return strings.Compare(a.member, b.member)
}

func (e *entry) sortedZ() []zmember {
	if e.zorder != nil {
		return e.zorder
	}
	out := make([]zmember, 0, len(e.zset))
	for m, s := range e.zset {
		out = append(out, zmember{m, s})
	}
	slices.SortFunc(out, compareMembers)
	e.zorder = out
	return out
}

func (e *entry) sortedSet() []string {
	out := make([]string, 0, len(e.set))
	for m := range e.set {
		out = append(out, m)
	}
	slices.Sort(out)
	return out
}

func formatScore(f float64) string {
	switch {
	case math.IsInf(f, 1):
		return "inf"
	case math.IsInf(f, -1):
		return "-inf"
	case f == math.Trunc(f) && math.Abs(f) < 1e17:
		return strconv.FormatInt(int64(f), 10)
	}
	return strconv.FormatFloat(f, 'g', -1, 64)
}

type bstr string

func (b bstr) MarshalJSON() ([]byte, error) {
	if utf8.ValidString(string(b)) {
		return json.Marshal(string(b))
	}
	return json.Marshal(map[string]string{"base64": base64.StdEncoding.EncodeToString([]byte(b))})
}

func (b *bstr) UnmarshalJSON(data []byte) error {
	var s string
	if err := json.Unmarshal(data, &s); err == nil {
		*b = bstr(s)
		return nil
	}
	var o struct {
		Base64 string `json:"base64"`
	}
	if err := json.Unmarshal(data, &o); err != nil {
		return err
	}
	raw, err := base64.StdEncoding.DecodeString(o.Base64)
	if err != nil {
		return err
	}
	*b = bstr(raw)
	return nil
}

type savedKey struct {
	Key      bstr      `json:"key"`
	Type     string    `json:"type"`
	Value    *bstr     `json:"value,omitempty"`
	Fields   [][2]bstr `json:"fields,omitempty"`
	Items    []bstr    `json:"items,omitempty"`
	Members  [][2]bstr `json:"members,omitempty"`
	ExpireAt int64     `json:"expire_at_ms,omitempty"`
}

func saveDatabase(d *database, now int64) []savedKey {
	out := []savedKey{}
	for _, k := range d.sortedKeys(now) {
		e := d.keys[k]
		s := savedKey{Key: bstr(k), Type: e.typ, ExpireAt: e.expireAt}
		switch e.typ {
		case typeString:
			v := bstr(e.str)
			s.Value = &v
		case typeHash:
			for _, f := range e.hash.keys {
				s.Fields = append(s.Fields, [2]bstr{bstr(f), bstr(e.hash.values[f])})
			}
		case typeList:
			s.Items = make([]bstr, len(e.list()))
			for i, v := range e.list() {
				s.Items[i] = bstr(v)
			}
		case typeSet:
			for _, v := range e.sortedSet() {
				s.Items = append(s.Items, bstr(v))
			}
		case typeZSet:
			for _, m := range e.sortedZ() {
				s.Members = append(s.Members, [2]bstr{bstr(m.member), bstr(formatScore(m.score))})
			}
		}
		out = append(out, s)
	}
	return out
}

func loadDatabase(keys []savedKey) (*database, error) {
	d := newDatabase()
	for _, s := range keys {
		e := &entry{typ: s.Type, expireAt: s.ExpireAt}
		switch s.Type {
		case typeString:
			if s.Value != nil {
				e.str = string(*s.Value)
			}
		case typeHash:
			e.hash = newHash()
			for _, f := range s.Fields {
				e.hash.set(string(f[0]), string(f[1]))
			}
		case typeList:
			e.listData = make([]string, len(s.Items))
			for i, v := range s.Items {
				e.listData[i] = string(v)
			}
		case typeSet:
			e.set = map[string]struct{}{}
			for _, v := range s.Items {
				e.set[string(v)] = struct{}{}
			}
		case typeZSet:
			e.zset = map[string]float64{}
			for _, m := range s.Members {
				score, ok := parseScore(string(m[1]))
				if !ok {
					return nil, fmt.Errorf("upstash fake state: key %q: score %q", s.Key, m[1])
				}
				e.zset[string(m[0])] = score
			}
		default:
			return nil, fmt.Errorf("upstash fake state: key %q has type %q", s.Key, s.Type)
		}
		d.keys[string(s.Key)] = e
	}
	return d, nil
}

func parseScore(s string) (float64, bool) {
	switch strings.ToLower(s) {
	case "inf", "+inf":
		return math.Inf(1), true
	case "-inf":
		return math.Inf(-1), true
	}
	if s == "" || strings.TrimSpace(s) != s {
		return 0, false
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(f) {
		return 0, false
	}
	return f, true
}

func b64enc(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
