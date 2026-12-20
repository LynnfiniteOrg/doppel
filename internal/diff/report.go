package diff

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/LynnfiniteOrg/doppel/internal/fakes"
	"github.com/LynnfiniteOrg/doppel/internal/files"
	"github.com/LynnfiniteOrg/doppel/internal/inputs"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

type Side struct {
	Name             string
	Changes          Changes
	Setup            map[string]SetupSummary
	Calls            []record.Call
	Files, BaseFiles *files.Tree
}

type ForkCost struct {
	CloneMethod string `json:"clone_method,omitempty"`
	Pooled      bool   `json:"pooled,omitempty"`
	DiskBytes   int64  `json:"disk_bytes,omitempty"`
	DeltaBytes  int64  `json:"delta_bytes,omitempty"`
}

type ReportCost struct {
	A              *ForkCost `json:"a,omitempty"`
	B              *ForkCost `json:"b,omitempty"`
	Control        *ForkCost `json:"control,omitempty"`
	TotalDiskBytes int64     `json:"total_disk_bytes"`
	PeakDiskBytes  int64     `json:"peak_disk_bytes"`
}

type Report struct {
	Stale        inputs.Staleness   `json:"stale"`
	StaleInputs  []inputs.Change    `json:"stale_inputs,omitempty"`
	A            string             `json:"a"`
	B            string             `json:"b"`
	Control      string             `json:"control,omitempty"`
	Equal        bool               `json:"equal"`
	Setup        []SetupDiff        `json:"setup"`
	Database     []RowDiff          `json:"database"`
	Files        []FileDiff         `json:"files"`
	Calls        []ItemDiff         `json:"calls"`
	Emails       []ItemDiff         `json:"emails"`
	SMS          []ItemDiff         `json:"sms"`
	Responses    []ItemDiff         `json:"responses"`
	Blocked      []ItemDiff         `json:"blocked"`
	Noise        []string           `json:"noise"`
	Warnings     []string           `json:"warnings"`
	Expectations *ExpectationResult `json:"expectations,omitempty"`
	Cost         *ReportCost        `json:"cost,omitempty"`
	Summary      *Summary           `json:"summary,omitempty"`

	Extra map[string][]ItemDiff `json:"-"`

	matches []match
}

type match struct {
	x, y    *entry
	table   string
	section string
}

type RowDiff struct {
	Table      string         `json:"table"`
	Key        map[string]any `json:"key,omitempty"`
	A          *ChangeView    `json:"a"`
	B          *ChangeView    `json:"b"`
	Fields     []Field        `json:"fields,omitempty"`
	References []Field        `json:"references,omitempty"`
}

type ChangeView struct {
	Kind    string            `json:"kind"`
	Row     map[string]any    `json:"row,omitempty"`
	Columns map[string]FromTo `json:"columns,omitempty"`
}

type FromTo struct {
	From any `json:"from"`
	To   any `json:"to"`
}

type ItemDiff struct {
	Change string  `json:"change"`
	A      any     `json:"a,omitempty"`
	B      any     `json:"b,omitempty"`
	Fields []Field `json:"fields,omitempty"`
}

type Field struct {
	Path    string
	A       any
	B       any
	Text    string
	Omitted *Omitted
}

const noiseValue = "<noise>"

func Compare(a, b, control *Side) *Report {
	r := &Report{A: a.Name, B: b.Name, Setup: []SetupDiff{}, Database: []RowDiff{}, Files: []FileDiff{}, Calls: []ItemDiff{}, Emails: []ItemDiff{}, SMS: []ItemDiff{}, Responses: []ItemDiff{}, Blocked: []ItemDiff{}, Noise: []string{}, Warnings: []string{}}
	if control != nil {
		r.Control = control.Name
	}
	r.compareSetup(a, b)
	r.compareDatabase(a, b, control)
	r.compareFiles(a, b, control)
	if !slices.EqualFunc(a.Calls, b.Calls, identicalCall) || control != nil && !slices.EqualFunc(a.Calls, control.Calls, identicalCall) {
		r.compareCalls(a, b, control)
	}
	r.checkReferences()
	sort.Strings(r.Noise)
	r.Equal = len(r.Setup)+len(r.Database)+len(r.Files)+len(r.Calls)+len(r.Emails)+len(r.SMS)+r.extraCount()+len(r.Responses)+len(r.Blocked) == 0
	r.Summary = r.BuildSummary()
	return r
}

