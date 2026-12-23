package stripe

import (
	"bytes"
	"encoding/json"
	"fmt"
)

type idempotentResult struct {
	method, path, params string
	status               int
	body, newest         []byte
}

func (f *Fake) answer(method, path string, params map[string]any, key string) (status int, body, newest []byte, replayed bool) {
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
			return prior.status, prior.body, prior.newest, true
		}
	}
	var stored object
	apiErr := f.adaptParams(method, path, params)
	if apiErr == nil {
		stored, apiErr = f.route(method, path, params)
	}
	var obj object
	if apiErr == nil {
		obj, apiErr = f.present(stored, params)
	}
	latest := latestVersion().shape
	if apiErr != nil {
		status, body = apiErr.status, mustJSON(f.renderError(apiErr).body)
		if f.shape() != latest {
			end := f.as(latest)
			newest = mustJSON(f.renderError(apiErr).body)
			end()
		}
	} else {
		status, body = 200, mustJSON(obj)
		if f.shape() != latest {
			newest = mustJSON(f.newest(stored, params))
		}
	}
	if bytes.Equal(body, newest) {
		newest = nil
	}
	if key != "" && (status < 400 || status == 402 || status >= 500) {
		if f.idempotent == nil {
			f.idempotent = map[string]*idempotentResult{}
		}
		f.idempotent[key] = &idempotentResult{method: method, path: path, params: fingerprint, status: status, body: body, newest: newest}
	}
	return status, body, newest, false
}

func idempotencyError(message string) (int, []byte, []byte, bool) {
	body, _ := json.Marshal(object{"error": object{"type": "idempotency_error", "message": message}})
	return 400, body, nil, false
}
