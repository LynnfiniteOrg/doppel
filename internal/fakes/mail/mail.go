package mail

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

type Fake struct {
	*store
	rec *record.Recorder
	act *record.Activity
}

func New(file string, clock func() time.Time, rec *record.Recorder, act *record.Activity) (*Fake, error) {
	s, err := loadStore(file, clock)
	if err != nil {
		return nil, err
	}
	return &Fake{store: s, rec: rec, act: act}, nil
}

func (f *Fake) Close() error { return f.save() }

func writeJSON(w http.ResponseWriter, status int, v any) []byte {
	body, _ := json.Marshal(v)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Doppel-Service", "fake mail")
	w.WriteHeader(status)
	w.Write(body)
	return body
}

type apiError struct {
	status int
	name   string
	msg    string
}

func (f *Fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.act.Begin()
	defer f.act.End()
	raw, _ := io.ReadAll(r.Body)
	reqBody := record.Body(r.Header.Get("Content-Type"), raw)
	call := record.Call{Service: "mail", Kind: record.Request, Method: r.Method, Path: r.URL.Path, Request: reqBody}
	if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
		call.Status = 401
		writeJSON(w, 401, errorBody(&apiError{401, "missing_api_key", "Missing API key in the authorization header."}))
		f.rec.AddStray(call)
		return
	}
	f.mu.Lock()
	out, apiErr := f.route(r.Method, r.URL.Path, reqBody)
	f.mu.Unlock()
	status, resp := 200, any(out)
	if apiErr != nil {
		status, resp = apiErr.status, errorBody(apiErr)
	}
	body := writeJSON(w, status, resp)
	call.Status = status
	call.Response = record.Body("application/json", body)
	f.rec.Add(call)
}

func errorBody(e *apiError) map[string]any {
	return map[string]any{"statusCode": e.status, "name": e.name, "message": e.msg}
}

func (f *Fake) route(method, path string, body any) (any, *apiError) {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	switch {
	case method == "POST" && path == "/emails":
		return f.send(body)
	case method == "POST" && path == "/emails/batch":
		list, ok := body.([]any)
		if !ok {
			return nil, &apiError{422, "validation_error", "The batch body must be a list of emails."}
		}
		var ids []any
		for _, item := range list {
			out, err := f.send(item)
			if err != nil {
				return nil, err
			}
			ids = append(ids, out)
		}
		return map[string]any{"data": ids}, nil
	case method == "GET" && len(parts) == 2 && parts[0] == "emails":
		if email, ok := f.data.Emails[parts[1]]; ok {
			return email, nil
		}
		return nil, &apiError{404, "not_found", "Email not found"}
	}
	return nil, &apiError{404, "not_found", fmt.Sprintf("doppel's fake mail does not support %s %s", method, path)}
}

func (f *Fake) send(body any) (any, *apiError) {
	m, ok := body.(map[string]any)
	if !ok {
		return nil, &apiError{422, "validation_error", "The body must be a JSON object."}
	}
	for _, field := range []string{"from", "to", "subject"} {
		if m[field] == nil || m[field] == "" {
			return nil, &apiError{422, "missing_required_field", fmt.Sprintf("Missing `%s` field.", field)}
		}
	}
	if m["html"] == nil && m["text"] == nil && m["react"] == nil {
		return nil, &apiError{422, "missing_required_field", "Missing `html` or `text` field."}
	}
	email := map[string]any{}
	for _, k := range []string{"from", "subject", "html", "text", "reply_to", "headers", "tags"} {
		if v, ok := m[k]; ok {
			email[k] = v
		}
	}
	for _, k := range []string{"to", "cc", "bcc"} {
		if v, ok := m[k]; ok {
			email[k] = list(v)
		}
	}
	id, _ := f.add(email, nil)
	return map[string]any{"id": id}, nil
}

func list(v any) []any {
	if l, ok := v.([]any); ok {
		return l
	}
	return []any{v}
}