func identicalCall(a, b record.Call) bool {
	return a.Seq == b.Seq && a.Service == b.Service && a.Kind == b.Kind && a.Method == b.Method &&
		a.Host == b.Host && a.Path == b.Path && a.Status == b.Status && identicalObject(a.Headers, b.Headers) &&
		identicalValue(a.Query, b.Query) && identicalValue(a.Request, b.Request) && identicalValue(a.Response, b.Response)
}

func (r *Report) compareCalls(a, b, control *Side) {
	aSec, bSec := split(a.Calls), split(b.Calls)
	var cSec sections
	if control != nil {
		cSec = split(control.Calls)
	}
	r.Calls = r.compareItems("calls", aSec.calls, bSec.calls, cSec.calls, control != nil, callIdentity)
	r.Emails = r.compareItems("emails", aSec.emails, bSec.emails, cSec.emails, control != nil, emailIdentity)
	r.SMS = r.compareItems("sms", aSec.sms, bSec.sms, cSec.sms, control != nil, smsIdentity)
	for _, sec := range fakes.Sections() {
		items := r.compareSection(sec, aSec.extra[sec.Name], bSec.extra[sec.Name], cSec.extra[sec.Name], control != nil)
		if len(items) > 0 {
			if r.Extra == nil {
				r.Extra = map[string][]ItemDiff{}
			}
			r.Extra[sec.Name] = items
		}
	}
	r.Responses = r.compareItems("responses", aSec.responses, bSec.responses, cSec.responses, control != nil, callIdentity)
	r.Blocked = r.compareItems("blocked", aSec.blocked, bSec.blocked, cSec.blocked, control != nil, callIdentity)
}

func identicalChanges(a, b *TableChanges) bool {
	return a != nil && b != nil && slices.Equal(a.Key, b.Key) && maps.EqualFunc(a.Changes, b.Changes, func(x, y Change) bool {
		return x.Kind == y.Kind && identicalObject(x.Before, y.Before) && identicalObject(x.After, y.After)
	})
}

func (r *Report) compareDatabase(a, b, control *Side) {
	names := map[string]bool{}
	for n := range a.Changes {
		names[n] = true
	}
	for n := range b.Changes {
		names[n] = true
	}
	for _, name := range sortedKeys(names) {
		if control == nil && identicalChanges(a.Changes[name], b.Changes[name]) {
			continue
		}
		key := keyOf(a.Changes[name], b.Changes[name])
		ea, eb := rowEntries(a.Changes[name]), rowEntries(b.Changes[name])
		if control != nil {
			r.learn("table "+name, ea, rowEntries(control.Changes[name]), func(x, y *entry) bool { return true })
			r.noiseNames(func(_ *entry, leaf string) string {
				_, col, _ := strings.Cut(leaf, ".")
				return "database." + name + "." + col
			}, ea)
		}
		r.Database = append(r.Database, r.compareRows(name, key, ea, eb)...)
	}
}

func keyOf(tables ...*TableChanges) []string {
	for _, t := range tables {
		if t != nil {
			return t.Key
		}
	}
	return nil
}

func rowEntries(t *TableChanges) []*entry {
	if t == nil {
		return nil
	}
	keyCol := map[string]bool{}
	for _, k := range t.Key {
		keyCol[k] = true
	}
	var out []*entry
	for k, ch := range t.Changes {
		value := map[string]any{"kind": ch.Kind}
		if ch.Before != nil {
			value["before"] = map[string]any(ch.Before)
		}
		if ch.After != nil {
			value["after"] = map[string]any(ch.After)
		}
		e := newEntry(ch.Kind+"|"+k, ch.Kind, value)
		changed := changedColumns(ch)
		e.shape = ch.Kind + ":" + strings.Join(sortedKeys(changed), ",")
		e.learnable = func(partner *entry, leaf string) bool {
			top, rest, _ := strings.Cut(leaf, ".")
			col, _, _ := strings.Cut(rest, ".")
			switch {
			case keyCol[col]:
				return true
			case ch.Kind == "insert":
				return top == "after"
			case ch.Kind == "delete":
				return top == "before"
			default:
				pv, _ := partner.value["before"].(map[string]any)
				pa, _ := partner.value["after"].(map[string]any)
				return top == "after" && (changed[col] || canonical(pv[col]) != canonical(pa[col]))
			}
		}
		out = append(out, e)
	}
	return sortedEntries(out)
}

