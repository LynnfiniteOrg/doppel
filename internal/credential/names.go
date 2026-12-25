package credential

import (
	"encoding/base64"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	password = "password"
	session  = "session"
	token    = "token"
	secret   = "secret"
)

var endings = []struct{ words, kind string }{
	{"password", password},
	{"passwords", password},
	{"passwd", password},
	{"pwd", password},
	{"passphrase", password},
	{"password hash", password},
	{"password digest", password},
	{"password confirmation", password},
	{"password confirm", password},
	{"session token", session},
	{"session", session},
	{"session id", session},
	{"session key", session},
	{"sessionid", session},
	{"sid", session},
	{"phpsessid", session},
	{"jsessionid", session},
	{"token", token},
	{"tokens", token},
	{"token hash", token},
	{"token digest", token},
	{"jwt", token},
	{"otp", token},
	{"authorization", token},
	{"secret", secret},
	{"secrets", secret},
	{"secret key", secret},
	{"secret key base", secret},
	{"secret access key", secret},
	{"api key", secret},
	{"apikey", secret},
	{"private key", secret},
	{"privatekey", secret},
}

var joined = []struct{ word, kind string }{{"password", password}, {"passwd", password}, {"token", token}, {"secret", secret}}

var notLogin = []string{"page", "sync", "continuation", "next", "previous", "prev", "cursor", "start"}

var public = []string{"public", "publishable"}

var loginSession = []string{"user", "auth", "login", "web", "browser", "admin", "app", "customer", "member", "account", "my", "x",
	"current", "old", "new", "previous", "secure", "host", "php", "asp", "net", "connect", "express", "better", "next", "js", "django", "rails", "laravel"}

var passThrough = map[string]bool{"a": true, "b": true, "from": true, "to": true, "row": true, "columns": true, "key": true, "value": true,
	"fields": true, "references": true, "before": true, "after": true, "difference": true, "match": true}

var errorNames = []string{"error", "errors", "validation", "issues", "problems"}

func words(name string) []string {
	var out []string
	start := -1
	flush := func(end int) {
		if start >= 0 {
			out = append(out, strings.ToLower(name[start:end]))
		}
		start = -1
	}
	var prev rune
	for i, r := range name {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			flush(i)
		} else {
			next, _ := utf8.DecodeRuneInString(name[i+utf8.RuneLen(r):])
			if start >= 0 && unicode.IsUpper(r) && (!unicode.IsUpper(prev) || unicode.IsLower(next)) {
				flush(i)
			}
			if start < 0 {
				start = i
			}
		}
		prev = r
	}
	flush(len(name))
	if n := len(out); n > 0 {
		if last := strings.TrimRight(out[n-1], "0123456789"); last != "" {
			out[n-1] = last
		}
	}
	return out
}

func kindOf(path []string, cookie bool) string {
	if len(path) == 0 {
		return ""
	}
	w := words(path[len(path)-1])
	if len(path) > 1 && len(w) == 1 && w[0] == "id" {
		if parent := words(path[len(path)-2]); len(parent) > 0 && strings.TrimSuffix(parent[len(parent)-1], "s") == "session" {
			w = append(parent, "id")
		}
	}
	for i := range w {
		if w[i] == "sessions" {
			w[i] = "session"
		}
	}
	name := " " + strings.Join(w, " ")
	best, kind := "", ""
	for _, e := range endings {
		if len(e.words) > len(best) && strings.HasSuffix(name, " "+e.words) {
			best, kind = e.words, e.kind
		}
	}
	if kind == "" {
		for _, j := range joined {
			if strings.HasSuffix(name, j.word) {
				return j.kind
			}
		}
		return ""
	}
	before := strings.Fields(strings.TrimSuffix(name, best))
	switch {
	case best == "token" && len(before) > 0 && slices.Contains(notLogin, before[len(before)-1]):
		return ""
	case kind == secret && slices.ContainsFunc(before, func(w string) bool { return slices.Contains(public, w) }):
		return ""
	case kind == session && best != "session token" && !cookie &&
		slices.ContainsFunc(before, func(w string) bool { return !slices.Contains(loginSession, w) }):
		return ""
	}
	return kind
}

func endsIn(name string, last ...string) bool {
	w := words(name)
	return len(w) > 0 && slices.Contains(last, w[len(w)-1])
}

var (
	placeholder = regexp.MustCompile(`(?i)^(null|nil|none|undefined|true|false|<noise>|\[(redacted|filtered)\]|<redacted>)$`)
	publicKey   = regexp.MustCompile(`^(pk_|-----BEGIN (CERTIFICATE|[A-Z0-9 ]*PUBLIC KEY)-----)`)
	recordID    = regexp.MustCompile(`^((cs|bps)_|[A-Z]{2}[0-9a-f]{32}$)`)
)

func holdsValue(v string) bool {
	return strings.ContainsFunc(v, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }) &&
		!placeholder.MatchString(v)
}

func hasSpace(v string) bool { return strings.ContainsFunc(v, unicode.IsSpace) }

func distinctive(v string) bool {
	return len(v) >= 12 && (strings.ContainsFunc(v, unicode.IsDigit) || strings.ContainsFunc(v, unicode.IsUpper) && strings.ContainsFunc(v, unicode.IsLower))
}

func random(v string) bool {
	return len(v) >= 16 && !hasSpace(v) && strings.ContainsFunc(v, unicode.IsDigit) && strings.ContainsFunc(v, unicode.IsLetter)
}

func accepts(name, kind, v string, prose bool) bool {
	switch {
	case !holdsValue(v), endsIn(name, "tokens") && strings.Trim(v, "0123456789") == "":
		return false
	case prose || kind == session:
		return distinctive(v) && !hasSpace(v) && (kind != secret || !publicKey.MatchString(v)) && (kind != session || !recordID.MatchString(v))
	case kind == secret:
		return !publicKey.MatchString(v)
	case kind == password:
		return true
	}
	return !hasSpace(v)
}

func isBasic(v string) bool {
	v = strings.TrimRight(v, "=")
	for _, enc := range []*base64.Encoding{base64.RawStdEncoding, base64.RawURLEncoding} {
		if b, err := enc.DecodeString(v); err == nil && utf8.Valid(b) && strings.Contains(string(b), ":") {
			return true
		}
	}
	return false
}
