package record

import (
	"maps"
	"net/http"
	"regexp"
	"strings"
)

// What Call.IdempotencyKey says. The key itself is never recorded.
const (
	KeySent    = "sent"
	KeyNotSent = "not sent"
)

// TakesIdempotencyKey reports whether Stripe reads an Idempotency-Key on this call: on every POST, and in API v2 on
// DELETE too. On anything else it has no effect. See https://docs.stripe.com/api/idempotent_requests and
// https://docs.stripe.com/api-v2-overview. A call that takes one and doesn't say whether it had one is from a
// recording made before this was recorded.
func (c Call) TakesIdempotencyKey() bool {
	if c.Service != "stripe" || c.Kind != Request {
		return false
	}
	v2 := strings.HasPrefix(c.Path, "/v2/")
	return c.Method == "POST" && (v2 || strings.HasPrefix(c.Path, "/v1/")) || c.Method == "DELETE" && v2
}

// NoteIdempotencyKey records whether the call was sent with an Idempotency-Key, if that matters to Stripe.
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

// HideIdempotencyKey returns Stripe's answer without the key that an idempotency_error quotes.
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