func changedColumns(ch Change) map[string]bool {
	out := map[string]bool{}
	for col, v := range ch.After {
		if canonical(ch.Before[col]) != canonical(v) {
			out[col] = true
		}
	}
	return out
}

func keyIsNoise(e *entry, key []string) bool {
	for leaf := range e.noise {
		_, rest, _ := strings.Cut(leaf, ".")
		col, _, _ := strings.Cut(rest, ".")
		for _, k := range key {
			if col == k {
				return true
			}
		}
	}
	return len(key) == 0 && len(e.noise) > 0
}

func (r *Report) compareRows(table string, key []string, a, b []*entry) []RowDiff {
	usedB := make([]bool, len(b))
	matchedA := make([]bool, len(a))
	index := newSameIndex(b)
	match := func(sameKey bool) {
		for i, x := range a {
			if matchedA[i] {
				continue
			}
			for _, j := range index.of(x) {
				y := b[j]
				if !usedB[j] && (x.key == y.key) == sameKey && x.group == y.group {
					usedB[j], matchedA[i] = true, true
					r.matches = append(r.matches, match{x: x, y: y, table: table})
					break
				}
			}
		}
	}
	match(true)
	match(false)
	var out []RowDiff
	pair := func(x, y *entry, keyed bool) RowDiff {
		d := RowDiff{Table: table}
		if keyed && len(key) > 0 {
			_, k, _ := strings.Cut(x.key, "|")
			d.Key = keyValues(key, k)
		}
		if x != nil {
			d.A = rowView(x, x, !keyed)
		}
		if y != nil {
			d.B = rowView(y, x, !keyed)
		}
		if x != nil && y != nil {
			d.Fields = reportedFields(x, y)
			d.A, d.B = omitRow(d.A, d.Fields, "a"), omitRow(d.B, d.Fields, "b")
		}
		return d
	}
	for i, x := range a {
		if matchedA[i] {
			continue
		}
		for j, y := range b {
			if !usedB[j] && x.key == y.key {
				usedB[j], matchedA[i] = true, true
				out = append(out, pair(x, y, true))
				break
			}
		}
	}
	for i, x := range a {
		if matchedA[i] || !keyIsNoise(x, key) {
			continue
		}
		best, bestScore := -1, -1.0
		for j, y := range b {
			if usedB[j] || x.group != y.group {
				continue
			}
			if s := score(x, y); best < 0 || compareScores(s, x, y, bestScore, x, b[best]) > 0 {
				best, bestScore = j, s
			}
		}
		if best >= 0 {
			usedB[best], matchedA[i] = true, true
			out = append(out, pair(x, b[best], false))
		}
	}
	for i, x := range a {
		if !matchedA[i] {
			d := pair(x, nil, !keyIsNoise(x, key))
			out = append(out, d)
		}
	}
	for j, y := range b {
		if !usedB[j] {
			d := RowDiff{Table: table, B: rowView(y, nil, len(key) == 0)}
			if len(key) > 0 {
				_, k, _ := strings.Cut(y.key, "|")
				d.Key = keyValues(key, k)
			}
			out = append(out, d)
		}
	}
	return out
}

func rowView(e, noiseFrom *entry, keyless bool) *ChangeView {
	ch := entryChange(e, e.value)
	v := view(ch)
	if noiseFrom != nil && len(noiseFrom.noise) > 0 {
		own := v.Columns
		ch = entryChange(e, mask(e.value, "", noiseFrom.noise).(map[string]any))
		v = view(ch)
		for col := range v.Columns {
			if _, ok := own[col]; !ok {
				delete(v.Columns, col)
			}
		}
	}
	if keyless && ch.Kind == "update" {
		v.Row = ch.After
	}
	return v
}

func entryChange(e *entry, value map[string]any) *Change {
	ch := &Change{Kind: e.group}
	if before, ok := value["before"].(map[string]any); ok {
		ch.Before = before
	}
	if after, ok := value["after"].(map[string]any); ok {
		ch.After = after
	}
	return ch
}

