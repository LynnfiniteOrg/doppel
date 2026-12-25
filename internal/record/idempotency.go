package record

import (
	"maps"
	"net/http"
	"regexp"
	"strings"
)

const (
	KeySent    = "sent"
	KeyNotSent = "not sent"
)

func (c Call) TakesIdempotencyKey() bool {
	if c.Service != "stripe" || c.Kind != Request {
		return false
	}
	parts := c.PathParts()
	if len(parts) < 2 {
		return false
	}
	return c.Method == "POST" && (parts[0] == "v1" || parts[0] == "v2") || c.Method == "DELETE" && parts[0] == "v2"
}

func (c Call) PathParts() []string { return strings.Split(strings.Trim(c.Path, "/"), "/") }

func (c *Call) NoteIdempotencyKey(h http.Header) {
	if !c.TakesIdempotencyKey() {
		return
	}
	c.IdempotencyKey = KeyNotSent
	if h.Get("Idempotency-Key") != "" {
		c.IdempotencyKey = KeySent
	}
}

var quotedKey = regexp.MustCompile(`(?s)^(Keys for idempotent requests can only be used .*? Try using a key other than ').*(' if you meant to execute a different request\.)$`)

func HideQuotedKey(message string) string {
	return quotedKey.ReplaceAllString(message, "${1}[key]${2}")
}

var quotedKeyInLines = regexp.MustCompile(`(?s)(Try using a key other than ').*?(' if you meant to execute a different request\.)`)

func HideQuotedKeyInLines(text string) string {
	return quotedKeyInLines.ReplaceAllString(text, "${1}[key]${2}")
}

func HideIdempotencyKey(response any) any {
	body, _ := response.(map[string]any)
	e, _ := body["error"].(map[string]any)
	message, _ := e["message"].(string)
	if e["type"] != "idempotency_error" || !quotedKey.MatchString(message) {
		return response
	}
	body, e = maps.Clone(body), maps.Clone(e)
	e["message"] = HideQuotedKey(message)
	body["error"] = e
	return body
}
