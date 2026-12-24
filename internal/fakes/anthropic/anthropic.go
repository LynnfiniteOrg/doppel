package anthropic

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/llm"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

var DefaultModels = []string{
	"claude-fable-5-2", "claude-opus-5-5", "claude-sonnet-5-5", "claude-haiku-5-5", "claude-opus-5", "claude-sonnet-5", "claude-haiku-4-5",
}

type Fake struct {
	mu     sync.Mutex
	file   string
	data   data
	policy *llm.Policy
	models []string
	clock  func() time.Time
	rec    *record.Recorder
	act    *record.Activity
}

type data struct {
	Counters map[string]int `json:"counters"`
	RuleHits map[string]int `json:"rule_hits"`
}

type object = map[string]any

func New(file string, cfg *Config, clock func() time.Time, rec *record.Recorder, act *record.Activity) (*Fake, error) {
	f := &Fake{file: file, clock: func() time.Time { return clock().UTC() }, rec: rec, act: act, models: DefaultModels}
	if err := llm.LoadState(file, &f.data); err != nil {
		return nil, fmt.Errorf("anthropic fake state: %w", err)
	}
	if f.data.Counters == nil {
		f.data.Counters = map[string]int{}
	}
	if f.data.RuleHits == nil {
		f.data.RuleHits = map[string]int{}
	}
	if cfg == nil {
		cfg = &Config{}
	}
	if len(cfg.Models) > 0 {
		f.models = cfg.Models
	}
	f.policy = &llm.Policy{Rules: cfg.Rules, Hits: f.data.RuleHits, Clock: f.clock}
	return f, nil
}

func (f *Fake) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return llm.SaveState(f.file, f.data)
}

func (f *Fake) next(prefix string) string {
	f.data.Counters[prefix]++
	return llm.ID(prefix, f.data.Counters[prefix])
}

type apiError struct {
	status     int
	typ, msg   string
	retryAfter *int
}

func invalid(format string, args ...any) *apiError {
	return &apiError{status: 400, typ: "invalid_request_error", msg: fmt.Sprintf(format, args...)}
}

func unsupported(format string, args ...any) *apiError {
	return invalid("doppel's fake Anthropic API does not support "+format, args...)
}

var errorTypes = map[int]string{
	400: "invalid_request_error", 401: "authentication_error", 402: "billing_error", 403: "permission_error",
	404: "not_found_error", 413: "request_too_large", 429: "rate_limit_error", 500: "api_error",
	504: "timeout_error", 529: "overloaded_error",
}

func ruleError(r *llm.RuleError) *apiError {
	e := &apiError{status: r.Status, typ: r.Type, msg: r.Message, retryAfter: r.RetryAfter}
	if e.typ == "" {
		e.typ = errorTypes[r.Status]
		if e.typ == "" && r.Status >= 500 {
			e.typ = "api_error"
		} else if e.typ == "" {
			e.typ = "invalid_request_error"
		}
	}
	if e.msg == "" {
		e.msg = fmt.Sprintf("doppel rule: error %d", r.Status)
	}
	return e
}

type exchange struct {
	w         http.ResponseWriter
	requestID string
	status    int
	recorded  any
}

func (x *exchange) json(status int, v any) {
	body, _ := json.Marshal(v)
	h := x.w.Header()
	h.Set("Content-Type", "application/json")
	h.Set("Request-Id", x.requestID)
	h.Set("Doppel-Service", "fake anthropic")
	x.w.WriteHeader(status)
	x.w.Write(body)
	x.status, x.recorded = status, record.Body("application/json", body)
}

func (x *exchange) record(v any) {
	body, _ := json.Marshal(v)
	x.recorded = record.Body("application/json", body)
}

func (x *exchange) fail(e *apiError) {
	if e.retryAfter != nil {
		x.w.Header().Set("Retry-After", strconv.Itoa(*e.retryAfter))
	}
	x.json(e.status, object{"type": "error", "error": object{"type": e.typ, "message": e.msg}, "request_id": x.requestID})
}

func (x *exchange) stream() *llm.SSE {
	x.status = 200
	return llm.StartSSE(x.w, map[string]string{"Request-Id": x.requestID, "Doppel-Service": "fake anthropic"})
}