func keyValues(key []string, k string) map[string]any {
	if len(key) == 0 {
		return nil
	}
	var values []any
	if err := decodeJSON(k, &values); err != nil || len(values) != len(key) {
		return nil
	}
	out := make(map[string]any, len(key))
	for i, col := range key {
		out[col] = values[i]
	}
	return out
}

func view(ch *Change) *ChangeView {
	if ch == nil {
		return nil
	}
	v := &ChangeView{Kind: ch.Kind}
	switch ch.Kind {
	case "insert":
		v.Row = ch.After
	case "delete":
		v.Row = ch.Before
	default:
		v.Columns = map[string]FromTo{}
		for col, to := range ch.After {
			if from := ch.Before[col]; canonical(from) != canonical(to) {
				v.Columns[col] = FromTo{From: from, To: to}
			}
		}
		for col, from := range ch.Before {
			if _, ok := ch.After[col]; !ok {
				v.Columns[col] = FromTo{From: from, To: nil}
			}
		}
	}
	return v
}

type sections struct {
	calls, emails, sms, responses, blocked []map[string]any
	extra                                  map[string][]map[string]any
}

func split(calls []record.Call) sections {
	var s sections
	for _, c := range calls {
		item := map[string]any{"method": c.Method, "path": c.Path, "status": c.Status}
		for k, v := range map[string]any{"query": c.Query, "request": c.Request, "response": c.Response, "headers": c.Headers} {
			if v != nil {
				item[k] = v
			}
		}
		switch {
		case c.Service == "blocked":
			item["host"] = c.Host
			if c.Path == "" {
				delete(item, "path")
			}
			s.blocked = append(s.blocked, item)
		case c.Service == "app":
			s.responses = append(s.responses, item)
		default:
			section, items, ok := fakes.Entries(c)
			switch {
			case !ok:
				item["service"] = c.Service
				item["kind"] = c.Kind
				s.calls = append(s.calls, item)
			case section == "":
			case section == "emails":
				s.emails = append(s.emails, items...)
			case section == "sms":
				s.sms = append(s.sms, items...)
			default:
				if s.extra == nil {
					s.extra = map[string][]map[string]any{}
				}
				s.extra[section] = append(s.extra[section], items...)
			}
		}
	}
	return s
}

func callIdentity(item map[string]any) string {
	return fmt.Sprint(endpointKey(item), " ", item["path"])
}

func emailIdentity(item map[string]any) string {
	return canonical(item["to"])
}

func smsIdentity(item map[string]any) string {
	return canonical(item["To"])
}

var indexPattern = regexp.MustCompile(`\[\d+\]`)

func flatten(v any, prefix string, out map[string]any) {
	switch v := v.(type) {
	case map[string]any:
		if len(v) == 0 {
			out[prefix] = v
		}
		for k, child := range v {
			p := k
			if prefix != "" {
				p = prefix + "." + k
			}
			if prefix == "" && k == "path" {
				if s, ok := child.(string); ok {
					for i, seg := range strings.Split(s, "/") {
						out["path/"+strconv.Itoa(i)] = seg
					}
					continue
				}
			}
			flatten(child, p, out)
		}
	case []any:
		if len(v) == 0 {
			out[prefix] = v
		}
		for i, child := range v {
			flatten(child, prefix+"["+strconv.Itoa(i)+"]", out)
		}
	default:
		out[prefix] = v
	}
}

func generalize(path string) string { return indexPattern.ReplaceAllString(path, "[*]") }

func mask(v any, prefix string, noisy map[string]bool) any {
	switch v := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, child := range v {
			p := k
			if prefix != "" {
				p = prefix + "." + k
			}
			if prefix == "" && k == "path" {
				if s, ok := child.(string); ok {
					segs := strings.Split(s, "/")
					for i := range segs {
						if noisy["path/"+strconv.Itoa(i)] {
							segs[i] = noiseValue
						}
					}
					out[k] = strings.Join(segs, "/")
					continue
				}
			}
			out[k] = mask(child, p, noisy)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, child := range v {
			out[i] = mask(child, prefix+"["+strconv.Itoa(i)+"]", noisy)
		}
		return out
	default:
		if noisy[prefix] || noisy[generalize(prefix)] {
			return noiseValue
		}
		return v
	}
}

