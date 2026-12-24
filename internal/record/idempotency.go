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
	v2 := strings.HasPrefix(c.Path, "/v2/")
	return c.Method == "POST" && (v2 || strings.HasPrefix(c.Path, "/v1/")) || c.Method == "DELETE" && v2
}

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

func HideIdempotencyKey(response any) any {
	body, _ := response.(map[string]any)
	e, _ := body["error"].(map[string]any)
	message, _ := e["message"].(string)
	if e["type"] != "idempotency_error" || !quotedKey.MatchString(message) {
		return response
	}
	body, e = maps.Clone(body), maps.Clone(e)
	e["message"] = quotedKey.ReplaceAllString(message, "${1}[key]${2}")
	body["error"] = e
	return body
}
