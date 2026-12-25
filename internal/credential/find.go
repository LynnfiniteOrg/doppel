package credential

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
)

type span struct {
	start, end int
	kind       string
	value      string
}

func (sp span) raw(s string) string {
	if sp.value != "" {
		return sp.value
	}
	return s[sp.start:sp.end]
}

var (
	nameSep  = regexp.MustCompile(`([A-Za-z_][A-Za-z0-9_.\-]*(?:(?:\[|%5[Bb])[A-Za-z0-9_\-]*(?:\]|%5[Dd]))*)(\\*["'])?([ \t]*)(=>|=|:|%3[Dd])([ \t]*)`)
	bearer   = regexp.MustCompile(`(?i)\bBearer(?:[ \t]+|%20)([A-Za-z0-9\-._~+/%]+=*)`)
	basic    = regexp.MustCompile(`(?i)\bBasic(?:[ \t]+|%20)([A-Za-z0-9+/_\-]+=*)`)
	jwt      = regexp.MustCompile(`\beyJ[A-Za-z0-9_\-]{6,}\.[A-Za-z0-9_\-]{6,}\.[A-Za-z0-9_\-]*`)
	userInfo = regexp.MustCompile(`(?i)[a-z][a-z0-9+.\-]*://[^\s/:@"'<>\\]*:([^\s/@"'<>\\]+)@`)
	htmlTag  = regexp.MustCompile(`(?i)<(?:input|meta)\b[^>]*>`)
	tagName  = regexp.MustCompile(`(?i)\sname=\\*["']?([^\s"'\\>]+)`)
	tagValue = regexp.MustCompile(`(?i)\s(?:value|content)=\\*(?:"([^"\\]*)|'([^'\\]*)|([^\s"'\\>]+))`)
	urlPart  = regexp.MustCompile(`/([A-Za-z][A-Za-z0-9_\-]*)/([A-Za-z0-9_\-~+=%]+)`)
	cookie   = regexp.MustCompile(`(?:^|[;,])[ \t]*([^\s=;,"\\]+)=(?:\\*")?([^;,\s"\\]*)`)
	bareSet  = regexp.MustCompile(`(?i)([A-Za-z0-9_.\-]+)=([^;,\s"'\\]+);[ \t]*(?:Path=|Domain=|Expires=|Max-Age=|SameSite=|HttpOnly|Secure\b)`)
	scheme   = regexp.MustCompile(`(?i)^[ \t]*(Bearer|Basic|Token|Digest|Negotiate|NTLM|ApiKey|DPoP|Hawk|AWS4-HMAC-SHA256)[ \t]+`)
	word     = regexp.MustCompile(`[^\s,;"'\\<>&]+`)
)

const (
	unquotedEnd = " \t\r\n&\"'`<>;,|()[]{}\\"
	trailing    = ".,!?:"
)

var cookieAttributes = []string{"path", "domain", "expires", "max-age", "samesite", "priority", "version"}

func inValue(path []string, inList bool, s string) []span {
	if s == "" {
		return nil
	}
	last, parent := "", ""
	if n := len(path); n > 0 {
		last = path[n-1]
		if n > 1 {
			parent = path[n-2]
		}
	}
	prose := slices.ContainsFunc(path, func(p string) bool { return endsIn(p, errorNames...) })
	switch {
	case endsIn(last, "cookie", "cookies"):
		return clean(s, append(inCookies(s, 0, len(s)), inText(s)...))
	case endsIn(last, "authorization"):
		return clean(s, append(inAuthorization(s, 0, len(s), prose), inText(s)...))
	}
	inCookie := endsIn(parent, "cookie", "cookies")
	kind := kindOf(path, inCookie)
	if inCookie && kind == "" && random(s) {
		kind = token
	}
	if whole := kind == password || kind == secret; whole && isDiff(s) {
		return clean(s, append(inDiff(s, kind, true), inText(s)...))
	}
	if kind == "" || keyBegin.MatchString(s) || keyEnd.MatchString(s) {
		return clean(s, inText(s))
	}
	if accepts(last, kind, s, prose || inList && hasSpace(s)) {
		return []span{{end: len(s), kind: kind}}
	}
	return clean(s, inText(s))
}