func endpointKey(item map[string]any) string {
	var parts []string
	for _, k := range []string{"service", "kind", "method", "host"} {
		if v, ok := item[k]; ok {
			parts = append(parts, fmt.Sprint(v))
		}
	}
	return strings.Join(parts, " ")
}

func WebhookEvent(request any) string {
	req, _ := request.(map[string]any)
	for _, f := range fakes.WebhookFields() {
		if v, ok := req[f.Field]; ok {
			return fmt.Sprint(v)
		}
	}
	return ""
}

func ruleKey(item map[string]any) string {
	key := endpointKey(item)
	if item["kind"] == "webhook" {
		key += " " + WebhookEvent(item["request"])
	}
	if _, ok := item["subject"]; ok {
		key += "to=" + canonical(item["to"]) + " subject=" + canonical(item["subject"])
	}
	if to, ok := item["To"]; ok {
		key += "sms to=" + canonical(to)
	}
	return key
}

func (r *Report) compareItems(section string, a, b, c []map[string]any, haveControl bool, identity func(map[string]any) string) []ItemDiff {
	return r.compareEntries(section, itemEntries, a, b, c, haveControl, identity)
}

func identicalValue(a, b any) bool {
	switch a := a.(type) {
	case nil, bool, int, string, json.Number:
		return a == b
	case map[string]any:
		b, ok := b.(map[string]any)
		return ok && identicalObject(a, b)
	case []any:
		b, ok := b.([]any)
		return ok && (a == nil) == (b == nil) && slices.EqualFunc(a, b, identicalValue)
	}
	return false
}

func identicalObject(a, b map[string]any) bool {
	return (a == nil) == (b == nil) && maps.EqualFunc(a, b, identicalValue)
}

func (r *Report) compareEntries(section string, entries func([]map[string]any) []*entry, a, b, c []map[string]any, haveControl bool, identity func(map[string]any) string) []ItemDiff {
	learnNoise := haveControl && !slices.EqualFunc(a, c, identicalObject)
	if !learnNoise {
		for len(a) > 0 && len(b) > 0 && identicalObject(a[0], b[0]) {
			a, b = a[1:], b[1:]
		}
		if len(a) == 0 && len(b) == 0 {
			return []ItemDiff{}
		}
	}
	ea, eb := entries(a), entries(b)
	if learnNoise {
		r.learn(section, ea, entries(c), pathsCompatible)
		r.noiseNames(func(e *entry, leaf string) string {
			if strings.HasPrefix(leaf, "path/") {
				leaf = "(path id)"
			}
			return section + ": " + itemWhere(e) + " " + leaf
		}, ea)
	}
	n, m := len(ea), len(eb)
	index := newSameIndex(eb)
	sameAs := make([][]int, n)
	var matchRows, matchCols int
	for i, x := range ea {
		js := index.of(x)
		sameAs[i] = js
		if len(js) > 0 {
			matchRows = i + 1
			matchCols = max(matchCols, js[len(js)-1]+1)
		}
	}
	same := func(i, j int) bool {
		k := sort.SearchInts(sameAs[i], j)
		return k < len(sameAs[i]) && sameAs[i][k] == j
	}
	down := make([]uint64, (matchRows*matchCols+63)/64)
	below, row := make([]int32, matchCols+1), make([]int32, matchCols+1)
	for i := matchRows - 1; i >= 0; i-- {
		row[matchCols] = 0
		k := len(sameAs[i]) - 1
		for j := matchCols - 1; j >= 0; j-- {
			isSame := k >= 0 && sameAs[i][k] == j
			if isSame {
				k--
				row[j] = below[j+1] + 1
			} else {
				row[j] = max(below[j], row[j+1])
			}
			if below[j] >= row[j+1] {
				pos := i*matchCols + j
				down[pos/64] |= 1 << (pos % 64)
			}
		}
		below, row = row, below
	}
	goesDown := func(i, j int) bool {
		pos := i*matchCols + j
		return i >= matchRows || j >= matchCols || down[pos/64]&(1<<(pos%64)) != 0
	}
	out := []ItemDiff{}
	var onlyA, onlyB []*entry
	shown := func(e, noiseFrom *entry) map[string]any {
		if noiseFrom == nil || len(noiseFrom.noise) == 0 {
			return e.value
		}
		return mask(e.value, "", noiseFrom.noise).(map[string]any)
	}
	flush := func() {
		used := make([]bool, len(onlyB))
		byIdentity := map[string]map[string][]int{}
		for _, x := range onlyA {
			sig := noiseSignature(x.noise)
			ids, ok := byIdentity[sig]
			if !ok {
				ids = map[string][]int{}
				for j, y := range onlyB {
					id := identity(shown(y, x))
					ids[id] = append(ids[id], j)
				}
				byIdentity[sig] = ids
			}
			id := identity(shown(x, x))
			queue := ids[id]
			for len(queue) > 0 && used[queue[0]] {
				queue = queue[1:]
			}
			if len(queue) > 0 {
				j := queue[0]
				used[j] = true
				queue = queue[1:]
				y := onlyB[j]
				fields := reportedFields(x, y)
				out = append(out, ItemDiff{Change: "changed", A: omitItem(shown(x, x), fields, "a"), B: omitItem(shown(y, x), fields, "b"), Fields: fields})
			} else {
				out = append(out, ItemDiff{Change: "only_in_a", A: shown(x, x)})
			}
			ids[id] = queue
		}
		for j, y := range onlyB {
			if !used[j] {
				out = append(out, ItemDiff{Change: "only_in_b", B: y.value})
			}
		}
		onlyA, onlyB = nil, nil
	}
	i, j := 0, 0
	for i < n || j < m {
		switch {
		case i < n && j < m && same(i, j):
			flush()
			r.matches = append(r.matches, match{x: ea[i], y: eb[j], section: section})
			i++
			j++
		case j >= m || (i < n && goesDown(i, j)):
			onlyA = append(onlyA, ea[i])
			i++
		default:
			onlyB = append(onlyB, eb[j])
			j++
		}
	}
	flush()
	return out
}

