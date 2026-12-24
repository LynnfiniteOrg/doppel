package openai

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/llm"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

var DefaultModels = []string{
	"gpt-5", "gpt-5-mini", "gpt-5-nano", "gpt-4.1", "gpt-4.1-mini", "gpt-4o", "gpt-4o-mini", "o4-mini",
	"text-embedding-3-small", "text-embedding-3-large", "text-embedding-ada-002", "omni-moderation-latest",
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
	Counters  map[string]int    `json:"counters"`
	RuleHits  map[string]int    `json:"rule_hits"`
	Responses map[string]stored `json:"responses"`
}

type stored struct {
	Response     map[string]any `json:"response"`
	Conversation []any          `json:"conversation"`
}

type object = map[string]any

func New(file string, cfg *Config, clock func() time.Time, rec *record.Recorder, act *record.Activity) (*Fake, error) {
	f := &Fake{file: file, clock: func() time.Time { return clock().UTC() }, rec: rec, act: act, models: DefaultModels}
	if err := llm.LoadState(file, &f.data); err != nil {
		return nil, fmt.Errorf("openai fake state: %w", err)
	}
	if f.data.Counters == nil {
		f.data.Counters = map[string]int{}
	}
	if f.data.RuleHits == nil {
		f.data.RuleHits = map[string]int{}
	}
	if f.data.Responses == nil {
		f.data.Responses = map[string]stored{}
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
	msg, typ   string
	param      any
	code       any
	retryAfter *int
}

func invalid(param any, format string, args ...any) *apiError {
	return &apiError{status: 400, msg: fmt.Sprintf(format, args...), typ: "invalid_request_error", param: param}
}

func unsupported(param string, format string, args ...any) *apiError {
	e := invalid(param, "doppel's fake OpenAI does not support "+format, args...)
	e.code = "unsupported_value"
	return e
}

func (e *apiError) body() object {
	return object{"error": object{"message": e.msg, "type": e.typ, "param": e.param, "code": e.code}}
}

func ruleError(r *llm.RuleError) *apiError {
	e := &apiError{status: r.Status, msg: r.Message, typ: r.Type, param: nil, retryAfter: r.RetryAfter}
	if r.Code != "" {
		e.code = r.Code
	}
	if e.typ == "" {
		switch {
		case r.Status == 429:
			e.typ = "requests"
		case r.Status >= 500:
			e.typ = "server_error"
		default:
			e.typ = "invalid_request_error"
		}
	}
	if e.code == nil {
		switch r.Status {
		case 401:
			e.code = "invalid_api_key"
		case 429:
			e.code = "rate_limit_exceeded"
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
	h.Set("X-Request-Id", x.requestID)
	h.Set("Doppel-Service", "fake openai")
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
	x.json(e.status, e.body())
}

func (x *exchange) stream() *llm.SSE {
	x.status = 200
	return llm.StartSSE(x.w, map[string]string{"X-Request-Id": x.requestID, "Doppel-Service": "fake openai"})
}

func (f *Fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.act.Begin()
	defer f.act.End()
	raw, tooLarge := llm.ReadBody(r)
	call := record.Call{Service: "openai", Kind: record.Request, Method: r.Method, Path: r.URL.Path, Request: record.Body(r.Header.Get("Content-Type"), raw)}
	if r.URL.RawQuery != "" {
		call.Query = record.Form(r.URL.Query())
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	x := &exchange{w: w, requestID: f.peek("req_")}
	if key := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")); !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") || key == "" {
		x.json(401, (&apiError{msg: "You didn't provide an API key. You need to provide your API key in an Authorization header using Bearer auth (i.e. Authorization: Bearer YOUR_KEY), or as the password field (with blank username) if you're accessing the API from your browser and are prompted for a username.", typ: "invalid_request_error"}).body())
		call.Status, call.Response = x.status, x.recorded
		f.rec.AddStray(call)
		return
	}
	x.requestID = f.next("req_")
	if tooLarge {
		x.fail(&apiError{status: 413, msg: "doppel's fake OpenAI does not take " + llm.TooLarge, typ: "invalid_request_error"})
	} else {
		f.route(x, r.Method, r.URL.Path, raw, r.Header.Get("Content-Type"))
	}
	call.Status, call.Response = x.status, x.recorded
	f.rec.Add(call)
}

func (f *Fake) peek(prefix string) string { return llm.ID(prefix, f.data.Counters[prefix]+1) }

var outOfScope = []string{"/v1/images", "/v1/audio", "/v1/files", "/v1/uploads", "/v1/batches", "/v1/assistants", "/v1/threads", "/v1/vector_stores", "/v1/fine_tuning", "/v1/realtime", "/v1/completions", "/v1/evals", "/v1/containers", "/v1/conversations", "/v1/videos"}

func (f *Fake) route(x *exchange, method, path string, raw []byte, contentType string) {
	body := func() (object, bool) {
		media := strings.TrimSpace(strings.SplitN(contentType, ";", 2)[0])
		if media != "application/json" {
			x.fail(invalid(nil, "doppel's fake OpenAI expects a JSON body (Content-Type: application/json), not %q", contentType))
			return nil, false
		}
		m, err := llm.Decode(raw)
		if err != nil {
			x.fail(invalid(nil, "We could not parse the JSON body of your request. (HINT: This likely means you aren't using your HTTP library correctly. The OpenAI API expects a JSON payload, but what was sent was not valid JSON. If you have trouble figuring out how to fix this, please contact us through our help center at help.openai.com.)"))
			return nil, false
		}
		if err := llm.CheckNumbers(m); err != nil {
			x.fail(invalid(nil, "We could not parse the JSON body of your request: %s.", err))
			return nil, false
		}
		return m, true
	}
	switch {
	case method == "POST" && path == "/v1/chat/completions":
		if m, ok := body(); ok {
			f.chat(x, m)
		}
		return
	case method == "POST" && path == "/v1/responses":
		if m, ok := body(); ok {
			f.responses(x, m)
		}
		return
	case method == "GET" && strings.HasPrefix(path, "/v1/responses/") && !strings.Contains(strings.TrimPrefix(path, "/v1/responses/"), "/"):
		f.getResponse(x, strings.TrimPrefix(path, "/v1/responses/"))
		return
	case method == "POST" && path == "/v1/embeddings":
		if m, ok := body(); ok {
			f.embeddings(x, m)
		}
		return
	case method == "POST" && path == "/v1/moderations":
		if m, ok := body(); ok {
			f.moderations(x, m)
		}
		return
	case method == "GET" && path == "/v1/models":
		data := []any{}
		for _, id := range f.models {
			data = append(data, f.model(id))
		}
		x.json(200, object{"object": "list", "data": data})
		return
	case method == "GET" && strings.HasPrefix(path, "/v1/models/") && len(path) > len("/v1/models/"):
		x.json(200, f.model(strings.TrimPrefix(path, "/v1/models/")))
		return
	}
	msg := fmt.Sprintf("Invalid URL (%s %s)", method, path)
	for _, p := range outOfScope {
		if path == p || strings.HasPrefix(path, p+"/") {
			msg += ": doppel's fake OpenAI does not implement this API"
			break
		}
	}
	if !strings.Contains(msg, "doppel") {
		msg += ": doppel's fake OpenAI implements POST /v1/chat/completions, POST /v1/responses, GET /v1/responses/{id}, POST /v1/embeddings, POST /v1/moderations, GET /v1/models and GET /v1/models/{id}"
	}
	x.json(404, (&apiError{msg: msg, typ: "invalid_request_error"}).body())
}

func (f *Fake) model(id string) object {
	return object{"id": id, "object": "model", "created": f.clock().Unix(), "owned_by": "openai"}
}

func checkKeys(m object, known, notImplemented []string) *apiError {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if slices.Contains(notImplemented, k) && m[k] != nil {
			return unsupported(k, "the parameter '%s'", k)
		}
		if !slices.Contains(known, k) && !slices.Contains(notImplemented, k) {
			return invalid(nil, "Unrecognized request argument supplied: %s", k)
		}
	}
	return nil
}

func typeName(v any) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case string:
		return "a string"
	case bool:
		return "a boolean"
	case json.Number:
		if strings.ContainsAny(string(x), ".eE") {
			return "a decimal"
		}
		return "an integer"
	case []any:
		return "an array"
	case map[string]any:
		return "an object"
	}
	return "a value"
}

