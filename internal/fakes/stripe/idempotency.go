package stripe

import (
	"encoding/json"
	"fmt"
)

type idempotentResult struct {
	method, path, params string
	status               int
	body                 []byte
}

func (f *Fake) answer(method, path string, params map[string]any, key string) (status int, body []byte, replayed bool) {
	var fingerprint string
	if key != "" {
		b, _ := json.Marshal(params)
		fingerprint = string(b)
		if prior, ok := f.idempotent[key]; ok {
			switch {
			case prior.method != method || prior.path != path:
				return idempotencyError(fmt.Sprintf("Keys for idempotent requests can only be used for the same endpoint they were first used for ('%s %s' vs '%s %s'). Try using a key other than '%s' if you meant to execute a different request.",
					prior.method, prior.path, method, path, key))
			case prior.params != fingerprint:
				return idempotencyError(fmt.Sprintf("Keys for idempotent requests can only be used with the same parameters they were first used with. Try using a key other than '%s' if you meant to execute a different request.", key))
			}
			return prior.status, prior.body, true
		}
	}
	obj, apiErr := f.route(method, path, params)
	if apiErr == nil {
		obj, apiErr = f.present(obj, params)
	}
	status, resp := 200, any(obj)
	if apiErr != nil {
		status, resp = apiErr.status, apiErr.body
	}
	body, _ = json.Marshal(resp)
	if key != "" && (status < 400 || status == 402 || status >= 500) {
		if f.idempotent == nil {
			f.idempotent = map[string]*idempotentResult{}
		}
		f.idempotent[key] = &idempotentResult{method: method, path: path, params: fingerprint, status: status, body: body}
	}
	return status, body, false
}

func idempotencyError(message string) (int, []byte, bool) {
	body, _ := json.Marshal(object{"error": object{"type": "idempotency_error", "message": message}})
	return 400, body, false
}
