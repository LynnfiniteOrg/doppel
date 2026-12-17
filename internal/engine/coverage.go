package engine

import (
	"cmp"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/LynnfiniteOrg/doppel/internal/diff"
	"github.com/LynnfiniteOrg/doppel/internal/record"
	"github.com/LynnfiniteOrg/doppel/internal/state"
)

type Coverage struct {
	Incomplete      bool               `json:"incomplete,omitempty"`
	Endpoints       []EndpointCoverage `json:"endpoints"`
	Tables          []TableCoverage    `json:"tables"`
	UntouchedTables []string           `json:"untouched_tables"`
	TablesObserved  bool               `json:"tables_observed"`
	Fakes           []FakeCoverage     `json:"fakes"`
	UnusedFakes     []string           `json:"unused_fakes"`
}

type EndpointCoverage struct {
	Method   string `json:"method"`
	Path     string `json:"path"`
	Count    int    `json:"count"`
	Statuses []int  `json:"statuses"`
}

type TableCoverage struct {
	Name    string `json:"name"`
	Inserts int    `json:"inserts"`
	Updates int    `json:"updates"`
	Deletes int    `json:"deletes"`
}

type FakeCoverage struct {
	Name       string   `json:"name"`
	Requests   int      `json:"requests"`
	Webhooks   int      `json:"webhooks"`
	Operations []string `json:"operations"`
}

func (c *Coverage) Empty() bool {
	if c == nil {
		return true
	}
	return !c.Incomplete && len(c.Endpoints) == 0 && len(c.Tables) == 0 && len(c.UntouchedTables) == 0 && len(c.Fakes) == 0 && len(c.UnusedFakes) == 0 && c.TablesObserved
}