func inText(s string) []span {
	low := strings.ToLower(s)
	has := func(any ...string) bool {
		return slices.ContainsFunc(any, func(part string) bool { return strings.Contains(low, part) })
	}
	all := func(when bool, re *regexp.Regexp) [][]int {
		if !when {
			return nil
		}
		return re.FindAllStringSubmatchIndex(s, -1)
	}
	login := has("token", "passw", "passphrase", "pwd", "sess", "sid", "jwt", "otp", "secret", "api_key", "api-key", "apikey", "private_key", "private-key", "privatekey")
	var out []span
	if isDiff(s) {
		out = inDiff(s, secret, false)
		for at := 0; has(" private key") && at < len(s); at = lineEnd(s, at) + 1 {
			for _, sp := range inKeys(s[at:lineEnd(s, at)]) {
				if keyBegin.MatchString(s[at : at+sp.start]) {
					out = append(out, span{start: at + sp.start, end: at + sp.end, kind: secret})
				}
			}
		}
	} else if has(" private key") {
		out = inKeys(s)
	}
	for _, m := range all(login || has("authorization", "cookie"), nameSep) {
		out = append(out, named(s, m)...)
	}
	for _, m := range all(has("bearer"), bearer) {
		start, end := m[2], trimEnd(s, m[2], m[3])
		v := s[start:end]
		if m[3] < len(s) && s[m[3]] == '"' && s[m[3]-1] == '=' {
			continue
		}
		if strings.ContainsAny(v, "0123456789_") || distinctive(v) || m[0] == 0 && m[1] == len(s) {
			out = append(out, span{start: start, end: end, kind: token})
		}
	}
	for _, m := range all(has("basic"), basic) {
		if isBasic(s[m[2]:m[3]]) {
			out = append(out, span{start: m[2], end: m[3], kind: token})
		}
	}
	for _, m := range all(has("eyj"), jwt) {
		out = append(out, span{start: m[0], end: m[1], kind: token})
	}
	for _, m := range all(has("://") && has("@"), userInfo) {
		if holdsValue(s[m[2]:m[3]]) {
			out = append(out, span{start: m[2], end: m[3], kind: password})
		}
	}
	for _, m := range all(login && has("<input", "<meta"), htmlTag) {
		tag := s[m[0]:m[1]]
		name, value := tagName.FindStringSubmatch(tag), tagValue.FindStringSubmatchIndex(tag)
		if name == nil || value == nil {
			continue
		}
		for i := 2; i < len(value); i += 2 {
			if kind := kindOf(splitName(name[1]), false); value[i] >= 0 && kind != "" && accepts(name[1], kind, tag[value[i]:value[i+1]], false) {
				out = append(out, span{start: m[0] + value[i], end: m[0] + value[i+1], kind: kind})
			}
		}
	}
	for at := 0; login; {
		m := urlPart.FindStringSubmatchIndex(s[at:])
		if m == nil {
			break
		}
		start, end := at+m[4], at+m[5]
		path := []string{s[at+m[2] : at+m[3]]}
		if endsIn(path[0], "session", "sessions") {
			path = append(path, "id")
		}
		file := end+1 < len(s) && s[end] == '.' && isWord(s[end+1])
		if kind := kindOf(path, false); kind != "" && !file && random(s[start:end]) && accepts(path[0], kind, s[start:end], true) {
			out = append(out, span{start: start, end: end, kind: kind})
		}
		at = start - 1
	}
	for _, m := range all(has("path=", "domain=", "expires=", "max-age=", "samesite=", "httponly", "secure"), bareSet) {
		out = append(out, cookiePair(s, m[2], m[3], m[4], m[5])...)
	}
	return out
}

func named(s string, m []int) []span {
	start, at := m[2], m[1]
	switch {
	case start > 0 && s[start-1] == '\\' && strings.IndexByte("nrt", s[start]) >= 0:
		start++
	case start > 1 && s[start-2] == '%' && isHex(s[start-1]) && isHex(s[start]):
		start++
	case start > 0 && s[start-1] == '%' && m[3]-start > 2 && isHex(s[start]) && isHex(s[start+1]):
		start += 2
	}
	path, sep := splitName(s[start:m[3]]), s[m[8]:m[9]]
	last := path[len(path)-1]
	isCookie, isAuth := endsIn(last, "cookie", "cookies"), endsIn(last, "authorization")
	kind := kindOf(path, false)
	if kind == "" && !isCookie {
		return nil
	}
	end, quoted := quotedEnd(s, &at)
	if isCookie || isAuth {
		if !quoted {
			end = lineEnd(s, at)
		}
		if isCookie {
			return inCookies(s, at, end)
		}
		return inAuthorization(s, at, end, !quoted)
	}
	if quoted {
		if accepts(last, kind, s[at:end], false) {
			return []span{{start: at, end: end, kind: kind}}
		}
		return nil
	}
	end = at
	for end < len(s) && strings.IndexByte(unquotedEnd, s[end]) < 0 &&
		!(sep[0] == '%' && s[end] == '%' && end+2 < len(s) && s[end+1] == '2' && strings.IndexByte("0236", s[end+2]) >= 0) {
		end++
	}
	end = trimEnd(s, at, end)
	spaced := sep == ":" || sep == "=>" || m[7] > m[6] || m[11] > m[10]
	if (kind == password || kind == secret) && spaced {
		if end < len(s) && s[end] == '(' {
			return nil
		}
		if rest := strings.TrimLeft(s[end:lineEnd(s, end)], " \t"); rest != "" && s[end] == ' ' && isWord(rest[0]) {
			return nil
		}
		spaced = false
	}
	if at == end || !accepts(last, kind, s[at:end], spaced) {
		return nil
	}
	return []span{{start: at, end: end, kind: kind}}
}