func itemEntries(items []map[string]any) []*entry {
	out := make([]*entry, len(items))
	for i, item := range items {
		path, _ := item["path"].(string)
		group := fmt.Sprintf("%s #%d", ruleKey(item), strings.Count(path, "/"))
		if _, isEmail := item["subject"]; isEmail {
			group = "email to=" + canonical(item["to"])
		}
		if to, isSMS := item["To"]; isSMS {
			group = "sms to=" + canonical(to)
		}
		out[i] = newEntry(ruleKey(item)+" "+path, group, item)
		out[i].shape = fmt.Sprint(item["status"])
	}
	markIds(out)
	return out
}

var idField = regexp.MustCompile(`(^|[._])(id|[A-Za-z]+_id|[a-z]+Id)$`)

func isIDField(leaf string) bool { return idField.MatchString(leaf) }

func resourceName(name string, named map[string]bool) string {
	if singular := strings.TrimSuffix(name, "s"); named[singular] {
		return singular
	}
	if strings.HasSuffix(name, "ies") {
		if singular := strings.TrimSuffix(name, "ies") + "y"; named[singular] {
			return singular
		}
	}
	return name
}

func integerScope(m match, leaf string, named map[string]bool) string {
	name := leaf[strings.LastIndex(leaf, ".")+1:]
	name = strings.TrimSuffix(strings.TrimSuffix(name, "_id"), "Id")
	if name == "id" {
		name = m.table
		if name == "" {
			fields := strings.Split(leaf, ".")
			if len(fields) > 2 {
				name = fields[len(fields)-2]
				if i := strings.Index(name, "["); i >= 0 {
					name = name[:i]
				}
			}
		}
		if name == "" {
			for _, seg := range m.x.path {
				if seg != "" && !allDigits(seg) {
					name = seg
				}
			}
		}
	}
	return "#" + resourceName(name, named) + ":"
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func (r *Report) checkReferences() {
	named := map[string]bool{}
	for _, m := range r.matches {
		for leaf := range m.x.noise {
			if !isIDField(leaf) {
				continue
			}
			fields := strings.Split(leaf, ".")
			name := fields[len(fields)-1]
			if name != "id" {
				named[strings.TrimSuffix(strings.TrimSuffix(name, "_id"), "Id")] = true
			} else if m.table == "" && len(fields) > 2 {
				name = fields[len(fields)-2]
				if i := strings.Index(name, "["); i >= 0 {
					name = name[:i]
				}
				named[name] = true
			}
		}
	}
	type ref struct {
		leaf   string
		av, bv string
	}
	refsOf := func(m match) []ref {
		var out []ref
		for _, leaf := range sortedKeys(m.x.noise) {
			av, bv := m.x.leaves[leaf], m.y.leaves[leaf]
			switch {
			case isRef(av) && isRef(bv) && av != bv:
				out = append(out, ref{leaf, av.(string), bv.(string)})
			case isIDField(leaf) && kindOf(av) == "number" && kindOf(bv) == "number" && canonical(av) != canonical(bv):
				out = append(out, ref{leaf, integerScope(m, leaf, named) + canonical(av), integerScope(m, leaf, named) + canonical(bv)})
			}
			if t := m.x.strNoise[leaf]; t != nil {
				as, _ := av.(string)
				bs, _ := bv.(string)
				ca, cb := t.captures(as), t.captures(bs)
				var scopes []string
				prefix := ""
				for _, p := range t.parts {
					if !p.gap {
						prefix = p.lit
						continue
					}
					segs := strings.Split(strings.TrimSuffix(prefix, "/"), "/")
					scope := ""
					if strings.HasSuffix(prefix, "/") && len(segs) > 0 {
						scope = "#" + resourceName(segs[len(segs)-1], named) + ":"
					}
					scopes = append(scopes, scope)
				}
				for k := range ca {
					if k < len(cb) && ca[k] != cb[k] {
						if allDigits(ca[k]) && allDigits(cb[k]) && scopes[k] != "" {
							out = append(out, ref{leaf, scopes[k] + ca[k], scopes[k] + cb[k]})
						} else if isRef(ca[k]) && isRef(cb[k]) {
							out = append(out, ref{leaf, ca[k], cb[k]})
						}
					}
				}
			}
		}
		return out
	}
	aToB := map[string]map[string]int{}
	bToA := map[string]map[string]int{}
	allRefs := make([][]ref, len(r.matches))
	for i, m := range r.matches {
		refs := refsOf(m)
		allRefs[i] = refs
		for _, rf := range refs {
			if aToB[rf.av] == nil {
				aToB[rf.av] = map[string]int{}
			}
			if bToA[rf.bv] == nil {
				bToA[rf.bv] = map[string]int{}
			}
			aToB[rf.av][rf.bv]++
			bToA[rf.bv][rf.av]++
		}
	}
	majority := func(counts map[string]int) string {
		best, n, tie := "", 0, false
		for v, c := range counts {
			switch {
			case c > n:
				best, n, tie = v, c, false
			case c == n:
				tie = true
			}
		}
		if tie {
			return ""
		}
		return best
	}
	for i, m := range r.matches {
		var bad []Field
		for _, rf := range allRefs[i] {
			if majority(aToB[rf.av]) != rf.bv || majority(bToA[rf.bv]) != rf.av {
				bad = append(bad, Field{Path: rf.leaf, A: rf.av, B: rf.bv})
			}
		}
		if len(bad) == 0 {
			continue
		}
		sort.SliceStable(bad, func(i, j int) bool { return bad[i].Path < bad[j].Path })
		switch m.section {
		case "":
			r.Database = append(r.Database, RowDiff{Table: m.table, A: rowView(m.x, nil, true), B: rowView(m.y, nil, true), References: bad})
		case "calls":
			r.Calls = append(r.Calls, ItemDiff{Change: "changed", A: m.x.value, B: m.y.value, Fields: bad})
		case "emails":
			r.Emails = append(r.Emails, ItemDiff{Change: "changed", A: m.x.value, B: m.y.value, Fields: bad})
		case "sms":
			r.SMS = append(r.SMS, ItemDiff{Change: "changed", A: m.x.value, B: m.y.value, Fields: bad})
		case "blocked":
			r.Blocked = append(r.Blocked, ItemDiff{Change: "changed", A: m.x.value, B: m.y.value, Fields: bad})
		case "responses":
			r.Responses = append(r.Responses, ItemDiff{Change: "changed", A: m.x.value, B: m.y.value, Fields: bad})
		default:
			if r.Extra == nil {
				r.Extra = map[string][]ItemDiff{}
			}
			r.Extra[m.section] = append(r.Extra[m.section], ItemDiff{Change: "changed", A: m.x.value, B: m.y.value, Fields: bad})
		}
	}
}