var (
	versionSegPattern = regexp.MustCompile(`(?i)^v[0-9]+(?:(?:alpha|beta|rc)[0-9]*)?$`)
	isoDatePattern    = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}$`)
	uuidSegPattern    = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	hexIDPattern      = regexp.MustCompile(`^[0-9a-fA-F]{16,}$`)
	prefixedIDPattern = regexp.MustCompile(`^(?:[a-z]{1,6}_[A-Za-z0-9]{6,}|[A-Z]{2}[0-9a-fA-F]{16,})$`)
)

func sortedKeysNonNil[K cmp.Ordered](m map[K]bool) []K {
	if len(m) == 0 {
		return []K{}
	}
	return slices.Sorted(maps.Keys(m))
}

func BuildCoverage(calls []record.Call, configuredFakes []string, before, after []state.Table, callsOK, tablesObserved bool) *Coverage {
	cov, _ := coverageAndChanges(calls, configuredFakes, before, after, callsOK, tablesObserved)
	return cov
}

func coverageAndChanges(calls []record.Call, configuredFakes []string, before, after []state.Table, callsOK, tablesObserved bool) (*Coverage, diff.Changes) {
	cov := &Coverage{
		Incomplete:      !callsOK,
		Endpoints:       []EndpointCoverage{},
		Tables:          []TableCoverage{},
		UntouchedTables: []string{},
		TablesObserved:  tablesObserved,
		Fakes:           []FakeCoverage{},
		UnusedFakes:     []string{},
	}
	type epKey struct{ method, path string }
	type epAcc struct {
		count    int
		statuses map[int]bool
	}
	epMap := map[epKey]*epAcc{}
	type fakeAcc struct {
		requests int
		webhooks int
		ops      map[string]bool
	}
	fakeMap := map[string]*fakeAcc{}
	seenIDs := map[string]bool{}

	if callsOK {
		for _, c := range calls {
			collectSeenIDs(c.Response, seenIDs)
		}
		for _, c := range calls {
			switch {
			case c.Service == "app" && c.Kind == record.Response:
				norm := normalizeCoverageCallPath(c, seenIDs)
				k := epKey{c.Method, norm}
				acc := epMap[k]
				if acc == nil {
					acc = &epAcc{statuses: map[int]bool{}}
					epMap[k] = acc
				}
				acc.count++
				acc.statuses[c.Status] = true
			case c.Service != "" && c.Service != "app" && c.Service != "blocked":
				acc := fakeMap[c.Service]
				if acc == nil {
					acc = &fakeAcc{ops: map[string]bool{}}
					fakeMap[c.Service] = acc
				}
				norm := normalizeCoverageCallPath(c, seenIDs)
				op := strings.TrimSpace(c.Method + " " + norm)
				if c.Kind == record.Webhook {
					acc.webhooks++
					op = strings.TrimSpace("webhook " + op)
				} else {
					acc.requests++
				}
				if op != "" {
					acc.ops[op] = true
				}
			}
		}
	}

	for k, acc := range epMap {
		cov.Endpoints = append(cov.Endpoints, EndpointCoverage{
			Method:   k.method,
			Path:     k.path,
			Count:    acc.count,
			Statuses: sortedKeysNonNil(acc.statuses),
		})
	}
	slices.SortFunc(cov.Endpoints, func(a, b EndpointCoverage) int {
		return cmp.Or(cmp.Compare(a.Path, b.Path), cmp.Compare(a.Method, b.Method))
	})

	for name, acc := range fakeMap {
		cov.Fakes = append(cov.Fakes, FakeCoverage{
			Name:       name,
			Requests:   acc.requests,
			Webhooks:   acc.webhooks,
			Operations: sortedKeysNonNil(acc.ops),
		})
	}
	sort.Slice(cov.Fakes, func(i, j int) bool {
		return cov.Fakes[i].Name < cov.Fakes[j].Name
	})

	if callsOK {
		unusedSeen := map[string]bool{}
		for _, name := range configuredFakes {
			if fakeMap[name] == nil && !unusedSeen[name] {
				unusedSeen[name] = true
				cov.UnusedFakes = append(cov.UnusedFakes, name)
			}
		}
		sort.Strings(cov.UnusedFakes)
	}

	var changes diff.Changes
	if tablesObserved {
		known := map[string]bool{}
		for _, t := range before {
			known[t.Name] = true
		}
		for _, t := range after {
			known[t.Name] = true
		}
		changes = diff.Compute(before, after)
		touched := map[string]bool{}
		for _, name := range slices.Sorted(maps.Keys(changes)) {
			tc := changes[name]
			if tc == nil || len(tc.Changes) == 0 {
				continue
			}
			var ins, upd, del int
			for _, ch := range tc.Changes {
				switch ch.Kind {
				case "insert":
					ins++
				case "update":
					upd++
				case "delete":
					del++
				}
			}
			if ins+upd+del > 0 {
				touched[name] = true
				cov.Tables = append(cov.Tables, TableCoverage{
					Name:    name,
					Inserts: ins,
					Updates: upd,
					Deletes: del,
				})
			}
		}
		for _, name := range slices.Sorted(maps.Keys(known)) {
			if !touched[name] {
				cov.UntouchedTables = append(cov.UntouchedTables, name)
			}
		}
	}

	return cov, changes
}

func MergeCoverage(list ...*Coverage) *Coverage {
	hasAny := false
	for _, c := range list {
		if c != nil {
			hasAny = true
			break
		}
	}
	if !hasAny {
		return nil
	}
	out := &Coverage{
		Endpoints:       []EndpointCoverage{},
		Tables:          []TableCoverage{},
		UntouchedTables: []string{},
		TablesObserved:  true,
		Fakes:           []FakeCoverage{},
		UnusedFakes:     []string{},
	}
	type epKey struct{ method, path string }
	type epAcc struct {
		count    int
		statuses map[int]bool
	}
	epMap := map[epKey]*epAcc{}
	tableMap := map[string]TableCoverage{}
	untouchedSet := map[string]bool{}
	type fakeAcc struct {
		requests int
		webhooks int
		ops      map[string]bool
	}
	fakeMap := map[string]*fakeAcc{}
	unusedSet := map[string]bool{}

	for _, c := range list {
		if c == nil {
			out.Incomplete = true
			out.TablesObserved = false
			continue
		}
		if c.Incomplete {
			out.Incomplete = true
		}
		if !c.TablesObserved {
			out.TablesObserved = false
		}
		for _, ep := range c.Endpoints {
			k := epKey{ep.Method, ep.Path}
			acc := epMap[k]
			if acc == nil {
				acc = &epAcc{statuses: map[int]bool{}}
				epMap[k] = acc
			}
			acc.count += ep.Count
			for _, st := range ep.Statuses {
				acc.statuses[st] = true
			}
		}
		for _, t := range c.Tables {
			prev := tableMap[t.Name]
			prev.Name = t.Name
			prev.Inserts += t.Inserts
			prev.Updates += t.Updates
			prev.Deletes += t.Deletes
			tableMap[t.Name] = prev
		}
		for _, t := range c.UntouchedTables {
			untouchedSet[t] = true
		}
		for _, f := range c.Fakes {
			acc := fakeMap[f.Name]
			if acc == nil {
				acc = &fakeAcc{ops: map[string]bool{}}
				fakeMap[f.Name] = acc
			}
			acc.requests += f.Requests
			acc.webhooks += f.Webhooks
			for _, op := range f.Operations {
				acc.ops[op] = true
			}
		}
		for _, f := range c.UnusedFakes {
			unusedSet[f] = true
		}
	}

	for k, acc := range epMap {
		out.Endpoints = append(out.Endpoints, EndpointCoverage{
			Method:   k.method,
			Path:     k.path,
			Count:    acc.count,
			Statuses: sortedKeysNonNil(acc.statuses),
		})
	}
	slices.SortFunc(out.Endpoints, func(a, b EndpointCoverage) int {
		return cmp.Or(cmp.Compare(a.Path, b.Path), cmp.Compare(a.Method, b.Method))
	})

	if out.TablesObserved {
		for _, name := range slices.Sorted(maps.Keys(tableMap)) {
			out.Tables = append(out.Tables, tableMap[name])
			delete(untouchedSet, name)
		}
		out.UntouchedTables = sortedKeysNonNil(untouchedSet)
	}

	for _, name := range slices.Sorted(maps.Keys(fakeMap)) {
		acc := fakeMap[name]
		out.Fakes = append(out.Fakes, FakeCoverage{
			Name:       name,
			Requests:   acc.requests,
			Webhooks:   acc.webhooks,
			Operations: sortedKeysNonNil(acc.ops),
		})
		delete(unusedSet, name)
	}
	if !out.Incomplete {
		out.UnusedFakes = sortedKeysNonNil(unusedSet)
	}

	return out
}

func collectSeenIDs(v any, seen map[string]bool) {
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			if s, ok := val.(string); ok && isIDKey(k) {
				if looksLikeDynamicID(s) && !isStaticToken(s) {
					seen[s] = true
				}
			}
			collectSeenIDs(val, seen)
		}
	case []any:
		for _, item := range x {
			collectSeenIDs(item, seen)
		}
	}
}

func looksLikeDynamicID(s string) bool {
	if len(s) < 1 || strings.Contains(s, "/") || strings.ContainsAny(s, " \t\r\n") {
		return false
	}
	if uuidSegPattern.MatchString(s) || isAllDigits(s) || hexIDPattern.MatchString(s) {
		return true
	}
	digits := 0
	for i := 0; i < len(s); i++ {
		if s[i] >= '0' && s[i] <= '9' {
			digits++
		}
	}
	if len(s) >= 6 && strings.ContainsAny(s, "_-") {
		return true
	}
	if len(s) >= 8 && digits >= 1 {
		return true
	}
	return len(s) >= 16
}

func isStaticToken(s string) bool {
	switch strings.ToLower(s) {
	case "oauth", "oauth2", "base32", "base64", "sha1", "sha256", "sha512", "md5", "utf8", "http2", "tls12", "tls13", "x509", "ed25519", "ipv4", "ipv6", "win32", "win64", "amd64", "arm64", "arm32":
		return true
	}
	return versionSegPattern.MatchString(s)
}

func isIDKey(k string) bool {
	return k == "id" || k == "sid" || k == "token" || strings.HasSuffix(k, "_id") || strings.HasSuffix(k, "Id") || strings.HasSuffix(k, "_sid") || strings.HasSuffix(k, "_token")
}

func normalizeCoverageCallPath(c record.Call, seenIDs map[string]bool) string {
	if c.Traffic != nil {
		if c.Traffic.NormalizedPath != "" {
			return normalizeSegments(strings.Split(c.Traffic.NormalizedPath, "/"), true, seenIDs)
		}
		if c.Traffic.Path != "" {
			return normalizeSegments(strings.Split(c.Traffic.Path, "/"), true, seenIDs)
		}
	}
	return normalizeCoveragePath(c.Path, seenIDs)
}

func normalizeCoveragePath(raw string, seenIDs map[string]bool) string {
	if raw == "" {
		return ""
	}
	if q := strings.IndexByte(raw, '?'); q >= 0 {
		raw = raw[:q]
	}
	return normalizeSegments(strings.Split(raw, "/"), false, seenIDs)
}

func normalizeSegments(segs []string, unescape bool, seenIDs map[string]bool) string {
	for i, rawSeg := range segs {
		if rawSeg == "" {
			continue
		}
		seg := rawSeg
		if unescape {
			if dec, err := url.PathUnescape(rawSeg); err == nil {
				seg = dec
			}
		}
		if versionSegPattern.MatchString(seg) || isoDatePattern.MatchString(seg) || isStaticToken(seg) {
			if unescape {
				segs[i] = canonicalizePercentHex(rawSeg)
			}
			continue
		}
		if repl, ok := normalizeCoverageSegment(seg, i, seenIDs); ok {
			segs[i] = repl
			continue
		}
		if unescape {
			segs[i] = canonicalizePercentHex(rawSeg)
		}
	}
	return strings.Join(segs, "/")
}

func canonicalizePercentHex(s string) string {
	if !strings.ContainsRune(s, '%') {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) && isHexDigit(s[i+1]) && isHexDigit(s[i+2]) {
			if b.Len() == 0 {
				b.Grow(len(s))
				b.WriteString(s[:i])
			}
			b.WriteByte('%')
			b.WriteString(strings.ToUpper(s[i+1 : i+3]))
			i += 2
			continue
		}
		if b.Len() > 0 {
			b.WriteByte(s[i])
		}
	}
	if b.Len() == 0 {
		return s
	}
	return b.String()
}

func isHexDigit(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

func normalizeCoverageSegment(seg string, idx int, seenIDs map[string]bool) (string, bool) {
	if idx < 1 || strings.ContainsAny(seg, "/?#") {
		return "", false
	}
	if isAllDigits(seg) || uuidSegPattern.MatchString(seg) {
		return ":id", true
	}
	if idx >= 2 && (seenIDs[seg] || isOpaqueID(seg)) {
		return ":id", true
	}
	if dot := strings.LastIndexByte(seg, '.'); dot > 0 && dot < len(seg)-1 {
		ext := seg[dot+1:]
		if !isCoverageFileExt(ext) {
			return "", false
		}
		stem := seg[:dot]
		if isAllDigits(stem) || uuidSegPattern.MatchString(stem) {
			return ":id." + ext, true
		}
		if idx >= 2 && (seenIDs[stem] || isOpaqueID(stem)) {
			return ":id." + ext, true
		}
	}
	return "", false
}

func isCoverageFileExt(ext string) bool {
	if len(ext) == 0 || len(ext) > 16 {
		return false
	}
	hasAlpha := false
	for i := 0; i < len(ext); i++ {
		b := ext[i]
		switch {
		case (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z'):
			hasAlpha = true
		case b >= '0' && b <= '9':
		default:
			return false
		}
	}
	return hasAlpha
}

func isOpaqueID(s string) bool {
	if len(s) < 8 || isStaticToken(s) {
		return false
	}
	if hexIDPattern.MatchString(s) {
		return true
	}
	digits := 0
	letters := 0
	for i := 0; i < len(s); i++ {
		b := s[i]
		switch {
		case b >= '0' && b <= '9':
			digits++
		case (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z'):
			letters++
		case b == '_' || b == '-':
		default:
			return false
		}
	}
	if prefixedIDPattern.MatchString(s) && digits >= 1 {
		return true
	}
	return digits >= 3 && letters >= 1
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
