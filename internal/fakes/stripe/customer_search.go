package stripe

import (
	"encoding/base64"
	"regexp"
	"strconv"
	"strings"
)

var searchClause = regexp.MustCompile(`^(-?)(created|email|name|phone|metadata\[(?:'(?:\\.|[^'\\])*'|"(?:\\.|[^"\\])*")\])(:|~|>=|<=|>|<)('(?:\\.|[^'\\])*'|"(?:\\.|[^"\\])*"|[A-Za-z0-9_.+-]+)`)

var searchJoin = regexp.MustCompile(`^(?i:(AND|OR))\s+`)

func searchError(query string) *apiError {
	return fail(400, "invalid_request_error", "", "query",
		"Invalid query: '"+query+"'. Check the query syntax at https://docs.stripe.com/search#search-query-language.")
}

func unquoteSearch(s string) (string, bool) {
	if len(s) < 2 || (s[0] != '\'' && s[0] != '"') {
		return s, false
	}
	s = s[1 : len(s)-1]
	var out strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
		}
		out.WriteByte(s[i])
	}
	return out.String(), true
}

func containsWords(value, query string) bool {
	have, want := strings.Fields(strings.ToLower(value)), strings.Fields(strings.ToLower(query))
	if len(want) == 0 {
		return false
	}
	for i := 0; i+len(want) <= len(have); i++ {
		match := true
		for j, w := range want {
			if have[i+j] != w {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

func searchClauseFilter(neg bool, field, op, raw string, query string) (filter, *apiError) {
	value, quoted := unquoteSearch(raw)
	isNull := !quoted && raw == "null"
	key := ""
	if strings.HasPrefix(field, "metadata[") {
		key, _ = unquoteSearch(field[len("metadata[") : len(field)-1])
		field = "metadata"
	}
	var n int64
	switch {
	case field == "created":
		var err error
		if n, err = strconv.ParseInt(value, 10, 64); err != nil || op == "~" {
			return nil, searchError(query)
		}
	case !quoted && !isNull:
		return nil, searchError(query)
	case op != ":" && op != "~":
		return nil, searchError(query)
	case op == "~" && (field == "metadata" || isNull || len([]rune(value)) < 3):
		return nil, searchError(query)
	}
	return func(c object) bool {
		actual, _ := c[field].(string)
		if field == "metadata" {
			actual, _ = mapParam(c, "metadata")[key].(string)
		}
		var matches bool
		switch {
		case field == "created":
			a := jsonInt(c["created"])
			switch op {
			case ":":
				matches = a == n
			case ">":
				matches = a > n
			case "<":
				matches = a < n
			case ">=":
				matches = a >= n
			case "<=":
				matches = a <= n
			}
		case isNull:
			matches = actual == ""
		case op == "~":
			matches = strings.Contains(strings.ToLower(actual), strings.ToLower(value))
		case field == "metadata":
			matches = actual != "" && strings.EqualFold(actual, value)
		default:
			matches = containsWords(actual, value)
		}
		return matches != neg
	}, nil
}

func parseCustomerQuery(query string) ([]filter, bool, *apiError) {
	remaining := strings.TrimSpace(query)
	var clauses []filter
	join := ""
	for remaining != "" {
		if len(clauses) > 0 {
			next := "AND"
			if m := searchJoin.FindStringSubmatch(remaining); m != nil {
				next = strings.ToUpper(m[1])
				remaining = remaining[len(m[0]):]
			}
			if join != "" && join != next {
				return nil, false, searchError(query)
			}
			join = next
		}
		m := searchClause.FindStringSubmatch(remaining)
		if m == nil || len(clauses) == 10 {
			return nil, false, searchError(query)
		}
		clause, err := searchClauseFilter(m[1] == "-", m[2], m[3], m[4], query)
		if err != nil {
			return nil, false, err
		}
		clauses = append(clauses, clause)
		rest := remaining[len(m[0]):]
		if rest != "" && !strings.ContainsAny(rest[:1], " \t\r\n") {
			return nil, false, searchError(query)
		}
		remaining = strings.TrimSpace(rest)
	}
	if len(clauses) == 0 {
		return nil, false, searchError(query)
	}
	return clauses, join == "OR", nil
}

func (f *Fake) searchCustomers(p map[string]any) (object, *apiError) {
	if err := check(p, spec{"query": nil, "limit": nil, "page": nil}); err != nil {
		return nil, err
	}
	query := str(p, "query")
	if query == "" {
		return nil, invalid("query", "Missing required param: query.")
	}
	clauses, or, err := parseCustomerQuery(query)
	if err != nil {
		return nil, err
	}
	limit := int64(10)
	if n, set, err := intParam(p, "limit"); err != nil {
		return nil, err
	} else if set {
		if n < 1 || n > 100 {
			return nil, fail(400, "invalid_request_error", "parameter_invalid_integer", "limit",
				"Invalid integer: limit must be between 1 and 100")
		}
		limit = n
	}
	start := 0
	if page := str(p, "page"); page != "" {
		decoded, e := base64.RawURLEncoding.DecodeString(page)
		n, e2 := strconv.Atoi(strings.TrimPrefix(string(decoded), "doppel:"))
		if e != nil || e2 != nil || n < 1 || !strings.HasPrefix(string(decoded), "doppel:") {
			return nil, fail(400, "invalid_request_error", "", "page", "Invalid page: '"+page+"'")
		}
		start = n
	}
	var matches []object
	for _, c := range f.ofKind("cus", "customer") {
		keep := !or
		for _, clause := range clauses {
			if or {
				keep = keep || clause(c)
			} else {
				keep = keep && clause(c)
			}
		}
		if keep {
			matches = append(matches, c)
		}
	}
	start = min(start, len(matches))
	end := min(start+int(limit), len(matches))
	data := []any{}
	for _, c := range matches[start:end] {
		data = append(data, c)
	}
	var next any
	if end < len(matches) {
		next = base64.RawURLEncoding.EncodeToString([]byte("doppel:" + strconv.Itoa(end)))
	}
	return object{"object": "search_result", "data": data, "has_more": end < len(matches), "next_page": next,
		"url": "/v1/customers/search"}, nil
}