func (f *Fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.act.Begin()
	defer f.act.End()
	raw, tooLarge := llm.ReadBody(r)
	call := record.Call{Service: "anthropic", Kind: record.Request, Method: r.Method, Path: r.URL.Path, Request: record.Body(r.Header.Get("Content-Type"), raw)}
	if r.URL.RawQuery != "" {
		call.Query = record.Form(r.URL.Query())
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	x := &exchange{w: w, requestID: llm.ID("req_", f.data.Counters["req_"]+1)}
	bearer := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	if strings.TrimSpace(r.Header.Get("X-Api-Key")) == "" && (!strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") || bearer == "") {
		x.fail(&apiError{status: 401, typ: "authentication_error", msg: "x-api-key header is required"})
		call.Status, call.Response = x.status, x.recorded
		f.rec.AddStray(call)
		return
	}
	x.requestID = f.next("req_")
	if tooLarge {
		x.fail(&apiError{status: 413, typ: "request_too_large", msg: "doppel's fake Anthropic API does not take " + llm.TooLarge})
	} else {
		f.route(x, r, raw)
	}
	call.Status, call.Response = x.status, x.recorded
	f.rec.Add(call)
}

var outOfScope = []string{"/v1/messages/batches", "/v1/files", "/v1/skills", "/v1/complete", "/v1/agents", "/v1/sessions", "/v1/environments", "/v1/vaults", "/v1/organizations", "/v1/memory_stores", "/v1/deployments"}

func (f *Fake) route(x *exchange, r *http.Request, raw []byte) {
	h := headers{version: r.Header.Get("Anthropic-Version"), betas: betaList(r.Header.Values("Anthropic-Beta"))}
	if h.version == "" {
		x.fail(invalid("anthropic-version: header is required"))
		return
	}
	body := func() (object, bool) {
		media := strings.TrimSpace(strings.SplitN(r.Header.Get("Content-Type"), ";", 2)[0])
		m, err := llm.Decode(raw)
		if media != "application/json" || err != nil {
			x.fail(invalid("There was an issue with your request body: it must be a JSON object sent with Content-Type: application/json"))
			return nil, false
		}
		if err := llm.CheckNumbers(m); err != nil {
			x.fail(invalid("There was an issue with your request body: %s", err))
			return nil, false
		}
		return m, true
	}
	method, path := r.Method, r.URL.Path
	switch {
	case method == "POST" && path == "/v1/messages":
		if m, ok := body(); ok {
			f.messages(x, m, h)
		}
		return
	case method == "POST" && path == "/v1/messages/count_tokens":
		if m, ok := body(); ok {
			req, e := parse(m, h, true)
			if e != nil {
				x.fail(e)
				return
			}
			x.json(200, object{"input_tokens": llm.InputTokens(req)})
		}
		return
	case method == "GET" && path == "/v1/models":
		f.listModels(x, r)
		return
	case method == "GET" && strings.HasPrefix(path, "/v1/models/") && len(path) > len("/v1/models/"):
		x.json(200, f.model(strings.TrimPrefix(path, "/v1/models/")))
		return
	}
	msg := "Not Found: doppel's fake Anthropic API implements POST /v1/messages, POST /v1/messages/count_tokens, GET /v1/models and GET /v1/models/{model_id}"
	for _, p := range outOfScope {
		if path == p || strings.HasPrefix(path, p+"/") {
			msg = fmt.Sprintf("Not Found: doppel's fake Anthropic API does not implement %s %s", method, path)
			break
		}
	}
	x.fail(&apiError{status: 404, typ: "not_found_error", msg: msg})
}

func displayName(id string) string {
	var words, version []string
	for _, part := range strings.Split(id, "-") {
		if part != "" && strings.IndexFunc(part, func(r rune) bool { return !unicode.IsDigit(r) }) < 0 && len(part) < 3 {
			version = append(version, part)
			continue
		}
		if len(version) > 0 {
			words = append(words, strings.Join(version, "."))
			version = nil
		}
		if part != "" {
			words = append(words, strings.ToUpper(part[:1])+part[1:])
		}
	}
	if len(version) > 0 {
		words = append(words, strings.Join(version, "."))
	}
	return strings.Join(words, " ")
}

func (f *Fake) model(id string) object {
	in, out := 1000000, 128000
	if id == "claude-haiku-4-5" {
		in, out = 200000, 64000
	}
	yes := object{"supported": true}
	return object{
		"type": "model", "id": id, "display_name": displayName(id), "created_at": f.clock().Format(time.RFC3339),
		"max_input_tokens": in, "max_tokens": out,
		"capabilities": object{
			"batch": yes, "citations": yes, "code_execution": yes, "image_input": yes, "pdf_input": yes, "structured_outputs": yes,
			"context_management": object{"supported": true},
			"thinking":           object{"supported": true, "types": object{"enabled": object{"supported": false}, "adaptive": yes}},
			"effort":             object{"supported": true, "low": yes, "medium": yes, "high": yes, "xhigh": yes, "max": yes},
		},
	}
}

func (f *Fake) listModels(x *exchange, r *http.Request) {
	q := r.URL.Query()
	limit := 20
	if s := q.Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > 1000 {
			x.fail(invalid("limit: Input should be between 1 and 1000"))
			return
		}
		limit = n
	}
	ids := f.models
	if after := q.Get("after_id"); after != "" {
		if i := slices.Index(ids, after); i >= 0 {
			ids = ids[i+1:]
		}
	}
	if before := q.Get("before_id"); before != "" {
		if i := slices.Index(ids, before); i >= 0 {
			ids = ids[:i]
			if len(ids) > limit {
				ids = ids[len(ids)-limit:]
			}
		}
	}
	more := len(ids) > limit
	if more {
		ids = ids[:limit]
	}
	data := []any{}
	for _, id := range ids {
		data = append(data, f.model(id))
	}
	var first, last any
	if len(ids) > 0 {
		first, last = ids[0], ids[len(ids)-1]
	}
	x.json(200, object{"data": data, "has_more": more, "first_id": first, "last_id": last})
}