func splitName(s string) []string {
	s = strings.NewReplacer("%5B", ".", "%5b", ".", "%5D", "", "%5d", "", "[", ".", "]", "").Replace(s)
	parts := strings.FieldsFunc(s, func(r rune) bool { return r == '.' })
	for len(parts) > 1 && strings.Trim(parts[len(parts)-1], "0123456789") == "" {
		parts = parts[:len(parts)-1]
	}
	if len(parts) == 0 {
		return []string{s}
	}
	return parts
}

func quotedEnd(s string, at *int) (int, bool) {
	i := *at
	for i < len(s) && s[i] == '\\' {
		i++
	}
	if i == len(s) || s[i] != '"' && s[i] != '\'' {
		return 0, false
	}
	quote, slashes := s[i], i-*at
	*at = i + 1
	line := lineEnd(s, *at)
	run := 0
	for j := *at; j < line; j++ {
		switch s[j] {
		case '\\':
			run++
			continue
		case quote:
			if run <= slashes {
				return j - run, true
			}
		}
		run = 0
	}
	return line, true
}

func lineEnd(s string, at int) int {
	if n := strings.IndexAny(s[at:], "\r\n"); n >= 0 {
		return at + n
	}
	return len(s)
}

func trimEnd(s string, start, end int) int {
	return start + len(strings.TrimRight(s[start:end], trailing))
}

func inCookies(s string, start, end int) []span {
	var out []span
	for _, m := range cookie.FindAllStringSubmatchIndex(s[start:end], -1) {
		out = append(out, cookiePair(s, start+m[2], start+m[3], start+m[4], start+m[5])...)
	}
	return out
}

func cookiePair(s string, name, nameEnd, start, end int) []span {
	n, v := s[name:nameEnd], s[start:end]
	if slices.Contains(cookieAttributes, strings.ToLower(n)) || !holdsValue(v) {
		return nil
	}
	kind := kindOf(splitName(n), true)
	switch {
	case kind == "" && (endsIn(n, "auth") || random(v)):
		kind = token
	case kind == "" || kind == session && !distinctive(v):
		return nil
	}
	return []span{{start: start, end: end, kind: kind}}
}

func inAuthorization(s string, start, end int, prose bool) []span {
	v := s[start:end]
	if m := scheme.FindStringIndex(v); m != nil {
		start += m[1]
		if name := strings.ToLower(strings.TrimSpace(v[:m[1]])); prose && name != "digest" && !strings.HasPrefix(name, "aws4") {
			w := word.FindStringIndex(s[start:end])
			if w == nil || w[0] != 0 {
				return nil
			}
			end = trimEnd(s, start, start+w[1])
		}
		if holdsValue(s[start:end]) {
			return []span{{start: start, end: end, kind: token}}
		}
		return nil
	}
	if !prose && accepts("", token, v, false) {
		return []span{{start: start, end: end, kind: token}}
	}
	var out []span
	for _, w := range word.FindAllStringIndex(v, 2) {
		if e := trimEnd(v, w[0], w[1]); distinctive(v[w[0]:e]) {
			out = append(out, span{start: start + w[0], end: start + e, kind: token})
		}
	}
	return out
}

func clean(s string, spans []span) []span {
	slices.SortStableFunc(spans, func(a, b span) int { return cmp.Or(cmp.Compare(a.start, b.start), cmp.Compare(b.end, a.end)) })
	var out []span
	at := 0
	for _, sp := range spans {
		if sp.start < at {
			sp.start, sp.value = at, ""
		}
		if sp.start >= sp.end || !holdsValue(s[sp.start:sp.end]) {
			continue
		}
		out = append(out, sp)
		at = sp.end
	}
	return out
}

func isWord(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_' || c >= 0x80
}

func isHex(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}

func startsWhole(s string, start int) bool {
	if start == 0 {
		return true
	}
	c := s[start-1]
	switch {
	case start > 1 && s[start-2] == '\\' && strings.IndexByte("nrt", c) >= 0:
		return true
	case start > 5 && s[start-6] == '\\' && s[start-5] == 'u' && isHex(c):
		return true
	case start > 2 && s[start-3] == '%' && isHex(s[start-2]) && isHex(c):
		return !strings.EqualFold(s[start-2:start], "2B")
	case c == '-':
		return start == 1 || s[start-2] == '\n'
	case c == '.' || c == '~' || c == '+':
		return start == 1 || !isWord(s[start-2])
	}
	return !isWord(c)
}

func endsWhole(s string, end int) bool {
	if end == len(s) {
		return true
	}
	next := func(i int) bool { return end+i < len(s) && isWord(s[end+i]) }
	switch c := s[end]; {
	case c == '-' || c == '~' || c == '+':
		return false
	case c == '.':
		return !next(1)
	case c == '=':
		return next(1)
	case c == '%' && end+2 < len(s) && isHex(s[end+1]) && isHex(s[end+2]):
		return !strings.EqualFold(s[end+1:end+3], "2B") && !strings.EqualFold(s[end+1:end+3], "3D")
	default:
		return !isWord(c)
	}
}
