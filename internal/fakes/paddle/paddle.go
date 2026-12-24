package paddle

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/fake"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/webhook"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

const service = "paddle"

const StableURL = "http://doppel-fake-paddle"

type Fake struct {
	mu       sync.Mutex
	file     string
	cfg      *Config
	data     data
	clock    func() time.Time
	rec      *record.Recorder
	act      *record.Activity
	recorded chan struct{}
	hooks    *webhook.Queue
	base     string
	appMu    sync.Mutex
	appBase  string
	client   *http.Client
}

type data struct {
	Counters map[string]int    `json:"counters"`
	Objects  map[string]object `json:"objects"`
}

type object = map[string]any

func New(file string, cfg *Config, clock func() time.Time, rec *record.Recorder, act *record.Activity, hooks *webhook.Queue) (*Fake, error) {
	f := &Fake{file: file, cfg: cfg, clock: func() time.Time { return clock().UTC() }, rec: rec, act: act, hooks: hooks,
		client: &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		data:   data{Counters: map[string]int{}, Objects: map[string]object{}}}
	if b, err := os.ReadFile(file); err == nil {
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.UseNumber()
		if err := dec.Decode(&f.data); err != nil {
			return nil, fmt.Errorf("paddle fake state: %w", err)
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	return f, nil
}

func (f *Fake) SetBaseURL(url string) {
	f.mu.Lock()
	f.base = strings.TrimSuffix(url, "/")
	f.mu.Unlock()
}

func (f *Fake) baseURL() string {
	if f.base == "" {
		return StableURL
	}
	return f.base
}

func (f *Fake) SetApp(url string, transport http.RoundTripper) {
	f.appMu.Lock()
	f.appBase = strings.TrimSuffix(url, "/")
	f.client.Transport = transport
	f.appMu.Unlock()
}

func (f *Fake) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	b, err := json.MarshalIndent(f.data, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(f.file, b, 0o644)
}

func (f *Fake) newID(prefix string) string {
	f.data.Counters[prefix]++
	return fmt.Sprintf("%s_01doppel%018d", prefix, f.data.Counters[prefix])
}

func (f *Fake) uuid(kind string) string {
	f.data.Counters[kind]++
	return fmt.Sprintf("00000000-0000-4000-8000-%012d", f.data.Counters[kind])
}

func stamp(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000000Z") }

func (f *Fake) now() string { return stamp(f.clock()) }

type apiError struct {
	status int
	typ    string
	code   string
	detail string
	errors []any
	docs   string
}

func (e *apiError) body(requestID string) object {
	docs := e.docs
	if docs == "" {
		docs = "https://developer.paddle.com/v1/errors/shared/" + e.code
	}
	inner := object{"type": e.typ, "code": e.code, "detail": e.detail,
		"documentation_url": docs}
	if e.errors != nil {
		inner["errors"] = e.errors
	}
	return object{"error": inner, "meta": object{"request_id": requestID}}
}

func requestError(status int, code, detail string) *apiError {
	return &apiError{status: status, typ: "request_error", code: code, detail: detail}
}

func invalidField(field, message string) *apiError {
	e := requestError(400, "invalid_field", "Invalid request.")
	e.errors = []any{object{"field": field, "message": message}}
	return e
}

func unsupported(field, what string) *apiError {
	return invalidField(field, "doppel's fake Paddle does not support "+what)
}

func notFound(id string) *apiError {
	return requestError(404, "not_found", fmt.Sprintf("Entity %s not found", id))
}

func routeMissing(method, path string) *apiError {
	return requestError(404, "not_found", fmt.Sprintf("doppel's fake Paddle does not support %s %s", method, path))
}

type result struct {
	status     int
	data       any
	pagination object
	err        *apiError
	noContent  bool
}

func ok(v any) result      { return result{status: 200, data: v} }
func created(v any) result { return result{status: 201, data: v} }
func failed(e *apiError) result {
	return result{err: e}
}

type request struct {
	method string
	path   string
	parts  []string
	query  url.Values
	body   any
	origin string
}

func (f *Fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if control(r) {
		defer fake.Direct(f.act, f.hooks)()
	}
	f.act.Begin()
	defer f.act.End()
	recorded := make(chan struct{})
	defer close(recorded)
	raw, _ := io.ReadAll(r.Body)
	call := record.Call{Service: service, Kind: record.Request, Method: r.Method, Path: r.URL.Path}
	if r.URL.RawQuery != "" {
		call.Query = record.Form(r.URL.Query())
	}
	if len(raw) > 0 {
		call.Request = record.Body(r.Header.Get("Content-Type"), raw)
	}
	if f.serveControl(w, r, raw, &call, recorded) {
		f.rec.Add(call)
		return
	}
	f.mu.Lock()
	f.recorded = recorded
	res, stray := f.serve(r, raw)
	requestID := "00000000-0000-4000-8000-000000000000"
	if !stray {
		requestID = f.uuid("request")
	}
	f.mu.Unlock()
	var body []byte
	switch {
	case res.err != nil:
		res.status = res.err.status
		body, _ = json.Marshal(res.err.body(requestID))
	case res.noContent:
		res.status = 204
	default:
		meta := object{"request_id": requestID}
		if res.pagination != nil {
			meta["pagination"] = res.pagination
		}
		body, _ = json.Marshal(object{"data": res.data, "meta": meta})
	}
	if body != nil {
		w.Header().Set("Content-Type", "application/json")
	}
	w.Header().Set("Request-Id", requestID)
	w.WriteHeader(res.status)
	w.Write(body)
	call.Status = res.status
	call.Response = record.Body("application/json", body)
	if stray {
		f.rec.AddStray(call)
	} else {
		f.rec.Add(call)
	}
}

func control(r *http.Request) bool {
	return !realHost(r) && (strings.HasPrefix(r.URL.Path, CheckoutPath) || r.URL.Path == "/pay")
}

func realHost(r *http.Request) bool { return strings.HasSuffix(fake.RequestHost(r), "paddle.com") }

func (f *Fake) serve(r *http.Request, raw []byte) (res result, stray bool) {
	auth := r.Header.Get("Authorization")
	if auth == "" {
		return failed(&apiError{status: 401, typ: "request_error", code: "authentication_missing",
			detail: "Authentication header missing"}), true
	}
	scheme, key, _ := strings.Cut(auth, " ")
	if !strings.EqualFold(scheme, "bearer") || strings.TrimSpace(key) == "" {
		return failed(&apiError{status: 401, typ: "request_error", code: "authentication_malformed",
			detail: "Authentication header included, but incorrectly formatted"}), false
	}
	req := request{method: r.Method, path: r.URL.Path, query: r.URL.Query(),
		parts: strings.Split(strings.Trim(r.URL.Path, "/"), "/"), origin: "http://" + r.Host}
	if realHost(r) {
		req.origin = "https://" + fake.RequestHost(r)
	}
	if len(bytes.TrimSpace(raw)) > 0 {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		if err := dec.Decode(&req.body); err != nil {
			return failed(requestError(400, "bad_request", "Invalid request body: it is not valid JSON.")), false
		}
	}
	return f.route(req), false
}

func (f *Fake) route(q request) result {
	p := q.parts
	m := q.method
	n := len(p)
	switch {
	case p[0] == "products":
		return f.catalog(q, "pro", "product")
	case p[0] == "prices":
		return f.catalog(q, "pri", "price")
	case p[0] == "customers" && n <= 2:
		return f.catalog(q, "ctm", "customer")
	case p[0] == "customers" && n >= 3 && (p[2] == "addresses" || p[2] == "businesses"):
		return f.customerChild(q)
	case p[0] == "transactions" && n == 2 && p[1] == "preview" && m == "POST":
		return f.previewTransaction(q)
	case p[0] == "transactions" && n <= 2:
		return f.transactions(q)
	case p[0] == "subscriptions":
		return f.subscriptions(q)
	case p[0] == "notification-settings":
		return f.notificationSettings(q)
	case p[0] == "adjustments" && n == 1:
		return f.adjustments(q)
	}
	return failed(routeMissing(m, q.path))
}

type spec map[string]any

type anyValue struct{}

var free = anyValue{}

func check(v any, s spec) *apiError { return checkAt(v, s, "") }

func checkAt(v any, s spec, at string) *apiError {
	m, isObj := v.(map[string]any)
	if !isObj {
		if v == nil && at == "" {
			return nil
		}
		return invalidField(strings.TrimPrefix(at, "."), "must be an object")
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		field := strings.TrimPrefix(at+"."+k, ".")
		want, known := s[k]
		if !known {
			return unsupported(field, "the field "+field)
		}
		switch want := want.(type) {
		case spec:
			if m[k] == nil {
				continue
			}
			if err := checkAt(m[k], want, "."+field); err != nil {
				return err
			}
		case []spec:
			if m[k] == nil {
				continue
			}
			l, isList := m[k].([]any)
			if !isList {
				return invalidField(field, "must be an array")
			}
			for i, item := range l {
				if err := checkAt(item, want[0], fmt.Sprintf(".%s[%d]", field, i)); err != nil {
					return err
				}
			}
		case nil:
			switch m[k].(type) {
			case map[string]any, []any:
				return invalidField(field, "must be a scalar value")
			}
		}
	}
	return nil
}

func str(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

func obj(v any) object {
	m, _ := v.(map[string]any)
	return m
}

func list(v any) []any {
	l, _ := v.([]any)
	return l
}

func oneOf(m object, key string, values ...string) *apiError {
	v, present := m[key]
	if !present {
		return nil
	}
	s, _ := v.(string)
	for _, allowed := range values {
		if s == allowed {
			return nil
		}
	}
	return invalidField(key, fmt.Sprintf("must be one of: %s", strings.Join(values, ", ")))
}

func copyValue(v any) any {
	switch v := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, x := range v {
			out[k] = copyValue(x)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, x := range v {
			out[i] = copyValue(x)
		}
		return out
	}
	return v
}

const hidden = "_doppel_"

func visible(o object) object {
	out := object{}
	for k, v := range o {
		if !strings.HasPrefix(k, hidden) {
			out[k] = copyValue(v)
		}
	}
	return out
}

func amount(v any) (int64, bool) {
	s, isStr := v.(string)
	if !isStr || s == "" || strings.TrimLeft(s, "0123456789") != "" {
		return 0, false
	}
	n, err := strconv.ParseInt(s, 10, 64)
	return n, err == nil
}

func amountOf(v any) int64 {
	n, _ := amount(v)
	return n
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func intOf(v any) (int64, bool) {
	switch v := v.(type) {
	case json.Number:
		n, err := v.Int64()
		return n, err == nil
	case int64:
		return v, true
	case int:
		return int64(v), true
	case float64:
		return int64(v), v == float64(int64(v))
	}
	return 0, false
}

func (f *Fake) ofKind(prefix string) []object {
	var out []object
	for id, o := range f.data.Objects {
		if strings.HasPrefix(id, prefix+"_") {
			out = append(out, o)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i]["id"].(string) < out[j]["id"].(string) })
	return out
}

func (f *Fake) get(prefix, id string) (object, *apiError) {
	o, found := f.data.Objects[id]
	if !found || !strings.HasPrefix(id, prefix+"_") {
		return nil, notFound(id)
	}
	return o, nil
}

func (f *Fake) page(q request, items []object, allowed map[string]bool, keep func(o object, query url.Values) (bool, *apiError), render func(object) object) result {
	for k := range q.query {
		if k != "after" && k != "per_page" && k != "order_by" && !allowed[k] {
			return failed(unsupported(k, "the query parameter "+k+" on "+q.path))
		}
	}
	perPage := 50
	if s := q.query.Get("per_page"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > 200 {
			return failed(invalidField("per_page", "must be between 1 and 200"))
		}
		perPage = n
	}
	switch q.query.Get("order_by") {
	case "", "id[ASC]":
	case "id[DESC]":
		for i, j := 0, len(items)-1; i < j; i, j = i+1, j-1 {
			items[i], items[j] = items[j], items[i]
		}
	default:
		return failed(unsupported("order_by", "order_by="+q.query.Get("order_by")+" (id[ASC], id[DESC])"))
	}
	var matching []object
	for _, o := range items {
		if keep != nil {
			k, err := keep(o, q.query)
			if err != nil {
				return failed(err)
			}
			if !k {
				continue
			}
		}
		matching = append(matching, o)
	}
	start := 0
	if after := q.query.Get("after"); after != "" {
		start = len(matching)
		for i, o := range matching {
			if o["id"] == after {
				start = i + 1
			}
		}
	}
	end := min(start+perPage, len(matching))
	data := []any{}
	for _, o := range matching[start:end] {
		data = append(data, render(o))
	}
	next := url.Values{}
	for k, v := range q.query {
		next[k] = v
	}
	if end > start {
		next.Set("after", matching[end-1]["id"].(string))
	}
	link := q.origin + q.path + "?" + next.Encode()
	return result{status: 200, data: data, pagination: object{"per_page": perPage, "next": link,
		"has_more": end < len(matching), "estimated_total": len(matching)}}
}

func inList(query url.Values, key, v string) bool {
	s := query.Get(key)
	if s == "" {
		return true
	}
	for _, x := range strings.Split(s, ",") {
		if strings.TrimSpace(x) == v {
			return true
		}
	}
	return false
}

func includes(query url.Values, allowed ...string) (map[string]bool, *apiError) {
	out := map[string]bool{}
	s := query.Get("include")
	if s == "" {
		return out, nil
	}
	for _, x := range strings.Split(s, ",") {
		found := false
		for _, a := range allowed {
			found = found || a == x
		}
		if !found {
			return nil, unsupported("include", "include="+x)
		}
		out[x] = true
	}
	return out, nil
}