func wrongType(param, want string, v any) *apiError {
	return invalid(param, "Invalid type for '%s': expected %s, but got %s instead.", param, want, typeName(v))
}

func str(m object, key, param string) (string, *apiError) {
	v, ok := m[key]
	if !ok || v == nil {
		return "", nil
	}
	s, ok := v.(string)
	if !ok {
		return "", wrongType(param, "a string", v)
	}
	return s, nil
}

func integer(m object, key, param string) (int, bool, *apiError) {
	v, ok := m[key]
	if !ok || v == nil {
		return 0, false, nil
	}
	n, isNum := v.(json.Number)
	i, err := strconv.Atoi(string(n))
	if !isNum || err != nil {
		return 0, false, wrongType(param, "an integer", v)
	}
	return i, true, nil
}

func boolean(m object, key, param string) (bool, *apiError) {
	v, ok := m[key]
	if !ok || v == nil {
		return false, nil
	}
	b, ok := v.(bool)
	if !ok {
		return false, wrongType(param, "a boolean", v)
	}
	return b, nil
}

func text(v any, param string, types ...string) (string, *apiError) {
	switch c := v.(type) {
	case nil:
		return "", nil
	case string:
		return c, nil
	case []any:
		var parts []string
		for i, p := range c {
			pm, ok := p.(map[string]any)
			if !ok {
				return "", wrongType(fmt.Sprintf("%s[%d]", param, i), "an object", p)
			}
			t, _ := pm["type"].(string)
			if !slices.Contains(types, t) {
				return "", unsupported(fmt.Sprintf("%s[%d].type", param, i), "content parts of type '%s' (images, audio and files are out of scope)", t)
			}
			key := "text"
			if t == "refusal" {
				key = "refusal"
			}
			s, _ := pm[key].(string)
			parts = append(parts, s)
		}
		return strings.Join(parts, "\n"), nil
	}
	return "", wrongType(param, "a string or an array", v)
}

func schemaOf(v any) any {
	if v == nil {
		return map[string]any{"type": "object", "properties": map[string]any{}}
	}
	return v
}

func (f *Fake) answers(req *llm.Request, n int, formatParam string) ([]llm.Answer, *apiError) {
	rule := f.policy.Match(req)
	out := make([]llm.Answer, n)
	for i := range out {
		a, err := f.policy.Respond(req, rule, i)
		var se *llm.SynthesisError
		if errors.As(err, &se) {
			param := formatParam
			if se.Tools {
				param = "tools"
			}
			return nil, invalid(param, "%s", se.Msg)
		} else if err != nil {
			return nil, invalid(nil, "%s", err.Error())
		}
		if a.Error != nil {
			return nil, ruleError(a.Error)
		}
		out[i] = a
	}
	return out, nil
}
